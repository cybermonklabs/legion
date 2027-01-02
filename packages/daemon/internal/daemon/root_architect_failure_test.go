package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// rootFailureLimit is the launch failure limit of the scenario: one refused launch reaches it.
const rootFailureLimit = 1

// rootFailureBound bounds each wait of the scenario. Every step it waits for follows from one decision the
// daemon makes in its own process, so a step that has not happened in this time has not been decided.
const rootFailureBound = 30 * time.Second

// launchFailureHour is supervise's launchFailureWindow: a claim whose launches failed the limit within it is
// launched again once the oldest of those failures is this old.
const launchFailureHour = time.Hour

// rootConflictSession is the session name the root architect records, and which the boot finds held for no claim.
const rootConflictSession = "ses_root_conflict"

// persistingHours is how many times a root architect whose system prompt is too large at every launch is held in
// the persisting scenario; the rig passes the hold once between them. Each start after such a failure is a failed
// launch of the hour once it launches, and with the limit of rootFailureLimit the start after it is held until that
// launch is an hour old.
const persistingHours = 2

// rootFailure names how the root architect's claim fails.
type rootFailure string

// rootEnd names how the scenario ends after the root architect's claim fails.
type rootEnd string

const (
	// endsWithNextArchitect is exactly one next architect, which reads the failure.
	endsWithNextArchitect rootEnd = ""
	// endsTaskStopped is no next architect: the root's task was stopped, and the claim stays failed.
	endsTaskStopped rootEnd = "no next architect, the task stopped"
	// endsPastTheLimit is every launch refused: each start after a failure fills the hour's launch failure limit once
	// it launches, and INFRA-3570 holds the next start until the hour has passed, so the architect gets three launches
	// while the rig passes one hour: the first, the start right after its failure, and the start after the hour.
	endsPastTheLimit rootEnd = "every launch refused, the end of a launch refused past the limit"
)

const (
	// failsPastTheLimit is a launch the cluster refuses, charged to the launch failure limit.
	failsPastTheLimit rootFailure = "launches refused past the limit"
	// failsPromptTooLarge is a launch refused for a system prompt too large to carry, charged nothing:
	// the supervisor fails the claim at once (supervise promptRefused).
	failsPromptTooLarge rootFailure = "a system prompt too large to launch"
	// failsCredentialWait is a launch whose GitHub token is refused until an hour has passed: the supervisor
	// then fails the claim (supervise credentialWaitFails).
	failsCredentialWait rootFailure = "a GitHub token not minted within the hour"
	// failsSessionConflict is a session name the stored claim records and does not hold, which the boot finds:
	// the supervisor fails the claim (supervise failSessionConflict).
	failsSessionConflict rootFailure = "a session name it does not hold, found at the boot"
)

