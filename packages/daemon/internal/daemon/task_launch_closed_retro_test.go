package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newRetroRig(t *testing.T, root string) *pacedLaunchRig {
	t.Helper()
	const retro = "generated/retro/1/default/build"
	task := dispatch.WorkflowTask{ID: retro, BlockID: retro, Role: "retro", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		s.PullRequests, s.Tasks[0].Serves = openPullAt(pacedLaunchHead), new("default/build")
		grantOwnTeamPlan(s)
	})
	p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld = p.st.HasTaskClaim, p.st.TaskProcessHeld
	if root != "" {
		p.asChildOf(root)
	}
	return p
}

func newClosedRetroRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	p := newRetroRig(t, "")
	p.closeTheIssue()
	return p
}

func newRetroRigClosedInDispatchAlone(t *testing.T) *pacedLaunchRig {
	t.Helper()
	p := newRetroRig(t, "")
	p.closeTheIssueInDispatch()
	return p
}

var closedRetroRigs = map[string]func(*testing.T) *pacedLaunchRig{
	"closed in Dispatch alone":          newRetroRigClosedInDispatchAlone,
	"closed in the daemon's record too": newClosedRetroRig,
}

func (p *pacedLaunchRig) closeTheIssueInDispatch() {
	p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = false, "done" })
}

func (p *pacedLaunchRig) closeTheIssue() {
	p.t.Helper()
	p.closeTheIssueInDispatch()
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
	for name, closed := range closedRetroRigs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			closed(t).refusedUntilConfirmed(staleLaunch, pacedLaunchHead)
		})
	}
}

func TestTheRetroOfAClosedIssueStartsOnceTheReportsSavedInItsPodAreSent(t *testing.T) {
	t.Parallel()
	p := newClosedRetroRig(t)
	p.rt.OnSpawn = func(context.Context) error {
		if len(p.rt.CallsOf("Spawn")) < 3 {
			return runtime.NoProcessStarted(runtime.ErrReportsWait)
		}
		return nil
	}
	p.deliverSettled()
	for try := 1; try < 3; try++ {
		if spawns, launch := len(p.rt.CallsOf("Spawn")), p.launch(); spawns != try || launch.Launch != 1 || launch.ProcessLocator != nil {
			t.Fatalf("while a saved report waits in its pod the retro was tried %d times with launch %+v, want try %d of launch 1 with no process", spawns, launch, try)
		}
		p.nextPacedRead(p.dispatch.asked())
	}
	launch := p.launch()
	worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
	if err != nil || !found || worker.Locator == nil || worker.Budgets.LaunchFailures != 0 || launch.Launch != 1 || launch.ProcessGeneration != worker.Generation {
		t.Fatalf("once the reports are sent the retro's claim is %+v with launch %+v, found %t, %v; want its process running and no launch charged", worker, launch, found, err)
	}
	if tries := len(p.rt.CallsOf("Spawn")); tries != 3 || p.w.taskIssues.owesRetry() {
		t.Fatalf("the retro started after %d tries and owes another read: %t, want three tries and no read owed", tries, p.w.taskIssues.owesRetry())
	}
}

func TestARefusedRetroIsNotAskedAgainOnceItsTeamClosedItsPlan(t *testing.T) {
	t.Parallel()
	for name, closed := range closedRetroRigs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := closed(t)
			p.lostWhenRefused(func() { closeTeamPlan(p.dispatch.snapshot) })
		})
	}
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
	t.Run("in the same daemon", func(t *testing.T) {
		t.Parallel()
		p := newRetroRig(t, "")
		p.refusedThenClosed()
		p.nextPacedRead(1)
		p.started(pacedLaunchHead)
	})
	t.Run("a month after a child closed under a root that still runs", func(t *testing.T) {
		t.Parallel()
		p := newRetroRig(t, closedRetroRoot)
		if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, closedRetroRoot, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		p.refusedThenClosed()
		if _, err := p.st.Pool().Exec(p.ctx, `update issues set closed_on_checks_at = now() - interval '30 days' where key = $1`, p.issue); err != nil {
			t.Fatal(err)
		}
		p.nextPacedRead(1)
		p.started(pacedLaunchHead)
	})
	t.Run("from the first roster of a restarted daemon", func(t *testing.T) {
		t.Parallel()
		p := newRetroRig(t, "")
		p.refusedThenClosed()
		p.restartFrom()
		read := make(chan struct{}, 1)
		queue, err := newTaskIssueQueue(p.w, p.dispatch, func(ctx context.Context, shown dispatch.WorkflowSnapshot) error {
			err := p.w.launchSelectedTask(ctx, shown, shown.Tasks[0])
			read <- struct{}{}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		queue.retained = p.st.HeldTaskIssues
		if err := queue.readRoster(p.ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the first roster to read the closed issue", read)
		if spawns, launch := p.rt.CallsOf("Spawn"), p.launch(); len(spawns) != 1 || launch.Launch != 1 || launch.ProcessGeneration == 0 {
			t.Fatalf("the restarted daemon started %d processes for launch %+v, want the retro's one", len(spawns), launch)
		}
	})
	t.Run("once Dispatch shows its root closed again after a session's todo took the pod", func(t *testing.T) {
		t.Parallel()
		p := newRetroRig(t, "")
		p.asChildOf(closedRetroRoot)
		exec := func(statement string) {
			if _, err := p.st.Pool().Exec(p.ctx, statement, p.issue); err != nil {
				t.Fatal(err)
			}
		}
		exec(`update issues set tree = key where key = $1`)
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
		p.deliverSettled()
		p.takeTheVerifiedClose()
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
		p.runTheClosesStops()
		spawned := func() int {
			shown, err := p.dispatch.WorkflowSnapshot(p.ctx, p.issue)
			if err != nil {
				t.Fatal(err)
			}
			team := p.launch().TeamRun
			local, err := p.w.readTaskIssueFacts(p.ctx, shown, team)
			if err != nil {
				t.Fatal(err)
			}
			facts, slots, _ := taskGraphInputs(shown, local, team, time.Now())
			for _, action := range taskgraph.Decide(facts) {
				if action.Kind != taskgraph.Launch {
					continue
				}
				if err := p.w.launchSelectedTask(p.ctx, shown, slots[action.Task]); err != nil {
					t.Fatal(err)
				}
			}
			return len(p.rt.CallsOf("Spawn"))
		}
		p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = true, "todo" })
		if processes := spawned(); processes != 0 {
			t.Fatalf("the waiting retro started %d processes while Dispatch shows its closed root at todo, want none", processes)
		}
		exec(`delete from outbox where issue = $1`)
		p.rt.ScriptIssuePod(p.issue, releasedPodUID)
		p.w.idleStore, p.w.idleRuntime = p.st, &releaseRuntime{Runtime: p.rt, sandboxName: "the-pod-of-the-issue"}
		p.w.idlePass(p.ctx)
		if suspensions := p.runTheClosesStops(); suspensions != 1 {
			t.Fatalf("the pass over the pod of the closed root wrote %d suspensions, want one", suspensions)
		}
		p.closeTheIssueInDispatch()
		if processes := spawned(); processes != 1 {
			t.Fatalf("the waiting retro started %d processes once Dispatch shows its root closed again, want one", processes)
		}
	})
}

