//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/exadmax/TeamAgentOrchestrator/internal/gitflow"
	"github.com/exadmax/TeamAgentOrchestrator/internal/tasks"
)

func sprintFixtures(t *testing.T, mode string) (string, string, func() *App) {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := filepath.Join(bin, "calls")
	t.Setenv("CALL_LOG", log)
	t.Setenv("SCENARIO", mode)
	t.Setenv("TRACE_DIR", bin)
	if err := os.WriteFile(log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex", "opencode", "trace.sh"} {
		data, err := os.ReadFile(filepath.Join("testdata", "flow-cli", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, name), data, 0755); err != nil {
			t.Fatal(err)
		}
	}
	newApp := func() *App {
		a := NewApp()
		for i, c := range a.catalog {
			if c.ID == "codex" || c.ID == "opencode" {
				a.catalog[i].Exe = filepath.Join(bin, c.ID)
			}
		}
		return a
	}
	return bin, log, newApp
}

// Exercise the same exported calls as the Sprints view, including real subprocesses,
// stream decoding, disk persistence, callbacks and the sequential scheduler.
func TestSprintCLI(t *testing.T) {
	for _, mode := range []string{"changes", "human", "peer", "commit", "pr", "unauthorized"} {
		t.Run(mode, func(t *testing.T) {
			dir := gitInit(t)
			bin, log, newApp := sprintFixtures(t, mode)
			a := newApp()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(a.open(dir))
			var prReady atomic.Bool
			if mode == "pr" {
				repo := a.gitRepo()
				repo.LookPath = func(string) (string, error) { return "fake-gh", nil }
				repo.Exec = func(ctx context.Context, dir, name string, args ...string) (string, error) {
					if slices.Contains(args, "remote") {
						if slices.Contains(args, "get-url") {
							return "https://example.invalid/repo", nil
						}
						return "origin", nil
					}
					if name == "gh" {
						if prReady.Load() {
							return "https://example.invalid/pr/1", nil
						}
						return "", errors.New("simulated PR failure")
					}
					if slices.Contains(args, "push") {
						return "", nil
					}
					return gitflow.DefaultExec(ctx, dir, name, args...)
				}
			}
			check(a.NewSprint("Sprint", ""))
			check(a.StartSprint("S1"))
			for _, name := range []string{"A", "B", "dependent"} {
				check(a.AddTask(tasks.NewTask{Title: "Card " + name, Assignee: "engenheiro", Sprint: "S1"}))
			}
			check(a.SetTaskDeps("T003", []string{"T001"}))
			head := func() string {
				out, err := exec.Command("git", "-C", dir, "rev-parse", "main").Output()
				check(err)
				return string(out)
			}
			base := head()
			hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
			if mode == "commit" {
				check(os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0755))
			}
			check(a.StartFlow(true)) // stale clients may still pass the old auto-merge flag
			wait := func(predicate func(BoardView) bool) BoardView {
				t.Helper()
				end := time.Now().Add(10 * time.Second)
				for {
					b := a.Board()
					if predicate(b) {
						return b
					}
					if time.Now().After(end) {
						calls, _ := os.ReadFile(log)
						t.Fatalf("timeout: calls=%s board=%+v", calls, b)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if mode == "commit" || mode == "pr" {
				v := wait(func(b BoardView) bool { return b.Flow.Waiting && b.Tasks[0].Block.Stage == "submit" })
				if v.Tasks[0].Approved {
					t.Fatal("approved failed commit")
				}
				if mode == "commit" {
					check(os.Remove(hook))
				} else {
					prReady.Store(true)
				}
				check(a.AnswerTask("T001", "retry"))
			}
			if mode == "human" || mode == "unauthorized" {
				v := wait(func(b BoardView) bool { return b.Flow.Waiting && b.Tasks[0].Blocked() && b.Tasks[1].Approved })
				original := v.Tasks[0]
				if original.Block.Stage != "review" || original.Block.Agent != "revisor" || v.Tasks[2].Status != tasks.Ready {
					t.Fatal(v)
				}
				a.StopFlow()
				a = newApp()
				check(a.open(dir))
				restored := a.Board().Tasks[0]
				if restored.Block != original.Block || restored.Question != original.Question {
					t.Fatal("reopen lost origin")
				}
				check(a.StartFlow(false))
				reviewerPath := filepath.Join(bin, "opencode")
				check(os.Rename(reviewerPath, reviewerPath+".off"))
				if err := a.AnswerTask("T001", "limited to CSV"); err == nil {
					t.Fatal("expected launch failure")
				}
				saved, err := tasks.Load(dir)
				check(err)
				card, _ := saved.Task("T001")
				if card.Question != original.Question || card.Block != original.Block {
					t.Fatalf("lost review block: %+v", card)
				}
				check(os.Rename(reviewerPath+".off", reviewerPath))
				check(a.AnswerTask("T001", "limited to CSV"))
			}
			v := wait(func(b BoardView) bool { return b.Flow.Waiting && b.Tasks[0].Approved && b.Tasks[1].Approved })
			calls, err := os.ReadFile(log)
			check(err)
			want := "A-work\nA-review\nA-work\nA-review\nB-work\nB-review\n"
			switch mode {
			case "human", "unauthorized":
				want = "A-work\nA-review\nB-work\nB-review\nA-review\n"
			case "peer":
				want = "A-work\nA-review\npeer\nA-review\nB-work\nB-review\n"
			case "commit", "pr":
				want = "A-work\nB-work\nB-review\nA-review\n"
			}
			if string(calls) != want {
				t.Fatalf("calls %q want %q", calls, want)
			}
			for i, call := range strings.Fields(want) {
				trace := filepath.Join(bin, fmt.Sprint(i+1))
				read := func(file string) string {
					data, err := os.ReadFile(filepath.Join(trace, file))
					check(err)
					return strings.TrimSpace(string(data))
				}
				id := "T001"
				if strings.HasPrefix(call, "B-") {
					id = "T002"
				}
				prompt := read("prompt")
				require := func(parts ...string) {
					for _, part := range parts {
						if !strings.Contains(prompt, part) {
							t.Fatalf("%s prompt missing %q: %s", call, part, prompt)
						}
					}
				}
				require(id)
				if read("cwd") != filepath.Join(dir, ".tao", "worktrees", id) {
					t.Fatalf("wrong worktree for %s", call)
				}
				if mode == "changes" {
					switch i {
					case 1:
						require("Review the task", "check-output: PASS", "change.txt |", "[work / engenheiro]")
					case 2:
						require("[review / revisor]", "CHANGES: add the CSV header", "repair item two: check HEADER in change.txt")
					case 3:
						require("check-header: PASS", "change.txt |", "fixed both")
					}
				}
				if mode == "human" && i == 4 {
					require("Review the task", "Which scope is approved?", "limited to CSV")
				}
				t.Logf("%s %s -> %s", id, call, read("reply"))
			}
			if v.Tasks[2].Status != tasks.Ready || v.Tasks[0].Status != tasks.Review || base != head() {
				t.Fatal("dependency or merge gate failed")
			}
			if mode == "changes" && (!strings.Contains(v.Tasks[0].Handoffs[0].Report, "check-output: PASS") || !strings.Contains(v.Tasks[0].Handoffs[1].Report, "repair item two")) {
				t.Fatal("incomplete persisted handoffs")
			}
		})
	}
}

func TestSprintDependencyGraph(t *testing.T) {
	dir := gitInit(t)
	bin, log, newApp := sprintFixtures(t, "graph")
	a := newApp()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if git("remote") != "" {
		t.Fatal("fixture has remote")
	}
	check(a.open(dir))
	check(a.NewSprint("Graph", ""))
	check(a.StartSprint("S1"))
	for _, name := range []string{"A", "B", "C", "D", "E"} {
		check(a.AddTask(tasks.NewTask{Title: "Graph card " + name, Assignee: "engenheiro", Sprint: "S1"}))
	}
	check(a.SetTaskDeps("T002", []string{"T001"}))
	check(a.SetTaskDeps("T003", []string{"T002"}))
	check(a.SetTaskDeps("T004", []string{"T001"}))
	check(a.SetTaskDeps("T005", []string{"T003", "T004"}))
	if a.SetTaskDeps("T001", []string{"T005"}) == nil || a.SetTaskDeps("T005", []string{"missing"}) == nil {
		t.Fatal("accepted invalid dependency")
	}
	check(a.SetTaskPriority("T004", true))
	head := git("rev-parse", "main")
	check(a.StartFlow(true))
	// Every checkpoint is quiescent. Compare the complete process ledger, the five
	// persisted statuses and the actual git ref before allowing the next manual action.
	checkpoint := func(states, ledger string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			b := a.Board()
			var got []string
			for _, card := range b.Tasks {
				value := string(card.Status)
				switch {
				case card.Running:
					value = "running"
				case card.Blocked():
					value = "question"
				case card.Approved && card.Status == tasks.Review:
					value = "approved"
				}
				got = append(got, value)
			}
			calls, err := os.ReadFile(log)
			check(err)
			if strings.Join(got, " ") == states && (b.Flow.Waiting || !b.Flow.On) {
				if strings.Join(strings.Fields(string(calls)), " ") != ledger {
					t.Fatalf("unexpected process sequence: %s", calls)
				}
				if git("rev-parse", "main") != head {
					t.Fatal("main moved without manual merge")
				}
				t.Logf("%s | %s", states, ledger)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("wanted %s; got %v; calls %s", states, got, calls)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	merge := func(id string) {
		t.Helper()
		check(a.MergeTask(id))
		next := git("rev-parse", "main")
		if next == head || git("show", "main:"+id+".txt") != id {
			t.Fatalf("manual merge did not integrate %s", id)
		}
		head = next
	}
	ledger := "T001-work T001-review"
	checkpoint("approved ready ready ready ready", ledger)
	merge("T001")
	ledger += " T004-work T004-review T002-work T002-review"
	checkpoint("done approved ready question ready", ledger)
	merge("T002")
	ledger += " T003-work T003-review"
	checkpoint("done done approved question ready", ledger)
	merge("T003")
	checkpoint("done done done question ready", ledger)
	a.StopFlow()
	a = newApp()
	check(a.open(dir))
	if block := a.Board().Tasks[3].Block; block.Stage != "review" || block.Agent != "revisor" {
		t.Fatalf("reopened origin: %+v", block)
	}
	check(a.StartFlow(false))
	check(a.AnswerTask("T004", "include CSV"))
	ledger += " T004-review"
	checkpoint("done done done approved ready", ledger)
	merge("T004")
	ledger += " T005-work T005-review"
	checkpoint("done done done done approved", ledger)
	merge("T005")
	checkpoint("done done done done done", ledger)
	if _, err := os.Stat(filepath.Join(bin, "overlap")); !os.IsNotExist(err) {
		t.Fatalf("overlap marker: %v", err)
	}
}

func TestReviewRemainsBoundToCommitAfterRestart(t *testing.T) {
	dir := gitInit(t)
	_, log, newApp := sprintFixtures(t, "commit")
	a := newApp()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	check(a.open(dir))
	check(a.AddTask(tasks.NewTask{Title: "Card A", Assignee: "engenheiro"}))
	check(a.StartFlow(false))
	waitApproval := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			b := a.Board()
			if b.Flow.Waiting && b.Tasks[0].Approved {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("missing approval")
	}
	waitApproval()
	a.StopFlow()
	wt := filepath.Join(dir, ".tao", "worktrees", "T001")
	check(os.WriteFile(filepath.Join(wt, "change.txt"), []byte("new scope\n"), 0644))
	runGit(wt, "commit", "-am", "change after review")
	base := runGit(dir, "rev-parse", "main")
	a = newApp()
	check(a.open(dir))
	if err := a.MergeTask("T001"); err == nil {
		t.Fatal("merged a different commit with the previous approval")
	}
	if runGit(dir, "rev-parse", "main") != base || a.Board().Tasks[0].Approved {
		t.Fatal("stale approval survived")
	}
	check(a.StartFlow(false))
	waitApproval()
	if runGit(dir, "rev-parse", "main") != base {
		t.Fatal("review auto-merged")
	}
	check(a.MergeTask("T001"))
	if a.Board().Tasks[0].Status != tasks.Done || runGit(dir, "show", "main:change.txt") != "new scope" {
		t.Fatal("manual merge missing")
	}
	calls, err := os.ReadFile(log)
	check(err)
	if string(calls) != "A-work\nA-review\nA-review\n" {
		t.Fatalf("wrong resume: %s", calls)
	}
}

// The child exits after the real worktree commit but before the callback can
// submit the card. A new app process must recover using only persisted data.
func TestRestartAfterWorkerCommit(t *testing.T) {
	if dir := os.Getenv("TAO_CRASH_TEST_PROJECT"); dir != "" {
		a := NewApp()
		for i, c := range a.catalog {
			if c.ID == "codex" || c.ID == "opencode" {
				a.catalog[i].Exe = filepath.Join(os.Getenv("TRACE_DIR"), c.ID)
			}
		}
		if err := a.open(dir); err != nil {
			t.Fatal(err)
		}
		a.gitRepo().Exec = func(ctx context.Context, dir, name string, args ...string) (string, error) {
			out, err := gitflow.DefaultExec(ctx, dir, name, args...)
			if err == nil && slices.Contains(args, "commit") {
				os.Exit(42)
			}
			return out, err
		}
		if err := a.StartFlow(false); err != nil {
			t.Fatal(err)
		}
		<-time.After(10 * time.Second)
		t.Fatal("did not reach commit")
	}
	dir := gitInit(t)
	_, log, newApp := sprintFixtures(t, "commit")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	a := newApp()
	check(a.open(dir))
	check(a.AddTask(tasks.NewTask{Title: "Card A", Assignee: "engenheiro"}))
	child := exec.Command(os.Args[0], "-test.run=^TestRestartAfterWorkerCommit$")
	child.Env = append(os.Environ(), "TAO_CRASH_TEST_PROJECT="+dir)
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("crash point: %v %s", err, out)
	}
	a = newApp()
	check(a.open(dir))
	check(a.StartFlow(false))
	deadline := time.Now().Add(10 * time.Second)
	for !a.Flow().Waiting && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	calls, err := os.ReadFile(log)
	check(err)
	card := a.Board().Tasks[0]
	if !card.Approved || string(calls) != "A-work\nA-review\n" || !strings.Contains(card.Summary, "check-output: PASS") {
		t.Fatalf("restart: %q approved=%v report=%q", calls, card.Approved, card.Summary)
	}
}

// Hold the first reviewer after it receives its prompt, edit the live card,
// then let that reviewer return APPROVED for the superseded criteria.
func TestReviewCriteriaEdit(t *testing.T) {
	dir := gitInit(t)
	bin, log, newApp := sprintFixtures(t, "criteria")
	a := newApp()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatal("timed out")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	check(a.open(dir))
	check(a.AddTask(tasks.NewTask{Title: "Card A", Done: "accept CSV", Assignee: "engenheiro"}))
	check(a.StartFlow(false))
	wait(func() bool { _, err := os.Stat(filepath.Join(bin, "review-started")); return err == nil })
	card := a.Board().Tasks[0].Task
	card.Done = "require JSON"
	check(a.UpdateTask(card))
	check(os.WriteFile(filepath.Join(bin, "release-review"), nil, 0600))
	wait(func() bool { return a.Flow().Waiting && a.Board().Tasks[0].Approved })
	a.StopFlow()
	read := func(path string) string { t.Helper(); data, err := os.ReadFile(path); check(err); return string(data) }
	if got := read(log); got != "A-work\nA-review\nA-review\n" {
		t.Fatalf("accepted stale verdict: calls=%q", got)
	}
	if !strings.Contains(read(filepath.Join(bin, "3", "prompt")), "Done when: require JSON") {
		t.Fatal("new reviewer did not receive current criteria")
	}
	card = a.Board().Tasks[0].Task
	if len(card.Verdicts) != 1 {
		t.Fatalf("obsolete verdict in history: %v", card.Verdicts)
	}
	// An unrelated edit preserves approval. A subsequent scope edit revokes it,
	// even across restart and even though the Git commit did not move.
	card.Priority = tasks.High
	check(a.UpdateTask(card))
	if !a.Board().Tasks[0].Approved {
		t.Fatal("priority change revoked approval")
	}
	card.Done = "require schema validation"
	check(a.UpdateTask(card))
	a = newApp()
	check(a.open(dir))
	if a.Board().Tasks[0].Approved || a.MergeTask(card.ID) == nil {
		t.Fatal("scope edit retained approval after restart")
	}
	check(a.StartFlow(false))
	wait(func() bool { return a.Flow().Waiting && a.Board().Tasks[0].Approved })
	if !strings.Contains(read(filepath.Join(bin, "4", "prompt")), "Done when: require schema validation") {
		t.Fatal("restart lost criteria")
	}
	check(a.MergeTask(card.ID))
	wait(func() bool { return !a.Flow().On })
	if a.Board().Tasks[0].Status != tasks.Done {
		t.Fatal("fresh review did not allow manual merge")
	}
}