// A root architect whose claim fails for a cause that no failure budget counts gets exactly one next architect,
// that next architect reads the failure with its structured fields, and the controller gets no copy of the
// failure. This holds wherever the root stands: outside its acceptance, in its acceptance while the root has a
// hold, and in its acceptance with no hold, the one standing in which the daemon started a failed root architect
// again before. The causes are a system prompt too large to launch, a GitHub token not minted within the hour, a
// session name the claim does not hold, and a provider error that cannot clear. A launch refused past the limit
// is INFRA-3570's: its architect retry keeps the claim and launches it again once the hour of its failed launches
// has passed, outside the acceptance, in the acceptance with a hold, and in the acceptance with no hold. A root
// whose task was stopped gets no next architect wherever it stands. Each start after such a failure is a failed
// launch of the hour, so a failure that stays is held as a launch refused past the limit is: INFRA-3570 holds the
// architect until the hour of its failed launches has passed, and it gets one launch an hour.
// A root architect that owes a held refresh is held the same way.
func TestARootArchitectThatFailsGetsANextArchitectWithItsFaultAndTheControllerNoCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		phase       phase.Phase
		hold        *record.Hold
		how         rootFailure
		ends        rootEnd
		refreshHeld bool
	}{
		{name: "prompt too large, outside its acceptance, in implementing", phase: phase.Implementing, how: failsPromptTooLarge},
		{name: "prompt too large, in its acceptance while the root has an escalation hold", phase: phase.Held,
			hold: &record.Hold{From: phase.Accepting, Reason: record.HoldEscalated}, how: failsPromptTooLarge},
		{name: "token not minted, outside its acceptance, in implementing", phase: phase.Implementing, how: failsCredentialWait},
		{name: "session conflict at the boot, outside its acceptance, in implementing", phase: phase.Implementing, how: failsSessionConflict},
		{name: "launches refused past the limit, outside its acceptance, in implementing", phase: phase.Implementing, how: failsPastTheLimit},
		{name: "launches refused past the limit, in its acceptance while the root has an escalation hold", phase: phase.Held,
			hold: &record.Hold{From: phase.Accepting, Reason: record.HoldEscalated}, how: failsPastTheLimit},
		{name: "control: launches refused past the limit, in its acceptance with no hold", phase: phase.Accepting, how: failsPastTheLimit},
		{name: "prompt too large, control: in its acceptance with no hold", phase: phase.Accepting, how: failsPromptTooLarge},
		{name: "token not minted, control: in its acceptance with no hold", phase: phase.Accepting, how: failsCredentialWait},
		{name: "prompt too large, its task stopped in implementing: no next architect", phase: phase.Held,
			hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}, how: failsPromptTooLarge, ends: endsTaskStopped},
		{name: "prompt too large at every launch, in implementing: the launch limit holds it each hour", phase: phase.Implementing,
			how: failsPromptTooLarge, ends: endsPastTheLimit},
		{name: "prompt too large at every launch while it owes a held refresh, in implementing: the launch limit holds it each hour", phase: phase.Implementing,
			how: failsPromptTooLarge, ends: endsPastTheLimit, refreshHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failRootArchitect(t, tc.phase, tc.hold, tc.how, tc.ends, tc.refreshHeld)
		})
	}
	t.Run("provider error that cannot clear, outside its acceptance, in implementing", func(t *testing.T) {
		t.Parallel()
		failRootArchitectByProvider(t)
	})
}

// refusingArchitectRuntime refuses the first launches of one claim, as a cluster that cannot start its pane
// does, and counts every launch of that claim, refused or not. It launches every other claim as the fake does.
type refusingArchitectRuntime struct {
	*fake.Runtime
	architect claim.Token
	refusal   func() error
	now       func() time.Time

	mu        sync.Mutex
	refusals  int
	refused   int
	refusedAt time.Time
	launched  []runtime.SpawnSpec
}

func (r *refusingArchitectRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.launch(spec); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *refusingArchitectRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.launch(spec); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

func (r *refusingArchitectRuntime) launch(spec runtime.SpawnSpec) error {
	if spec.Claim != r.architect {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refused < r.refusals {
		r.refused++
		r.refusedAt = r.now()
		return r.refusal()
	}
	r.launched = append(r.launched, spec)
	return nil
}

// counts answers how many launches of the architect were refused and how many went through after them.
func (r *refusingArchitectRuntime) counts() (refused, launched int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused, len(r.launched)
}

// lastRefusal answers when, on the rig's clock, the runtime last refused the architect's launch.
func (r *refusingArchitectRuntime) lastRefusal() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refusedAt
}

func (r *refusingArchitectRuntime) launches() []runtime.SpawnSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runtime.SpawnSpec(nil), r.launched...)
}

func rootFailureDispatch(t *testing.T, project, key string) string {
	t.Helper()
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var answer any
		switch {
		case servedBootCall(t, w, r, project):
			return
		case r.Method == http.MethodGet && (r.URL.Path == "/api/v1/issues" || r.URL.Path == "/api/v2/issues"):
			answer = []any{}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants":
			answer = map[string]any{"grants": []any{}}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key+"/workflow":
			answer = map[string]any{"issue": key, "open": false}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key:
			answer = map[string]any{"key": key, "project": project, "title": "the root whose architect fails", "status": "in_progress",
				"rank": "U", "last_seq": 1, "resolved_repo": "acme/widgets", "claim": nil, "external_links": []any{}}
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+key+"/steps/") &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"+key+"/steps/"), "/"):
			// The daemon writes the root's step records to Dispatch, as it does for the stored claim of the session row.
			answer = map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"+key+"/steps/")}
		case servedRanOutQuestion(t, w, r):
			return
		default:
			t.Errorf("the rig's Dispatch board serves no %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			answer = map[string]string{"error": "not found"}
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("write the Dispatch answer to %s %s: %v", r.Method, r.URL.Path, err)
		}
	})
}

