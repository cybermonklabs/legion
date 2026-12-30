package daemon

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newRetroRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	const retro = "generated/retro/1/default/build"
	task := dispatch.WorkflowTask{ID: retro, BlockID: retro, Role: "retro", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		s.PullRequests, s.Tasks[0].Serves = openPullAt(pacedLaunchHead), new("default/build")
		grantOwnTeamPlan(s)
	})
}

func newClosedRetroRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	p := newRetroRig(t)
	p.closeTheIssue()
	return p
}

func (p *pacedLaunchRig) closeTheIssue() {
	p.t.Helper()
	p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = false, "done" })
	if _, err := p.st.Pool().Exec(p.ctx, `update issues set status = 'done', dispatch_status = 'done', phase = 'done' where key = $1`, p.issue); err != nil {
		p.t.Fatal(err)
	}
	launch, found, err := p.st.LatestTaskLaunch(p.ctx, p.issue, p.task, custodyTestAttempt)
	if err != nil {
		p.t.Fatal(err)
	}
	if !found {
		return
	}
	p.sup.takeOverMove(p.ctx, p.issue, true)
	testwait.Until(p.t, "the supervisor to let the closed issue's queued claim go", func() (struct{}, bool) {
		_, held := p.sup.Machine(launch.Claim)
		return struct{}{}, !held
	})
}

func TestARefusedRetroOfAClosedIssueStartsFromAPacedRead(t *testing.T) {
	t.Parallel()
	newClosedRetroRig(t).refusedUntilConfirmed(staleLaunch, pacedLaunchHead)
}

func TestARefusedRetroIsNotAskedAgainOnceItsTeamClosedItsPlan(t *testing.T) {
	t.Parallel()
	p := newClosedRetroRig(t)
	p.lostWhenRefused(func() { closeTeamPlan(p.dispatch.snapshot) })
}

func (p *pacedLaunchRig) refusedThenClosed() {
	p.t.Helper()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	p.closeTheIssue()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
}

func TestARetroQueuedWhenItsIssueClosesStarts(t *testing.T) {
	t.Parallel()
	for name, restart := range map[string]bool{"in the same daemon": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t)
			p.refusedThenClosed()
			if restart {
				p.restartFrom()
				if held, err := p.st.HeldTaskIssues(p.ctx, "LEGION"); err != nil || !slices.Contains(held, p.issue) {
					t.Fatalf("the restarted daemon reads the held issues %v again, %v; want the closed %s among them", held, err, p.issue)
				}
			}
			p.nextPacedRead(1)
			p.started(pacedLaunchHead)
		})
	}
}

func TestARetroThatStandsNoMoreWhenItsIssueClosesNeverStarts(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*dispatch.WorkflowSnapshot){
		"its attempt is no longer current": func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false },
		"its team closed its plan":         closeTeamPlan,
		"its issue is parked":              func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = true, "backlog" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t)
			p.refusedThenClosed()
			p.dispatch.change(func() { lose(p.dispatch.snapshot) })
			p.nextPacedRead(1)
			if asked, spawns := p.dispatch.asked(), len(p.rt.CallsOf("Spawn")); asked != 1 || spawns != 0 || p.w.taskIssues.owesRetry() {
				t.Fatalf("the retro got %d confirmations and %d processes, and owes a paced read: %t; want nothing after the refusal before the close",
					asked, spawns, p.w.taskIssues.owesRetry())
			}
		})
	}
}

const closedRetroRoot = "LEGION-200"

func (p *pacedLaunchRig) asChildOf(root string) {
	p.t.Helper()
	putOutboxIssue(p.t, p.st.Pool(), p.w.records, record.Issue{Key: root, Project: "LEGION", Tree: root, Title: "Root", Repo: pacedLaunchRepo,
		GitHubRepo: pacedLaunchRepo, DefaultBranch: "main", Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Phase: phase.Implementing, Rank: "A", LastDispatchSeq: 1})
	if _, err := p.st.Pool().Exec(p.ctx, `update issues set tree = $2, parent = $2 where key = $1`, p.issue, root); err != nil {
		p.t.Fatal(err)
	}
	p.dispatch.change(func() {
		p.dispatch.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}
	})
}

func (p *pacedLaunchRig) takeTheVerifiedClose() {
	p.t.Helper()
	const revision, event = pacedLaunchRevision + 1, 12
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := p.st.Pool().Exec(p.ctx, `update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress'
		where key = $1`, p.issue, pacedLaunchRepo); err != nil {
		p.t.Fatal(err)
	}
	actor := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}
	payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": []string{"legion"},
		"resolved_repo": pacedLaunchRepo, "closed_at": at,
		"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}
	p.dispatch.change(func() {
		s := p.dispatch.snapshot
		s.Open, s.Status, s.Revision = false, "done", revision
		s.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "done", IssueRevision: revision,
			Changed: &dispatch.WorkflowPeopleSource{EventID: event, Sequence: revision, At: at, Actor: actor}}}
		if s.Parent != nil {
			payload["parent"] = s.Parent.Issue
		}
		raw, err := json.Marshal(map[string]any{"id": event, "seq": revision, "type": "issue.closed", "issue_key": p.issue, "project": "LEGION",
			"created_at": at, "actor": actor, "payload": payload})
		if err != nil {
			p.t.Fatal(err)
		}
		p.dispatch.event = raw
	})
	engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, admit.New(p.w.records, engine, 1, "LEGION", quietLogger()))
	if err := p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: revision, Event: event, Kind: "issue.closed"}); err != nil {
		p.t.Fatalf("take the verified close: %v", err)
	}
	testwait.Receive(p.t, "the pass that took the close to reach the launch", p.applied)
	closed := readIssue(p.t, p.st.Pool(), p.issue)
	if closed == nil || closed.Status != "done" || closed.ClosedOnChecksAt == nil {
		p.t.Fatalf("after its verified close the daemon's record is %+v, want it done on its checks", closed)
	}
}

