package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
)

// rootFailureLimit is the launch failure limit of the scenario: one refused launch reaches it.
const rootFailureLimit = 1

// rootFailureBound bounds each wait of the scenario. Every step it waits for follows from one decision the
// daemon makes in its own process, so a step that has not happened in this time has not been decided.
const rootFailureBound = 30 * time.Second

// launchFailureHour is supervise's launchFailureWindow: a claim whose launches failed the limit within it is
// launched again once the oldest of those failures is this old.
const launchFailureHour = time.Hour

// rootFailure names how the root architect's launch fails.
type rootFailure string

const (
	// failsPastTheLimit is a launch the cluster refuses, charged to the launch failure limit.
	failsPastTheLimit rootFailure = "launches refused past the limit"
	// failsPromptTooLarge is a launch refused for a system prompt too large to carry, charged nothing:
	// the supervisor fails the claim at once (supervise promptRefused).
	failsPromptTooLarge rootFailure = "a system prompt too large to launch"
	// failsCredentialWait is a launch whose GitHub token is refused until an hour has passed: the supervisor
	// then fails the claim (supervise credentialWaitFails).
	failsCredentialWait rootFailure = "a GitHub token not minted within the hour"
)

// A root architect whose launches fail gets a next architect, that next architect reads the failure with its
// structured fields, and the controller gets no copy of the failure. This holds wherever the root stands:
// outside its acceptance, and in its acceptance while the root has a hold, as well as in its acceptance with no
// hold, the one standing in which the daemon starts a failed root architect again today. It holds for launches
// refused past the worker failure limit, and for the failures that end a claim without that limit: a system
// prompt too large to launch, and a GitHub token not minted within the hour.
func TestARootArchitectThatFailsGetsANextArchitectWithItsFaultAndTheControllerNoCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		hold  *record.Hold
		how   rootFailure
	}{
		{name: "outside its acceptance, in implementing", phase: phase.Implementing, how: failsPastTheLimit},
		{name: "in its acceptance while the root has an escalation hold", phase: phase.Held,
			hold: &record.Hold{From: phase.Accepting, Reason: record.HoldEscalated}, how: failsPastTheLimit},
		{name: "control: in its acceptance with no hold", phase: phase.Accepting, how: failsPastTheLimit},
		{name: "prompt too large, outside its acceptance, in implementing", phase: phase.Implementing, how: failsPromptTooLarge},
		{name: "prompt too large, control: in its acceptance with no hold", phase: phase.Accepting, how: failsPromptTooLarge},
		{name: "token not minted, outside its acceptance, in implementing", phase: phase.Implementing, how: failsCredentialWait},
		{name: "token not minted, control: in its acceptance with no hold", phase: phase.Accepting, how: failsCredentialWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failRootArchitect(t, tc.phase, tc.hold, tc.how)
		})
	}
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

