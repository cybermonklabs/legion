package daemon

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	firstReviewAttempt  = custodyTestAttempt
	secondReviewAttempt = "29abebe8-06c5-4da2-8bba-034ba682eb19"
)

type reviewRoundsBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	t          *testing.T
	snapshot   dispatch.WorkflowSnapshot
	comparison report.ReviewComparison
	preceding  *report.Receipt
	texts      map[string]report.SavedTaskText
}

func (b *reviewRoundsBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return b.snapshot, nil
}

func (b *reviewRoundsBoard) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, sent report.Binding) (report.Confirmation, error) {
	at := slices.IndexFunc(b.snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
	if at < 0 || sent.Revision != b.comparison.Head {
		return report.Confirmation{}, staleLaunch
	}
	place := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: sent.Repository,
		PullRequest: b.comparison.PullRequest, Revision: sent.Revision}
	b.snapshot.Attempts[at].Launches = []dispatch.WorkflowLaunch{{Number: number, BindingID: sent.BindingID,
		Session: sent.Session, Agent: sent.AgentKey, Placement: place, ReportWriteRoute: report.DurableWriteRoute}}
	word := report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: place, ReviewBase: b.comparison.Base,
		ReviewComparison: &b.comparison, PrecedingReview: b.preceding}
	if first, saved := b.texts[attempt]; sent.TaskText != nil && saved && first.Text != sent.TaskText.Text {
		b.t.Errorf("the round %s was given a second text:\n%s", attempt, sent.TaskText.Text)
	} else if sent.TaskText != nil && !saved {
		bound := time.Now()
		b.texts[attempt] = report.SavedTaskText{Text: sent.TaskText.Text, BoundAt: &bound}
	}
	if text, saved := b.texts[attempt]; saved {
		word.TaskText = &text
	}
	return word, nil
}

func TestEachReviewRoundOfOneLiveAgentReadsItsOwnCommits(t *testing.T) {
	t.Parallel()
	reviewer := dispatch.WorkflowTask{ID: "check", BlockID: "check", Role: "reviewer"}
	for _, tc := range []struct {
		name      string
		task      dispatch.WorkflowTask
		byCommand []claim.Role
		sameHead  bool
	}{
		{name: "a reviewer by command at a new head", task: reviewer, byCommand: []claim.Role{claim.RoleReviewer}},
		{name: "a plan's review role by command at a new head", task: ofPlan("checker", stepplan.TypeReview), byCommand: []claim.Role{claim.RoleReviewer}},
		{name: "a reviewer outside acp_roles at a new head", task: reviewer},
		{name: "a reviewer by command at the same head", task: reviewer, byCommand: []claim.Role{claim.RoleReviewer}, sameHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.task.Repository, tc.task.Attests = "acme/widgets", []string{"build"}
			r := newReviewRoundsRig(t, tc.task, tc.byCommand)

			r.round(firstReviewAttempt, r.repo.head)
			first := lastLaunch(t, r.rt, r.worker)
			prior := r.machine().Claim()
			r.reads("head\n", "file", "notes.txt")

			r.turnStarts()
			next := r.repo.head
			if !tc.sameHead {
				next = r.commit("second")
			}
			r.finishReview(r.repo.head)
			r.assign(secondReviewAttempt, next)
			r.pass()
			if got := lastLaunch(t, r.rt, r.worker); got.Generation != first.Generation || len(r.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("the second round ended the turn of the first: launch %d, %d stops", got.Generation, len(r.rt.CallsOf("Stop")))
			}
			r.turnEnds()
			r.begin(prior.Generation)

			text := r.text()
			previous := regexp.MustCompile("review-read (diff [0-9a-f]{40})`").FindStringSubmatch(text)
			if previous == nil || previous[1] != "diff "+r.repo.head {
				t.Fatalf("the second round's text names no comparison with the reviewed head %s:\n%s", r.repo.head, text)
			}
			if tc.sameHead {
				r.reads("head\n", "file", "notes.txt")
				r.reads("", strings.Fields(previous[1])...)
			} else {
				r.reads("second\n", "file", "notes.txt")
				r.reads("added.txt\nnotes.txt\n", "ls")
				r.readsPatch([]string{"-ancestor", "+second"}, "diff")
				r.readsPatch([]string{"-head", "+second"}, strings.Fields(previous[1])...)
			}

			spec, c := lastLaunch(t, r.rt, r.worker), r.machine().Claim()
			if spec.ReviewHead != next || spec.ReviewBase != r.repo.base || spec.ReviewBaseRef != "main" {
				t.Errorf("the second round's process reviews %s..%s on %q, want %s..%s on main", spec.ReviewBase, spec.ReviewHead, spec.ReviewBaseRef, r.repo.base, next)
			}
			if spec.Generation <= first.Generation || spec.ResumeSession != prior.Session && spec.ResumeSessionID != prior.Session || c.Session != prior.Session {
				t.Errorf("the second round runs in session %q (%q) of launch %d, want a new launch after %d that goes on with %q",
					spec.ResumeSession, spec.ResumeSessionID, spec.Generation, first.Generation, prior.Session)
			}
			if c.EndedWork.Cause != "" || c.EndedWork.Died || c.EndCause.Kind != supervise.EndRequested {
				t.Errorf("the restart is recorded as the ended work %+v and the end %+v, want an end that the daemon asked for and no lost work", c.EndedWork, c.EndCause)
			}
			if c.ReviewLaunchHead != next {
				t.Errorf("the worker records the review head %q, want %s", c.ReviewLaunchHead, next)
			}
			starts := r.starts()
			r.pass()
			if got := r.starts(); starts != 2 || got != starts {
				t.Errorf("the two rounds started %d processes and another look %d more, want 2 and none", starts, got-starts)
			}
			if got := len(r.board.texts) + len(r.prompts()); got != 2 {
				t.Errorf("the agent was given %d texts for two rounds, want one for each", got)
			}
		})
	}
}

