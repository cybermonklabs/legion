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

func (s *refusedOnceStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	if s.armed.CompareAndSwap(true, false) {
		return &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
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
// the store-unavailable entry is answered the 500 of an action the machine failed, as before.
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
		if !strings.Contains(sentence, "retry "+string(architectToken)+" made nothing and wrote nothing") || !strings.Contains(sentence, "ask again in 30s") {
			t.Errorf("the refusal says %q, want it to say the retry made nothing and when to ask again", sentence)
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
			t.Fatalf("the retry of a caller below the entry = %d, want 500 as before; body %s", recorder.Code, recorder.Body)
		}
		if got := recorder.Header().Get("Retry-After"); got != "" {
			t.Errorf("Retry-After = %q, want none, as before", got)
		}
	})
}