func (p *pacedLaunchRig) beginTreeCleanup(confirmed bool) error {
	_, err := p.st.Pool().Exec(p.ctx, `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
		select $1, tree, 1, 'workflow', true, case when $3 then now() end from issues where key = $2
		on conflict (project, tree) do update set cleanup_started = true, cleanup_confirmed_at = excluded.cleanup_confirmed_at`,
		p.project, p.issue, confirmed)
	return err
}

func TestARetroStartsNoMoreOnceTheCleanupOfItsTreeHasBegun(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		for when, tc := range map[string]struct {
			confirmed, asItStarts bool
			asked                 int
		}{
			"reserved before the read":                {asked: 1},
			"confirmed before the read":               {confirmed: true, asked: 1},
			"reserved between the read and the start": {asItStarts: true, asked: 3},
		} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, root)
				p.refusedThenClosed()
				asked := 1
				if tc.asItStarts {
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return p.beginTreeCleanup(false) } })
					p.nextPacedRead(asked)
					asked = tc.asked
				} else if err := p.beginTreeCleanup(tc.confirmed); err != nil {
					t.Fatal(err)
				}
				p.nextPacedRead(asked)
				p.deliverSettled()
				if got, spawns := p.dispatch.asked(), len(p.rt.CallsOf("Spawn")); got != tc.asked || spawns != 0 || p.w.taskIssues.owesRetry() {
					t.Fatalf("the retro got %d confirmations and %d processes, and owes a paced read: %t; want %d confirmations, no process and no further read",
						got, spawns, p.w.taskIssues.owesRetry(), tc.asked)
				}
				told := 0
				for line := range strings.Lines(p.logs.String()) {
					if strings.Contains(line, "the cleanup of its tree has begun") && strings.Contains(line, p.issue) && strings.Contains(line, custodyTestAttempt) {
						told++
					}
				}
				if told != 1 {
					t.Fatalf("two reads of the lost retro wrote %d lines that name its issue and its attempt, want one:\n%s", told, p.logs.String())
				}
			})
		}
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
			p := newRetroRig(t, "")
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
		Phase: phase.Implementing, Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	if _, err := p.st.Pool().Exec(p.ctx, `update issues set tree = $2, parent = $2 where key = $1`, p.issue, root); err != nil {
		p.t.Fatal(err)
	}
	p.dispatch.change(func() {
		p.dispatch.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}
	})
}

type closeKind string

const (
	verifiedClose closeKind = "closed on its checks"
	personsClose  closeKind = "closed by a person"
	listedClose   closeKind = "closed by a person and first seen in the list"
	listedAlone   closeKind = "closed by a person and seen in the list alone"
	heldClose     closeKind = "closed by an agent before its delivery showed"
)

func (p *pacedLaunchRig) takeTheVerifiedClose() {
	p.t.Helper()
	p.takeTheClose(verifiedClose)
}

func (p *pacedLaunchRig) takeTheClose(kind closeKind) {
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
	switch kind {
	case verifiedClose:
	case heldClose:
		actor = dispatch.Actor{Kind: "session", ID: "ses-architect"}
		payload["changed"] = []string{"status", "closed_at"}
		delete(payload, "close")
	default:
		actor = dispatch.Actor{Kind: "user", ID: "a-person"}
		payload["changed"], payload["close"] = []string{"status"}, map[string]string{"disposition": "ordinary", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}
	}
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
	if kind == listedClose || kind == listedAlone {
		parent, _ := payload["parent"].(string)
		fact := intake.DispatchIssue{Key: p.issue, Parent: parent, Status: "done", Title: "Build the fixture", Rank: "A", Seq: revision,
			HandedOver: true, ResolvedRepo: pacedLaunchRepo, Listed: true}
		if err := p.w.applyUnseenListedStatus(p.ctx, p.w.taskSnapshotOnce(fact.Key), fact); err != nil {
			p.t.Fatalf("take the listed close: %v", err)
		}
	}
	if kind == listedAlone {
		return
	}
	read := func(hint intake.IssueHint) {
		p.t.Helper()
		if err := p.w.taskIssues.reconcile(p.ctx, hint); err != nil {
			p.t.Fatalf("the pass on %s's %s returned its notification for redelivery: %v", kind, hint.Kind, err)
		}
		testwait.Receive(p.t, "the pass that took the "+hint.Kind+" to reach the launch", p.applied)
	}
	taken := intake.IssueHint{Issue: p.issue, Revision: revision, Event: event, Kind: "issue.closed"}
	if kind == heldClose {
		p.whileTheCloseIsHeld(func() { read(taken) })
		taken = intake.IssueHint{Issue: p.issue, Revision: revision + 1, Event: event + 1, Kind: "pull_request.finalized", Reload: true}
	}
	read(taken)
	closed := readIssue(p.t, p.st.Pool(), p.issue)
	if closed == nil || closed.Status != "done" || (closed.ClosedOnChecksAt != nil) != (kind == verifiedClose) {
		p.t.Fatalf("%s, the daemon's record is %+v, want it done, and done on its checks only at a verified close", kind, closed)
	}
}

