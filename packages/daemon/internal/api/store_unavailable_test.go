package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// refusedOnceStore is the supervise store whose next claim write, once armed, the server refuses
// for a CHECK the row breaks, which the claim-write policy refuses rather than owes: the machine
// reads its row again and holds its claim's writes for a probe interval (supervise's withheld).
type refusedOnceStore struct {
	supervise.Store
	armed atomic.Bool
}

func (s *refusedOnceStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		return false, &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
			Severity: "ERROR", ConstraintName: "claims_state_check"}
	}
	return s.Store.PutClaim(ctx, c)
}

// heldFailedArchitect is the operator's architect failed with its launch budget spent, its claim's
// writes then held after a claim write the store refused: the harness's clock stands still, so the
// window a probe interval long stays open for the whole test.
func heldFailedArchitect(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = refusing
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	h.ready(architectToken, "ses_architect", 1)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the relaunch")}
	h.runtime.ScriptResume(refused, refused, refused)
	machine, _ := h.supervisor.Machine(architectToken)
	gone := runtime.Observation{Locator: *machine.Claim().Locator, Kind: runtime.Gone}
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: gone}); err == nil {
		t.Fatal("the relaunches the runtime refused answered no error")
	}
	if failed := h.stored(architectToken); failed.State != supervise.StateFailed {
		t.Fatalf("the architect is stored %s, want failed", failed.State)
	}
	refusing.armed.Store(true)
	c := machine.Claim()
	if err := machine.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); err == nil {
		t.Fatal("the claim write the store refused answered no error")
	}
	return h
}

// The operator's retry of a claim whose writes are held after a claim write the store refused
// launches nothing and writes nothing, and is answered 503 STORE_UNAVAILABLE with a Retry-After of
// what is left of the window, the probe interval, so the operator asks again then. A caller below
// the store-unavailable entry is answered no 503: the retry is the 500 of an action the machine
// failed (operationFailure), where before that entry it was a 200 whose launch the machine made at
// the window's end.
//
// The negative control is the 503 taken off (operationFailure answering the window's wait as any
// other failure), under which the retry is the 500 of a failed action.
func TestARetryWhileTheClaimsWritesAreHeldIsAnsweredStoreUnavailable(t *testing.T) {
	t.Parallel()
	retry := "/legion/v1/operator/claims/" + string(architectToken) + "/retry"
	t.Run("at the entry", func(t *testing.T) {
		t.Parallel()
		h := heldFailedArchitect(t)
		resumes := len(h.runtime.CallsOf("Resume"))

		recorder := h.operator(http.MethodPost, retry, nil)

		sentence := refused(t, recorder, http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		if got := recorder.Header().Get("Retry-After"); got != "30" {
			t.Errorf("Retry-After = %q, want %q, the window's 30s probe interval left", got, "30")
		}
		if !strings.Contains(sentence, "retry "+string(architectToken)+" did nothing: ") ||
			!strings.Contains(sentence, "the store refused an earlier write for this claim, so the daemon accepts no change to the claim until ") ||
			!strings.Contains(sentence, ". Send the same request again in 30 seconds.") {
			t.Errorf("the refusal says %q, want it to say the retry did nothing, why, and when to send it again", sentence)
		}
		if got := len(h.runtime.CallsOf("Resume")); got != resumes {
			t.Errorf("the runtime was asked %d resumes, want the %d made before the retry", got, resumes)
		}
		if stored := h.stored(architectToken); stored.State != supervise.StateFailed {
			t.Errorf("the architect is stored %s after the retry, want it failed as it was", stored.State)
		}
	})
	t.Run("below the entry", func(t *testing.T) {
		t.Parallel()
		h := heldFailedArchitect(t)
		header := http.Header{"Authorization": {"Bearer " + testOperatorToken},
			pluginContractHeader: {strconv.Itoa(entryNumber(storeUnavailableContract) - 1)}}

		recorder := h.request(http.MethodPost, retry, nil, header)

		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("the retry of a caller below the entry = %d, want the 500 of a failed action; body %s", recorder.Code, recorder.Body)
		}
		if got := recorder.Header().Get("Retry-After"); got != "" {
			t.Errorf("Retry-After = %q, want none, as before", got)
		}
	})
}

