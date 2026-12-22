package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The teardown of the release of a pod no claim owns (outbox.releaseIssue): the answer it acts on,
// and a teardown whose step fails after the runtime took the pod, which runs again and finishes.
// The rig is idle_pod_rig_test.go's.

// The teardown acts on the answer the runtime took under its pod lock, not on the one this row
// read before it. The two differ: the release's rows run on the issue's lifecycle lane, and a
// re-admission can move the issue's run on in between. A teardown that took the first answer and
// ignored the second would record a release of a pod that still stands.
func TestATeardownTheRuntimeFindsUnauthorizedCancelsTheRelease(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.stoppedImplementer(t, false)
	rig.w.releaseUnownedPods(ctx)
	// Under the pod lock, before the store is asked: a re-admission moved the issue's run on,
	// which is a close's business and not a release's.
	rig.rt.beforeAuthorize = func() {
		if _, err := rig.pool.Exec(ctx, `update issues set generation = 2 where key = $1`, rig.issue.Key); err != nil {
			t.Errorf("move the issue's generation on: %v", err)
		}
	}

	rig.drain(t)

	if refused := rig.rt.refusals(); refused != 1 {
		t.Fatalf("authorizations refused under the pod lock = %d, want the one the teardown asked for", refused)
	}
	if _, suspended := rig.rt.reads(); suspended != 0 {
		t.Fatalf("Sandbox teardowns = %d, want none: the store refused the pod", suspended)
	}
	records := rig.records(t)
	if len(records.Releases) != 0 {
		t.Fatalf("releases recorded = %+v, want none: the pod still stands", records.Releases)
	}
	if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldUnauthorized.String() {
		t.Fatalf("holds = %+v, want the one %s", records.Holds, workflow.IdleHoldUnauthorized)
	}
	if rig.marked(t) {
		t.Fatal("the cancelled release left its mark behind")
	}
	if got := rig.storedClaim(t, rig.token); got.State != supervise.StateFailed || got.Budgets.LaunchFailures != stoppedImplementerFailures {
		t.Fatalf("the claim = %s after %d launch failures, want it as the failure left it: the release changes no claim",
			got.State, got.Budgets.LaunchFailures)
	}
}