func (p *pacedLaunchRig) whileTheCloseIsHeld(read func()) {
	p.t.Helper()
	verifying := *readIssue(p.t, p.st.Pool(), p.issue)
	verifying.Phase, verifying.Status, verifying.DispatchStatus = phase.Verifying, "testing", "testing"
	putOutboxIssue(p.t, p.st.Pool(), p.w.records, verifying)
	if _, err := p.st.Pool().Exec(p.ctx, `insert into defects (issue, generation, kind, text, head, reported_at, carried_by, merged_at)
		select key, generation, 'unmerged_head', 'task t passed at ' || $2::text, $2::text, now(), generation, now() from issues where key = $1`,
		p.issue, pacedLaunchNextHead); err != nil {
		p.t.Fatal(err)
	}
	confirm := p.dispatch.refuse
	p.dispatch.change(func() {
		p.dispatch.refuse = func(sent report.Binding) error {
			if sent.Session == "" {
				return staleLaunch
			}
			return confirm(sent)
		}
	})
	read()
	if held := readIssue(p.t, p.st.Pool(), p.issue); held == nil || held.Phase != phase.Verifying || held.Status != "testing" {
		p.t.Fatalf("the agent's done that Dispatch shows with no delivery left the record %+v, want it held in verifying", held)
	}
	p.dispatch.change(func() {
		p.dispatch.refuse = confirm
		p.dispatch.snapshot.Revision++
		p.dispatch.snapshot.PullRequests = append(p.dispatch.snapshot.PullRequests, dispatch.WorkflowPull{Repository: pacedLaunchRepo,
			Number: pacedLaunchPull + 1, Head: pacedLaunchNextHead, State: "merged", Protected: true})
	})
}

func (p *pacedLaunchRig) theClosesStops() []record.OutboxRow {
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
	return stops
}

func (p *pacedLaunchRig) stopsOf(worker claim.Token) (stops []string) {
	p.t.Helper()
	for _, row := range p.theClosesStops() {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			p.t.Fatal(err)
		}
		request, ofAClaim := payload.(record.SuperviseRequest)
		if !ofAClaim {
			stops = append(stops, string(row.Kind))
			continue
		}
		named, err := request.ClaimOf(p.project, p.issue)
		if err != nil {
			p.t.Fatal(err)
		}
		if named == worker && request.Op != "start" {
			stops = append(stops, string(request.Op))
		}
	}
	return stops
}

func (p *pacedLaunchRig) runTheClosesStops() (suspensions int) {
	p.t.Helper()
	runner := &outbox{project: p.project, dispatchProject: "LEGION", pool: p.st.Pool(), records: p.w.records, trees: p.st, supervisor: p.sup,
		log: quietLogger(), now: time.Now}
	for _, stop := range p.theClosesStops() {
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
	refused := func(p *pacedLaunchRig) {
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
		p.deliverSettled()
		p.waiting(1, staleLaunch.Code)
		p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	}
	for _, issue := range []struct {
		name, root string
		kinds      []closeKind
	}{
		{name: "a root", kinds: []closeKind{verifiedClose, personsClose, listedClose, heldClose}},
		{name: "a child", root: closedRetroRoot, kinds: []closeKind{verifiedClose, listedClose}},
	} {
		for before, tc := range map[string]struct {
			state  func(*pacedLaunchRig)
			launch uint64
		}{
			"first asked for after the close": {state: func(*pacedLaunchRig) {}, launch: 1},
			"refused before the close":        {state: refused, launch: 1},
			"waiting with its second launch":  {state: func(p *pacedLaunchRig) { refused(p); p.secondLaunchWaits() }, launch: 2},
		} {
			for _, kind := range issue.kinds {
				t.Run(fmt.Sprintf("%s %s, %s", issue.name, kind, before), func(t *testing.T) {
					t.Parallel()
					p := newRetroRig(t, issue.root)
					tc.state(p)
					p.takeTheClose(kind)
					suspensions, spawns, launch := p.runTheClosesStops(), len(p.rt.CallsOf("Spawn")), p.launch()
					worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim)
					if err != nil || !found {
						t.Fatalf("read the retro's claim: found %t, %v", found, err)
					}
					if suspensions != 0 || spawns != 1 || worker.State != supervise.StateLaunching || worker.Locator == nil ||
						launch.Launch != tc.launch || launch.ProcessGeneration != worker.Generation || launch.EndedAt != nil {
						t.Fatalf("after the close's stops the retro's claim is %s with process %t, its launch %+v, after %d processes and %d suspensions of its pod; want launch %d's one process running and no suspension",
							worker.State, worker.Locator != nil, launch, spawns, suspensions, tc.launch)
					}
				})
			}
		}
	}
}