// The operator's retry of a failed phase worker while its claim's writes are held after a claim
// write the store refused is answered 503 STORE_UNAVAILABLE: its first act, the emptying of the
// worker's window of failed launches (supervise.Machine.PrepareAskedRetry), changes nothing and
// answers the window's wait, so the worker keeps its failed launches, nothing is launched, and the
// operator asks again once the window is over.
//
// The negative control is PrepareAskedRetry asking no window before it changes the claim, under
// which the retry is the 500 of a failed action and the worker's window is emptied in memory over
// a row that still counts its failed launches.
func TestAPhaseWorkersRetryWhileItsWritesAreHeldIsAnsweredStoreUnavailable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
	h.supervisor.deps.Store = refusing
	h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody())
	refusedLaunch := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptSpawn(refusedLaunch, refusedLaunch, refusedLaunch)
	worker := spawnBody()
	worker.Issue, worker.Role = "LEGION-209", claim.RoleImplementer
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("spawn of a worker whose every launch the runtime refused = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	token, err := claim.NewToken(testProject, worker.Issue, worker.Role)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := h.supervisor.Machine(token)
	c := m.Claim()
	failed := len(c.LaunchFailureTimes)
	if c.State != supervise.StateFailed || failed == 0 {
		t.Fatalf("setup: the worker is %s counting the failed launches %v, want failed with some counted", c.State, c.LaunchFailureTimes)
	}
	refusing.armed.Store(true)
	if err := m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); err == nil {
		t.Fatal("the claim write the store refused answered no error")
	}
	spawns := len(h.runtime.CallsOf("Spawn"))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)

	sentence := refused(t, recorder, http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	if !strings.Contains(sentence, "retry "+string(token)+" did nothing: ") {
		t.Errorf("the refusal says %q, want it to say the retry did nothing", sentence)
	}
	if got := m.Claim(); got.State != supervise.StateFailed || len(got.LaunchFailureTimes) != failed || len(h.runtime.CallsOf("Spawn")) != spawns {
		t.Errorf("after the retry the worker is %s counting the failed launches %v, with %d spawns more; want it failed as it was, counting %d, spawned no more",
			got.State, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns, failed)
	}
}

// A stopped phase worker can restart its phase without clearing any failed launches or leaving
// its session behind. That retry must still wait for the claim's write window before it records
// the restart or queues a start.
func TestAQueuedPhaseWorkersRetryWaitsForItsClaimWrites(t *testing.T) {
	t.Parallel()
	atEntry := entryNumber(storeUnavailableContract)
	for _, tc := range []struct {
		name       string
		contract   int
		held       bool
		status     int
		retryAfter string
	}{
		{name: "at the entry", contract: atEntry, held: true, status: http.StatusServiceUnavailable, retryAfter: "30"},
		{name: "below the entry", contract: atEntry - 1, held: true, status: http.StatusInternalServerError},
		{name: "after the window", contract: atEntry, status: http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := retryHarness(t)
			refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
			h.supervisor.deps.Store = refusing
			clock := &steppedClock{now: stillClock{}.Now()}
			h.supervisor.deps.Clock = clock
			token, _ := h.launchIn(statusRoot, statusChild, claim.RoleImplementer)
			h.ready(token, "ses_implementer", 1)
			workingIssue(t, h, phase.Implementing)
			route := "/legion/v1/operator/claims/" + string(token)
			if recorder := h.operator(http.MethodPost, route+"/stop", nil); recorder.Code != http.StatusOK {
				t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			m, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatalf("no machine for %s", token)
			}
			c := m.Claim()
			refusing.armed.Store(true)
			if err := m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); err == nil || refusing.armed.Load() {
				t.Fatalf("the claim write must reach the store and be refused, got %v", err)
			}
			if c := m.Claim(); c.State != supervise.StateQueued || len(c.LaunchFailureTimes) != 0 ||
				c.Budgets.LaunchFailures != 0 || c.Session != "ses_implementer" {
				t.Fatalf("setup: worker is %s on %q with %d launch failures (%v), want queued on ses_implementer with none",
					c.State, c.Session, c.Budgets.LaunchFailures, c.LaunchFailureTimes)
			}
			before := readIssue(t, h, statusChild)
			if before == nil || before.Phase != phase.Implementing {
				t.Fatalf("setup: issue = %+v, want implementing", before)
			}
			factCount := len(facts.recorded())
			rows := outboxRowsOf(t, h, statusChild)
			spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))
			if !tc.held {
				clock.set(clock.Now().Add(h.supervisor.deps.Timeouts.Probe))
			}

			header := http.Header{"Authorization": {"Bearer " + testOperatorToken},
				pluginContractHeader: {strconv.Itoa(tc.contract)}}
			recorder := h.request(http.MethodPost, route+"/retry", nil, header)

			if recorder.Code != tc.status {
				t.Errorf("retry = %d, want %d; body %s", recorder.Code, tc.status, recorder.Body)
			} else if tc.status == http.StatusServiceUnavailable {
				refused(t, recorder, http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
			}
			if got := recorder.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After = %q, want %q", got, tc.retryAfter)
			}
			if gotSpawns, gotResumes := len(h.runtime.CallsOf("Spawn"))-spawns, len(h.runtime.CallsOf("Resume"))-resumes; gotSpawns != 0 || gotResumes != 0 {
				t.Errorf("the route asked the runtime for %d spawns and %d resumes, want neither", gotSpawns, gotResumes)
			}
			applied := facts.recorded()[factCount:]
			after := readIssue(t, h, statusChild)
			if after == nil {
				t.Fatal("the issue's record disappeared")
			}
			if tc.held {
				if len(applied) != 0 {
					t.Errorf("the held retry applied %+v, want no fact", applied)
				}
				if after.Phase != before.Phase || !after.MovedAt.Equal(before.MovedAt) {
					t.Errorf("the held retry left the issue at %s, moved at %s; want it unchanged at %s, moved at %s",
						after.Phase, after.MovedAt, before.Phase, before.MovedAt)
				}
				if got := outboxRowsOf(t, h, statusChild); got != rows {
					t.Errorf("the held retry left %d outbox rows, want the same %d", got, rows)
				}
				return
			}
			want := intake.RestartPhase{Issue: statusChild, Role: claim.RoleImplementer, Claim: token}
			if len(applied) != 1 || applied[0] != want {
				t.Errorf("the retry after the window applied %+v, want %+v", applied, want)
			}
			if after.Phase != phase.Implementing || !after.MovedAt.After(before.MovedAt) {
				t.Errorf("the retry after the window left the issue at %s, moved at %s; want implementing with a move after %s",
					after.Phase, after.MovedAt, before.MovedAt)
			}
			_, start := queuedStart(t, h, statusChild, claim.RoleImplementer)
			if !start.ResendEntry {
				t.Errorf("the retry after the window queued %+v, want a resend of the implementing step", start)
			}
		})
	}
}

