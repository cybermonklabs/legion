package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func openRunOf(t *testing.T, pool *store.Pool, records record.Store, issue string, token claim.Token) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	if err := store.TransactWith(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = records.RunOfClaim(ctx, tx, issue, 1, token)
		return err
	}); err != nil {
		t.Fatalf("read the run %s works: %v", token, err)
	}
	if !found || run.Claim != token || run.Mark != record.RunOpen {
		t.Fatalf("%s works %+v (found %t), want its own open run of %s", token, run, found, issue)
	}
	return run
}

func reportsOf(published []listenerPublish) []string {
	var reports []string
	for _, publish := range published {
		reports = append(reports, publish.Message+" "+publish.Payload)
	}
	return reports
}

func requireNoReportHolds(t *testing.T, pool *store.Pool, project, text string, acceptedOn func(topic string) []listenerPublish) {
	t.Helper()
	kinds := append(stateKindNames(), string(record.OutboxKindWorkerEvent))
	testwait.Eventually(t, "the daemon to publish each report it queued", func() bool {
		var queued int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = any($1)`, kinds).Scan(&queued); err != nil {
			t.Fatalf("count the queued reports: %v", err)
		}
		return queued == 0
	})
	for _, topic := range []string{notify.WorkerTopic(project), notify.StateTopic(project)} {
		reports := reportsOf(acceptedOn(topic))
		if len(reports) == 0 {
			t.Fatalf("the daemon published no report on %s, so this check proves nothing", topic)
		}
		for _, report := range reports {
			if strings.Contains(report, text) {
				t.Fatalf("a report on %s holds %q, the text an agent gave its wait: %s", topic, text, report)
			}
		}
	}
}

func (r *pauseDaemonRig) startsBlockedBy(issue, blocker string) {
	r.t.Helper()
	blockers := []string{blocker}
	r.board.place(blocker, "in_progress", "", false)
	r.board.block(issue, blockers)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry(blockers)}); err != nil {
			return err
		}
		return r.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: r.project, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		r.t.Fatalf("mirror what %s waits on: %v", issue, err)
	}
}

func (r *pauseDaemonRig) workerEventsOf(delivery string) []string {
	r.t.Helper()
	var kinds []string
	for _, published := range r.envoy.acceptedOn(notify.WorkerTopic(r.project)) {
		var report record.WorkerEvent
		if err := json.Unmarshal([]byte(published.Payload), &report); err != nil {
			r.t.Fatalf("decode the worker report %q: %v", published.Payload, err)
		}
		for _, event := range report.Events {
			if event.Delivery == delivery {
				kinds = append(kinds, event.Kind)
			}
		}
	}
	return kinds
}

type mergerWaitDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskWaitClient
	snapshot dispatch.WorkflowSnapshot
	launch   store.SavedTaskLaunch
}

func (d *mergerWaitDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, errors.New("unexpected issue for the merge task's snapshot")
	}
	return d.snapshot, nil
}

func (d *mergerWaitDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return launch == d.launch.TaskLaunch && session == d.launch.Session && proof == d.launch.TaskLaunchProof, nil
}

func (d *mergerWaitDispatch) DeclareTaskWait(_ context.Context, issue, id string, input report.TaskWaitDeclaration) (report.TaskWait, error) {
	if issue != d.launch.Issue || input.TaskWaitProof != d.launch.TaskWaitProof() || id == "" {
		return report.TaskWait{}, errors.New("unexpected task launch proof for the merge wait")
	}
	wait := report.TaskWait{ID: id, Task: input.Task, Attempt: input.Attempt, Launch: input.Launch,
		Session: input.Session, WaitingOn: input.WaitingOn, WakeAt: input.WakeAt, Current: true, DeclaredAt: time.Now().UTC()}
	d.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}
	return wait, nil
}

func TestWaitSettlementThroughDaemonEntryPoints(t *testing.T) {
	t.Parallel()
	t.Run("boot reconciliation", func(t *testing.T) {
		parent := startedParent
		client := &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, listing: []dispatch.IssueSummary{
			{Key: filedChild, Parent: &parent, Status: "triage", LastSeq: 1},
		}}
		pool, w := catchUpRig(t, client, 1)
		w.consumers = bootClaimConsumers(t, pool)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, parent)
		run := seedDaemonSettlementWait(t, pool, parent, "boot-wait", "boot-session")
		assertDaemonSettlementWait(t, pool, run, "boot-wait", "")

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile the boot listing: %v", err)
		}
		assertDaemonSettlementParentHeld(t, pool, parent, filedChild)
		assertDaemonSettlementWait(t, pool, run, "boot-wait", "run ended")
	})

	t.Run("outbox handover drop", func(t *testing.T) {
		pool, w := catchUpRig(t, nil, 1)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, startedParent)
		run := seedDaemonSettlementWait(t, pool, startedParent, "outbox-wait", "old-session")
		const root, member = "CAPTURE-70", "CAPTURE-71"
		linger := catchUpClock().Add(time.Hour)
		closed := bootRecord(root, "done", phase.Done)
		closed.LingerUntil = &linger
		seedTickIssue(t, pool, *closed)
		child := bootRecord(member, "in_progress", phase.Admitted)
		child.Tree, child.Parent = root, new(string(root))
		seedTickIssue(t, pool, *child)
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return records.PutHandover(ctx, tx, record.Handover{Issue: member, Tree: root, Generation: 1})
		})
		applyFact(t, pool, "test", "outbox-wait-control", intake.ControllerTick{}, workflow.WaitReconciler{Engine: w.engine})
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "")
		tag, err := pool.Exec(t.Context(), "update claims set session = 'new-session' where token = $1", string(run.Claim))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the claim's session outside intake: %s, %v", tag, err)
		}
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "")

		runner := &outbox{pool: pool, records: w.records, handlers: w.handlers}
		if err := runner.dropHandover(t.Context(), member, record.HandOverStatusWrite("todo", "in_progress", root, 1)); err != nil {
			t.Fatalf("drop the handover through outbox settlement: %v", err)
		}
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			kept, err := records.Handover(ctx, tx, member)
			if err == nil && kept != nil {
				t.Fatalf("the outbox left the handover in place: %+v", kept)
			}
			return err
		})
		assertDaemonSettlementWait(t, pool, run, "outbox-wait", "fresh session")
	})

	t.Run("child issue fact", func(t *testing.T) {
		pool, w := catchUpRig(t, nil, 1)
		w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
		seedStartedParent(t, pool, startedParent)
		child := bootRecord(filedChild, "todo", phase.Admitted)
		child.Tree, child.Parent, child.LastDispatchSeq = startedParent, new("CAPTURE-62"), 1
		seedTickIssue(t, pool, *child)
		run := seedDaemonSettlementWait(t, pool, startedParent, "parent-wait", "parent-session")
		assertDaemonSettlementWait(t, pool, run, "parent-wait", "")

		result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "child-moved-under-parent", intake.DispatchIssue{
			Key: filedChild, Parent: startedParent, Seq: 2, Type: "issue.updated", Status: "todo",
			Title: filedChild, Rank: "B", ResolvedRepo: "acme/widgets", Blockers: []string{"CAPTURE-63"},
		}, w.handlers...)
		if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
			t.Fatalf("apply the child fact: result %+v, error %v", result, err)
		}
		if parent := copied(t, pool, filedChild).parent; parent != startedParent {
			t.Fatalf("the child fact copied parent %q, want %s", parent, startedParent)
		}
		assertDaemonSettlementParentHeld(t, pool, startedParent, filedChild)
		assertDaemonSettlementWait(t, pool, run, "parent-wait", "run ended")
	})

	t.Run("root of another project", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedStartedParent(t, pool, startedParent)
		const foreignRoot, member = "OTHER-70", "CAPTURE-71"
		root := bootRecord(foreignRoot, "in_progress", phase.Admitted)
		root.Project = "OTHER"
		seedTickIssue(t, pool, *root)
		child := bootRecord(member, "in_progress", phase.Implementing)
		child.Tree, child.Parent = foreignRoot, new(string(foreignRoot))
		seedTickIssue(t, pool, *child)
		foreign := seedDaemonSettlementWait(t, pool, member, "foreign-root-wait", "foreign-root-session")
		local := seedDaemonSettlementWait(t, pool, startedParent, "local-root-wait", "local-root-session")
		assertDaemonSettlementWait(t, pool, foreign, "foreign-root-wait", "")
		assertDaemonSettlementWait(t, pool, local, "local-root-wait", "")

		engine := workflow.New(ProjectRecords("CAPTURE"), workflow.Config{
			Project: "CAPTURE", Steps: config.DesignGateRootIssues.Steps(),
		}, quietLogger(), workflowtest.Core)
		applyFact(t, pool, "test", "foreign-root-waits", intake.ControllerTick{}, workflow.WaitReconciler{Engine: engine})
		assertDaemonSettlementWait(t, pool, foreign, "foreign-root-wait", "tree closed or lingers")
		assertDaemonSettlementWait(t, pool, local, "local-root-wait", "")
	})
}

func seedDaemonSettlementWait(t *testing.T, pool *store.Pool, issue, id, session string) record.Run {
	t.Helper()
	at := catchUpClock().Add(-time.Second)
	var run record.Run
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var found bool
		var err error
		run, found, err = records.LatestRun(ctx, tx, issue, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 2})
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen || run.Role != claim.RoleImplementer {
			t.Fatalf("seed %s: expected an open implementer run, got %+v", issue, run)
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select $1, 'capture', tree, key, 'implementer', generation, $2, $3, 'ready', 0, 0, 0, 0
			from issues where key = $4`, string(run.Claim), session, "/sessions/"+session+".jsonl", issue); err != nil {
			return err
		}
		return records.PutRunWait(ctx, tx, run.Ref, run.Claim, record.RunWait{
			ID: id, WaitingOn: "the remote check", Session: session, DeclaredAt: at,
			WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry,
		})
	})
	return run
}