// If a root leaves the workflow under the teardown's pod lock, the unowned release cancels.
// It must not start a claim or overtake the close that takes the Sandbox and its role Secrets. The
// leave is a person's icebox: a backlog stops the root and keeps it in the workflow, and its stop
// suspends the pod on its own row (R36 of dispatch://INFRA-3570/spec).
func TestACancelOfAnIssueThatLeftTheWorkflowLetsItsCloseDeleteTheSandbox(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.stoppedImplementer(t, false)
	engine := workflow.New(rig.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	rig.runner.handlers = []intake.Handler{engine}
	spawns, resumes := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume"))
	if got := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) }); !slices.Equal(got, []string{"issue_bundle", "issue_release"}) {
		t.Fatalf("queued rows = %v, want only the unowned release's check and teardown", got)
	}

	var parked sync.Once
	rig.rt.beforeAuthorize = func() {
		parked.Do(func() {
			result, err := intake.ApplyFact(ctx, rig.pool, "dispatch", "park", intake.DispatchIssue{
				Key: rig.issue.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "icebox", Title: rig.issue.Title, Rank: rig.issue.Rank}, engine)
			if err != nil || result.Refusal != nil {
				t.Errorf("park the root: result %+v, error %v", result, err)
			}
		})
	}
	rig.drain(t)

	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue", "SuspendIssue"}) {
		t.Fatalf("teardowns asked = %v, want the refused release followed by the close", asked)
	}
	if _, deleted := rig.rt.reads(); deleted != 1 || rig.rt.refusals() != 1 {
		t.Fatalf("teardowns deleted %d pods and were refused %d times, want one of each", deleted, rig.rt.refusals())
	}
	if rig.marked(t) || len(rig.records(t).Releases) != 0 {
		t.Fatal("the cancelled release left its mark or recorded a release")
	}
	var left int
	if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1
		and kind in ('supervise', 'issue_suspend', 'issue_release')`, rig.issue.Key).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 || len(rig.rt.CallsOf("Spawn")) != spawns || len(rig.rt.CallsOf("Resume")) != resumes {
		t.Fatalf("the cancelled release and close left %d lifecycle rows or asked the runtime to launch; want neither", left)
	}
}

// clearRefusedOnce is the daemon's tree store with the teardown's last step refused once: the
// first ClearIssueRelease answers an error, as a store that lost its connection would, and every
// later one runs.
type clearRefusedOnce struct {
	outboxTrees
	refused *bool
}

func (t clearRefusedOnce) ClearIssueRelease(ctx context.Context, project, issue string) error {
	if !*t.refused {
		*t.refused = true
		return errors.New("the pool is gone")
	}
	return t.outboxTrees.ClearIssueRelease(ctx, project, issue)
}

// A release's teardown is one-way once the runtime has taken the pod (the reviewer's second
// read-ahead of dispatch://INFRA-3589, D1). The teardown's record names the release's mark before
// any step that can fail. Here the teardown's last step fails, so its row runs again. That
// attempt finishes the release whatever happened meanwhile: it asks the runtime nothing, cancels
// nothing, and records no second release. An attempt that read the mark again would cancel a
// release whose pod was gone where the pod was given work or the issue's run moved on in between.
// An attempt with nothing new would take the pod a second time and record a second release.
func TestATeardownThatFailsAfterItsPodIsGoneFinishesOnItsNextAttempt(t *testing.T) {
	t.Parallel()
	cases := append(slices.Clone(teardownInterleavings), struct {
		name    string
		between func(t *testing.T, rig *idleRig)
	}{name: "nothing changed", between: func(*testing.T, *idleRig) {}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			rig.stoppedImplementer(t, false)
			refused := false
			rig.runner.trees = clearRefusedOnce{outboxTrees: rig.st, refused: &refused}
			teardown := rig.heldTeardown(t)
			if err := rig.runner.execute(ctx, teardown); err == nil || !refused {
				t.Fatalf("the teardown's first attempt = %v, want the refused last step's error", err)
			}
			if _, taken := rig.rt.reads(); taken != 1 || !rig.marked(t) {
				t.Fatalf("after the first attempt the runtime took %d pods and the mark stands = %t; want the pod taken once and the mark left for the next attempt",
					taken, rig.marked(t))
			}
			tc.between(t, rig)

			if err := rig.runner.execute(ctx, teardown); err != nil {
				t.Fatalf("the teardown's next attempt: %v", err)
			}
			records := rig.records(t)
			if _, taken := rig.rt.reads(); rig.marked(t) || len(records.Releases) != 1 || taken != 1 {
				t.Fatalf("after the next attempt the mark stands = %t, the releases = %+v and the runtime took %d pods; want the release finished once: no mark, one release and one pod taken",
					rig.marked(t), records.Releases, taken)
			}
		})
	}
}

// The runtime's read under the pod's launch turn is the teardown's point of no return: the runtime
// takes the pod on it. So that read commits the release where it acts (store's
// CommitIssueRelease), before the runtime's later steps. Here a later step of the runtime fails
// after the pod is gone, which leaves no record of the release, and the row runs again after the
// pod was given work or the issue's run moved on. That attempt finishes the release: it asks the
// runtime again, records the release once, and cancels nothing. An attempt that read the mark
// again would cancel a release whose pod was gone.
func TestATeardownWhoseRuntimeFailsAfterItTookThePodFinishesOnItsNextAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range teardownInterleavings {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			rig.stoppedImplementer(t, false)
			rig.rt.failsAfterAuthorize = 1
			teardown := rig.heldTeardown(t)
			if err := rig.runner.execute(ctx, teardown); err == nil {
				t.Fatal("the teardown's first attempt succeeded, want the runtime's error after it took the pod")
			}
			if records := rig.records(t); len(records.Releases) != 0 || !rig.marked(t) {
				t.Fatalf("after the first attempt the releases = %+v and the mark stands = %t; want no record and the mark left", records.Releases, rig.marked(t))
			}
			tc.between(t, rig)

			if err := rig.runner.execute(ctx, teardown); err != nil {
				t.Fatalf("the teardown's next attempt: %v", err)
			}
			records := rig.records(t)
			asked := rig.rt.teardownsAsked()
			if rig.marked(t) || len(records.Releases) != 1 || !slices.Equal(asked, []string{"ReleaseIssue", "ReleaseIssue"}) {
				t.Fatalf("after the next attempt the mark stands = %t, the releases = %+v and the runtime was asked %v; want the release finished: no mark, one release, and the runtime asked again",
					rig.marked(t), records.Releases, asked)
			}
		})
	}
}

// The record of a release (store.Store.RecordPodRelease) is the teardown's first step once the
// runtime has answered, and it can fail too: the runtime has taken the pod, and no record names
// the mark yet (pod_releases.issue_release_id). A daemon that stops between the runtime's answer
// and the record leaves the store in the same state, and the daemon that replaces it runs the row
// again. Here the record fails once, and the row runs again after the pod was given work or the
// issue's run moved on: in the same daemon, and in a daemon restarted from the store alone
// (idleRig.restarted). The runtime's read committed the release (store's CommitIssueRelease), so
// that attempt finishes it: it asks the runtime again, records the release once, and cancels
// nothing. An attempt that read the mark again would cancel a release whose pod was gone.
func TestATeardownWhoseRecordFailsOnceFinishesOnItsNextAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range teardownInterleavings {
		for _, restart := range []bool{false, true} {
			name := tc.name
			if restart {
				name += ", and the daemon restarted"
			}
			t.Run(name, func(t *testing.T) {
				rig := newIdleRig(t)
				ctx := context.Background()
				rig.stoppedImplementer(t, false)
				teardown := rig.heldTeardown(t)
				refusePodReleaseRecordOnce(t, rig.pool)
				if err := rig.runner.execute(ctx, teardown); err == nil {
					t.Fatal("the teardown's first attempt succeeded, want the error of its record")
				}
				if _, taken := rig.rt.reads(); taken != 1 || len(rig.records(t).Releases) != 0 || !rig.marked(t) {
					t.Fatalf("after the first attempt the runtime took %d pods, the releases = %+v and the mark stands = %t; want the pod taken once, no record and the mark left",
						taken, rig.records(t).Releases, rig.marked(t))
				}
				tc.between(t, rig)
				runner := rig.runner
				if restart {
					runner = rig.restarted(t)
				}

				if err := runner.execute(ctx, teardown); err != nil {
					t.Fatalf("the teardown's next attempt: %v", err)
				}
				records := rig.records(t)
				asked := rig.rt.teardownsAsked()
				if rig.marked(t) || len(records.Releases) != 1 || len(records.Holds) != 0 ||
					!slices.Equal(asked, []string{"ReleaseIssue", "ReleaseIssue"}) {
					t.Fatalf("after the next attempt the mark stands = %t, the releases = %+v, the holds = %+v and the runtime was asked %v; want the release finished: no mark, one release, no cancel's hold, and the runtime asked again",
						rig.marked(t), records.Releases, records.Holds, asked)
				}
			})
		}
	}
}

// teardownInterleavings are what can come between two attempts of a release's teardown, each of
// which cancels a release that no read of the runtime has committed: a start of another role
// queued, which gives the pod work, and a re-admission that moves the issue's run on.
var teardownInterleavings = []struct {
	name string
	// between is what happens between the two attempts of the teardown.
	between func(t *testing.T, rig *idleRig)
}{
	{name: "a start of another role was queued", between: func(t *testing.T, rig *idleRig) {
		rig.startQueuedAt(t, rig.outboxID(t)+100, claim.RoleTester)
	}},
	{name: "the issue's run moved on", between: func(t *testing.T, rig *idleRig) {
		if _, err := rig.pool.Exec(context.Background(), `update issues set generation = 2 where key = $1`, rig.issue.Key); err != nil {
			t.Fatalf("move the issue's generation on: %v", err)
		}
	}},
}

// heldTeardown runs the release of the rig's pod, which no claim may own, up to its teardown and
// answers the teardown's row. The row is held back an hour, so the drain leaves it, and the test
// runs each of its attempts itself.
func (r *idleRig) heldTeardown(t *testing.T) record.OutboxRow {
	t.Helper()
	ctx := context.Background()
	r.w.releaseUnownedPods(ctx)
	holdTeardownBack(t, r)
	r.drain(t)
	if !r.marked(t) {
		t.Fatal("the release left no mark after its check; want its teardown to come")
	}
	var teardown record.OutboxRow
	if err := r.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'issue_release'`,
		r.issue.Key).Scan(&teardown.ID, &teardown.Kind, &teardown.Issue, &teardown.Payload); err != nil {
		t.Fatalf("read the teardown row: %v", err)
	}
	return teardown
}

