// Package tasks gerencia o quadro versionável de tarefas e sprints.
package tasks

import (
	"encoding/json"
	"fmt"
	"github.com/exadmax/TeamAgentOrchestrator/internal/fsx"
	"github.com/exadmax/TeamAgentOrchestrator/internal/i18n"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const FileName = "tao.tasks.json"
const historyLimit = 50

type Status string

const (
	Proposed   Status = "proposed"
	Ready      Status = "ready"
	InProgress Status = "in_progress"
	Review     Status = "review"
	Done       Status = "done"
)

var Statuses = []Status{Proposed, Ready, InProgress, Review, Done}

func (s Status) Label() string {
	switch s {
	case Proposed:
		return i18n.T("tasks.status.proposed")
	case Ready:
		return i18n.T("tasks.status.ready")
	case InProgress:
		return i18n.T("tasks.status.in_progress")
	case Review:
		return i18n.T("tasks.status.review")
	case Done:
		return i18n.T("tasks.status.done")
	}
	return string(s)
}

type Priority string

const (
	Normal Priority = "normal"
	High   Priority = "high"
)

type Event struct {
	At   time.Time `json:"at"`
	By   string    `json:"by"`
	What string    `json:"what"`
	Key  string    `json:"key,omitempty"`
	Args []string  `json:"args,omitempty"`
}

// Text translates structured events and preserves legacy history verbatim.
func (e Event) Text() string {
	if e.Key == "" {
		return e.What
	}
	return i18n.T(e.Key, eventArgs(e.Args)...)
}
func eventArgs(args []string) []any {
	out := make([]any, len(args))
	for i, arg := range args {
		out[i] = arg
	}
	return out
}

type Block struct {
	Kind  string `json:"kind"`
	Stage string `json:"stage"`
	Agent string `json:"agent"`
}

type Handoff struct {
	Stage  string `json:"stage"`
	Agent  string `json:"agent"`
	Report string `json:"report"`
}

type Task struct {
	ReviewScopeVersion uint64 `json:"review_scope_version,omitempty"`

	SubmissionAgent string    `json:"submission_agent,omitempty"`
	ReviewedCommit  string    `json:"reviewed_commit,omitempty"`
	Block           Block     `json:"block,omitzero"`
	Handoffs        []Handoff `json:"handoffs,omitempty"`
	Branch          string    `json:"branch,omitempty"`
	PR              string    `json:"pr,omitempty"`
	Approved        bool      `json:"approved,omitempty"`
	ID              string    `json:"id"`
	Title           string    `json:"title"`
	Done            string    `json:"done"`
	Assignee        string    `json:"assignee"`
	Reviewer        string    `json:"reviewer,omitempty"`
	Sprint          string    `json:"sprint,omitempty"`
	Deps            []string  `json:"deps,omitempty"`
	Status          Status    `json:"status"`
	Priority        Priority  `json:"priority"`
	Origin          string    `json:"origin"`
	Question        string    `json:"question,omitempty"`
	Summary         string    `json:"summary,omitempty"`
	Verdicts        []string  `json:"verdicts,omitempty"`
	Archived        bool      `json:"archived,omitempty"`
	Created         time.Time `json:"created"`
	Updated         time.Time `json:"updated"`
	History         []Event   `json:"history,omitempty"`
}

func (t Task) Blocked() bool { return t.Question != "" }

type SprintStatus string

const (
	Planned SprintStatus = "planned"
	Active  SprintStatus = "active"
	Closed  SprintStatus = "closed"
)

type Sprint struct {
	ID      string       `json:"id"`
	Title   string       `json:"title"`
	Goal    string       `json:"goal"`
	Status  SprintStatus `json:"status"`
	Created time.Time    `json:"created"`
	Started *time.Time   `json:"started,omitempty"`
	Closed  *time.Time   `json:"closed,omitempty"`
	Retro   []string     `json:"retro,omitempty"`
}
type Board struct {
	Sprints []Sprint `json:"sprints"`
	Tasks   []Task   `json:"tasks"`
}

func Load(dir string) (*Board, error) {
	b := &Board{Sprints: []Sprint{}, Tasks: []Task{}}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if os.IsNotExist(err) {
		return b, nil
	}
	if err != nil {
		return nil, i18n.Err("tasks.read_board", err)
	}
	if err = json.Unmarshal(data, b); err != nil {
		return nil, i18n.Err("tasks.invalid_board", err)
	}
	return b, nil
}

// ResumeBlock recovers the origin from older cards without rewriting imported board data.
func (t Task) ResumeBlock() Block {
	if t.Block.Stage != "" || !t.Blocked() {
		return t.Block
	}
	by := "user"
	for j := len(t.History) - 1; j >= 0; j-- {
		if t.History[j].Key == "tasks.event.question" {
			by = t.History[j].By
			break
		}
	}
	return t.originBlock("question", by)
}

func (t Task) originBlock(kind, by string) Block {
	stage, agent := "work", t.Assignee
	if t.Status == Review {
		stage, agent = "review", t.Reviewer
	}
	if by != "" && by != "user" {
		agent = by
	}
	return Block{Kind: kind, Stage: stage, Agent: agent}
}

func (b *Board) Save(dir string) error {
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return i18n.Err("tasks.encode_board", err)
	}
	f, err := os.CreateTemp(dir, ".tao.tasks-*")
	if err != nil {
		return i18n.Err("tasks.create_temp", err)
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err != nil {
		f.Close()
		return i18n.Err("tasks.write_board", err)
	}
	if err = f.Close(); err != nil {
		return i18n.Err("tasks.close_temp", err)
	}
	if err = fsx.Replace(f.Name(), filepath.Join(dir, FileName)); err != nil {
		return i18n.Err("tasks.replace_board", err)
	}
	return nil
}
func nextID(ids []string, prefix string, width int) string {
	max := 0
	for _, id := range ids {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(id, prefix)
		if suffix == "" || strings.IndexFunc(suffix, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err == nil && n > max {
			max = n
		}
	}
	return fmt.Sprintf("%s%0*d", prefix, width, max+1)
}
func (b *Board) NewSprint(title, goal string, now time.Time) (Sprint, error) {
	if strings.TrimSpace(title) == "" {
		return Sprint{}, i18n.Err("tasks.sprint_title_required")
	}
	ids := []string{}
	for _, s := range b.Sprints {
		ids = append(ids, s.ID)
	}
	s := Sprint{ID: nextID(ids, "S", 1), Title: title, Goal: goal, Status: Planned, Created: now}
	b.Sprints = append(b.Sprints, s)
	return s, nil
}
func (b *Board) sprintIndex(id string) (int, error) {
	for i := range b.Sprints {
		if b.Sprints[i].ID == id {
			return i, nil
		}
	}
	return -1, i18n.Err("tasks.sprint_not_found", id)
}
func (b *Board) Sprint(id string) (Sprint, bool) {
	i, e := b.sprintIndex(id)
	if e != nil {
		return Sprint{}, false
	}
	s := b.Sprints[i]
	s.Retro = append([]string(nil), s.Retro...)
	if s.Started != nil {
		v := *s.Started
		s.Started = &v
	}
	if s.Closed != nil {
		v := *s.Closed
		s.Closed = &v
	}
	return s, true
}
func (b *Board) ActiveSprint() (Sprint, bool) {
	for _, s := range b.Sprints {
		if s.Status == Active {
			return b.Sprint(s.ID)
		}
	}
	return Sprint{}, false
}
func (b *Board) StartSprint(id string, now time.Time) error {
	i, e := b.sprintIndex(id)
	if e != nil {
		return e
	}
	if b.Sprints[i].Status != Planned {
		return i18n.Err("tasks.sprint_must_be_planned", id)
	}
	if s, ok := b.ActiveSprint(); ok {
		return i18n.Err("tasks.active_sprint_exists", s.ID)
	}
	b.Sprints[i].Status = Active
	b.Sprints[i].Started = &now
	return nil
}
func (b *Board) validSprint(id string) error {
	if id == "" {
		return nil
	}
	i, e := b.sprintIndex(id)
	if e != nil {
		return e
	}
	if b.Sprints[i].Status == Closed {
		return i18n.Err("tasks.sprint_closed", id)
	}
	return nil
}
func (b *Board) CloseSprint(id string, retro []string, carryTo string, now time.Time) error {
	i, e := b.sprintIndex(id)
	if e != nil {
		return e
	}
	if b.Sprints[i].Status != Active {
		return i18n.Err("tasks.sprint_must_be_active", id)
	}
	if carryTo == id {
		return i18n.Err("tasks.same_sprint")
	}
	if e = b.validSprint(carryTo); e != nil {
		return e
	}
	for j := range b.Tasks {
		t := &b.Tasks[j]
		if t.Sprint == id && t.Status != Done && !t.Archived {
			t.Sprint = carryTo
			t.Updated = now
		}
	}
	b.Sprints[i].Status = Closed
	b.Sprints[i].Closed = &now
	b.Sprints[i].Retro = append([]string(nil), retro...)
	return nil
}

type NewTask struct {
	Title, Done, Assignee, Sprint, Origin string
	Priority                              Priority
	Proposed                              bool
}

func validPriority(p Priority) error {
	if p != Normal && p != High {
		return i18n.Err("tasks.invalid_priority", p)
	}
	return nil
}
func (b *Board) AddTask(n NewTask, by string, now time.Time) (Task, error) {
	if strings.TrimSpace(n.Title) == "" {
		return Task{}, i18n.Err("tasks.title_required")
	}
	if e := b.validSprint(n.Sprint); e != nil {
		return Task{}, e
	}
	if n.Priority == "" {
		n.Priority = Normal
	}
	if e := validPriority(n.Priority); e != nil {
		return Task{}, e
	}
	if n.Origin == "" {
		n.Origin = "manual"
	}
	ids := []string{}
	for _, t := range b.Tasks {
		ids = append(ids, t.ID)
	}
	t := Task{ID: nextID(ids, "T", 3), Title: n.Title, Done: n.Done, Assignee: n.Assignee, Sprint: n.Sprint, Origin: n.Origin, Priority: n.Priority, Status: Ready, Created: now}
	if n.Proposed {
		t.Status = Proposed
	}
	record(&t, by, "tasks.event.created", now)
	b.Tasks = append(b.Tasks, t)
	return cloneTask(t), nil
}
func cloneTask(t Task) Task {
	t.Handoffs = append([]Handoff(nil), t.Handoffs...)
	t.History = append([]Event(nil), t.History...)
	for i := range t.History {
		t.History[i].Args = append([]string(nil), t.History[i].Args...)
	}
	t.Verdicts = append([]string(nil), t.Verdicts...)
	t.Deps = append([]string(nil), t.Deps...)
	return t
}
func (b *Board) taskIndex(id string) (int, error) {
	for i := range b.Tasks {
		if b.Tasks[i].ID == id {
			return i, nil
		}
	}
	return -1, i18n.Err("tasks.not_found", id)
}
func (b *Board) Task(id string) (Task, bool) {
	i, e := b.taskIndex(id)
	if e != nil {
		return Task{}, false
	}
	return cloneTask(b.Tasks[i]), true
}
func record(t *Task, by, key string, now time.Time, args ...string) {
	t.Updated = now
	t.History = append(t.History, Event{At: now, By: by, Key: key, Args: append([]string(nil), args...), What: i18n.TL(i18n.EN, key, eventArgs(args)...)})
	if len(t.History) > historyLimit {
		t.History = append([]Event(nil), t.History[len(t.History)-historyLimit:]...)
	}
}
func (b *Board) mutate(id, by string, now time.Time, fn func(*Task) (Event, error)) error {
	i, e := b.taskIndex(id)
	if e != nil {
		return e
	}
	t := cloneTask(b.Tasks[i])
	what, e := fn(&t)
	if e != nil {
		return e
	}
	record(&t, by, what.Key, now, what.Args...)
	b.Tasks[i] = t
	return nil
}
func require(t *Task, states ...Status) error {
	if !t.Archived {
		for _, s := range states {
			if t.Status == s {
				return nil
			}
		}
	}
	return i18n.Err("tasks.invalid_state", t.ID)
}
func (b *Board) UpdateTask(t Task, by string, now time.Time) error {
	return b.mutate(t.ID, by, now, func(old *Task) (Event, error) {
		if strings.TrimSpace(t.Title) == "" {
			return Event{}, i18n.Err("tasks.title_required")
		}
		if e := validPriority(t.Priority); e != nil {
			return Event{}, e
		}
		if e := b.validSprint(t.Sprint); e != nil {
			return Event{}, e
		}
		event := Event{Key: "tasks.event.edited"}
		if old.Status == Review && (old.Title != t.Title || old.Done != t.Done || old.Reviewer != t.Reviewer) {
			old.ReviewScopeVersion++
			old.Approved = false
			old.ReviewedCommit = ""
			if old.Block.Kind != "failure" || old.Reviewer != t.Reviewer {
				old.Question = ""
				old.Block = Block{}
			}
			event.Key = "tasks.event.review_scope_changed"
		}
		old.Title = t.Title
		old.Done = t.Done
		old.Assignee = t.Assignee
		old.Reviewer = t.Reviewer
		old.Sprint = t.Sprint
		old.Priority = t.Priority
		return event, nil
	})
}
func (b *Board) Approve(id, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Proposed); e != nil {
			return Event{}, e
		}
		t.Status = Ready
		return Event{Key: "tasks.event.approved"}, nil
	})
}
func (b *Board) Start(id, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Ready, InProgress); e != nil {
			return Event{}, e
		}
		if open := b.DepsOpen(*t); len(open) > 0 {
			return Event{}, i18n.Err("tasks.deps_open", t.ID, strings.Join(open, ", "))
		}
		t.ReviewedCommit = ""
		t.Approved = false
		t.Status = InProgress
		t.Question = ""
		t.Block = Block{}
		return Event{Key: "tasks.event.started"}, nil
	})
}
func (b *Board) Ask(id, by, question string, now time.Time) error {
	return b.Wait(id, by, question, Block{Kind: "question"}, now)
}