type pacedTurn struct {
	machine *supervise.Machine
	clock   *heldClock
	at      time.Time
}

func (p *pacedLaunchRig) closeReachesTheMachine() *supervise.Machine {
	p.t.Helper()
	machine, unpin, found, err := p.sup.MachineOf(p.ctx, p.launch().Claim)
	if err != nil || !found {
		p.t.Fatalf("the waiting retro's claim: found %t, %v", found, err)
	}
	unpin()
	p.w.records = projectRecords{Store: record.NewStore(), project: "LEGION", overMoved: func(issue string, left bool) {
		p.sup.takeOverMove(p.ctx, issue, left)
		testwait.Until(p.t, "the retro's machine to take the close", func() (struct{}, bool) {
			c := machine.View().Claim
			return struct{}{}, supervise.ClaimOver(&c)
		})
		machine.Wait()
	}}
	return machine
}

func (p *pacedLaunchRig) waitsItsTurn() pacedTurn {
	p.t.Helper()
	clock := &heldClock{at: time.Now().UTC()}
	p.sup.deps.Clock, p.sup.deps.WakePace, p.sup.deps.TaskStartDue = clock, parkedFor(clock, time.Minute), p.w.taskStartDue
	p.w.life = p.ctx
	p.deliverSettled()
	machine := p.closeReachesTheMachine()
	waiting := machine.View().WakeWaiting
	if waiting == nil {
		p.t.Fatal("the retro waits for no turn before the close")
	}
	return pacedTurn{machine: machine, clock: clock, at: waiting.At}
}

func (turn pacedTurn) comes(t *testing.T) {
	t.Helper()
	turn.clock.advance(turn.at.Sub(turn.clock.Now()))
	if fired := turn.clock.fireAt(turn.at); fired != 1 {
		t.Fatalf("the turn fired %d timers, want one: the close dropped the retro's place in the pacing", fired)
	}
}

func TestARetroThatWaitsItsTurnAsItsIssueClosesStartsAtThatTurn(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		for _, kind := range []closeKind{verifiedClose, listedAlone} {
			t.Run(name+" "+string(kind), func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, root)
				turn := p.waitsItsTurn()
				p.takeTheClose(kind)
				suspensions := p.runTheClosesStops()
				turn.machine.Wait()
				if spawns := len(p.rt.CallsOf("Spawn")); suspensions != 0 || spawns != 0 {
					t.Fatalf("before its turn the retro has %d processes and %d suspensions of its pod, want none", spawns, suspensions)
				}
				turn.comes(t)
				testwait.Receive(t, "the turn to read the closed issue", p.applied)
				if spawns := len(p.rt.CallsOf("Spawn")); spawns != 1 {
					t.Fatalf("the turn after the close started %d processes, want the retro's one", spawns)
				}
			})
		}
	}
}

func TestARetroWhoseTurnStartsNothingLetsItsMachineGo(t *testing.T) {
	t.Parallel()
	p := newRetroRig(t, "")
	turn := p.waitsItsTurn()
	p.takeTheClose(listedAlone)
	p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
	turn.comes(t)
	testwait.Receive(t, "the turn to read the closed issue", p.applied)
	testwait.Until(t, "the supervisor to let the machine of the lost retro go", func() (struct{}, bool) {
		_, held := p.sup.Machine(p.launch().Claim)
		return struct{}{}, !held
	})
	if spawns := len(p.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the turn of a retro whose team closed its plan started %d processes, want none", spawns)
	}
}

func TestAClosedIssuesRetroLeavesTheSessionOfAnotherModel(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]string{"a root": "", "a child": closedRetroRoot} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, root)
			p.dispatch.change(func() {
				p.dispatch.snapshot.Attempts[0].Definition.Model = "a-provider/the-roles-model"
				p.dispatch.refuse = func(report.Binding) error { return staleLaunch }
			})
			p.deliverSettled()
			p.secondLaunchWaits()
			worker, found, err := p.st.ReadClaim(p.ctx, p.launch().Claim)
			if err != nil || !found {
				t.Fatalf("read the retro's claim: found %t, %v", found, err)
			}
			worker.Session, worker.SessionFile, worker.Generation = "earlier-session", "/sessions/earlier-session.jsonl", 3
			worker.SessionRun = supervise.SessionRun{Backend: runtime.BackendOmp, Role: worker.Role, WorkerModel: "a-provider/a-fallback"}
			worker.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: worker.Token, Incarnation: "ended", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
			worker.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: worker.Generation, Incarnation: "ended"}
			if _, err := p.st.PutClaim(p.ctx, worker); err != nil {
				t.Fatal(err)
			}
			p.restartFrom(worker)
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
			p.closeReachesTheMachine()
			p.takeTheVerifiedClose()
			p.runTheClosesStops()
			spawns, resumes, launch := len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Resume")), p.launch()
			after, _, err := p.st.ReadClaim(p.ctx, launch.Claim)
			if err != nil || spawns != 1 || resumes != 0 || after.State != supervise.StateLaunching || after.Session != "" ||
				launch.Launch != 2 || launch.ProcessGeneration != after.Generation {
				t.Fatalf("after the close the retro's claim is %s with session %q and its launch %+v, after %d new and %d resumed processes (%v); want launch 2 in one new session",
					after.State, after.Session, launch, spawns, resumes, err)
			}
		})
	}
}

type rootLeave struct {
	name, status string
	labelled     bool
}

var rootLeaves = []rootLeave{
	{name: "closed", status: "done", labelled: true},
	{name: "was parked", status: "backlog", labelled: true},
	{name: "lost its label", status: "in_progress"},
}