type reviewRoundsRig struct {
	*issueRig
	t       *testing.T
	repo    selectedReviewRange
	board   *reviewRoundsBoard
	w       *workflowRuntime
	task    dispatch.WorkflowTask
	worker  claim.Token
	command bool
	agents  []*fake.Conn
	slot    dispatch.WorkflowTaskSlot
	turnOf  string
	legion  string
}

func newReviewRoundsRig(t *testing.T, task dispatch.WorkflowTask, byCommand []claim.Role) *reviewRoundsRig {
	t.Helper()
	st := taskCustodyTestStore(t)
	r := &reviewRoundsRig{issueRig: newIssueRig(t), t: t, repo: newSelectedReviewRange(t, true), task: task, command: len(byCommand) != 0, legion: buildLegion(t)}
	programs := agentPrograms(func(role claim.Role) bool { return slices.Contains(byCommand, role) }, onClaudeCode)
	runs, pods := newTaskwayRuns(), &launcherPods{Runtime: r.rt, registry: taskway.NewRegistry(), image: []string{newWay}}
	runs.serve(taskway.NewAgents(), pods.registry, r.sup.post, st, time.Now, quietLogger())
	var claude []claim.Role
	if r.command {
		claude = claim.RolesByCommand
	}
	launches, roles := r.repo.builder, planRoleSpecs(t, r.project, claude, byCommand)
	launches.project, launches.commandPrompts, launches.agentRole, launches.backendFor = r.project, roles.commandPrompts, roles.agentRole, roles.backendFor
	launches.planRole = roles.planRole
	launches.runtime, launches.oldPods, launches.agentRun, launches.log = pods, &sync.Map{}, runs.ordered, quietLogger()
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime, r.sup.deps.Specs = st, st, pods, launches
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.AgentRun, r.sup.deps.TaskByCommand = runs.ordered, taskByCommand(programs, pods, runs)
	if _, err := st.OpenTreeLifecycle(t.Context(), r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	r.board = &reviewRoundsBoard{t: t, snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}, texts: map[string]report.SavedTaskText{}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), life: t.Context(), dispatch: r.board, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramOf: programs, taskEnds: &taskEnds{}, log: quietLogger(),
		now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
	return r
}