func (b *Board) Wait(id, by, question string, block Block, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Proposed, Ready, InProgress, Review); e != nil {
			return Event{}, e
		}
		if strings.TrimSpace(question) == "" {
			return Event{}, i18n.Err("tasks.question_required")
		}
		if block.Stage == "" {
			block = t.originBlock(block.Kind, by)
		}
		t.Block = block
		t.Question = question
		return Event{Key: "tasks.event.question", Args: []string{question}}, nil
	})
}
func (b *Board) Answer(id, by, answer string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Proposed, Ready, InProgress, Review); e != nil {
			return Event{}, e
		}
		if !t.Blocked() {
			return Event{}, i18n.Err("tasks.no_pending_question", id)
		}
		t.Question = ""
		t.Block = Block{}
		return Event{Key: "tasks.event.answer", Args: []string{answer}}, nil
	})
}

// Keep the evidence on the card even if the origin session cannot be restarted.
func (b *Board) PeerEvidence(id, by, fact string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if !t.Blocked() {
			return Event{}, i18n.Err("tasks.no_pending_question", id)
		}
		t.Handoffs = append(t.Handoffs, Handoff{Stage: t.Block.Stage, Agent: by, Report: fact})
		return Event{Key: "tasks.event.peer_evidence", Args: []string{fact}}, nil
	})
}

