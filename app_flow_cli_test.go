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

// Exercise the same exported calls as the Sprints view, including real subprocesses,
// stream decoding, disk persistence, callbacks and the sequential scheduler.
func TestSprintCLI(t *testing.T) {
	for _, mode := range []string{"changes", "human", "peer", "commit", "pr", "unauthorized"} {
		t.Run(mode, func(t *testing.T) {
			dir := gitInit(t)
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