func failRootArchitect(t *testing.T, at phase.Phase, hold *record.Hold, how rootFailure) {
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
	switch how {
	case failsPastTheLimit:
		rt.refusal = func() error { return errors.New(fault) }
	case failsPromptTooLarge:
		tooLarge := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 4 << 20, Frame: 4<<20 + 512}
		fault = tooLarge.Error()
		rt.refusal = func() error { return tooLarge }
	case failsCredentialWait:
		rt.refusals = 2
		rt.refusal = func() error { return &runtime.CredentialRefused{Err: errors.New(fault)} }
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
	// A copy of the failure for the controller is a controller notice row, which the outbox can finish before the
	// test looks. A trigger keeps each such row as it is queued, so the check sees a copy however soon it went.
	if _, err := raw.Exec(context.Background(), `create table root_failure_controller_rows (issue text not null, payload jsonb not null);
		create function root_failure_keep_controller_row() returns trigger language plpgsql as $$
		begin insert into root_failure_controller_rows (issue, payload) values (new.issue, new.payload); return new; end $$;
		create trigger root_failure_keep_controller_row after insert on outbox for each row
		when (new.kind = '`+string(record.OutboxKindControllerNotice)+`') execute function root_failure_keep_controller_row()`); err != nil {
		t.Fatalf("keep the controller notice rows the daemon queues: %v", err)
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
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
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
		_, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityOperator)
		return err
	}); err != nil {
		t.Fatalf("seed the running root %s at %s with hold %+v: %v", key, at, hold, err)
	}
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
	if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
		refused, _ := rt.counts()
		state, failedLaunches := storedClaim()
		return refused >= rt.refusals && (state == string(supervise.StateFailed) || failedLaunches >= rootFailureLimit || diedNotices() > 0)
	}) {
		refused, launched := rt.counts()
		state, failedLaunches := storedClaim()
		t.Fatalf("premise: after %d refused and %d launched launches the claim %s is stored %s with %d failed launches of the hour and no worker-died notice; want its failure decided",
			refused, launched, architect, state, failedLaunches)
	}
	// The daemon holds the next launch of a claim whose launches failed the limit within the hour until the oldest
	// of them is an hour old, whichever part of the daemon queued that launch: the supervisor keeping the claim, or
	// a restart of the failed claim. The state hides such a hold (api.PacedWakes), so at each look the rig passes
	// the hour from the refusal on its clock, which also fires a hold armed after an earlier look. The workflow
	// stamps the start it queues with the daemon's clock, while the outbox sends a row once the database's clock
	// reaches it; where the rig's clock is ahead, the rig makes each supervise row of the root that is due on its
	// clock due on the database's too.
	hourAfter := rt.lastRefusal().Add(launchFailureHour)
	if !testwait.Holds(rootFailureBound, 50*time.Millisecond, func() bool {
		if _, launched := rt.counts(); launched >= 1 {
			return true
		}
		if _, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at > now() and next_at <= $3`,
			key, string(record.OutboxKindSupervise), clock.Now()); err != nil {
			t.Fatalf("make the supervise rows of %s due on the rig's clock due now: %v", key, err)
		}
		clock.passTheHold(hourAfter)
		return false
	}) {
		refused, _ := rt.counts()
		t.Errorf("no next architect: %d launch of %s's architect %s was refused (%s) with %q, and nothing launched an architect of %s again in %s, "+
			"with the rig's clock past the hour of the failed launches (%s); the claim is stored %s and %s's outbox holds the supervise rows %v",
			refused, key, architect, how, fault, key, rootFailureBound, hourAfter.Format(time.RFC3339Nano), storedState(), key,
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
			notice.Failure.Cause != string(supervise.CauseLaunchRefused) || notice.Failure.StartFailure != fault ||
			notice.Failure.LaunchFailures != (record.FailureBudget{Count: rootFailureLimit, Limit: rootFailureLimit}) {
			t.Errorf("%s's next architect read %+v with failure %+v, want the architect's worker-died with cause %s, start failure %q and %d of %d launches failed",
				key, notice, notice.Failure, supervise.CauseLaunchRefused, fault, rootFailureLimit, rootFailureLimit)
		}
	}

	time.Sleep(time.Second)
	if refused, launched := rt.counts(); launched > 1 {
		t.Errorf("after %d refused launches %s's architect was launched %d times, want one next architect: %+v", refused, key, launched, rt.launches())
	}
	var copies []listenerPublish
	for _, published := range append(listener.acceptedOn(controllerTopic), listener.refusedOn(controllerTopic)...) {
		if published.Message == "worker-died on "+key || strings.Contains(published.Payload, fault) {
			copies = append(copies, published)
		}
	}
	marker := "root-fault-"
	if how == failsPromptTooLarge {
		marker = "system prompt is"
	}
	var queued []string
	rows, err := raw.Query(context.Background(), `select payload::text from root_failure_controller_rows where issue = $1
		and (payload->>'kind' = 'worker-died' or payload::text like '%' || $2 || '%')`, key, marker)
	if err != nil {
		t.Fatalf("read the controller notice rows of %s: %v", key, err)
	}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a controller notice row of %s: %v", key, err)
		}
		queued = append(queued, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the controller notice rows of %s: %v", key, err)
	}
	if len(copies) != 0 || len(queued) != 0 {
		t.Errorf("the controller's topic took %+v and the daemon queued the controller notices %v of %s's failure, want no copy: the failure is its next architect's", copies, queued, key)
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