func (p *pacedLaunchRig) runTheClosesStops() (suspensions int) {
	p.t.Helper()
	rows, err := p.st.Pool().Query(p.ctx, `select id, kind, payload from outbox where issue = $1 and kind in ('supervise', 'issue_suspend') order by id`, p.issue)
	if err != nil {
		p.t.Fatal(err)
	}
	stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		stop := record.OutboxRow{Issue: p.issue}
		err := row.Scan(&stop.ID, &stop.Kind, &stop.Payload)
		return stop, err
	})
	if err != nil {
		p.t.Fatal(err)
	}
	runner := &outbox{project: p.project, dispatchProject: "LEGION", pool: p.st.Pool(), records: p.w.records, trees: p.st, supervisor: p.sup,
		log: quietLogger(), now: time.Now}
	for _, stop := range stops {
		if stop.Kind == record.OutboxKindIssueSuspend {
			suspensions++
		}
		if err := runner.execute(p.ctx, stop); err != nil {
			p.t.Fatalf("run the close's %s row %s: %v", stop.Kind, stop.Payload, err)
		}
	}
	return suspensions
}

func TestARetroThatStartsAsItsIssueClosesOutlivesTheClosesStops(t *testing.T) {
	t.Parallel()
	for issue, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		for before, refused := range map[string]bool{"refused before the close": true, "first asked for after the close": false} {
			t.Run(issue+", "+before, func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t)
				if root != "" {
					p.asChildOf(root)
				}
				if refused {
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
					p.deliverSettled()
					p.waiting(1, staleLaunch.Code)
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
				}
				p.takeTheVerifiedClose()
				suspensions, spawns, launch := p.runTheClosesStops(), len(p.rt.CallsOf("Spawn")), p.launch()
				worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
				if err != nil || !found {
					t.Fatalf("read the retro's claim: found %t, %v", found, err)
				}
				if suspensions != 0 || spawns != 1 || worker.State != supervise.StateLaunching || worker.Locator == nil ||
					launch.ProcessGeneration != worker.Generation || launch.EndedAt != nil {
					t.Fatalf("after the close's stops the retro's claim is %s with process %t, its launch %+v, after %d processes and %d suspensions of its pod; want its one process running and no suspension",
						worker.State, worker.Locator != nil, launch, spawns, suspensions)
				}
			})
		}
	}
}

func TestTheCloseOfATeamWithoutItsPlanKeepsNoRetro(t *testing.T) {
	t.Parallel()
	p := newRetroRig(t)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
	p.takeTheVerifiedClose()
	if suspensions, spawns := p.runTheClosesStops(), len(p.rt.CallsOf("Spawn")); suspensions != 1 || spawns != 0 {
		t.Fatalf("the close wrote %d suspensions of the retro's pod and %d processes started, want one suspension and no process", suspensions, spawns)
	}
}

func TestThePodOfAClosedChildStaysUntilItsRetroReported(t *testing.T) {
	t.Parallel()
	running := func(p *pacedLaunchRig) {
		launch := p.launch()
		if _, err := p.st.Pool().Exec(p.ctx, `update claims set state = 'idle', session = 'ses-retro', activity_at = now() + interval '1 second',
			activity_background = false, activity_kinds = '' where token = $1`, launch.Claim); err != nil {
			p.t.Fatal(err)
		}
		p.dispatch.change(func() {
			p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: "ses-retro"}}
		})
	}
	for name, tc := range map[string]struct {
		refused bool
		then    func(*pacedLaunchRig)
		kept    bool
	}{
		"the retro is queued":                      {refused: true, then: func(*pacedLaunchRig) {}, kept: true},
		"the retro runs and is idle between turns": {then: running, kept: true},
		"Dispatch does not answer": {kept: true, then: func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { p.dispatch.unread = contradictedLaunch })
		}},
		"the retro has reported": {then: func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Report = &report.Receipt{} })
		}},
		"the child is parked": {then: func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = true, "backlog" })
			if _, err := p.st.Pool().Exec(p.ctx, `update issues set status = 'backlog', dispatch_status = 'backlog' where key = $1`, p.issue); err != nil {
				p.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t)
			p.asChildOf(closedRetroRoot)
			if tc.refused {
				p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
				p.deliverSettled()
			}
			p.takeTheVerifiedClose()
			p.runTheClosesStops()
			tc.then(p)
			if _, err := p.st.Pool().Exec(p.ctx, `delete from outbox where issue = $1`, p.issue); err != nil {
				t.Fatal(err)
			}
			p.rt.ScriptIssuePod(p.issue, releasedPodUID)
			p.w.idleStore, p.w.idleRuntime = p.st, &releaseRuntime{Runtime: p.rt, sandboxName: "the-pod-of-the-child"}
			p.w.idlePass(p.ctx)
			var stops []string
			if err := p.st.Pool().QueryRow(p.ctx, `select coalesce(array_agg(case kind when 'supervise' then payload->>'op' else kind end order by id), '{}')
				from outbox where issue = $1`, p.issue).Scan(&stops); err != nil {
				t.Fatal(err)
			}
			if want := map[bool][]string{true: {}, false: {"end_session", "issue_suspend"}}[tc.kept]; !slices.Equal(stops, want) {
				t.Fatalf("the pass over the closed child's pod queued %v, want %v", stops, want)
			}
		})
	}
}
