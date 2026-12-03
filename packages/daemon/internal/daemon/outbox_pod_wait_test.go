package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// podRolesRuntime is the fake runtime with an issue pod built before some roles of the
// deployment: lacks names each such role with the uid of the pod (runtime.IssuePodRoles).
type podRolesRuntime struct {
	*fake.Runtime
	lacks map[claim.Role]string
}

func (r podRolesRuntime) PodLacksRole(_ string, role claim.Role) (string, bool) {
	pod, lacks := r.lacks[role]
	return pod, lacks
}

// podWaitRunner is the outbox over a real PostgreSQL with the issue LEGION-208 stored, the
// supervisor reading the claims of that store and its runtime answering that its pod lacks the
// roles of lacks.
func podWaitRunner(t *testing.T, lacks map[claim.Role]string) (*outbox, *supervisor, *fake.Runtime, record.Issue) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, lacks: lacks}
	sup.store = outboxTreeStore(t, pool, issue.Key)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
	}
	return runner, sup, rt, issue
}

// A start of a role that the issue's pod was built before waits on its row and makes no claim:
// the launch, not the pod's round or its release, would otherwise decide the pod, and a launch
// into it would replace it with the issue's disk. Where the pod holds the role, the
// same row creates the claim and spawns it.
func TestAStartOfARoleThePodLacksWaitsAndMakesNoClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
	}{
		{"the pod lacks the role", map[claim.Role]string{"checker": "pod-1"}},
		{"the pod holds the role", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, sup, rt, issue := podWaitRunner(t, tc.lacks)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
			row.ID = 93
			token, err := claim.NewToken("legion", issue.Key, "checker")
			if err != nil {
				t.Fatal(err)
			}

			err = runner.execute(context.Background(), row)
			_, found := sup.Machine(token)
			if tc.lacks == nil {
				if err != nil || !found {
					t.Fatalf("the start = %v (claim made %t), want it to create the checker's claim", err, found)
				}
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the checker's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })
				return
			}
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Errorf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate", err)
			}
			// The text the Added changelog line promises operators, written out rather than built
			// from the constant that writes it.
			const begins = "the start waits for its issue's pod: "
			text := fmt.Sprint(err)
			if !strings.HasPrefix(text, begins) {
				t.Errorf("the start's text = %q, want it to begin %q", text, begins)
			}
			for _, name := range []string{"checker", "LEGION-208", "pod-1"} {
				if !strings.Contains(text, name) {
					t.Errorf("the start's text = %q, want it to name %s", text, name)
				}
			}
			if found {
				t.Errorf("the start made the checker's claim, want none while it waits")
			}
			if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns)+len(resumes) > 0 {
				t.Errorf("the runtime was asked %d spawns and %d resumes, want none", len(spawns), len(resumes))
			}
		})
	}
}