func (p *pacedLaunchRig) theRootLeaves(leave rootLeave) {
	p.t.Helper()
	fact := intake.DispatchIssue{Key: closedRetroRoot, ResolvedRepo: pacedLaunchRepo, Seq: 2, Type: "issue.updated", Status: leave.status, Title: "Root",
		Rank: "A", HandedOver: leave.labelled, PersonActor: "a-person", StatusChanged: leave.labelled,
		TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2}}
	if leave.status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	if _, err := intake.ApplyFact(p.ctx, p.w.pool, "dispatch", "the-root-leaves", fact, p.w.taskIssues.lifecycleHandlers...); err != nil {
		p.t.Fatalf("take the leave of the root that %s: %v", leave.name, err)
	}
	if root := readIssue(p.t, p.st.Pool(), closedRetroRoot); root == nil || !root.Lingers() {
		p.t.Fatalf("the root that %s does not linger: %+v", leave.name, root)
	}
}

func TestAPlansWorkerNamedLikeTheRetroStartsNoMoreOnceItsIssueCloses(t *testing.T) {
	t.Parallel()
	for role, spawns := range map[claim.Role]int{claim.RoleImplementer: 0, claim.RoleRetro: 1} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, "")
			worker, err := claim.AgentToken(p.project, p.issue, claim.Agent(taskSlotName(taskAgentKey(*p.dispatch.snapshot, p.dispatch.snapshot.Attempts[0]))))
			if err != nil {
				t.Fatal(err)
			}
			if err := p.st.AdmitTaskClaim(p.ctx, supervise.Claim{Token: worker, Project: p.project, Issue: p.issue, Tree: p.issue,
				Role: role, State: supervise.StateQueued}, ""); err != nil {
				t.Fatal(err)
			}
			p.closeTheIssue()
			p.deliverSettled()
			if got := len(p.rt.CallsOf("Spawn")); got != spawns {
				t.Fatalf("after the close the stored %s with the retro's name got %d processes, want %d", role, got, spawns)
			}
		})
	}
}

func TestTheRetroOfAClosedChildOutlivesItsRoot(t *testing.T) {
	t.Parallel()
	for _, leave := range rootLeaves {
		for _, queued := range []bool{true, false} {
			t.Run("the root "+leave.name+map[bool]string{true: ", the retro queued", false: ", the retro at work"}[queued], func(t *testing.T) {
				t.Parallel()
				p := newRetroRig(t, closedRetroRoot)
				if queued {
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
				}
				p.takeTheVerifiedClose()
				p.theRootLeaves(leave)
				if suspensions := p.runTheClosesStops(); suspensions != 0 {
					t.Fatalf("the two leaves queued %d suspensions of the child's pod, want none", suspensions)
				}
				if queued {
					p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
					p.nextPacedRead(p.dispatch.asked())
				}
				p.started(pacedLaunchHead)
				worker, found, err := p.st.ReadClaim(p.ctx, p.launch().Claim)
				if err != nil || !found || worker.State != supervise.StateLaunching || worker.Locator == nil {
					t.Fatalf("after its root left the retro's claim is %+v, found %t, %v; want its one process running", worker, found, err)
				}
			})
		}
	}
}

func TestTheCloseSparesARunningRetro(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		root, tree string
		kind       closeKind
		bound      bool
	}{
		"of a child, stored under its root's key":                             {root: closedRetroRoot, tree: closedRetroRoot, kind: verifiedClose},
		"of a child, stored under its own key":                                {root: closedRetroRoot, tree: custodyTestIssue, kind: verifiedClose},
		"of a root whose done was held":                                       {tree: custodyTestIssue, kind: heldClose},
		"of a root, stored under the tree it left":                            {tree: closedRetroRoot, kind: verifiedClose},
		"of a root that a task binds and a person closes":                     {tree: custodyTestIssue, kind: personsClose, bound: true},
		"of a root that a task binds and a person closes, first in a listing": {tree: custodyTestIssue, kind: listedClose, bound: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, tc.root)
			if tc.bound {
				p.dispatch.change(func() {
					p.dispatch.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: closedRetroRoot, TaskKey: "default/child"}
				})
			}
			p.deliverSettled()
			launch := p.launch()
			for statement, args := range map[string][]any{
				`update claims set state = 'idle', session = 'ses-retro', tree = $2 where token = $1`: {launch.Claim, tc.tree},
				`update task_agent_launches set session = 'ses-retro', process_locator = (select locator from claims where token = $1)
					where claim_token = $1`: {launch.Claim},
			} {
				if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			p.dispatch.change(func() {
				p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
					Placement: &report.Placement{}, Session: "ses-retro"}}
			})
			p.takeTheClose(tc.kind)
			if stops := p.stopsOf(launch.Claim); len(stops) != 0 {
				t.Fatalf("the close queued %v for the running retro or its pod, want no stop of either", stops)
			}
			if worker, found, err := p.st.ReadClaim(p.ctx, launch.Claim); err != nil || !found || worker.Session != "ses-retro" || len(p.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("after the close the retro's claim is %+v, found %t, %v, after %d processes; want its one process in its own session",
					worker, found, err, len(p.rt.CallsOf("Spawn")))
			}
		})
	}
}

type closedRetroBoard struct {
	dispatch.Client
	board  *pacedLaunchDispatch
	log    []json.RawMessage
	parent *string
}

func (b *closedRetroBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (b *closedRetroBoard) IssueEvent(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
	for _, raw := range b.log {
		var event struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID == id {
			return raw, err == nil, err
		}
	}
	return nil, false, nil
}

func (b *closedRetroBoard) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	shown, err := b.board.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return dispatch.Issue{}, err
	}
	return dispatch.Issue{Key: shown.Issue, Project: shown.Project, Parent: b.parent, Title: "Build the fixture", Status: shown.Status, Rank: "A",
		HandedOver: shown.Labeled, LastSeq: shown.Revision, ResolvedRepo: pacedLaunchRepo}, nil
}