// An architect's assignment that retries its reviewer, failed on a moved head, while that
// reviewer's claim writes are held after a claim write the store refused is recorded and answered
// 503 STORE_UNAVAILABLE: the reviewer's retry, whose first act (PrepareAskedRetry) would empty its
// window of failed launches, makes nothing and writes nothing, and the architect assigns again
// once the window is over. The reviewer stays failed with its failed launches counted. A caller
// below the store-unavailable entry is answered the assignment's success, with the reviewer not
// started again (storeUnavailableBelow).
//
// The negative control is the route answering the window's wait of that first act as any other
// failure of it (retryFailedReviewer's logged failure), under which the assignment is answered 200
// while its reviewer was not started again.
func TestAnAssignmentWhileItsReviewersWritesAreHeldIsAnsweredStoreUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header http.Header
		status int
	}{
		{"at the entry", nil, http.StatusServiceUnavailable},
		{"below the entry", http.Header{pluginContractHeader: {strconv.Itoa(entryNumber(storeUnavailableContract) - 1)}}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			refusing := &refusedOnceStore{Store: h.supervisor.deps.Store}
			h.supervisor.deps.Store = refusing
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
			refusing.armed.Store(true)
			c := m.Claim()
			if err := m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); err == nil {
				t.Fatal("the claim write the store refused answered no error")
			}
			launches := launchesOf(h)

			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, tc.header)

			if tc.status == http.StatusServiceUnavailable {
				sentence := refused(t, recorder, http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
				if !strings.Contains(sentence, "is recorded") || !strings.Contains(sentence, string(token)) {
					t.Errorf("the refusal says %q, want it to say the assignment is recorded and name the reviewer", sentence)
				}
			} else if recorder.Code != tc.status {
				t.Fatalf("the assignment of a caller below the entry = %d, want its success; body %s", recorder.Code, recorder.Body)
			}
			if got := m.Claim(); got.State != supervise.StateFailed || len(got.LaunchFailureTimes) != 3 || launchesOf(h) != launches {
				t.Errorf("after the assignment the reviewer is %s counting the failed launches %v, launched %d more times; want it failed as it was, counting three, launched no more",
					got.State, got.LaunchFailureTimes, launchesOf(h)-launches)
			}
		})
	}
}