// refusePodReleaseRecordOnce makes the database refuse the next record of a release: a trigger
// on pod_releases raises an error at the first insert, so the record's transaction
// (store.Store.RecordPodRelease) rolls back. The trigger counts on a sequence, which no rollback
// takes back, so every later insert goes through.
func refusePodReleaseRecordOnce(t *testing.T, pool *store.Pool) {
	t.Helper()
	for _, statement := range []string{
		`create sequence refused_pod_release_records`,
		`create function refuse_pod_release_record_once() returns trigger language plpgsql as $$
		begin
			if nextval('refused_pod_release_records') = 1 then
				raise exception 'the record of the release could not be written';
			end if;
			return new;
		end $$`,
		`create trigger refuse_pod_release_record_once before insert on pod_releases
			for each row execute function refuse_pod_release_record_once()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse the next record of a release: %v", err)
		}
	}
}

// implementerStarts is how many starts of the implementer the outbox holds.
func (r *idleRig) implementerStarts(t *testing.T) int {
	t.Helper()
	var starts int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'implementer'`, r.issue.Key).Scan(&starts); err != nil {
		t.Fatalf("count the implementer's starts: %v", err)
	}
	return starts
}

// restarted is the rig's daemon after a restart: a supervisor that restores every claim the store
// holds, as the boot does (supervisor.restore), on the same store and runtime, and an outbox
// runner over it that holds nothing of what the daemon before it did.
func (r *idleRig) restarted(t *testing.T) *outbox {
	t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = r.rt, r.st, api.DaemonAPIVersion()
	sup.store = r.st
	claims, err := snapshotClaims(ctx, r.st, "legion")
	if err != nil {
		t.Fatalf("read the claims the restarted daemon restores: %v", err)
	}
	if _, err := sup.restore(ctx, claims); err != nil {
		t.Fatalf("restore the claims: %v", err)
	}
	return &outbox{
		pool: r.pool, records: r.issues, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: r.st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(time.Minute) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
	}
}