func (b *closedRetroBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, b.log)
}

func (b *closedRetroBoard) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, issue, after)
	return page.Events, err
}

func TestACloseReadLateSparesTheRunningRetroOfItsRoot(t *testing.T) {
	t.Parallel()
	label := func(p *pacedLaunchRig, _ *string) error {
		at := p.dispatch.snapshot.Revision
		return p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Revision: at, Event: 11 + at - pacedLaunchRevision, Kind: "issue.updated", Lifecycle: true})
	}
	for name, tc := range map[string]struct {
		linked, bound, reopened, byPerson, gap bool
		read                                   func(*pacedLaunchRig, *string) error
	}{
		"linked, its label removed after the close":                                            {linked: true, read: label},
		"linked, its label removed after the close, with no event before the close in the log": {linked: true, gap: true, read: label},
		"bound, its label removed after the close": {linked: true, bound: true, read: func(p *pacedLaunchRig, parent *string) error {
			return p.w.reconcileTaskAdmission(p.ctx, []dispatch.IssueSummary{{Key: p.issue, Parent: parent, Title: "Build the fixture", Rank: "A",
				Status: "done", LastSeq: pacedLaunchRevision + 2, ResolvedRepo: pacedLaunchRepo}}, false)
		}},
		"linked, set to todo by a session after the close, then its label removed": {linked: true, reopened: true, read: label},
		"with no parent, set to todo by a session after the close": {reopened: true, read: func(p *pacedLaunchRig, _ *string) error {
			return p.w.taskIssues.reconcile(p.ctx, intake.IssueHint{Issue: p.issue, Reload: true})
		}},
		"with no parent, closed by a person, its label removed after the close": {byPerson: true, read: label},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, "")
			exec := func(statement string, args ...any) {
				if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			var parent *string
			if tc.linked {
				parent = new(closedRetroRoot)
				p.asChildOf(closedRetroRoot)
				exec(`update issues set tree = key where key = $1`, p.issue)
			}
			p.deliverSettled()
			launch, at := p.launch(), time.Now().UTC().Truncate(time.Microsecond)
			exec(`update claims set state = 'idle', session = 'ses-retro' where token = $1`, launch.Claim)
			exec(`update task_agent_launches set session = 'ses-retro', process_locator = (select locator from claims where token = $1)
				where claim_token = $1`, launch.Claim)
			exec(`update issues set repo = $2, github_repo = $2, default_branch = 'main', dispatch_status = 'in_progress', handed_over = true where key = $1`,
				p.issue, pacedLaunchRepo)
			if tc.gap {
				exec(`update issues set last_dispatch_seq = $2 where key = $1`, p.issue, pacedLaunchRevision-1)
			}
			stored := func(past int64, kind string, actor dispatch.Actor, change map[string]any) json.RawMessage {
				payload := map[string]any{"key": p.issue, "status": "done", "title": "Build the fixture", "rank": "A", "labels": []string{"legion"},
					"parent": parent, "resolved_repo": pacedLaunchRepo, "closed_at": at}
				maps.Copy(payload, change)
				raw, err := json.Marshal(map[string]any{"id": 11 + past, "seq": pacedLaunchRevision + past, "type": kind, "issue_key": p.issue,
					"project": "LEGION", "created_at": at, "actor": actor, "payload": payload})
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			unlabelled := map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"}
			person := dispatch.Actor{Kind: "user", ID: "a-person"}
			moves := []json.RawMessage{stored(2, "issue.updated", person, unlabelled)}
			if tc.reopened {
				moves = []json.RawMessage{stored(2, "issue.updated", dispatch.Actor{Kind: "session", ID: "ses-other"},
					map[string]any{"changed": []string{"status", "closed_at"}, "status": "todo", "closed_at": nil})}
				if tc.linked {
					unlabelled["status"], unlabelled["closed_at"] = "todo", nil
					moves = append(moves, stored(3, "issue.updated", person, unlabelled))
				}
			}
			closer, disposition := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}, "verified"
			if tc.byPerson {
				closer, disposition = person, "ordinary"
			}
			p.dispatch.change(func() {
				p.dispatch.Client = &closedRetroBoard{board: p.dispatch, parent: parent, log: append([]json.RawMessage{
					stored(1, "issue.closed", closer, map[string]any{"changed": []string{"status", "closed_at"},
						"close": map[string]string{"disposition": disposition, "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}})}, moves...)}
				s := p.dispatch.snapshot
				s.Open, s.Labeled, s.Status, s.Revision = false, false, "done", pacedLaunchRevision+1+int64(len(moves))
				if tc.reopened {
					s.Open, s.Labeled, s.Status = true, !tc.linked, "todo"
				}
				if !tc.bound {
					s.Parent = nil
				}
				s.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: launch.BindingID,
					Placement: &report.Placement{}, Session: "ses-retro"}}
			})
			engine := workflow.New(p.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			p.w.admission = admit.New(p.w.records, engine, 1, "LEGION", quietLogger())
			p.w.taskIssues.lifecycleHandlers = admit.Handlers(p.w.records, "LEGION", engine, p.w.admission)
			if err := tc.read(p, parent); err != nil && !errors.Is(err, intake.ErrTaskReopenNotAdmitted) {
				t.Fatal(err)
			}
			if stops, closed := p.stopsOf(launch.Claim), readIssue(t, p.st.Pool(), p.issue); len(stops) != 0 || closed.Status != "done" {
				t.Fatalf("the close read late queued %v for the running retro or its pod, and left the root %s; want no stop of either and done", stops, closed.Status)
			}
		})
	}
}

func newOldProductionRig(t *testing.T, root string) *pacedLaunchRig {
	t.Helper()
	const production = "generated/production/1/default/build"
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: production, BlockID: production, Role: "tester"}, func(s *dispatch.WorkflowSnapshot) {
		s.Tasks[0].Serves = new("default/build")
		grantOwnTeamPlan(s)
	})
	p.w.taskIssues.apply = func(context.Context, dispatch.WorkflowSnapshot) error {
		p.applied <- struct{}{}
		return nil
	}
	p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld = p.st.HasTaskClaim, p.st.TaskProcessHeld
	if root != "" {
		p.asChildOf(root)
	}
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, cmp.Or(root, p.issue), treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(p.project, p.issue, "task-worker")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, p.sup, p.ctx, supervise.Claim{Token: worker, Project: p.project, Issue: p.issue,
		Tree: cmp.Or(root, p.issue), Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	p.conns.Register(worker, fake.NewConn())
	if err := m.Handle(p.ctx, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	p.sayReady(worker, m)
	running, key := m.Claim(), claim.TaskLaunch{Issue: p.issue, Task: production, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := p.st.ReserveTaskLaunch(p.ctx, key, p.dispatch.snapshot.Attempts[0].TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(p.st.BindTaskProcess(p.ctx, launch, running.Generation), p.st.RecordTaskSession(p.ctx, launch, running.Session),
		m.Handle(p.ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Check the delivered work.", PlanTask: production,
			TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}),
		m.Handle(p.ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID})); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	p.dispatch.change(func() {
		p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, BindingID: launch.BindingID, Session: running.Session}}
	})
	return p
}

