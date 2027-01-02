package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type podFacts struct {
	lacks      map[claim.Role]string
	made       sandbox.PodContract
	slotsDrift func(issue, podUID string) (runtime.DriftReasons, error)
}

func (f podFacts) over(rt *fake.Runtime) runtime.Runtime {
	if f.lacks == nil && f.made.Pod == "" && f.slotsDrift == nil {
		return rt
	}
	return podRolesRuntime{Runtime: rt, podFacts: f}
}

type podRolesRuntime struct {
	*fake.Runtime
	podFacts
}

func (r podRolesRuntime) PodSlotsDrift(_ context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	if r.slotsDrift == nil {
		return nil, nil
	}
	return r.slotsDrift(issue, podUID)
}

func (r podRolesRuntime) PodLacks(_ string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	var pod string
	lack := runtime.PodLacks(func(name claim.Role) bool {
		uid, lacks := r.lacks[name]
		if lacks {
			pod = uid
		}
		return lacks
	}, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return pod, lack
}

func (r podRolesRuntime) PodLacksReviewCommits(_ string, role claim.Role) (string, runtime.DriftReason, bool) {
	if r.made.Pod == "" {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := sandboxContracts().ReviewRolesGap(r.made, role)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return r.made.Pod, reason, true
}

// PodLacksSHA256ReviewHeads reads a pod made below the sha256-review-heads entry, or recording no
// maker, as one whose role-init cannot prepare a review of a 64-digit head.
func (r podRolesRuntime) PodLacksSHA256ReviewHeads(string) (string, runtime.DriftReason, bool) {
	made, err := strconv.Atoi(r.made.Recorded)
	if r.made.Pod == "" || r.made.Present && err == nil && made >= api.DaemonAPISHA256ReviewHeads() {
		return "", runtime.DriftReason{}, false
	}
	return r.made.Pod, runtime.DriftReason{Kind: runtime.DriftRoles, Text: sha256ReviewHeadsFakeReason(r.made.Pod)}, true
}

func sha256ReviewHeadsFakeReason(pod string) string {
	return "pod " + pod + " cannot prepare a review of a 64-digit head"
}

func belowReviewCommits(pod string) sandbox.PodContract {
	return sandbox.PodContract{Pod: pod, Recorded: strconv.Itoa(api.DaemonAPIReviewRoles() - 1), Present: true}
}

func atReviewCommits(pod string) sandbox.PodContract {
	return sandbox.PodContract{Pod: pod, Recorded: strconv.Itoa(api.DaemonAPIReviewRoles()), Present: true}
}

func podWaitRunner(t *testing.T, lacks map[claim.Role]string) (*outbox, *supervisor, *fake.Runtime, record.Issue) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, podFacts: podFacts{lacks: lacks}}
	st := outboxTreeStore(t, pool, issue.Key)
	sup.store = st
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup, rt, issue
}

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
	read := func(t *testing.T) (map[string][]record.WaitingStart, *time.Time, string) {
		t.Helper()
		var waiting map[string][]record.WaitingStart
		var since *time.Time
		var lastError string
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if waiting, err = runner.records.StartsWaitingForPodSince(ctx, tx, "LEGION"); err != nil {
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
	if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != "checker" {
		t.Fatalf("the starts of %s that wait for their pod after the first try = %v, want the checker's start", issue.Key, waiting[issue.Key])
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

func TestAKeyedStartOfARoleOfThePlanJudgesThePodByItsSlotAlone(t *testing.T) {
	t.Parallel()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		names string
	}{
		{"the pod holds the slot", map[claim.Role]string{"prober": "pod-1"}, ""},
		{"the pod lacks the slot", map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"}, "without implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, sup, rt, issue := podWaitRunner(t, tc.lacks)
			seedKeyedPlanRole(t, runner, issue)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: issue.Generation}, time.Now())
			row.ID = 96

			err := runner.execute(context.Background(), row)
			_, found := sup.Machine(implementer)
			if tc.names == "" {
				if err != nil || !found {
					t.Fatalf("the start = %v (claim made %t), want it to create the claim %s", err, found, implementer)
				}
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the prober's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })
				return
			}
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.Contains(err.Error(), tc.names) || strings.Contains(err.Error(), "prober, the role of its step") {
				t.Errorf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate naming %q and not the prober", err, tc.names)
			}
			if found {
				t.Errorf("the start made the claim %s, want none while it waits", implementer)
			}
		})
	}
}