// idleRigReadPodGone is the start of the line a teardown logs when it cancels a release because
// the runtime no longer holds the pod the release was marked over, which its check read
// (outbox.releaseIssue's authorize).
const idleRigReadPodGone = "outbox: the pod the release was marked over is no longer the issue's pod"

// teardownRow is the issue's teardown row as the outbox holds it: the pod it takes or nothing
// (record.IssueRelease.PodUID), its attempts, and whether it is queued at all, since a row that
// finished is gone.
func (r *idleRig) teardownRow(t *testing.T) (pod string, attempts int, queued bool) {
	t.Helper()
	err := r.pool.QueryRow(context.Background(), `select coalesce(payload->>'podUid', ''), attempts from outbox
		where issue = $1 and kind = 'issue_release'`, r.issue.Key).Scan(&pod, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false
	}
	if err != nil {
		t.Fatalf("read the teardown row: %v", err)
	}
	return pod, attempts, true
}

// A teardown whose runtime read committed the release, and whose runtime failed after it took the
// pod, runs again once the runtime no longer holds the pod the launcher's read found clean
// (record.IssueRelease.PodUID): the runtime took it, so it holds no Sandbox of the issue and
// answers no pod for it. The retry reads the mark as committed (store.ReleaseDecision.Committed),
// and the pod check under the pod lock does not cancel it: the retry asks the runtime again, which
// finds no Sandbox, and the retry records the release, since the mark notes that the first attempt
// came to the runtime's first write (store.TeardownReached), and clears the mark. A teardown that
// committed the release before that check turned the retry's answer into a cancel the store
// refuses, since a committed release cannot be cancelled (store.CancelIssueRelease): every retry
// failed the same way, and the release never ended.
func TestACommittedTeardownRetriedAfterItTookItsReadPodFinishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, _ := noRoleRig(t, false)
	var logs syncBuffer
	rig.runner.log = jsonLogger(&logs)
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: idleRigUnpushed.Head})
	rig.rt.mu.Lock()
	rig.rt.failsAfterAuthorize = 1
	rig.rt.mu.Unlock()
	rig.w.releaseUnownedPods(ctx)
	// The launcher's check runs first, alone: the teardown waits, and the test runs its attempts.
	holdTeardownBack(t, rig)
	rig.drain(t)
	if pod, _, queued := rig.teardownRow(t); !queued || pod != "pod-a" || launcherReads(rig) != 1 {
		t.Fatalf("the teardown row takes pod %q (queued %t) after %d launcher reads, want a queued teardown of pod-a after one clean read",
			pod, queued, launcherReads(rig))
	}

	// The first attempt: the runtime's read commits the release, and the runtime takes pod-a and
	// fails after its first write.
	teardownDueAgain(t, rig, false)
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the teardown's first attempt: %v", err)
	}
	var committed bool
	var note string
	if err := rig.pool.QueryRow(ctx, `select committed, teardown from issue_releases where issue = $1`,
		rig.issue.Key).Scan(&committed, &note); err != nil {
		t.Fatalf("read the release's mark after the first attempt: %v", err)
	}
	if _, taken := rig.rt.reads(); taken != 1 || !committed || store.ReleaseTeardown(note) != store.TeardownReached ||
		len(rig.records(t).Releases) != 0 {
		t.Fatalf("after the first attempt the runtime took %d pods, the mark is committed = %t and notes %q, and the releases = %+v; want pod-a taken once, the mark committed and noting %q, and no record",
			taken, committed, note, rig.records(t).Releases, store.TeardownReached)
	}
	// The runtime took pod-a: it holds no Sandbox of the issue now, and answers no pod for it.
	rig.rt.mu.Lock()
	rig.rt.sandboxGone = true
	rig.rt.mu.Unlock()
	rig.rt.ScriptIssuePod(rig.issue.Key, "")

	teardownDueAgain(t, rig, false)
	before := len(logs.String())
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the teardown's retry: %v", err)
	}
	logged := logs.String()[before:]
	failed := loggedMessages(t, logged, "outbox row failed")
	if _, attempts, queued := rig.teardownRow(t); queued || len(failed) != 0 {
		t.Fatalf("after the retry the teardown row is queued = %t after %d attempts, and the retry failed %v; want the committed release finished",
			queued, attempts, failed)
	}
	retriedTeardownRecorded(t, rig, 1)
	if lines := loggedMessages(t, logged, idleRigReadPodGone); len(lines) != 0 {
		t.Fatalf("the retry logged %v, want no cancel of a committed release", lines)
	}
	if holds := rig.records(t).Holds; len(holds) != 0 {
		t.Fatalf("holds = %+v, want none: no cancel ran", holds)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue", "ReleaseIssue"}) || rig.rt.refusals() != 0 {
		t.Fatalf("the runtime was asked %v and refused %d times, want the release's teardown asked twice and never refused", asked, rig.rt.refusals())
	}
	if lines := loggedMessages(t, logged, idleRigUnownedTeardown); len(lines) != 1 {
		t.Fatalf("the retry logged %d lines %q, want one: its record is the release's", len(lines), idleRigUnownedTeardown)
	}
}