// keepControllerRows keeps each controller notice row the daemon queues, in a table of its own. A copy of the
// failure for the controller is such a row, which the outbox can finish before the test looks; the kept row shows
// a copy however soon it went.
func keepControllerRows(t *testing.T, raw *pgxpool.Pool) {
	t.Helper()
	if _, err := raw.Exec(context.Background(), `create table root_failure_controller_rows (issue text not null, payload jsonb not null);
		create function root_failure_keep_controller_row() returns trigger language plpgsql as $$
		begin insert into root_failure_controller_rows (issue, payload) values (new.issue, new.payload); return new; end $$;
		create trigger root_failure_keep_controller_row after insert on outbox for each row
		when (new.kind = '`+string(record.OutboxKindControllerNotice)+`') execute function root_failure_keep_controller_row()`); err != nil {
		t.Fatalf("keep the controller notice rows the daemon queues: %v", err)
	}
}

// keptControllerRows answers the payloads of the controller notice rows kept for issue that are a worker-died or
// name marker.
func keptControllerRows(t *testing.T, raw *pgxpool.Pool, issue, marker string) []string {
	t.Helper()
	rows, err := raw.Query(context.Background(), `select payload::text from root_failure_controller_rows where issue = $1
		and (payload->>'kind' = 'worker-died' or payload::text like '%' || $2 || '%')`, issue, marker)
	if err != nil {
		t.Fatalf("read the controller notice rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a controller notice row of %s: %v", issue, err)
		}
		kept = append(kept, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the controller notice rows of %s: %v", issue, err)
	}
	return kept
}