// CheckpointWork records the complete worker reply before any Git side effects.
func (b *Board) CheckpointWork(id, by, report string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if err := require(t, InProgress); err != nil {
			return Event{}, err
		}
		t.Summary, t.SubmissionAgent = report, by
		return Event{Key: "tasks.event.work_ready"}, nil
	})
}
func (b *Board) SubmissionFailed(id, by, report, reason string, now time.Time) error {
	if err := b.Wait(id, by, reason, Block{"failure", "submit", by}, now); err != nil {
		return err
	}
	i, _ := b.taskIndex(id)
	b.Tasks[i].Summary = report
	return nil
}
func (b *Board) Submit(id, by, summary string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, InProgress); e != nil {
			return Event{}, e
		}
		t.Status = Review
		t.SubmissionAgent = ""
		t.Summary = summary
		t.Handoffs = append(t.Handoffs, Handoff{"work", by, summary})
		return Event{Key: "tasks.event.submitted"}, nil
	})
}
func (b *Board) Review(id, by string, approve bool, note string, now time.Time) error {
	return b.ReviewRevision(id, by, approve, note, "", now)
}

func (b *Board) InvalidateApproval(id, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Review); e != nil {
			return Event{}, e
		}
		t.Approved = false
		t.ReviewedCommit = ""
		t.Block = Block{}
		return Event{Key: "tasks.event.review_invalidated"}, nil
	})
}