// A committed release holds every start of its issue until its teardown finishes, a start queued
// before the teardown row included (record's outboxInOrder). The release of a pod no claim owns
// commits while a worker start queued before its rows waits for the issue's admission slot: such a
// start holds no pod (store's idleWaitingRow), so neither the release's boundary nor its teardown
// is cancelled for it. Here the runtime fails once after it authorized the teardown
// (failsAfterAuthorize), so the release is committed and its teardown backs off, and then the
// issue's slot comes, which makes the start due. The outbox run while the teardown waits for its
// retry leaves the start queued and resumes the role in no pod. The retry finishes the release and
// clears its mark, and the start then runs once, after it: the role is resumed once, in the pod
// that comes back. Under the id rule alone the start, older than the teardown row, ran in that
// outbox run, and resumed the role in the pod the retry then took.
func TestACommittedTeardownHoldsAnOlderStartUntilItFinishes(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	// The daemon's suspension of the implementer leaves the pod no live claim, and holds no pod.
	if err := rig.machine.Handle(ctx, supervise.RequestEnd{Claim: rig.token, Reason: "the test stops the implementer"}); err != nil {
		t.Fatalf("suspend the implementer: %v", err)
	}
	rig.machine.Wait()
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes' where token = $1`,
		string(rig.token)); err != nil {
		t.Fatalf("backdate the suspension: %v", err)
	}
	rig.rt.failsAfterAuthorize = 1
	// The implementer's start as a re-admission writes it for an issue that holds no slot: it
	// waits for the slot, and it keeps the phase's task the claim holds (outbox_suspended_start_test.go).
	owed := record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleImplementer,
		Generation: rig.issue.Generation, Phase: rig.issue.Phase, Task: "Continue. Reason: the tree came back.",
		ResumeTask: true, NeedsSlot: true}
	enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, owed, time.Now().UTC()))
	resumes := len(rig.rt.CallsOf("Resume"))
	suspended := func(c supervise.Claim) bool {
		return c.State == supervise.StateQueued
	}

	// The release marks over the start and checks the workspace through the pod's launcher.
	teardown := rig.heldTeardown(t)
	if starts := rig.implementerStarts(t); starts != 1 {
		t.Fatalf("the implementer's queued starts after the release's check = %d, want the one waiting for its slot", starts)
	}

	// The teardown's first attempt, run by its lane: the runtime's read commits the release, and the
	// runtime takes the pod and fails after it, so the row backs off.
	teardownDueAgain(t, rig, false)
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the teardown's first attempt: %v", err)
	}
	var committed bool
	var attempts int
	var nextAt time.Time
	if err := rig.pool.QueryRow(ctx, `select r.committed, o.attempts, o.next_at from outbox o
		join issue_releases r on r.issue = o.issue and r.last_row = o.id where o.id = $1`, teardown.ID).Scan(&committed, &attempts, &nextAt); err != nil {
		t.Fatalf("read the teardown row and its mark after the first attempt: %v", err)
	}
	if _, taken := rig.rt.reads(); taken != 1 || !committed || attempts != 1 || !nextAt.After(rig.runner.now()) {
		t.Fatalf("after the first attempt the runtime took %d pods, the mark is committed = %t, and the teardown has %d attempts, due at %s; want the pod taken once, the mark committed and the row backing off past %s",
			taken, committed, attempts, nextAt, rig.runner.now())
	}

	// The issue's slot comes while the teardown backs off: the start is due, and older than the
	// teardown row.
	holdSlot(t, rig.pool, rig.issue.Key)
	rig.drain(t)
	if got := rig.machine.Claim(); !suspended(got) || len(rig.rt.CallsOf("Resume")) != resumes || rig.implementerStarts(t) != 1 {
		t.Fatalf("while the committed teardown waits for its retry the claim = %s after %d resumes, with %d starts queued; want it suspended, resumed in no pod, and its start queued: the retry takes the pod",
			got.State, len(rig.rt.CallsOf("Resume"))-resumes, rig.implementerStarts(t))
	}

	// The retry asks the runtime again; at that ask, no start of the role has resumed it.
	var resumedAtRetry atomic.Int32
	resumedAtRetry.Store(-1)
	rig.rt.mu.Lock()
	rig.rt.beforeAuthorize = func() { resumedAtRetry.Store(int32(len(rig.rt.CallsOf("Resume")))) }
	rig.rt.mu.Unlock()
	teardownDueAgain(t, rig, false)
	rig.drain(t)
	records := rig.records(t)
	if _, _, queued := rig.teardownRow(t); queued || rig.marked(t) || len(records.Releases) != 1 ||
		!slices.Equal(rig.rt.teardownsAsked(), []string{"ReleaseIssue", "ReleaseIssue"}) {
		t.Fatalf("after the retry the teardown row is queued = %t, the mark stands = %t, the releases = %+v and the runtime was asked %v; want the release finished once, with the runtime asked again",
			queued, rig.marked(t), records.Releases, rig.rt.teardownsAsked())
	}
	if at := resumedAtRetry.Load(); at != int32(resumes) {
		t.Fatalf("resumes when the teardown's retry asked the runtime = %d, want %d: the start resumed nothing before the release", at, resumes)
	}
	if got := rig.machine.Claim(); suspended(got) || len(rig.rt.CallsOf("Resume")) != resumes+1 || rig.implementerStarts(t) != 0 {
		t.Fatalf("after the release the claim = %s after %d resumes, with %d starts queued; want it resumed once, by its one start, and the start finished",
			got.State, len(rig.rt.CallsOf("Resume"))-resumes, rig.implementerStarts(t))
	}
}
