package main

import (
	"fmt"
	"github.com/exadmax/TeamAgentOrchestrator/internal/i18n"
	"regexp"
	"strings"
	"time"

	"github.com/exadmax/TeamAgentOrchestrator/internal/failure"
	"github.com/exadmax/TeamAgentOrchestrator/internal/store"
	"github.com/exadmax/TeamAgentOrchestrator/internal/tasks"
)

// Who does things by hand in the task history.
const human = "user" // the person at the keyboard; the UI shows it as "you"

// SprintView is a sprint plus its progress.
type SprintView struct {
	tasks.Sprint
	Progress tasks.Progress `json:"progress"`
}

// PhaseView is one step of the task pipeline as the UI shows it.
type PhaseView struct {
	Phase    string `json:"phase"`
	Status   string `json:"status"`
	Agent    string `json:"agent,omitempty"`
	Model    string `json:"model,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// TaskView is a task plus names and its pipeline.
type TaskView struct {
	tasks.Task
	StatusLabel  string      `json:"status_label"`
	AssigneeName string      `json:"assignee_name"`
	Running      bool        `json:"running"`
	Phases       []PhaseView `json:"phases"`
}

// BoardView is the Sprints tab.
type BoardView struct {
	Sprints []SprintView   `json:"sprints"`
	Tasks   []TaskView     `json:"tasks"`
	Active  string         `json:"active"`
	Backlog tasks.Progress `json:"backlog"`
	Git     GitView        `json:"git"`
	Flow    FlowView       `json:"flow"`
}

// noGitPhases is the pipeline of a project without the git flow: no submit, PR or merge.
var noGitPhases = []string{"start", "work", "review", "verdict"}

// board loads the task board, applies f and saves it, all under the board lock.
func (a *App) board(f func(b *tasks.Board) error) error {
	a.bmu.Lock()
	defer a.bmu.Unlock()
	a.mu.Lock()
	dir := a.dir
	a.mu.Unlock()
	if dir == "" {
		return i18n.Err("app.no_project")
	}
	b, err := tasks.Load(dir)
	if err != nil {
		return err
	}
	if f == nil {
		return nil
	}
	if err := f(b); err != nil {
		return err
	}
	if err := b.Save(dir); err != nil {
		return err
	}
	go func() { a.emit("board", a.Board()) }() // Board() locks bmu: it must run outside the caller
	return nil
}

// Board returns the whole task board for the UI.
func (a *App) Board() BoardView {
	a.bmu.Lock()
	a.mu.Lock()
	dir, st, t, gv, fv := a.dir, a.store, a.team, a.gitView, a.flow
	running := map[string]bool{}
	for id := range a.taskRuns {
		running[id] = true
	}
	a.mu.Unlock()
	b, err := tasks.Load(dir)
	a.bmu.Unlock()
	if err != nil || t == nil {
		return BoardView{Sprints: []SprintView{}, Tasks: []TaskView{}}
	}
	v := BoardView{Backlog: b.Progress(""), Sprints: []SprintView{}, Tasks: []TaskView{}, Git: gv, Flow: fv} // [] not null for the UI
	phases := noGitPhases
	if gv.On {
		phases = store.Phases
	}
	for _, sp := range b.Sprints {
		v.Sprints = append(v.Sprints, SprintView{Sprint: sp, Progress: b.Progress(sp.ID)})
		if sp.Status == tasks.Active {
			v.Active = sp.ID
		}
	}
	for _, tk := range b.Tasks {
		tk.Block = tk.ResumeBlock()
		tv := TaskView{Task: tk, StatusLabel: tk.Status.Label(), Running: running[tk.ID]}
		tv.History = make([]tasks.Event, len(tk.History))
		for i, e := range tk.History { // the UI shows What: render it in the current language
			e.What = e.Text()
			tv.History[i] = e
		}
		if ag, ok := t.Get(tk.Assignee); ok {
			tv.AssigneeName = ag.Name
		}
		state := st.State(tk.ID)
		for _, p := range phases {
			pv := PhaseView{Phase: p}
			if rec := state.Phases[p]; rec != nil {
				pv.Status, pv.Agent, pv.Model, pv.Attempts, pv.Detail = rec.Status, rec.Agent, rec.Model, rec.Attempts, rec.Detail
				if pv.Status == "running" && !tv.Running {
					pv.Status = "failed" // the app closed mid-session: the run is gone, the task can be run again
				}
			}
			tv.Phases = append(tv.Phases, pv)
		}
		v.Tasks = append(v.Tasks, tv)
	}
	return v
}

// ---------------------------------------------------------------- sprints

func (a *App) NewSprint(title, goal string) error {
	return a.board(func(b *tasks.Board) error { _, err := b.NewSprint(title, goal, time.Now()); return err })
}

func (a *App) StartSprint(id string) error {
	return a.board(func(b *tasks.Board) error { return b.StartSprint(id, time.Now()) })
}

func (a *App) CloseSprint(id string, retro []string, carryTo string) error {
	return a.board(func(b *tasks.Board) error { return b.CloseSprint(id, retro, carryTo, time.Now()) })
}

// ---------------------------------------------------------------- manual task edits

func (a *App) AddTask(n tasks.NewTask) error {
	return a.board(func(b *tasks.Board) error { _, err := b.AddTask(n, human, time.Now()); return err })
}

func (a *App) UpdateTask(t tasks.Task) error {
	// Serialize edits with verdict callbacks and the human merge action.
	a.fmu.Lock()
	defer a.fmu.Unlock()
	var refresh bool
	err := a.board(func(b *tasks.Board) error {
		before, _ := b.Task(t.ID)
		if err := b.UpdateTask(t, human, time.Now()); err != nil {
			return err
		}
		after, _ := b.Task(t.ID)
		refresh = before.ReviewScopeVersion != after.ReviewScopeVersion
		return nil
	})
	if err == nil && refresh {
		a.mu.Lock()
		st := a.store
		a.mu.Unlock()
		a.warn(t.ID, st.Mark(t.ID, "verdict", "pending", store.PhaseInfo{Detail: i18n.T("tasks.event.review_scope_changed")}))
		a.kick()
	}
	return err
}

func (a *App) ApproveTask(id string) error {
	return a.board(func(b *tasks.Board) error { return b.Approve(id, human, time.Now()) })
}

func (a *App) ArchiveTask(id string) error {
	return a.board(func(b *tasks.Board) error { return b.Archive(id, human, time.Now()) })
}

func (a *App) ReopenTask(id, reason string) error {
	err := a.board(func(b *tasks.Board) error { return b.Reopen(id, human, reason, time.Now()) })
	if err == nil {
		a.mu.Lock()
		_ = a.store.ResetState(id)
		a.mu.Unlock()
	}
	return err
}

// SetTaskDeps sets the cards this one waits for; the flow and Start refuse it while they are open.
func (a *App) SetTaskDeps(id string, deps []string) error {
	return a.board(func(b *tasks.Board) error { return b.SetDeps(id, deps, human, time.Now()) })
}

func (a *App) SetTaskPriority(id string, high bool) error {
	p := tasks.Normal
	if high {
		p = tasks.High
	}
	return a.board(func(b *tasks.Board) error { return b.SetPriority(id, p, human, time.Now()) })
}

// ---------------------------------------------------------------- agents working on tasks

// agentFor checks the agent and routes it: the result may be another model or the agent's reserve
// when the planned model is out of quota (see routeLocked).
func (a *App) agentFor(id, task string) (route, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.team == nil {
		return route{}, i18n.Err("app.no_project")
	}
	ag, ok := a.team.Get(id)
	if !ok {
		return route{}, i18n.Err("app.agent_not_found", id)
	}
	if ag.Paused {
		return route{}, i18n.Err("app.agent_paused", ag.Name)
	}
	return a.routeLocked(ag, task)
}

// noteRoute tells the activity panel when a session does not run as planned.
func (a *App) noteRoute(planned string, r route) {
	if r.note != "" {
		a.push(Line{Agent: planned, Kind: "info", Text: r.note})
	}
}

// RunTask hands the task to its assignee. The result moves the task: done work goes to review,
// a final question blocks it, a failure stays in progress with the reason in the history.
func (a *App) RunTask(id string) error {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	return a.runTask(id, "", 0)
}

// runTask runs the task once; switches counts the hops already made to another model or the reserve.
func (a *App) runTask(id, note string, switches int) error {
	return a.runTaskAs(id, note, switches, "", nil)
}
func (a *App) runTaskAs(id, note string, switches int, agent string, reply *taskReply) error {
	if err := a.flowBusy(id); err != nil {
		return err
	}
	var tk tasks.Task
	if err := a.board(func(b *tasks.Board) error {
		t, ok := b.Task(id)
		if !ok {
			return i18n.Err("app.task_not_found", id)
		}
		if t.Blocked() && reply == nil {
			return i18n.Err("flow.waiting_answer", id)
		}
		if open := b.DepsOpen(t); len(open) > 0 {
			return i18n.Err("tasks.deps_open", id, strings.Join(open, ", "))
		}
		if t.Assignee == "" {
			return i18n.Err("tasks.no_assignee", id)
		}
		if t.Status == tasks.Proposed {
			return i18n.Err("tasks.still_proposal", id)
		}
		tk = t
		return nil
	}); err != nil {
		return err
	}
	if tk.SubmissionAgent != "" {
		return a.finishSubmission(tk.ID, tk.SubmissionAgent, tk.Summary, nil)
	}
	if agent == "" {
		agent = tk.Assignee
	}
	r, err := a.agentFor(agent, id)
	if err != nil {
		return err
	}
	ag, model := r.agent, r.model
	a.noteRoute(tk.Assignee, r)
	a.mu.Lock()
	prompt := a.promptLocked(ag, taskPrompt(tk, note))
	st := a.store
	a.mu.Unlock()

	repo, workDir := a.gitRepo(), ""
	if repo != nil {
		if workDir, err = a.gitStart(repo, tk); err != nil {
			a.warn(id, st.Mark(id, "start", "failed", store.PhaseInfo{Agent: ag.ID, Detail: err.Error()}))
			return err
		}
	}
	admit := func() error {
		return a.board(func(b *tasks.Board) error {
			if err := reply.record(b, id); err != nil {
				return err
			}
			return b.Start(id, ag.ID, time.Now())
		})
	}
	a.warn(id, st.Mark(id, "start", "ok", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Detail: workDir}))
	a.warn(id, st.Mark(id, "work", "running", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Model: model}))
	a.setTaskRun(id, true)
	err = a.launchSession(ag.ID, ag.Client, model, prompt, fmt.Sprintf("[%s] %s", id, tk.Title), id, workDir, admit, func(o Outcome) {
		a.fmu.Lock()
		defer a.fmu.Unlock()
		a.setTaskRun(id, false)
		defer a.kick() // the work is handed on: review, a retry or the director
		now := time.Now()
		switch {
		case o.Kind != "" && switches < maxSwitches && a.switchable(o.Kind):
			// the failure set a clock on this model: the next route picks another model or the reserve
			a.warn(id, st.Mark(id, "work", "failed", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Model: model, Detail: string(o.Kind)}))
			if err := a.runTask(id, note, switches+1); err != nil {
				a.warn(id, a.board(func(b *tasks.Board) error {
					return b.Wait(id, ag.ID, i18n.T("tasks.failed_no_switch", o.Kind, err), tasks.Block{Kind: "failure"}, now)
				}))
			}
		case o.Kind != "":
			a.warn(id, st.Mark(id, "work", "failed", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Model: model, Detail: string(o.Kind)}))
			a.warn(id, a.board(func(b *tasks.Board) error {
				return b.Wait(id, ag.ID, i18n.T("tasks.failed", o.Kind, failure.Help(o.Kind)), tasks.Block{Kind: "failure"}, now)
			}))
		case o.Question != "":
			a.warn(id, st.Mark(id, "work", "blocked", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Model: model, Detail: "pergunta"}))
			a.waitQuestion(tk, ag.ID, "work", o.Final, workDir, reply)
		default:
			a.warn(id, st.Mark(id, "work", "ok", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Model: model}))
			if repo != nil {
				if err := a.board(func(b *tasks.Board) error { return b.CheckpointWork(id, ag.ID, o.Final, now) }); err != nil {
					a.stopFlow(err.Error())
					a.warn(id, err)
					return
				}
				a.warn(id, a.finishSubmission(id, ag.ID, o.Final, nil))
				return
			}
			a.warn(id, a.board(func(b *tasks.Board) error { return b.Submit(id, ag.ID, strings.TrimSpace(o.Final), now) }))
		}
	})
	if err != nil {
		a.setTaskRun(id, false)
		a.warn(id, st.Mark(id, "work", "failed", store.PhaseInfo{Agent: ag.ID, Client: ag.Client, Detail: err.Error()}))
	}
	return err
}

// AnswerTask answers the agent's question (or the failure) and puts it back to work.
func (a *App) AnswerTask(id, answer string) error {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	return a.resume(id, human, answer)
}

type taskReply struct{ by, answer string }

func (r *taskReply) record(b *tasks.Board, id string) error {
	if r == nil {
		return nil
	}
	return b.Answer(id, r.by, r.answer, time.Now())
}

func (a *App) resume(id, by, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return i18n.Err("tasks.write_answer")
	}
	if err := a.flowBusy(id); err != nil {
		return err
	}
	var tk tasks.Task
	if err := a.board(func(b *tasks.Board) error {
		tk, _ = b.Task(id)
		if !tk.Blocked() {
			return i18n.Err("tasks.no_pending_question", id)
		}
		return nil
	}); err != nil {
		return err
	}
	tk.Block = tk.ResumeBlock()
	reply := &taskReply{by, answer}
	note := i18n.T("prompt.you_asked", tk.Question, fmt.Sprintf("%s: %s", by, answer))
	var err error
	switch {
	case tk.Block.Stage == "submit":
		err = a.finishSubmission(id, tk.Block.Agent, tk.Summary, reply)
	case tk.Status == tasks.Review:
		err = a.reviewTask(id, note, tk.Block.Agent, reply)
	default:
		err = a.runTaskAs(id, note, 0, tk.Block.Agent, reply)
	}
	return err
}

// A retry uses the original report. Commit and PR creation can be retried after
// an interruption: the Git layer finds an existing commit or open PR.
func (a *App) finishSubmission(id, agent, report string, reply *taskReply) error {
	repo := a.gitRepo()
	var err error
	if repo == nil {
		err = i18n.Err("git.flow_off")
	} else {
		err = a.gitSubmit(repo, a.store, id, agent, report)
	}
	if err != nil {
		if reply == nil {
			if persist := a.board(func(b *tasks.Board) error { return b.SubmissionFailed(id, agent, report, err.Error(), time.Now()) }); persist != nil {
				a.stopFlow(persist.Error())
				return persist
			}
		}
		return err
	}
	err = a.board(func(b *tasks.Board) error {
		if err := reply.record(b, id); err != nil {
			return err
		}
		return b.Submit(id, agent, report, time.Now())
	})
	if err != nil {
		a.stopFlow(err.Error())
		return err
	}
	a.kick()
	return nil
}

// DelegateTask passes the task to another agent and starts it there.
func (a *App) DelegateTask(id, to, note string) error {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	if err := a.flowBusy(id); err != nil {
		return err
	}
	if _, err := a.agentFor(to, id); err != nil {
		return err
	}
	if err := a.board(func(b *tasks.Board) error {
		t, _ := b.Task(id)
		if t.Blocked() {
			return i18n.Err("flow.waiting_answer", id)
		}
		return b.Delegate(id, to, human, time.Now())
	}); err != nil {
		return err
	}
	if strings.TrimSpace(note) != "" {
		note = i18n.T("prompt.delegate_note", note)
	}
	return a.runTask(id, note, 0)
}

// ReviewTask asks a reviewer (the task's, or one picked from another client) to approve or not.
func (a *App) ReviewTask(id string) error {
	a.fmu.Lock()
	defer a.fmu.Unlock()
	return a.reviewTask(id, "", "", nil)
}
func (a *App) reviewTask(id, note, resumeAgent string, reply *taskReply) error {
	if err := a.flowBusy(id); err != nil {
		return err
	}
	var tk tasks.Task
	if err := a.board(func(b *tasks.Board) error {
		t, ok := b.Task(id)
		if !ok {
			return i18n.Err("app.task_not_found", id)
		}
		if (t.Blocked() && reply == nil) || t.Approved || len(b.DepsOpen(t)) > 0 || t.Status != tasks.Review {
			return i18n.Err("tasks.not_in_review", id)
		}
		tk = t
		return nil
	}); err != nil {
		return err
	}
	// the reviewer must be on another client than whoever did the work (it may have been the reserve)
	a.mu.Lock()
	st0 := a.store
	a.mu.Unlock()
	worker := ""
	if ph := st0.State(id).Phases["work"]; ph != nil {
		worker = ph.Client
	}
	if worker == "" {
		worker = a.clientOf(tk.Assignee)
	}
	revID := tk.Reviewer
	if resumeAgent != "" {
		revID = resumeAgent
	}
	if revID != "" && a.clientOf(revID) == worker {
		a.push(Line{Agent: id, Kind: "info", Text: i18n.T("tasks.same_client_reviewer", revID, worker)})
		revID = ""
	}
	if revID == "" {
		revID = a.pickReviewer(tk.Assignee, worker)
	}
	if revID == "" {
		return i18n.Err("tasks.no_reviewer")
	}
	r, err := a.agentFor(revID, id)
	if err != nil {
		return err
	}
	if r.agent.Client == worker {
		return i18n.Err("tasks.reviewer_same_client", r.agent.Name, worker)
	}
	rev, model := r.agent, r.model
	a.noteRoute(revID, r)
	a.mu.Lock()
	prompt := a.promptLocked(rev, reviewPrompt(tk)+"\n"+note)
	st := a.store
	a.mu.Unlock()
	repo, workDir := a.gitRepo(), ""
	revision := ""
	if tk.Branch != "" && repo == nil {
		return i18n.Err("git.flow_off")
	}
	if repo != nil && tk.Branch != "" {
		if workDir, err = a.gitStart(repo, tk); err != nil {
			return err
		}
		revision, err = reviewHead(repo, workDir, tk.Branch)
		if err != nil {
			return err
		}
		prompt += a.reviewContext(repo, tk)
	}
	a.warn(id, st.Mark(id, "review", "running", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Model: model}))
	a.setTaskRun(id, true)
	var admit func() error
	if reply != nil {
		admit = func() error { return a.board(func(b *tasks.Board) error { return reply.record(b, id) }) }
	}
	err = a.launchSession(rev.ID, rev.Client, model, prompt, i18n.T("tasks.review_label", id), id, workDir, admit, func(o Outcome) {
		a.fmu.Lock()
		defer a.fmu.Unlock()
		a.setTaskRun(id, false)
		defer a.kick() // approved goes to merge, changes go back to the assignee
		now := time.Now()
		// The CLI may have finished against criteria that were edited while
		// it was running. Drop every such outcome, including questions and errors.
		var current tasks.Task
		if err := a.board(func(b *tasks.Board) error { current, _ = b.Task(id); return nil }); err != nil {
			a.warn(id, err)
			return
		}
		if current.ReviewScopeVersion != tk.ReviewScopeVersion {
			a.warn(id, st.Mark(id, "review", "pending", store.PhaseInfo{Agent: rev.ID, Detail: i18n.T("tasks.event.review_scope_changed")}))
			return
		}
		if o.Kind != "" {
			a.warn(id, st.Mark(id, "review", "failed", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Model: model, Detail: string(o.Kind)}))
			// without this the flow would retry the review forever: the director sees the failure
			a.warn(id, a.board(func(b *tasks.Board) error {
				return b.Wait(id, rev.ID, i18n.T("tasks.failed", o.Kind, failure.Help(o.Kind)), tasks.Block{Kind: "failure"}, now)
			}))
			return
		}
		if revision != "" {
			current, err := reviewHead(repo, workDir, tk.Branch)
			if err == nil && current != revision {
				err = i18n.Err("git.review_stale")
			}
			if err != nil {
				a.warn(id, st.Mark(id, "review", "blocked", store.PhaseInfo{Agent: rev.ID, Detail: err.Error()}))
				a.warn(id, a.board(func(b *tasks.Board) error { return b.Wait(id, rev.ID, err.Error(), tasks.Block{Kind: "failure"}, now) }))
				return
			}
		}
		if o.Question != "" {
			a.warn(id, st.Mark(id, "review", "blocked", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Detail: o.Question}))
			a.waitQuestion(tk, rev.ID, "review", o.Final, workDir, reply)
			return
		}
		approve, _, ok := parseVerdict(o.Final)
		if !ok {
			a.warn(id, st.Mark(id, "review", "blocked", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Detail: "sem parecer"}))
			a.warn(id, a.board(func(b *tasks.Board) error {
				return b.Wait(id, rev.ID, i18n.T("tasks.unclear_verdict", o.Final), tasks.Block{Kind: "failure"}, now)
			}))
			return
		}
		verdict := "changes"
		if approve {
			verdict = "approve"
		}
		a.warn(id, st.Mark(id, "review", "ok", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Model: model}))
		a.warn(id, st.Mark(id, "verdict", "ok", store.PhaseInfo{Agent: rev.ID, Verdict: verdict}))
		a.warn(id, a.board(func(b *tasks.Board) error { return b.ReviewRevision(id, rev.ID, approve, o.Final, revision, now) }))
		if !approve {
			a.warn(id, st.Mark(id, "work", "pending", store.PhaseInfo{Detail: i18n.T("tasks.review_asked_changes")}))
		}
	})
	if err != nil {
		a.setTaskRun(id, false)
		a.warn(id, st.Mark(id, "review", "failed", store.PhaseInfo{Agent: rev.ID, Client: rev.Client, Detail: err.Error()}))
	}
	return err
}

// clientOf returns the client of an agent ("" if unknown).
func (a *App) clientOf(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.team == nil {
		return ""
	}
	ag, _ := a.team.Get(id)
	return ag.Client
}

// pickReviewer prefers an active reviewer-emblem agent on another client, then anyone on another client.
func (a *App) pickReviewer(author, worker string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.team == nil {
		return ""
	}
	best := ""
	for _, ag := range a.team.Agents {
		if ag.Paused || ag.ID == author || ag.Client == worker {
			continue
		}
		if ag.Emblem == "revisao" {
			return ag.ID
		}
		if best == "" {
			best = ag.ID
		}
	}
	return best
}

// GenerateTasks asks an agent to break an objective into tasks; they arrive as proposals.
func (a *App) GenerateTasks(agentID, objective, sprint string) error {
	objective = strings.TrimSpace(objective)
	if objective == "" {
		return i18n.Err("tasks.write_objective")
	}
	r, err := a.agentFor(agentID, "")
	if err != nil {
		return err
	}
	ag, model := r.agent, r.model
	a.noteRoute(agentID, r)
	a.mu.Lock()
	var roster []string
	var ids []string
	for _, x := range a.team.Agents {
		roster = append(roster, fmt.Sprintf("- %s: %s (%s)", x.ID, x.Name, x.Role))
		ids = append(ids, x.ID)
	}
	prompt := a.promptLocked(ag, i18n.T("prompt.generate", objective, strings.Join(roster, "\n")))
	a.mu.Unlock()
	return a.launch(ag.ID, ag.Client, model, prompt, i18n.T("tasks.plan_label", objective), "", "", func(o Outcome) {
		if o.Kind != "" {
			return
		}
		list, err := tasks.ParseGenerated(o.Final, ids)
		if err != nil {
			a.push(Line{Agent: ag.ID, Kind: "error", Error: true, Text: i18n.T("tasks.generated_unreadable", err)})
			return
		}
		a.warn(ag.ID, a.board(func(b *tasks.Board) error {
			for _, n := range list {
				n.Sprint, n.Origin, n.Proposed = sprint, "agent:"+ag.ID, true
				if _, err := b.AddTask(n, ag.ID, time.Now()); err != nil {
					return err
				}
			}
			return nil
		}))
		a.push(Line{Agent: ag.ID, Kind: "end", Text: i18n.T("tasks.generated_done", len(list))})
	})
}

// warn surfaces a failed state write (it used to be silently dropped) in "Atividade Recente".
func (a *App) warn(task string, err error) {
	if err != nil {
		a.push(Line{Agent: task, Kind: "error", Error: true, Text: i18n.T("app.state_write_failed", err)})
	}
}

func (a *App) setTaskRun(id string, on bool) {
	a.mu.Lock()
	if on {
		a.taskRuns[id] = true
	} else {
		delete(a.taskRuns, id)
	}
	a.mu.Unlock()
	go func() { a.emit("board", a.Board()) }() // Board() locks bmu: it must run outside the caller
}

// ---------------------------------------------------------------- prompts and parsing

func taskPrompt(t tasks.Task, note string) string {
	var b strings.Builder
	b.WriteString(i18n.T("prompt.task_head", t.ID, t.Title, orDash(t.Done)))
	if t.Summary != "" {
		b.WriteString(i18n.T("prompt.previous_result", t.Summary))
	}
	for _, v := range t.Verdicts {
		if strings.HasSuffix(v, ":changes") {
			b.WriteString(i18n.T("prompt.changes_requested"))
			break
		}
	}
	if n := len(t.History); n > 0 {
		b.WriteString(i18n.T("prompt.recent_history"))
		for _, e := range t.History[max(0, n-5):] {
			fmt.Fprintf(&b, "- %s (%s)\n", e.Text(), e.By)
		}
	}
	if note != "" {
		b.WriteString(note + "\n")
	}
	b.WriteString(reportContext(t))
	b.WriteString(i18n.T("prompt.do_task"))
	return b.String()
}

func reviewPrompt(t tasks.Task) string {
	return i18n.T("prompt.review", t.ID, t.Title, orDash(t.Done), orDash(t.Summary)) + reportContext(t)
}

// verdictRe tolerates markdown around the keyword ("**APPROVED** - ok", "> CHANGES: ...") and accepts the
// Portuguese words too, so a reviewer answering in either language is understood.
var verdictRe = regexp.MustCompile(`(?im)^[\s*_>#-]*(APPROVED|CHANGES|APROVADO|MUDAN[ÇC]AS)[\s*_:\-–]*(.*)$`)

// parseVerdict reads the reviewer's answer: the last APPROVED / CHANGES line wins.
func parseVerdict(text string) (approve bool, note string, ok bool) {
	m := verdictRe.FindAllStringSubmatch(text, -1)
	if len(m) == 0 {
		return false, "", false
	}
	last := m[len(m)-1]
	approved := strings.EqualFold(last[1], "APPROVED") || strings.EqualFold(last[1], "APROVADO")
	return approved, strings.TrimSpace(last[2]), true
}

func oneLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	out := strings.TrimSpace(lines[len(lines)-1])
	if r := []rune(out); len(r) > 300 {
		out = string(r[:299]) + "…"
	}
	return out
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func reportContext(t tasks.Task) string {
	var buf strings.Builder
	for _, h := range t.Handoffs {
		fmt.Fprintf(&buf, "\n[%s / %s]\n%s\n", h.Stage, h.Agent, h.Report)
	}
	for _, e := range t.History {
		if e.Key == "tasks.event.answer" || e.Key == "tasks.event.question" {
			fmt.Fprintf(&buf, "\n[%s] %s\n", e.By, e.Text())
		}
	}
	buf.WriteString(i18n.T("prompt.handoff", t.Assignee, t.Reviewer))
	return buf.String()
}

// Only a named participant already assigned to the card may provide factual evidence.
// A peer can decline. A second consultation in the same stage needs human attention.
func (a *App) waitQuestion(t tasks.Task, from, stage, question, workDir string, reply *taskReply) {
	block := tasks.Block{Kind: "question", Stage: stage, Agent: from}
	lines := strings.Split(strings.TrimSpace(question), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	peer := ""
	if len(fields) > 2 && fields[0] == "ASK_FACT" {
		candidate := strings.TrimSuffix(fields[1], ":")
		if candidate != from && (candidate == t.Assignee || candidate == t.Reviewer) {
			peer = candidate
		}
	}
	for i := len(t.History) - 1; i >= 0; i-- {
		e := t.History[i]
		if strings.HasPrefix(e.Key, "tasks.event.review_changes") || e.Key == "tasks.event.submitted" {
			break
		}
		if e.Key == "tasks.event.peer_evidence" || e.Key == "tasks.event.answer" && e.By != human {
			peer = ""
			break
		}
	}
	if err := a.board(func(b *tasks.Board) error { return b.Wait(t.ID, from, question, block, time.Now()) }); err != nil {
		a.warn(t.ID, err)
		return
	}
	if peer == "" || (reply != nil && reply.by != human) {
		return
	}
	r, err := a.agentFor(peer, t.ID)
	if err != nil || r.agent.ID != peer {
		return
	}
	a.mu.Lock()
	prompt := a.promptLocked(r.agent, i18n.T("prompt.consult", t.ID, question)+reportContext(t))
	a.mu.Unlock()
	a.setTaskRun(t.ID, true)
	err = a.launch(peer, r.agent.Client, r.model, prompt, t.Title, t.ID, workDir, func(o Outcome) {
		a.fmu.Lock()
		defer a.fmu.Unlock()
		a.setTaskRun(t.ID, false)
		defer a.kick()
		fact, ok := strings.CutPrefix(strings.TrimSpace(o.Final), "FACT:")
		if o.Kind == "" && o.Question == "" && ok && strings.TrimSpace(fact) != "" {
			if err := a.board(func(b *tasks.Board) error { return b.PeerEvidence(t.ID, peer, fact, time.Now()) }); err != nil {
				a.warn(t.ID, err)
				return
			}
			a.warn(t.ID, a.resume(t.ID, peer, fact))
		}
	})
	if err != nil {
		a.setTaskRun(t.ID, false)
		a.warn(t.ID, err)
	}
}