func seedKeyedPlanRole(t *testing.T, runner *outbox, issue record.Issue) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build and probe the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: stepplan.TypeImplementation, AgentKey: "a", Agent: "implementer"},
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 2, Role: "prober", Type: stepplan.TypeTesting, AgentKey: "a", Agent: "implementer"},
		}
		if err := runner.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return runner.records.PutPlanRoles(ctx, tx, issue.Key, issue.Generation, 1, []record.PlanRole{{Issue: issue.Key, Generation: issue.Generation, Role: "prober",
			PlanVersion: 1, Type: stepplan.TypeTesting, Prompt: "# Prober\n\nProbe the change."}})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
}

func queuedControllerNoticeKinds(t *testing.T, runner *outbox, issue string) []string {
	t.Helper()
	return queuedNoticeKinds(t, runner, issue, record.OutboxKindControllerNotice)
}

func queuedNoticeKinds(t *testing.T, runner *outbox, issue string, kind record.OutboxKind) []string {
	t.Helper()
	rows, err := runner.pool.Query(context.Background(), `select payload->>'kind' from outbox
		where issue = $1 and kind = $2 order by id`, issue, string(kind))
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

func TestAStartWaitsForAnUnownedPodWithoutNotifyingTheController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
	row.ID = 94
	for range 2 {
		err := runner.execute(ctx, row)
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("run start: %v, want the pod update wait", err)
		}
		row = retriedAfter(row, err, time.Now().UTC())
	}
	if notices := queuedControllerNoticeKinds(t, runner, issue.Key); len(notices) != 0 {
		t.Errorf("the tries queued controller notices %q, want none", notices)
	}
}

func TestAStartsFenceTellsNothingWhileARoundIsOpenOverAPodNoClaimRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Now().UTC()
	if _, err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued,
		UpdateRound: supervise.PodRound("pod-1"), UpdateReasons: "roles implementer, without checker", UpdateOpenedAt: &opened}); err != nil {
		t.Fatal(err)
	}
	claims, err := sup.EveryClaimOfProject(ctx)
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
		if notices := queuedControllerNoticeKinds(t, runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the %s try queued controller notices %q, want none", attempt, notices)
		}
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) {
			t.Fatalf("the %s try = %v, want a pod update wait that begins %q", attempt, err, pods.StartWaitsForPodPrefix)
		}
		row = retriedAfter(row, err, time.Now().UTC())
	}
}

func unreadablePlanRoles(t *testing.T, pool *store.Pool) func() {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `alter table plan_roles rename to plan_roles_away`); err != nil {
		t.Fatalf("rename the plan's roles away: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `alter table plan_roles_away rename to plan_roles`); err != nil {
			t.Fatalf("rename the plan's roles back: %v", err)
		}
	}
}