func TestAnOldProductionWorkerKeepsThePodOfAVerifiedCloseUntilItsLaunchEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		root  string
		leave *rootLeave
	}{
		"of a root":                       {},
		"of a child under a running tree": {root: closedRetroRoot},
		"of a child whose root closed":    {root: closedRetroRoot, leave: &rootLeaves[0]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newOldProductionRig(t, tc.root)
			worker := p.launch().Claim
			p.takeTheVerifiedClose()
			if tc.leave != nil {
				p.theRootLeaves(*tc.leave)
			}
			if stops := p.stopsOf(worker); len(stops) != 0 {
				t.Fatalf("the close queued %v for the worker in its turn or its pod, want no stop of either", stops)
			}
			p.runTheClosesStops()
			m, running := p.sup.Machine(worker)
			if !running {
				t.Fatal("the supervisor let the kept worker go")
			}
			if err := m.Handle(p.ctx, supervise.StreamTurnEnd{Claim: worker}); err != nil {
				t.Fatal(err)
			}
			m.Wait()
			if _, err := p.st.Pool().Exec(p.ctx, `update claims set activity_at = now() + interval '1 second', activity_background = false,
				activity_kinds = '' where token = $1`, worker); err != nil {
				t.Fatal(err)
			}
			if _, err := p.st.Pool().Exec(p.ctx, `delete from outbox where issue = $1`, p.issue); err != nil {
				t.Fatal(err)
			}
			p.rt.ScriptIssuePod(p.issue, releasedPodUID)
			p.w.idleStore, p.w.idleRuntime = p.st, &releaseRuntime{Runtime: p.rt, sandboxName: "the-pod-of-the-issue"}
			p.w.idlePass(p.ctx)
			if stops := p.stopsOf(worker); len(stops) != 0 {
				t.Fatalf("the pass between two turns of the worker queued %v, want its pod kept", stops)
			}
			p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Launches[0].EndedAt = new(time.Now()) })
			p.w.idlePass(p.ctx)
			if stops := p.stopsOf(worker); !slices.Equal(stops, []string{"end_session", "issue_suspend"}) {
				t.Fatalf("the pass after Dispatch showed the launch ended queued %v, want the end of its session and its pod", stops)
			}
		})
	}
}

func TestAnOldProductionWorkerEndsWithAPersonsClose(t *testing.T) {
	t.Parallel()
	for _, kind := range []closeKind{personsClose, listedClose} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			p := newOldProductionRig(t, "")
			worker := p.launch().Claim
			p.takeTheClose(kind)
			if stops := p.stopsOf(worker); !slices.Equal(stops, []string{"end_session", "issue_suspend"}) {
				t.Fatalf("the issue %s, and its close queued %v, want the end of the worker's session and its pod", kind, stops)
			}
		})
	}
}

func (p *pacedLaunchRig) secondLaunchWaits() {
	p.t.Helper()
	launch, at := p.launch(), time.Now().UTC()
	if _, err := p.st.Pool().Exec(p.ctx, `update task_agent_launches set ended_at = now() where issue = $1 and attempt = $2::uuid and launch = 1`,
		p.issue, custodyTestAttempt); err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.st.ReserveTaskLaunch(p.ctx, claim.TaskLaunch{Issue: p.issue, Task: p.task, Attempt: custodyTestAttempt, Launch: 2},
		launch.TeamRun, launch.Claim); err != nil {
		p.t.Fatal(err)
	}
	p.dispatch.change(func() {
		p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, BindingID: launch.BindingID,
			Placement: &report.Placement{}, Retired: true, EndedAt: &at}}
	})
}