func (r *reviewRoundsRig) machine() *supervise.Machine {
	r.t.Helper()
	m, found := r.sup.Machine(r.worker)
	if !found {
		r.t.Fatalf("no worker %s runs the review", r.worker)
	}
	return m
}

func (r *reviewRoundsRig) commit(content string) string {
	r.t.Helper()
	git, run := fixturegit.CompiledGit(r.t), fixturegit.Isolated(r.t, r.t.TempDir())
	for name, text := range map[string]string{"notes.txt": content, "added.txt": "added"} {
		if err := os.WriteFile(filepath.Join(r.repo.working.Clone, name), []byte(text+"\n"), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	run.Run(r.repo.working.Clone, git, "add", "notes.txt", "added.txt")
	run.Run(r.repo.working.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", content)
	return run.Run(r.repo.working.Clone, git, "rev-parse", "HEAD")
}

func (r *reviewRoundsRig) assign(attempt, head string) {
	r.t.Helper()
	ctx, s := r.t.Context(), &r.board.snapshot
	revision := int64(5 + len(s.Attempts))
	take, err := r.w.bootStore.ReserveTaskTake(ctx, custodyTestIssue, r.task.ID, revision)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.w.bootStore.RecordTaskTake(ctx, take, attempt); err != nil {
		r.t.Fatal(err)
	}
	build := dispatch.WorkflowAttempt{ID: "build-of-" + attempt, TaskKey: "build", TeamRun: take.TeamRun,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: r.task.Repository},
		Report:     &report.Receipt{ID: "built-" + attempt, Issue: custodyTestIssue, Status: report.Accepted, Facts: report.Facts{Commit: head}}}
	review := dispatch.WorkflowAttempt{ID: attempt, TaskKey: r.task.ID, TeamRun: take.TeamRun, Definition: r.task, Current: true,
		Inputs: []dispatch.WorkflowInput{{Attempt: build.ID, Attests: true}}}
	pull := *r.repo.pull
	pull.Head = head
	comparison := report.ReviewComparison{Repository: r.task.Repository, RepositoryID: 100, PullRequest: pull.Number, Base: r.repo.base, Head: head,
		MergeBase: r.repo.ancestor, State: report.ReviewComparisonProved}
	if r.board.preceding != nil {
		review.Previous = r.board.preceding.Run
		comparison.PreviousReceipt, comparison.Previous, comparison.PreviousAncestor = r.board.preceding.ID, r.board.preceding.Commit, new(true)
	}
	s.PullRequests, s.Attempts, r.board.comparison = []dispatch.WorkflowPull{pull}, append(s.Attempts, build, review), comparison
	r.slot = dispatch.WorkflowTaskSlot{ID: r.task.ID, Key: r.task.ID, Role: r.task.Role, TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: revision}
	r.worker, err = claim.AgentToken(r.project, custodyTestIssue, claim.Agent(taskAgentKey(*s, review)))
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *reviewRoundsRig) finishReview(head string) {
	last := &r.board.snapshot.Attempts[len(r.board.snapshot.Attempts)-1]
	launch := last.Launches[0]
	last.Current, last.Report = false, &report.Receipt{ID: "reviewed-" + last.ID, Issue: custodyTestIssue, Run: last.ID, Launch: launch.Number,
		Session: launch.Session, Status: report.Accepted, Facts: report.Facts{Commit: head, Summary: "One finding."}}
	r.board.preceding = last.Report
}

func (r *reviewRoundsRig) pass() {
	r.t.Helper()
	snapshot := r.board.snapshot
	snapshot.Attempts = slices.Clone(snapshot.Attempts)
	if err := r.w.launchSelectedTask(r.t.Context(), snapshot, r.slot); err != nil {
		r.t.Fatal(err)
	}
	testwait.Returns(r.t, "the pass to settle", r.machine().Wait)
}

func (r *reviewRoundsRig) round(attempt, head string) {
	r.t.Helper()
	r.assign(attempt, head)
	r.begin(0)
}

func (r *reviewRoundsRig) begin(running uint64) {
	r.t.Helper()
	conn := fake.NewConn()
	r.agents = append(r.agents, conn)
	r.conns.Register(r.worker, conn)
	r.rt.ScriptPodRepository(r.worker, r.task.Repository)
	if running != 0 {
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	}
	r.pass()
	if m := r.machine(); m.Claim().Generation != running {
		r.sayReady(r.worker, m)
	}
	r.pass()
}

func (r *reviewRoundsRig) turnStarts() {
	r.t.Helper()
	m := r.machine()
	begun := supervise.StreamTurnStart{Claim: r.worker, Generation: m.Claim().Generation}
	if !r.command {
		prompts := r.agents[len(r.agents)-1].Prompts()
		if len(prompts) != 1 {
			r.t.Fatalf("the first round sent %d prompts, want one", len(prompts))
		}
		begun.DeliveryID = prompts[0].DeliveryID
	}
	if err := m.Handle(r.t.Context(), begun); err != nil {
		r.t.Fatal(err)
	}
	r.turnOf = begun.DeliveryID
}

func (r *reviewRoundsRig) turnEnds() {
	r.t.Helper()
	m := r.machine()
	generation := m.Claim().Generation
	if err := m.Handle(r.t.Context(), supervise.StreamTurnEnd{Claim: r.worker, Generation: generation}); err != nil {
		r.t.Fatal(err)
	}
	if r.turnOf != "" {
		if err := m.Handle(r.t.Context(), supervise.StreamPromptResult{Claim: r.worker, DeliveryID: r.turnOf, AgentInvoked: true, Status: "completed"}); err != nil {
			r.t.Fatal(err)
		}
	}
	testwait.Returns(r.t, "the turn to end", m.Wait)
}

func (r *reviewRoundsRig) starts() int {
	return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
}

func (r *reviewRoundsRig) prompts() []string {
	var typed []string
	for _, conn := range r.agents {
		for _, prompt := range conn.Prompts() {
			typed = append(typed, prompt.Message)
		}
	}
	return typed
}

func (r *reviewRoundsRig) text() string {
	r.t.Helper()
	if r.command {
		return r.board.texts[secondReviewAttempt].Text
	}
	typed := r.prompts()
	if len(typed) == 0 {
		r.t.Fatal("the agent was given no text of its task")
	}
	return typed[len(typed)-1]
}

func (r *reviewRoundsRig) run(args ...string) (string, error) {
	r.t.Helper()
	variables := maps.Clone(lastLaunch(r.t, r.rt, r.worker).Env)
	variables["LEGION_WORKSPACE"], variables["PATH"], variables["HOME"] = r.repo.working.Dir, os.Getenv("PATH"), r.t.TempDir()
	command := exec.CommandContext(r.t.Context(), r.legion, append([]string{"review-read"}, args...)...)
	command.Dir, command.Env = r.repo.working.Dir, []string{}
	for name, value := range variables {
		command.Env = append(command.Env, name+"="+value)
	}
	var problem strings.Builder
	command.Stderr = &problem
	out, err := command.Output()
	if err != nil {
		r.t.Logf("review-read %s: %v: %s", strings.Join(args, " "), err, problem.String())
	}
	return string(out), err
}

func (r *reviewRoundsRig) reads(want string, args ...string) {
	r.t.Helper()
	if got, err := r.run(args...); err != nil || got != want {
		r.t.Errorf("review-read %s = %q, %v, want %q", strings.Join(args, " "), got, err, want)
	}
}

func (r *reviewRoundsRig) readsPatch(lines []string, args ...string) {
	r.t.Helper()
	got, err := r.run(args...)
	changed := slices.DeleteFunc(strings.Split(got, "\n"), func(line string) bool {
		return strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-")
	})
	if err != nil || !slices.Equal(slices.Sorted(slices.Values(changed)), slices.Sorted(slices.Values(append(lines, "+added")))) {
		r.t.Errorf("review-read %s changes %q, %v, want %q and the added file", strings.Join(args, " "), changed, err, lines)
	}
}