func assertDaemonSettlementWait(t *testing.T, pool *store.Pool, run record.Run, id, cause string) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		read, found, err := records.Run(ctx, tx, run.Ref)
		if err != nil {
			return err
		}
		if !found || read.Wait == nil || read.Wait.ID != id {
			t.Fatalf("run of %s lost its wait %s: found=%t, wait=%+v", run.Ref.Issue(), id, found, read.Wait)
		}
		if open := read.Wait.EndedAt == nil; open != (cause == "") || read.Wait.EndCause != cause {
			t.Fatalf("wait %s: open=%t, cause=%q; want open=%t, cause=%q", id, open, read.Wait.EndCause, cause == "", cause)
		}
		if read.Wait.EndedAt != nil && read.Wait.EndedAt.Before(read.Wait.DeclaredAt) {
			t.Fatalf("wait %s ended at %s before it was declared at %s", id, read.Wait.EndedAt, read.Wait.DeclaredAt)
		}
		return nil
	})
}

func assertDaemonSettlementParentHeld(t *testing.T, pool *store.Pool, parent, child string) {
	t.Helper()
	read := recordOf(t, pool, record.NewStore(), parent)
	if read.Phase != phase.AwaitingChildren || read.ChildrenWait == nil || !slices.Equal(read.ChildrenWait.Children, []string{child}) {
		t.Fatalf("%s stands at %s with wait %+v, want awaiting_children for %s", parent, read.Phase, read.ChildrenWait, child)
	}
}