func TestTheCloseKeepsNoRetroThatWillNotStart(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*pacedLaunchRig) error{
		"its team closed its plan": func(p *pacedLaunchRig) error {
			p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
			return nil
		},
		"the cleanup of its tree has begun": func(p *pacedLaunchRig) error {
			p.asChildOf(closedRetroRoot)
			return p.beginTreeCleanup(false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, "")
			p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
			p.deliverSettled()
			if err := lose(p); err != nil {
				t.Fatal(err)
			}
			p.takeTheVerifiedClose()
			if suspensions, spawns := p.runTheClosesStops(), len(p.rt.CallsOf("Spawn")); suspensions != 1 || spawns != 0 {
				t.Fatalf("the close wrote %d suspensions of the retro's pod and %d processes started, want one suspension and no process", suspensions, spawns)
			}
		})
	}
}

func TestThePodOfAClosedIssueStaysUntilItsRetroReported(t *testing.T) {
	t.Parallel()
	execute := func(p *pacedLaunchRig, statement string, args ...any) {
		p.t.Helper()
		if _, err := p.st.Pool().Exec(p.ctx, statement, args...); err != nil {
			p.t.Fatal(err)
		}
	}
	running := func(p *pacedLaunchRig) {
		launch := p.launch()
		execute(p, `update claims set state = 'idle', session = 'ses-retro', activity_at = now() + interval '1 second',
			activity_background = false, activity_kinds = '' where token = $1`, launch.Claim)
		p.dispatch.change(func() {
			p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: "ses-retro"}}
		})
	}
	reported := func(p *pacedLaunchRig) {
		running(p)
		p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Report = &report.Receipt{} })
	}
	setToTodo := func(then func(*pacedLaunchRig)) func(*pacedLaunchRig) {
		return func(p *pacedLaunchRig) {
			then(p)
			p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = true, "todo" })
		}
	}
	type podCase struct {
		refused, kept, gone bool
		then                func(*pacedLaunchRig)
	}
	cases := map[string]podCase{
		"the retro is queued":                      {refused: true, then: func(*pacedLaunchRig) {}, kept: true},
		"the retro waits with its second launch":   {refused: true, then: (*pacedLaunchRig).secondLaunchWaits, kept: true},
		"the retro runs and is idle between turns": {then: running, kept: true},
		"Dispatch does not answer": {kept: true, then: func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { p.dispatch.unread = contradictedLaunch })
		}},
		"the retro is idle and its team closed its plan": {then: func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
		}},
		"the retro is idle and a session's todo leaves the issue closed":      {then: setToTodo(running), kept: true},
		"the retro has reported and a session's todo leaves the issue closed": {then: setToTodo(reported)},
		"a session's todo leaves the issue closed and its team closed its plan": {then: setToTodo(func(p *pacedLaunchRig) {
			running(p)
			p.dispatch.change(func() { closeTeamPlan(p.dispatch.snapshot) })
		})},
		"the retro has reported": {then: reported},
		"the retro has reported and its turn goes on": {kept: true, then: func(p *pacedLaunchRig) {
			reported(p)
			execute(p, `update claims set state = 'working' where token = $1`, p.launch().Claim)
		}},
		"the retro has reported and a production check is open": {kept: true, then: func(p *pacedLaunchRig) {
			reported(p)
			execute(p, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at)
				select key, project, tree, $2, $3, $4, now(), now() + interval '1 day' from issues where key = $1`,
				p.issue, pacedLaunchRepo, pacedLaunchPull, pacedLaunchHead)
		}},
		"the retro has reported and the project is paused": {kept: true, then: func(p *pacedLaunchRig) {
			reported(p)
			execute(p, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'a test')`)
		}},
		"the pod is gone and nobody asks Dispatch": {kept: true, gone: true, then: func(p *pacedLaunchRig) {
			reported(p)
			p.dispatch.change(func() { p.dispatch.unread = contradictedLaunch })
		}},
	}
	parked := podCase{then: func(p *pacedLaunchRig) {
		running(p)
		p.dispatch.change(func() { p.dispatch.snapshot.Open, p.dispatch.snapshot.Status = true, "backlog" })
		execute(p, `update issues set status = 'backlog', dispatch_status = 'backlog' where key = $1`, p.issue)
	}}
	check := func(name, under string, leave *rootLeave, tc podCase) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newRetroRig(t, under)
			if tc.refused {
				p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
				p.deliverSettled()
			}
			p.takeTheVerifiedClose()
			if leave != nil {
				p.theRootLeaves(*leave)
			}
			p.runTheClosesStops()
			tc.then(p)
			execute(p, `delete from outbox where issue = $1`, p.issue)
			p.rt.ScriptIssuePod(p.issue, releasedPodUID)
			p.w.idleStore, p.w.idleRuntime = p.st, &releaseRuntime{Runtime: p.rt, sandboxName: "the-pod-of-the-issue", sandboxGone: tc.gone}
			p.w.idlePass(p.ctx)
			var stops []string
			if err := p.st.Pool().QueryRow(p.ctx, `select coalesce(array_agg(case kind when 'supervise' then payload->>'op' else kind end order by id), '{}')
				from outbox where issue = $1`, p.issue).Scan(&stops); err != nil {
				t.Fatal(err)
			}
			if want := map[bool][]string{true: {}, false: {"end_session", "issue_suspend"}}[tc.kept]; !slices.Equal(stops, want) {
				t.Fatalf("the pass over the closed issue's pod queued %v, want %v", stops, want)
			}
			if tc.gone && strings.Contains(p.logs.String(), "left pod close") {
				t.Fatalf("the pass decided an issue with no pod:\n%s", p.logs.String())
			}
		})
	}
	for name, tc := range cases {
		check("a root, "+name, "", nil, tc)
		check("a child under a running tree, "+name, closedRetroRoot, nil, tc)
		for _, leave := range rootLeaves {
			check("a child whose root "+leave.name+", "+name, closedRetroRoot, &leave, tc)
		}
	}
	check("a child under a running tree, the child is parked", closedRetroRoot, nil, parked)
}