// outboxPodWaitHeld are the reasons of the pod-wait-held controller notices the runner's pool
// holds for issue.
func outboxPodWaitHeld(t *testing.T, runner *outbox, issue string) []string {
	t.Helper()
	rows, err := runner.pool.Query(context.Background(), `select coalesce(payload->>'reason', '') from outbox
		where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		issue, string(record.OutboxKindControllerNotice), string(record.PodWaitHeldNotice))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// retriedAfter is row as the outbox's retry leaves it after a try at at that ended in err
// (record.Store.RetryOutbox): err's text as its last error, and its wait for the issue's pod
// (AwaitsPodSince) dated from the first try of that wait, which a try that ends another way
// clears. A row read for its next try carries both.
func retriedAfter(row record.OutboxRow, err error, at time.Time) record.OutboxRow {
	row.LastError = err.Error()
	switch {
	case !errors.Is(err, runtime.ErrAwaitsPodUpdate):
		row.AwaitsPodSince = nil
	case row.AwaitsPodSince == nil:
		row.AwaitsPodSince = &at
	}
	return row
}

// Under a deployment with no idle release (idle_minutes: 0), the idle release of a pod no claim
// holds (releaseUnownedPod) never ends a wait for a pod built before a role, and where no claim
// records a process in that pod no update round opens over it either: nothing ends the wait until
// an operator acts, so the controller is told, once for each wait that finds no process in the pod.
// Where a claim records a process there, the round the wait opens asks each role to push and
// replaces the pod once its read of the workspace is clean (TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns),
// and the controller is told nothing; where the idle release is on, it ends the wait.
// The mark that the wait was told is the text of the row's last error, read only while the row's
// own wait stands (its awaits_pod_since). A start of another role written over a told row carries
// that text and no wait (record.Store.EnqueueStart), so its own wait is told again, here through
// the outbox's whole run of each row: the lane's claim, the fence, the settle and its retry. The
// control is the fence reading the mark from the text alone, which tells the second start's wait
// to nobody.
func TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, idleReleases bool, lacks map[claim.Role]string) (*outbox, func(state supervise.ClaimState, recorded bool), record.Issue) {
		t.Helper()
		runner, sup, _, issue := podWaitRunner(t, lacks)
		runner.idleReleases = idleReleases
		implementerIs := func(state supervise.ClaimState, recorded bool) {
			t.Helper()
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: state}
			if state == supervise.StateSuspended {
				c.SuspendedBy = supervise.SuspendedByOperator
			}
			if recorded {
				c.Locator = podUpdateLocator(implementer, issue.Key, "pod-1")
			}
			if err := sup.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		return runner, implementerIs, issue
	}
	// tries runs the checker's start, held in memory, as the lane runs it (execute), and leaves it
	// as the retry does (retriedAfter).
	tries := func(t *testing.T, runner *outbox, issue record.Issue) func() error {
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
		row.ID = 94
		return func() error {
			err := runner.execute(ctx, row)
			if err != nil {
				row = retriedAfter(row, err, time.Now().UTC())
			}
			return err
		}
	}
	checkerLacked := map[claim.Role]string{"checker": "pod-1"}

	t.Run("no claim records a process", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, checkerLacked)
		implementerIs(supervise.StateSuspended, false)
		try := tries(t, runner, issue)
		first := try()
		notices := outboxPodWaitHeld(t, runner, "LEGION-208")
		if len(notices) != 1 {
			t.Fatalf("the first try queued %d pod-wait-held notices, want one", len(notices))
		}
		for _, want := range []string{"checker", "LEGION-208", "pod-1", "idle_minutes: 0", "can hold work that a role did not push"} {
			if !strings.Contains(notices[0], want) {
				t.Errorf("the notice's reason %q does not name %q", notices[0], want)
			}
		}
		for _, never := range []string{"remove", "delete"} {
			if strings.Contains(notices[0], never) {
				t.Errorf("the notice's reason %q says %q: it tells nobody to delete the pod", notices[0], never)
			}
		}
		if first == nil || !strings.HasPrefix(first.Error(), startWaitToldPrefix) {
			t.Errorf("the first try = %v, want a wait that begins %q", first, startWaitToldPrefix)
		}
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the row's second try the outbox holds %d pod-wait-held notices, want the first alone", len(notices))
		}
	})

	t.Run("a claim records a process in the pod", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, checkerLacked)
		implementerIs(supervise.StateIdle, true)
		try := tries(t, runner, issue)
		for _, attempt := range []string{"first", "second"} {
			err := try()
			if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 0 {
				t.Errorf("the %s try queued %d pod-wait-held notices, want none: the round replaces that pod after each role pushed", attempt, len(notices))
			}
			if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
				t.Errorf("the %s try = %v, want a wait that begins %q and not %q", attempt, err, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
			}
		}
		// The claim's process ended before a round opened over the pod.
		implementerIs(supervise.StateSuspended, false)
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the process ended the outbox holds %d pod-wait-held notices, want one", len(notices))
		}
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the try after it the outbox holds %d pod-wait-held notices, want the one", len(notices))
		}
	})

	t.Run("the idle release is on", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, true, checkerLacked)
		implementerIs(supervise.StateSuspended, false)
		try := tries(t, runner, issue)
		_ = try()
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 0 {
			t.Errorf("the tries queued %d pod-wait-held notices, want none: the idle release of a pod no claim holds ends that wait", len(notices))
		}
	})

	t.Run("a start of another role written over the told row", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, map[claim.Role]string{"checker": "pod-1", "critic": "pod-1"})
		implementerIs(supervise.StateSuspended, false)
		clock := time.Now().UTC()
		runner.now = func() time.Time { return clock }
		// run queues the start of role over the issue's owed start, as the workflow writes a phase
		// worker's start (record.Store.EnqueueStart), and runs that row once it is due.
		run := func(t *testing.T, role claim.Role, enqueue bool) string {
			t.Helper()
			var id int64
			var lastError string
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if enqueue {
					start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Phase: issue.Phase,
						Task: "Run the " + string(role) + ".", Generation: issue.Generation}, clock)
					if err := runner.records.EnqueueStart(ctx, tx, start); err != nil {
						return err
					}
				}
				return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id)
			}); err != nil {
				t.Fatalf("queue the start of the %s: %v", role, err)
			}
			clock = clock.Add(time.Hour)
			if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: issue.Key}); err != nil {
				t.Fatalf("run the start of the %s: %v", role, err)
			}
			if err := runner.pool.QueryRow(ctx, `select coalesce(last_error, '') from outbox where id = $1`, id).Scan(&lastError); err != nil {
				t.Fatalf("read the start of the %s after its try: %v", role, err)
			}
			return lastError
		}
		if lastError := run(t, "critic", true); !strings.HasPrefix(lastError, startWaitToldPrefix) {
			t.Fatalf("the critic's start after its try has the last error %q, want the told wait: this test proves nothing", lastError)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 || !strings.HasPrefix(notices[0], "critic of ") {
			t.Fatalf("the critic's try queued the pod-wait-held notices %q, want one of the critic", notices)
		}
		_ = run(t, "checker", true)
		notices := outboxPodWaitHeld(t, runner, issue.Key)
		if len(notices) != 2 || !strings.HasPrefix(notices[1], "checker of ") {
			t.Fatalf("after the checker's start took the critic's told row the outbox holds the pod-wait-held notices %q, want a second, of the checker: its row carried the critic's text and no wait", notices)
		}
		_ = run(t, "checker", false)
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 2 {
			t.Errorf("after the checker's second try the outbox holds the pod-wait-held notices %q, want the two", notices)
		}
	})
}

// A round open over the issue's pod where no claim records that pod, no process in it and no
// launch that waits on it (the case podlessRound handles: the walk ends the round, replaces the
// pod by issue, or tells of the late round or of the pause's hold), makes the pod the walk's
// (walkOwnsPod). So the fence of a start of the checker, a role the pod was built without, tells
// the controller nothing of its wait under a deployment with no idle release, over two tries, and
// marks no notice on the row, where with no round open it tells that the start waits until an
// operator acts (TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce). The control is the
// walk's ownership without the open round, which told the wait as one nothing but an operator
// ends while the walk's round decided the pod.
func TestAStartsFenceTellsNothingWhileARoundIsOpenOverAPodNoClaimRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Now().UTC()
	if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
		UpdateRound: supervise.PodRound("pod-1"), UpdateReasons: "roles implementer, without checker", UpdateOpenedAt: &opened}); err != nil {
		t.Fatal(err)
	}
	claims, err := sup.Claims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, byIssue := sup.podUpdateGroups(claims)
	if pod, split := groupPod(byIssue[issue.Key]); openPodRound(byIssue[issue.Key]) != supervise.PodRound("pod-1") || pod != "" || split {
		t.Fatalf("the issue's claims read round %q and pod %q (split %t), want the round open over pod-1 and no pod a claim records",
			openPodRound(byIssue[issue.Key]), pod, split)
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
	row.ID = 96
	for _, attempt := range []string{"first", "second"} {
		err := runner.execute(ctx, row)
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the %s try queued the pod-wait-held notices %q, want none: the round open over the pod is the walk's to end or to tell of", attempt, notices)
		}
		if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
			t.Fatalf("the %s try = %v, want a wait that begins %q and not %q", attempt, err, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
		}
		row = retriedAfter(row, err, time.Now().UTC())
	}
}

// A start of the checker that waits on the pod while a decline of that pod stands, where no claim
// of the issue records a pod (a process in it, or a launch that waits on it), is told to the
// controller once by its own fence: no round can open, and the idle release holds the pod for the
// decline. The notice names the checker, the pod, what the read found, what ends the wait and how
// to start a role in the pod, and offers no update round on request, which the request refuses
// where no claim records the pod (requestPodUpdate); the row's next try tells nobody. Where a
// claim records a process in the pod, the walk owns the pod (walkOwnsPod), decides the round and
// tells what holds it back (TestADeclineHoldsBackOnlyTheRoundOfAWaitThatBeganBeforeItsRead), so
// the fence tells nobody, whenever the decline was read. The controls are the fence as it stood,
// which told only a wait under no idle release with no process in the pod, and the notice as it
// stood, which offered the refused request.
func TestAStartThatWaitsBehindAStandingDeclineIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	queued := time.Now().UTC().Add(-time.Hour)
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
	for _, tc := range []struct {
		name         string
		idleReleases bool
		recorded     bool
		declinedAt   time.Time
		told         bool
	}{
		{name: "a keep read after the start was queued, the idle release on", idleReleases: true, recorded: true,
			declinedAt: queued.Add(time.Minute)},
		{name: "a keep read after the start was queued, the idle release off", recorded: true,
			declinedAt: queued.Add(time.Minute)},
		{name: "a keep read before the start was queued", idleReleases: true, recorded: true,
			declinedAt: queued.Add(-time.Minute)},
		{name: "a keep of a pod no claim records a process in, the idle release on", idleReleases: true,
			declinedAt: queued.Add(-time.Minute), told: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
			runner.idleReleases = tc.idleReleases
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}
			if tc.recorded {
				c.Locator = podUpdateLocator(implementer, issue.Key, "pod-1")
			} else {
				c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
			}
			if err := sup.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, declineOf(claim.RoleImplementer, "pod-1", tc.declinedAt, work, nil)); err != nil {
				t.Fatal(err)
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, queued)
			row.ID, row.CreatedAt = 95, queued
			try := func() error {
				err := runner.execute(ctx, row)
				if err != nil {
					row = retriedAfter(row, err, time.Now().UTC())
				}
				return err
			}
			first := try()
			notices := outboxPodWaitHeld(t, runner, issue.Key)
			if !tc.told {
				if len(notices) != 0 {
					t.Errorf("the try queued the pod-wait-held notices %q, want none: a claim records a process in the pod, so the walk decides its round and tells what holds it", notices)
				}
				if first == nil || strings.HasPrefix(first.Error(), startWaitToldPrefix) {
					t.Errorf("the try = %v, want a wait that does not begin %q", first, startWaitToldPrefix)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("the first try queued %d pod-wait-held notices (%q), want one", len(notices), notices)
			}
			var role string
			if err := runner.pool.QueryRow(ctx, `select coalesce(payload->>'role', '') from outbox where issue = $1 and kind = $2`,
				issue.Key, string(record.OutboxKindControllerNotice)).Scan(&role); err != nil || role != "checker" {
				t.Errorf("the controller notice is of the role %q (%v), want the checker", role, err)
			}
			for _, want := range []string{"checker", issue.Key, "pod-1", "work that no branch or tag on origin holds", "starts or runs a turn",
				"opens no update round", "legion claims resume"} {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice %q does not name %q", notices[0], want)
				}
			}
			if strings.Contains(notices[0], "ask for an update round") {
				t.Errorf("the notice %q offers an update round on request, which the request refuses where no claim records the pod", notices[0])
			}
			if first == nil || !strings.HasPrefix(first.Error(), startWaitToldPrefix) {
				t.Errorf("the first try = %v, want a wait that begins %q", first, startWaitToldPrefix)
			}
			_ = try()
			if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 {
				t.Errorf("after the row's second try the outbox holds %d pod-wait-held notices, want the first alone", len(notices))
			}
		})
	}
}

// A start whose try ends in a wait for its pod is recorded as waiting by its own row, through the
// outbox's whole run of it: the lane's claim, the start's fence, the settle and its retry
// (retryAt, which hands record.Store.RetryOutbox the moment of a wait for the pod). The state then
// names the checker as waiting (record.Store.StartsWaitingForPod), and the row holds the moment
// the try ended. A later try that ends in another error clears the wait: here the issue's record
// has moved to another tree while the start backed off, so the start's tree check refuses it
// with a plain error before its fence runs. The control is retryAt handing no moment for any
// cause, which leaves the first try recording no wait.
func TestAStartsRetryRecordsItsWaitForThePodAndAnotherErrorClearsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	runner.now = func() time.Time { return clock }
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.",
		Generation: issue.Generation}, clock)
	var id int64
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := runner.records.Enqueue(ctx, tx, start); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id)
	}); err != nil {
		t.Fatalf("queue the checker's start: %v", err)
	}
	// read is what the state and the row say of the start after a run.
	read := func(t *testing.T) (map[string][]claim.Role, *time.Time, string) {
		t.Helper()
		var waiting map[string][]claim.Role
		var since *time.Time
		var lastError string
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if waiting, err = runner.records.StartsWaitingForPod(ctx, tx, "LEGION"); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select awaits_pod_since, last_error from outbox where id = $1`, id).Scan(&since, &lastError)
		}); err != nil {
			t.Fatalf("read the checker's start: %v", err)
		}
		return waiting, since, lastError
	}

	if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
		t.Fatalf("run the checker's start: %v", err)
	}
	waiting, since, lastError := read(t)
	if !slices.Equal(waiting[issue.Key], []claim.Role{"checker"}) {
		t.Fatalf("the starts of %s that wait for their pod after the first try = %v, want [checker]", issue.Key, waiting[issue.Key])
	}
	if since == nil || !since.Equal(clock) {
		t.Fatalf("the row's wait for its pod is from %v, want the moment its try ended, %s", since, clock)
	}
	if !strings.HasPrefix(lastError, pods.StartWaitsForPodPrefix) {
		t.Fatalf("the row's last error = %q, want the wait's text", lastError)
	}

	moved := issue
	moved.Tree = "LEGION-200"
	putOutboxIssue(t, runner.pool, runner.records, moved)
	clock = clock.Add(time.Hour)
	if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
		t.Fatalf("run the checker's start again: %v", err)
	}
	waiting, since, lastError = read(t)
	if !strings.Contains(lastError, "does not match issue LEGION-208 tree LEGION-200") {
		t.Fatalf("the row's last error after its second try = %q, want the start's tree check: this test proves nothing", lastError)
	}
	if len(waiting[issue.Key]) != 0 || since != nil {
		t.Fatalf("after a try that ended in another error the starts of %s that wait for their pod = %v and the row's wait is from %v, want none",
			issue.Key, waiting[issue.Key], since)
	}
}