func (b *Board) ReviewRevision(id, by string, approve bool, note, revision string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Review); e != nil {
			return Event{}, e
		}
		verdict := "changes"
		what := Event{Key: "tasks.event.review_changes"}
		t.ReviewedCommit = ""
		t.Approved = false
		t.Status = InProgress
		t.Question = ""
		t.Block = Block{}
		if approve {
			verdict = "approve"
			what = Event{Key: "tasks.event.review_approved"}
			t.Status = Done
			if t.Branch != "" {
				t.Status = Review
				t.Approved = true
				t.ReviewedCommit = revision
				t.Block = Block{Kind: "approval", Stage: "merge", Agent: "user"}
				what = Event{Key: "tasks.event.review_merge_pending"}
			}
		}
		t.Handoffs = append(t.Handoffs, Handoff{"review", by, note})
		t.Verdicts = append(t.Verdicts, by+":"+verdict)
		if note != "" {
			what.Key += "_note"
			what.Args = []string{note}
		}
		return what, nil
	})
}
func (b *Board) Delegate(id, to, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := require(t, Proposed, Ready, InProgress, Review); e != nil {
			return Event{}, e
		}
		t.Assignee = to
		return Event{Key: "tasks.event.delegated", Args: []string{to}}, nil
	})
}
func (b *Board) Archive(id, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) { t.Archived = true; return Event{Key: "tasks.event.archived"}, nil })
}
func (b *Board) Reopen(id, by, reason string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if t.Status != Done {
			return Event{}, i18n.Err("tasks.reopen_requires_done")
		}
		t.Status = Ready
		t.Archived = false
		t.ReviewedCommit = ""
		t.Approved = false
		t.Verdicts = nil
		return Event{Key: "tasks.event.reopened", Args: []string{reason}}, nil
	})
}
func (b *Board) SetPriority(id string, p Priority, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if e := validPriority(p); e != nil {
			return Event{}, e
		}
		t.Priority = p
		return Event{Key: "tasks.event.priority_changed"}, nil
	})
}