func failRootArchitect(t *testing.T, at phase.Phase, hold *record.Hold, how rootFailure, ends rootEnd, refreshHeld bool) {
	t.Helper()
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	var key string
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		key = project + "-1"
		return rootFailureDispatch(t, project, key)
	})
	cfg.EnvoyURL = server.URL
	cfg.LaunchFailureLimit = rootFailureLimit
	cfg.ControllerWakeInterval = time.Hour
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	architectTopic := notify.RoleTopicPrefix + string(architect)
	controllerTopic := notify.RoleTopicPrefix + string(claim.ControllerToken(project))
	clock := &hourClock{}
	rt := &refusingArchitectRuntime{Runtime: fake.NewRuntime(), architect: architect, refusals: rootFailureLimit, now: clock.Now}
	fault := "the pane of the architect of " + key + " did not start: root-fault-" + strings.ToLower(string(at))
	marker := "root-fault-"
	switch how {
	case failsPastTheLimit:
		rt.refusal = func() error { return errors.New(fault) }
	case failsPromptTooLarge:
		tooLarge := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 4 << 20, Frame: 4<<20 + 512}
		fault, marker = tooLarge.Error(), "system prompt is"
		rt.refusal = func() error { return tooLarge }
		if ends == endsPastTheLimit {
			rt.refusals = math.MaxInt
		}
	case failsCredentialWait:
		rt.refusals = 2
		rt.refusal = func() error { return &runtime.CredentialRefused{Err: errors.New(fault)} }
	case failsSessionConflict:
		rt.refusals = 0
		fault, marker = "session name not its own: session "+rootConflictSession, "session name not its own"
	}
	seed := func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: key, Project: cfg.Project, Title: "the root whose architect fails", Phase: at, Hold: hold, Generation: 1, Status: "in_progress", Rank: "U",
		}, at); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()}); err != nil {
			return err
		}
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityOperator); err != nil || !refreshHeld {
			return err
		}
		// The root's architect owes a held refresh: its notice waits in the outbox. The row is due a day from now, so
		// the outbox does not send it during the test, and the architect owes it throughout.
		since := time.Now().Add(-time.Minute)
		row, err := record.NewOutboxRow(key, record.Notice{Kind: record.RefreshHeldNotice, Role: claim.RoleArchitect, HeldSince: &since,
			Reason: "The architect on " + key + " runs plugin contract 23. Its refresh to contract 24 waits for the current turn to end."},
			time.Now().Add(24*time.Hour))
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}
	if how == failsSessionConflict {
		// The boot reads the stored claims and fails each one that records a session name it does not hold, so the
		// root, its architect's claim and the name held for no claim are stored before the daemon boots.
		ctx := context.Background()
		st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
		if err != nil {
			t.Fatal(err)
		}
		migrateTestStore(t, ctx, cfg.PostgresDSN, st)
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), testpg.ForProject(st.Pool()), seed); err != nil {
			t.Fatalf("seed the running root %s at %s with hold %+v: %v", key, at, hold, err)
		}
		stored := earlierBootClaim(project, architect, key, rootConflictSession, supervise.StateIdle, 1)
		stored.SessionFile = "/sessions/root-conflict.jsonl"
		if _, err := st.PutClaim(ctx, stored); err != nil {
			t.Fatalf("record %s: %v", architect, err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values ($1, 'session', $2, '')`,
			project, rootConflictSession); err != nil {
			t.Fatalf("hold %s for no claim: %v", rootConflictSession, err)
		}
		st.Close()
		// The workflow starts the failed architect again as soon as the boot fails it, so its workspace is there
		// before the boot: a launch that found none would fail to provision it and spend the launch budget.
		hostWorkspace(t, cfg.StateDir, "acme/widgets", key)
	}
	o := fakeRuntime(rt, &built{})
	o.clock = clock
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.outboxSweep = 100 * time.Millisecond
	var passes *owedPassTimer
	o.owedPasses = func(timer *owedPassTimer) { passes = timer }
	d := startDaemon(t, cfg, o)
	registerProjectControllerAs(t, cfg.PostgresDSN, project, "ses-controller")
	listener.holds(string(claim.ControllerToken(project)), "ses-controller")

	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	if how != failsSessionConflict {
		keepControllerRows(t, raw)
	}
	owedAndPaid := func() (owed, paid uint64) {
		passes.mu.Lock()
		defer passes.mu.Unlock()
		return passes.owed, passes.paid
	}
	_, paidBefore := owedAndPaid()
	settled(t, d, "answer every delivery rank read it asked for and pay every admission pass it owes", func(s api.State) bool {
		owed, paid := owedAndPaid()
		quiet := paid == paidBefore && owed <= paid && s.Admission.Rank != nil && s.Admission.Rank.Unread == nil
		paidBefore = paid
		return quiet
	})
	if how != failsSessionConflict {
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, seed); err != nil {
			t.Fatalf("seed the running root %s at %s with hold %+v: %v", key, at, hold, err)
		}
	}
	if how != failsSessionConflict {
		hostWorkspace(t, cfg.StateDir, "acme/widgets", key)
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: key, Issue: key, Role: claim.RoleArchitect}, true)
		if how != failsCredentialWait && (status != http.StatusInternalServerError || !strings.Contains(string(body), fault)) {
			t.Fatalf("premise: the start of %s's architect answered %d %s, want its launch refused with %q", key, status, body, fault)
		}
		if how == failsCredentialWait {
			// GitHub refusing the launch's token holds the launch and retries it each minute, charging nothing, until
			// an hour from the first refusal. The rig moves its clock past that hour and fires the retry.
			if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool { refused, _ := rt.counts(); return refused >= 1 }) {
				t.Fatalf("premise: the start of %s's architect answered %d %s and its launch was never refused", key, status, body)
			}
			retryAt := rt.lastRefusal().Add(time.Minute)
			clock.pass(launchFailureHour)
			if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
				clock.passTheHold(retryAt)
				refused, _ := rt.counts()
				return refused >= rt.refusals
			}) {
				refused, _ := rt.counts()
				t.Fatalf("premise: %d of %d launches of %s's architect were refused for its GitHub token, an hour after the first", refused, rt.refusals, key)
			}
		}
	}

	storedClaim := func() (state string, failedLaunches int) {
		if err := pool.QueryRow(context.Background(), "select state, cardinality(launch_failure_times) from claims where token = $1",
			string(architect)).Scan(&state, &failedLaunches); err != nil {
			return "unread: " + err.Error(), 0
		}
		return state, failedLaunches
	}
	storedState := func() string {
		state, _ := storedClaim()
		return state
	}
	diedNotices := func() int {
		told := 0
		for _, published := range listener.acceptedOn(architectTopic) {
			if published.Message == "worker-died on "+key {
				told++
			}
		}
		for _, payload := range outboxPayloads(t, pool, key, record.OutboxKindNotice) {
			if strings.Contains(payload, `"worker-died"`) {
				told++
			}
		}
		return told
	}
	// The daemon has decided the failure once it stores the claim failed, once the claim's failed launches of the
	// hour reach the limit while the daemon keeps it, or once it has a worker-died notice of the architect. A
	// restart of a failed claim keeps the times, and the notice outlives it.
	refusedFirst := rt.refusals
	if ends == endsPastTheLimit {
		refusedFirst = 1
	}
	if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
		refused, _ := rt.counts()
		state, failedLaunches := storedClaim()
		return refused >= refusedFirst && (state == string(supervise.StateFailed) || failedLaunches >= rootFailureLimit || diedNotices() > 0)
	}) {
		refused, launched := rt.counts()
		state, failedLaunches := storedClaim()
		t.Fatalf("premise: after %d refused and %d launched launches the claim %s is stored %s with %d failed launches of the hour and no worker-died notice; want its failure decided",
			refused, launched, architect, state, failedLaunches)
	}
	// The daemon holds the next launch of a claim whose launches failed the limit within the hour until the oldest
	// of them is an hour old, whichever part of the daemon queued that launch: the supervisor keeping the claim, or
	// a restart of the failed claim, which is itself a failed launch of the hour. The state hides such a hold
	// (api.PacedWakes), so at each look the rig passes the hold's end on its clock, which also fires a hold armed
	// after an earlier look. The hold ends an hour after the oldest of the failed launches that fill the limit, as
	// the claim stores them, or an hour after the last refused launch where the claim stores fewer. A counted start
	// records its failed launch before it launches, so its refusal comes later, and the hold's timer is due before an
	// hour after the refusal: the rig passes the stored end, not the later of the two. The workflow
	// stamps the start it queues with the daemon's clock, while the outbox sends a row once the database's clock
	// reaches it; where the rig's clock is ahead, the rig makes each supervise row of the root that is due on its
	// clock due on the database's too.
	holdEnd := func() time.Time {
		var times []time.Time
		if err := pool.QueryRow(context.Background(), "select launch_failure_times from claims where token = $1",
			string(architect)).Scan(&times); err != nil || len(times) < rootFailureLimit {
			return rt.lastRefusal().Add(launchFailureHour)
		}
		return times[len(times)-rootFailureLimit].Add(launchFailureHour)
	}
	makeStartsDue := func() {
		if _, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at > now() and next_at <= $3`,
			key, string(record.OutboxKindSupervise), clock.Now()); err != nil {
			t.Fatalf("make the supervise rows of %s due on the rig's clock due now: %v", key, err)
		}
	}
	// The controller gets no copy of the failure, however the scenario ends: the failure is the root architect's.
	noControllerCopy := func() {
		t.Helper()
		var copies []listenerPublish
		for _, published := range append(listener.acceptedOn(controllerTopic), listener.refusedOn(controllerTopic)...) {
			if published.Message == "worker-died on "+key || strings.Contains(published.Payload, fault) {
				copies = append(copies, published)
			}
		}
		var queued []string
		if how == failsSessionConflict {
			// The boot fails the claim before the rig can keep the rows the daemon queues, so here the rig reads the
			// outbox, which the boot's failure fills before the daemon serves.
			for _, payload := range outboxPayloads(t, pool, key, record.OutboxKindControllerNotice) {
				if strings.Contains(payload, `"worker-died"`) || strings.Contains(payload, marker) {
					queued = append(queued, payload)
				}
			}
		} else {
			queued = keptControllerRows(t, raw, key, marker)
		}
		if len(copies) != 0 || len(queued) != 0 {
			t.Errorf("the controller's topic took %+v and the daemon queued the controller notices %v of %s's failure, want no copy: the failure is its next architect's", copies, queued, key)
		}
	}
	switch ends {
	case endsTaskStopped:
		// For two seconds the rig keeps each start of the root due and passes the hour of the failed launch, so a
		// start of the architect, queued or held, would launch it.
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			makeStartsDue()
			clock.passTheHold(holdEnd())
		}
		if refused, launched := rt.counts(); launched != 0 || storedState() != string(supervise.StateFailed) {
			t.Errorf("%s's task was stopped and its architect failed (%s): after %d refused launches the architect was launched %d times "+
				"and its claim is stored %s, want no next architect and the claim failed; %s's outbox holds the supervise rows %v",
				key, how, refused, launched, storedState(), key, outboxPayloads(t, pool, key, record.OutboxKindSupervise))
		}
		noControllerCopy()
		return
	case endsPastTheLimit:
		// The rig keeps each start of the root due and leaves its clock alone, so a queued start does not wait and a
		// launch held for the failed launches of the hour stays held. Once the architect is held, the rig passes the
		// hold once, and the next start after the next refused launch is held again; it stays so for two seconds more.
		held := func() bool {
			state, failedLaunches := storedClaim()
			return state != string(supervise.StateFailed) && state != string(supervise.StateExhausted) && failedLaunches >= rootFailureLimit
		}
		for hour := 1; hour <= persistingHours; hour++ {
			if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
				makeStartsDue()
				// The start right after the first refused launch launches at once, so hold h follows launch h+1.
				refused, _ := rt.counts()
				return refused >= hour+1 && held()
			}) {
				refused, launched := rt.counts()
				state, failedLaunches := storedClaim()
				t.Fatalf("a system prompt too large at every launch: after %d refused and %d launched launches %s's architect's claim is stored %s "+
					"with %d failed launches of the hour, want it held after its launch %d: neither failed nor exhausted, with %d failed launches of the hour",
					refused, launched, key, state, failedLaunches, hour+1, rootFailureLimit)
			}
			if hour < persistingHours {
				clock.passTheHold(holdEnd())
			}
		}
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			makeStartsDue()
		}
		// The first launch, the start right after its failure, and the start after the hour the rig passes.
		if refused, launched := rt.counts(); refused != 3 || launched != 0 {
			t.Errorf("a system prompt too large at every launch: %s's architect was refused %d launches and launched %d times, "+
				"want exactly 3 launches, all refused: the first, the start after its failure, and the start after the hour the rig "+
				"passes; %s's outbox holds the supervise rows %v",
				key, refused, launched, key, outboxPayloads(t, pool, key, record.OutboxKindSupervise))
		}
		if state, failedLaunches := storedClaim(); !held() {
			t.Errorf("a system prompt too large at every launch: %s's architect's claim is stored %s with %d failed launches of the hour, "+
				"want it held as INFRA-3570 holds an architect whose launches were refused past the limit: neither failed nor exhausted, "+
				"with %d failed launches of the hour", key, state, failedLaunches, rootFailureLimit)
		}
		if refreshHeld {
			var owed bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where issue = $1 and kind = 'notice'
				and payload->>'kind' = 'refresh-held')`, key).Scan(&owed); err != nil || !owed {
				t.Errorf("premise: %s's outbox holds a held refresh of its architect %v (%v), want it owed to the end", key, owed, err)
			}
		}
		noControllerCopy()
		return
	}
	if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
		if _, launched := rt.counts(); launched >= 1 {
			return true
		}
		makeStartsDue()
		clock.passTheHold(holdEnd())
		return false
	}) {
		refused, _ := rt.counts()
		t.Errorf("no next architect: %d launch of %s's architect %s was refused (%s) with %q, and nothing launched an architect of %s again in %s, "+
			"with the rig's clock past the hour of the failed launches (%s); the claim is stored %s and %s's outbox holds the supervise rows %v",
			refused, key, architect, how, fault, key, rootFailureBound, holdEnd().Format(time.RFC3339Nano), storedState(), key,
			outboxPayloads(t, pool, key, record.OutboxKindSupervise))
	}

	faultTold := func() []listenerPublish {
		var told []listenerPublish
		for _, published := range listener.acceptedOn(architectTopic) {
			if published.Message == "worker-died on "+key {
				told = append(told, published)
			}
		}
		return told
	}
	// The outbox runs on the wall clock, which the rig's hour did not move: a notice that waited for the held
	// launch waits at most parkedWakeBound for its next try, so the rig makes each notice row of the root due now.
	testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
		if _, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2`,
			key, string(record.OutboxKindNotice)); err != nil {
			t.Fatalf("make the notice rows of %s due: %v", key, err)
		}
		return len(faultTold()) > 0
	})
	told := faultTold()
	if len(told) != 1 {
		t.Errorf("%s's architect topic took the worker-died notices %+v, want the failure once for the next architect; its outbox holds the notices %v",
			key, told, outboxPayloads(t, pool, key, record.OutboxKindNotice))
	}
	for _, published := range told {
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			t.Fatalf("decode the notice %q told to %s's architect: %v", published.Payload, key, err)
		}
		if how != failsPastTheLimit {
			if notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.Failure == nil ||
				!strings.Contains(notice.Failure.Detail+" "+notice.Failure.StartFailure, fault) {
				t.Errorf("%s's next architect read %+v with failure %+v, want the architect's worker-died whose failure names %q", key, notice, notice.Failure, fault)
			}
			continue
		}
		if notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.Failure == nil ||
			notice.Failure.Cause != "launch_refused" || notice.Failure.StartFailure != fault ||
			notice.Failure.LaunchFailures != (record.FailureBudget{Count: rootFailureLimit, Limit: rootFailureLimit}) {
			t.Errorf("%s's next architect read %+v with failure %+v, want the architect's worker-died with cause %s, start failure %q and %d of %d launches failed",
				key, notice, notice.Failure, "launch_refused", fault, rootFailureLimit, rootFailureLimit)
		}
	}

	// Exactly one next architect: for two seconds the rig keeps each start of the root due and passes the hold of
	// the failed launches again, so a second start, queued or held, would launch the architect a second time.
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		makeStartsDue()
		clock.passTheHold(holdEnd())
	}
	if refused, launched := rt.counts(); launched != 1 {
		t.Errorf("after %d refused launches %s's architect was launched %d times, want exactly one next architect: %+v", refused, key, launched, rt.launches())
	}
	noControllerCopy()
}