func TestAStartWhosePlanCannotBeReadKeepsItsWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", "LEGION-208", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	queued := time.Now().UTC().Add(-time.Hour)

	t.Run("another start's wait, which the fence reads no plan for", func(t *testing.T) {
		t.Parallel()
		runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
		if _, err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Locator: podUpdateLocator(implementer, issue.Key, "pod-1")}); err != nil {
			t.Fatal(err)
		}
		probe := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: reviewer, Task: "Probe it.", Generation: issue.Generation}, queued)
		if _, err := runner.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since, created_at)
			values ($1, $2, $3, 1, now() + interval '1 day', $4, $5, $5)`, string(probe.Kind), probe.Issue, probe.Payload,
			pods.StartWaitsForPodPrefix+"prober of "+issue.Key+": the pod pod-1 was built without reviewer, the slot of the claim's agent; its update round or its release replaces it", queued); err != nil {
			t.Fatalf("store the waiting start of prober: %v", err)
		}
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, queued)
		row.ID, row.CreatedAt = 97, queued
		try := func() error {
			err := runner.execute(ctx, row)
			if err != nil {
				row.LastError = err.Error()
			}
			return err
		}
		restore := unreadablePlanRoles(t, runner.pool)
		first := try()
		if !errors.Is(first, wait.ErrWaiting) || !strings.HasPrefix(first.Error(), pods.StartWaitsForPodPrefix) {
			t.Fatalf("the try with an unavailable plan = %v, want a wait that begins %q", first, pods.StartWaitsForPodPrefix)
		}
		if notices := queuedControllerNoticeKinds(t, runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the try that cannot read the plan queued controller notices %q, want none", notices)
		}

		restore()
		next := try()
		if !errors.Is(next, wait.ErrWaiting) || !strings.HasPrefix(next.Error(), pods.StartWaitsForPodPrefix) {
			t.Errorf("once the plan reads, the try = %v, want a wait that begins %q", next, pods.StartWaitsForPodPrefix)
		}
		if notices := queuedControllerNoticeKinds(t, runner, issue.Key); len(notices) != 0 {
			t.Errorf("once the plan reads, the outbox holds controller notices %q, want none", notices)
		}
	})

	t.Run("the start's own read", func(t *testing.T) {
		t.Parallel()
		runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"})
		waits := pods.StartWaitsForPodPrefix + "prober of " + issue.Key + ": the pod pod-1 was built without implementer, the slot of the claim's agent; its update round or its release replaces it"
		since := queued.Truncate(time.Second)
		start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: issue.Generation}, queued)
		var id int64
		if err := runner.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since, created_at)
			values ($1, $2, $3, 1, $4, $5, $4, $4) returning id`, string(start.Kind), start.Issue, start.Payload, since, waits).Scan(&id); err != nil {
			t.Fatalf("store the waiting start of prober: %v", err)
		}
		restore := unreadablePlanRoles(t, runner.pool)
		defer restore()
		if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
			t.Fatalf("run the start of prober: %v", err)
		}
		var kept *time.Time
		var lastError string
		if err := runner.pool.QueryRow(ctx, `select awaits_pod_since, last_error from outbox where id = $1`, id).Scan(&kept, &lastError); err != nil {
			t.Fatalf("read the start of prober after its try: %v", err)
		}
		if kept == nil || !kept.Equal(since) || lastError != waits {
			t.Errorf("after the try that cannot read the plan the row waits for its pod since %v with the last error %q, want the wait it held, since %s with %q",
				kept, lastError, since, waits)
		}
		row := start
		row.ID, row.LastError = id, waits
		if err := runner.execute(ctx, row); err == nil || errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "read whether its plan defines the role prober") {
			t.Errorf("the try of a start that does not wait yet, its last error the text of a wait = %v, want the read's error, which is no wait", err)
		}
	})
}