type Progress struct {
	Done    int      `json:"done"`
	Total   int      `json:"total"`
	Pct     int      `json:"pct"`
	Blocked []string `json:"blocked"`
}

func (b *Board) Progress(sprint string) Progress {
	p := Progress{}
	for _, t := range b.Tasks {
		if t.Archived || t.Sprint != sprint {
			continue
		}
		p.Total++
		if t.Status == Done {
			p.Done++
		}
		if t.Blocked() {
			p.Blocked = append(p.Blocked, t.ID)
		}
	}
	if p.Total > 0 {
		p.Pct = 100 * p.Done / p.Total
	}
	sort.Strings(p.Blocked)
	return p
}
func (b *Board) Open() []Task {
	out := []Task{}
	for _, t := range b.Tasks {
		if !t.Archived && t.Status != Done {
			out = append(out, cloneTask(t))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, c := out[i], out[j]
		if (a.Priority == High) != (c.Priority == High) {
			return a.Priority == High
		}
		if a.Blocked() != c.Blocked() {
			return a.Blocked()
		}
		return a.ID < c.ID
	})
	return out
}

// SetGit updates supplied git references, recording only changes.
func (b *Board) SetGit(id, branch, pr, by string, now time.Time) error {
	i, err := b.taskIndex(id)
	if err != nil {
		return err
	}
	t := &b.Tasks[i]
	if branch != "" && branch != t.Branch {
		t.Branch = branch
		record(t, by, "tasks.event.branch", now, branch)
	}
	if pr != "" && pr != t.PR {
		t.PR = pr
		record(t, by, "tasks.event.pr", now, pr)
	}
	return nil
}

// Merged completes an approved task after its merge.
func (b *Board) Merged(id, by string, now time.Time) error {
	return b.mutate(id, by, now, func(t *Task) (Event, error) {
		if err := require(t, Review); err != nil {
			return Event{}, err
		}
		if !t.Approved {
			return Event{}, i18n.Err("tasks.approval_required", id)
		}
		t.Status = Done
		t.Block = Block{}
		return Event{Key: "tasks.event.merged"}, nil
	})
}
