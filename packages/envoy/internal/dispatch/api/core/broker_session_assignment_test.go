package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// currentMoveRow is the session's current session_moves row as CurrentSessionMove scans it: the
// workload's uid and the person, or no row at all.
type currentMoveRow struct {
	workload, person string
	none             bool
}

func (r currentMoveRow) Scan(dest ...any) error {
	if r.none {
		return pgx.ErrNoRows
	}
	*dest[0].(*string) = r.workload
	*dest[1].(*string) = r.person
	*dest[2].(*time.Time) = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	*dest[3].(*int16) = 0
	return nil
}

// currentMoveQueryer answers CurrentSessionMove's one statement with row and records the sessions
// it was asked about.
type currentMoveQueryer struct {
	row   currentMoveRow
	asked []string
}

func (q *currentMoveQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	session, _ := args[0].(string)
	q.asked = append(q.asked, session)
	return q.row
}

func (*currentMoveQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("the assignment check runs no Query")
}

func (*currentMoveQueryer) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

func (q *currentMoveQueryer) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

func TestBrokerSessionAssignmentHoldsAnInstanceToTheCurrentMove(t *testing.T) {
	t.Parallel()
	const (
		session  = "ses_actor_session"
		current  = "019a0000-1234-7000-8000-00000000000a"
		previous = "019a0000-1234-7000-8000-00000000000b"
	)
	moved := currentMoveRow{workload: current, person: "ada"}
	for _, row := range []struct {
		name   string
		caller ciphertoken.Caller
		row    currentMoveRow
		asks   bool
		refuse bool
	}{
		{"the current instance of the session's person passes", ciphertoken.Caller{Session: session, Person: "Ada", Instance: current}, moved, true, false},
		{"the instance the session moved away from is refused", ciphertoken.Caller{Session: session, Person: "ada", Instance: previous}, moved, true, true},
		{"another person on the current instance is refused", ciphertoken.Caller{Session: session, Person: "bob", Instance: current}, moved, true, true},
		{"an instance of a session no move assigned is refused", ciphertoken.Caller{Session: session, Person: "ada", Instance: previous}, currentMoveRow{none: true}, true, true},
		{"a person's pod of a session no move assigned passes", ciphertoken.Caller{Session: session, Person: "ada", PersonPod: true, SandboxUID: previous}, currentMoveRow{none: true}, true, false},
		{"a token that names no instance and is no person's pod is not asked about", ciphertoken.Caller{Session: session, Person: "ada"}, moved, false, false},
		{"a token that names no session is not asked about", ciphertoken.Caller{Person: "ada", Instance: previous}, moved, false, false},
		{"a person's pod is still held to its Sandbox, not to an instance", ciphertoken.Caller{Session: session, Person: "ada", PersonPod: true, SandboxUID: previous, Instance: current}, moved, true, true},
		{"a person's pod on the current Sandbox passes", ciphertoken.Caller{Session: session, Person: "ada", PersonPod: true, SandboxUID: current}, moved, true, false},
		{"a person's pod with no attested Sandbox is refused", ciphertoken.Caller{Session: session, Person: "ada", PersonPod: true}, moved, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			q := &currentMoveQueryer{row: row.row}
			err := CheckBrokerSessionAssignment(t.Context(), q, row.caller)
			if asked := len(q.asked) > 0; asked != row.asks {
				t.Errorf("the check asked for the current move %v, want %v", q.asked, row.asks)
			}
			if !row.refuse {
				if err != nil {
					t.Fatalf("CheckBrokerSessionAssignment(%+v) = %v, want it admitted", row.caller, err)
				}
				return
			}
			var refused *apicode.Refused
			if !errors.As(err, &refused) || refused.Code.Name() != apicode.BrokerTokenNotASession.Name() {
				t.Fatalf("CheckBrokerSessionAssignment(%+v) = %v, want %s", row.caller, err, apicode.BrokerTokenNotASession.Name())
			}
		})
	}
}

func TestAWorkloadRefusalAnswersItsOwnCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		err        error
		code       apicode.Code
		retryAfter int
	}{
		{ciphertoken.ErrWorkloadToken, apicode.WorkloadTokenInvalid, 0},
		{ciphertoken.ErrWorkloadAccount, apicode.WorkloadAccountNotListed, 0},
		{ciphertoken.ErrWorkloadSession, apicode.WorkloadSessionNotNamed, 0},
		{ciphertoken.ErrAssignmentMissing, apicode.AssignmentMissing, 0},
		{ciphertoken.ErrAssignmentMismatch, apicode.AssignmentMismatch, 0},
		{&serverwait.Waited{Err: fmt.Errorf("moved: %w", ciphertoken.ErrAssignmentFencing), Wait: 7 * time.Second}, apicode.AssignmentFencing, 7},
		{ciphertoken.ErrAssignmentsUnread, apicode.AssignmentsUnavailable, 1},
		{ciphertoken.ErrWorkloadIssuerDown, apicode.WorkloadIssuerUnavailable, 1},
	} {
		t.Run(row.code.Name(), func(t *testing.T) {
			t.Parallel()
			refusal, refused := (&Server{}).BrokerTokenRefusal(httptest.NewRequest(http.MethodGet, "/api/v2/me", nil), row.err)
			if !refused || refusal.Code != row.code || refusal.RetryAfter != row.retryAfter {
				t.Fatalf("BrokerTokenRefusal(%v) = %+v, %t; want %s with Retry-After %d", row.err, refusal, refused, row.code.Name(), row.retryAfter)
			}
		})
	}
}