// failRootArchitectByProvider fails a root architect in implementing for a provider error that cannot clear: the
// provider answers a turn the architect ran with HTTP 400. It runs the supervisor and the workflow on a real
// Postgres, as the fresh session tests do, and runs the outbox's rows by hand.
func failRootArchitectByProvider(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "the root whose architect fails", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatalf("seed the issue's admission slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store = openOutboxStore(t, pool)
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	trees := outboxTreeStore(t, pool, issue.Key)
	workspaceDir := t.TempDir()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		stateDir: t.TempDir(), tokens: outboxTokens{}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, now: time.Now,
		trees: trees,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: workspaceDir, Bookmark: "legion/" + issue.Key}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the root architect: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
	must := func(ev supervise.Event) {
		t.Helper()
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	must(supervise.RequestSpawn{Claim: architect})
	generation := machine.Claim().Generation
	must(supervise.StreamHello{Claim: architect, Generation: generation})
	must(supervise.RequestRegister{Claim: architect, Generation: generation, Session: oldSession, SessionFile: oldSessionFile})
	must(supervise.RequestReady{Claim: architect, Generation: generation, Session: oldSession})
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	launchesBefore := len(launchesOf(rt, architect))
	// The provider answers a turn the architect ran with HTTP 400, a provider error that cannot clear.
	must(supervise.RequestTurnOutcome{Claim: architect, Generation: machine.Claim().Generation, Sequence: 1, Refused: true,
		HTTPStatus: 400, Unprompted: true, Message: refusal400})
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	if got := machine.Claim(); got.State != supervise.StateFailed || got.FailureCause != "provider_error" || !strings.Contains(got.Failure, "cannot clear") {
		t.Fatalf("premise: the root architect is %s (%q, %q), want it failed by a provider error that cannot clear", got.State, got.FailureCause, got.Failure)
	}
	var died []record.Notice
	for _, payload := range outboxPayloads(t, pool, issue.Key, record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(payload), &notice); err != nil {
			t.Fatalf("decode the notice %q of %s: %v", payload, issue.Key, err)
		}
		if notice.Kind == "worker-died" {
			died = append(died, notice)
		}
	}
	if len(died) != 1 || died[0].Role != claim.RoleArchitect || died[0].Failure == nil ||
		died[0].Failure.Cause != "provider_error" || !strings.Contains(died[0].Failure.Detail, "cannot clear") {
		t.Errorf("%s's outbox holds the worker-died notices %+v, want one for its next architect, of the architect, with cause %s and a detail naming the provider error that cannot clear",
			issue.Key, died, "provider_error")
	}
	var copies []string
	for _, payload := range outboxPayloads(t, pool, issue.Key, record.OutboxKindControllerNotice) {
		if strings.Contains(payload, `"worker-died"`) || strings.Contains(payload, "cannot clear") {
			copies = append(copies, payload)
		}
	}
	if len(copies) != 0 {
		t.Errorf("the daemon queued the controller notices %v of %s's failure, want no copy: the failure is its next architect's", copies, issue.Key)
	}
	for range 3 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run what the failure queued: %v", err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if launched := len(launchesOf(rt, architect)) - launchesBefore; launched != 1 {
		t.Errorf("no next architect: after the provider error failed %s's root architect, the daemon launched it %d times, want exactly one next architect; "+
			"the claim is %s and %s's outbox holds the supervise rows %v",
			issue.Key, launched, machine.Claim().State, issue.Key, outboxPayloads(t, pool, issue.Key, record.OutboxKindSupervise))
	}
}

