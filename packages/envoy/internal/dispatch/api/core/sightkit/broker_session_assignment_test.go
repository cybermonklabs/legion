package sightkit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	pgx.Tx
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
		{"a person's actor on the workload record is not asked about, though the session ran in a pod", ciphertoken.Caller{Session: session, Person: "ada", PersonPod: true,
			WorkloadPrincipal: "person:ada", WorkloadRecord: session + "/1"}, moved, false, false},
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

// TestEachProjectsWorkloadSessionsAreNamedByTheirProject holds the names Dispatch gives a project's
// workload session, which has no person and no service, to its principal: the login of its
// Idempotency-Keys and the writer of its access log lines are the project's, one for every workload
// session of the project and another for each other project, and neither is the shared token's.
func TestEachProjectsWorkloadSessionsAreNamedByTheirProject(t *testing.T) {
	t.Parallel()
	workload := func(project, session string) ciphertoken.Caller {
		return ciphertoken.Caller{Session: session, Projects: []string{project},
			WorkloadPrincipal: model.ProjectPrincipalPrefix + project, WorkloadRecord: session + "/1"}
	}
	alpha, alphaAgain, beta := workload("ALPHA", "ses_alpha_one"), workload("ALPHA", "ses_alpha_two"), workload("BETA", "ses_beta_one")
	keyLogin := func(caller ciphertoken.Caller) string {
		return wirekit.RequestKeyLogin(BrokerSessionActor(caller), false)
	}
	shared := wirekit.RequestKeyLogin(model.Actor{Kind: "session", ID: "ses_shared_token"}, false)
	for _, row := range []struct {
		name      string
		got, want string
	}{
		{"the key login of a project's workload session", keyLogin(alpha), "project:ALPHA"},
		{"the key login of another workload session of the project", keyLogin(alphaAgain), "project:ALPHA"},
		{"the key login of another project's workload session", keyLogin(beta), "project:BETA"},
		{"the access log's writer of a project's workload session", brokerCallerWriter(alpha), "project:ALPHA"},
		{"the access log's writer of another project's workload session", brokerCallerWriter(beta), "project:BETA"},
		{"the access log's writer of a person's actor", brokerCallerWriter(ciphertoken.Caller{Session: "ses_actor", Person: "ada", PersonPod: true,
			WorkloadPrincipal: "person:ada", WorkloadRecord: "ses_actor/1"}), "ada"},
		{"the access log's writer of a service's token", brokerCallerWriter(ciphertoken.Caller{Session: "ses_fleet", Service: "example-fleet"}), "service:example-fleet"},
	} {
		if row.got != row.want {
			t.Errorf("%s = %q; want %q", row.name, row.got, row.want)
		}
	}
	if keyLogin(alpha) == shared {
		t.Errorf("a project's workload session keys its requests as the shared token does, %q", shared)
	}
	if BrokerSessionActor(alpha).Credential.ProjectPrincipal() != "project:ALPHA" || BrokerSessionActor(ciphertoken.Caller{Session: "s", Service: "example-fleet"}).Credential.ProjectPrincipal() != "" {
		t.Error("the credential of a project's workload session does not name its project's principal alone")
	}
}