func TestAStartKeepsItsWaitWhileTheLimitThatHoldsItsRoundIsLoggedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const role, pod = claim.Role("checker"), "pod-1"
	runner, sup, rt, issue := podWaitRunner(t, map[claim.Role]string{role: pod})
	logs := &syncBuffer{}
	s := &supervision{runtime: sup.deps.Runtime, log: slog.New(slog.NewJSONHandler(logs, nil))}
	now := time.Now().UTC()
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Task: "Check it.", Generation: issue.Generation}, now)
	token := mustClaimToken(t, issue.Key, role)
	tryStart := func(at time.Time) {
		t.Helper()
		err := runner.execute(ctx, row)
		if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) {
			t.Fatalf("start returned %v, want a wait for the existing pod", err)
		}
		row = retriedAfter(row, err, at)
		if _, found, err := sup.store.ReadClaim(ctx, token); err != nil || found {
			t.Fatalf("the waiting start left a claim: found=%t, err=%v", found, err)
		}
	}
	tryStart(now)
	waiting := []record.WaitingStart{{Role: role, Slot: claim.Agent(role), Since: *row.AwaitsPodSince}}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	held := func(at time.Time) {
		s.logLimitHeldWait(issue.Key, pod, nil, waiting, podPlanRoles{}, nil, limitPodUpdateOpenRounds, 1, at)
=======
	tell := func(at time.Time) {
		s.tellLimitHeldWait(ctx, issue.Key, pod, nil, waiting, podPlanRoles{}, nil, limitPodUpdateOpenRounds, 1, at)
	}
	if _, err := runner.pool.Exec(ctx, `
		create sequence pod_wait_notice_attempt;
		create function refuse_first_pod_wait_notice() returns trigger language plpgsql as $$
		begin
			if nextval('pod_wait_notice_attempt') = 1 then
				raise exception 'fixture refuses the first pod wait notice';
			end if;
			return new;
		end $$;
		create trigger refuse_first_pod_wait_notice before insert on outbox for each row
			when (new.kind = '`+string(record.OutboxKindNotice)+`' and new.payload->>'kind' = '`+string(record.PodWaitHeldNotice)+`')
			execute function refuse_first_pod_wait_notice();
	`); err != nil {
		t.Fatal(err)
	}
	attempts := func(want int64) {
		t.Helper()
		var got int64
		var called bool
		if err := runner.pool.QueryRow(ctx, `select last_value, is_called from pod_wait_notice_attempt`).Scan(&got, &called); err != nil || !called || got != want {
			t.Fatalf("pod-wait notice attempts = %d, called=%t, err=%v; want %d actual insert attempts", got, called, err, want)
		}
	}
	tell(now)
	attempts(1)
	if notices := queuedNoticeKinds(t, runner, issue.Key, record.OutboxKindNotice); len(notices) != 0 {
		t.Fatalf("refused insert left architect notices %q, want none", notices)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	held(now)
	tryStart(now.Add(time.Second))
	if row.AwaitsPodSince == nil || !row.AwaitsPodSince.Equal(now) {
		t.Fatalf("retry moved the beginning of the wait to %v, want %v", row.AwaitsPodSince, now)
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	held(now.Add(time.Second))
	held(now.Add(2 * time.Second))
	lines := loggedMessages(t, logs.String(), limitHeldWaitLine)
	if len(lines) != 1 {
		t.Fatalf("the sweeps logged the held wait %d times (%+v), want once", len(lines), lines)
	}
	line := lines[0]
	if line["issue"] != issue.Key || line["round"] != supervise.PodRound(pod) || line["limit"] != string(limitPodUpdateOpenRounds) || line["limitValue"] != float64(1) {
		t.Errorf("the line is %+v, want it to name %s, the round over %s and %s (1)", line, issue.Key, pod, limitPodUpdateOpenRounds)
	}
	assertNoticeFacts(t, fmt.Sprint(line["waits"]), string(role), issue.Key, pod)
	if notices := queuedControllerNoticeKinds(t, runner, issue.Key); len(notices) != 0 {
		t.Fatalf("the sweeps queued controller notices %q, want none", notices)
=======
	tell(now.Add(time.Second))
	tell(now.Add(2 * time.Second))
	attempts(2)
	if notices := queuedNoticeKinds(t, runner, issue.Key, record.OutboxKindNotice); len(notices) != 1 || notices[0] != string(record.PodWaitHeldNotice) {
		t.Fatalf("the sweeps queued architect notices %q, want exactly one pod wait notice", notices)
	}
	var gotRole, reason string
	if err := runner.pool.QueryRow(ctx, `select payload->>'role', payload->>'reason' from outbox
		where issue = $1 and kind = $2`, issue.Key, string(record.OutboxKindNotice)).Scan(&gotRole, &reason); err != nil || gotRole != string(role) {
		t.Fatalf("the held notice is for %q, err=%v, want %s", gotRole, err, role)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns)+len(resumes) != 0 {
		t.Fatalf("the start tried to run in a pod that lacks its role: spawns=%+v resumes=%+v", spawns, resumes)
	}
}