func outboxPayloads(t *testing.T, pool *store.Pool, issue string, kind record.OutboxKind) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload::text from outbox where issue = $1 and kind = $2 order by id`, issue, string(kind))
	if err != nil {
		t.Fatalf("read the %s rows of %s: %v", kind, issue, err)
	}
	defer rows.Close()
	var payloads []string
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a %s row of %s: %v", kind, issue, err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s rows of %s: %v", kind, issue, err)
	}
	return payloads
}

// launchesRanOut is the sentence a claim's failure starts with when its launch failures ran out, as a launch refused
// past the limit ends it.
const launchesRanOut = "launch failures ran out"

// loopOutcome is how the restart loop scenario ends: the starts after failures that launched the architect, whether
// the last start waits in the launch hold with the claim not failed, and whether the claim ended as its launch
// failures ran out.
type loopOutcome struct {
	Restarts int
	Held     bool
	RanOut   bool
}

// rootLoopLimit is the launch failure limit of the restart loop scenario.
const rootLoopLimit = 2

// rootLoopFailures is how many times the restart loop scenario's root architect reaches ready and then fails.
const rootLoopFailures = 5

// A root architect that reaches ready and then fails again and again, here for a provider error that cannot clear
// in each of its runs, is not started again without bound. The workflow starts a failed root architect again
// wherever its root stands; a start that reaches ready must not give the next failure a whole launch budget again,
// or a failure that comes back in each run starts the architect again for as long as the issue is open. The
// scenario runs the supervisor, the workflow and the outbox, as the provider row does, with a launch failure limit
// of rootLoopLimit, and counts the starts after up to rootLoopFailures such failures.
func TestARootArchitectThatFailsAfterEachReadyIsNotStartedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "the root whose architect fails", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatalf("seed the issue's admission slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = rootLoopLimit
	sup.store = openOutboxStore(t, pool)
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	trees := outboxTreeStore(t, pool, issue.Key)
	workspaceDir := t.TempDir()
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		stateDir: t.TempDir(), tokens: outboxTokens{}, notices: &outboxPublisher{}, handlers: []intake.Handler{engine}, now: time.Now,
		trees: trees,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: workspaceDir, Bookmark: "legion/" + issue.Key}, nil
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the root architect: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
	must := func(ev supervise.Event) {
		t.Helper()
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	must(supervise.RequestSpawn{Claim: architect})
	restarts := 0
	for failure := 1; failure <= rootLoopFailures; failure++ {
		generation := machine.Claim().Generation
		must(supervise.StreamHello{Claim: architect, Generation: generation})
		must(supervise.RequestRegister{Claim: architect, Generation: generation, Session: oldSession, SessionFile: oldSessionFile})
		must(supervise.RequestReady{Claim: architect, Generation: generation, Session: oldSession})
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		// The provider answers a turn the architect ran with HTTP 400, a provider error that cannot clear.
		must(supervise.RequestTurnOutcome{Claim: architect, Generation: generation, Sequence: uint64(failure), Refused: true,
			HTTPStatus: 400, Unprompted: true, Message: refusal400})
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if got := machine.Claim(); got.State != supervise.StateFailed {
			t.Fatalf("premise: after failure %d the root architect is %s (%q), want it failed", failure, got.State, got.Failure)
		}
		launched := len(launchesOf(rt, architect))
		for range 3 {
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run what failure %d queued: %v", failure, err)
			}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if len(launchesOf(rt, architect)) == launched {
			break
		}
		restarts++
	}
	// An architect does not exhaust here, so the hold at rootLoopLimit failed launches of the hour bounds its starts.
	// Each start after such a failure counts as a failed launch of the hour once it launches, and ready keeps those
	// failed launches, so rootLoopLimit starts launch and the next one waits in the hold, with the claim not ended.
	got := machine.Claim()
	outcome := loopOutcome{Restarts: restarts, Held: restarts < rootLoopFailures && got.State != supervise.StateFailed,
		RanOut: strings.HasPrefix(got.Failure, launchesRanOut+": ")}
	if want := (loopOutcome{Restarts: rootLoopLimit, Held: true, RanOut: false}); outcome != want {
		t.Errorf("a root architect that reached ready and then failed for a provider error that cannot clear, up to %d times, ended as %+v, "+
			"want %+v: each start after a failure inside the launch failure window is a failed launch of the hour once it launches, and "+
			"the start after the hour holds the limit of %d waits in the hold; the claim is %s with failure %q, %d failed launches "+
			"recorded and budgets %+v", rootLoopFailures, outcome, want, rootLoopLimit, got.State, got.Failure, len(got.LaunchFailureTimes),
			got.Budgets)
	}
}
