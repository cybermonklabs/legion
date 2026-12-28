package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

func TestEnrollingUnderANameAnotherPrincipalHoldsIs403SessionHeld(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	session := "role-" + t.Name()
	hers, herKey := ts.mintLauncherCredential(t, testApprover, "example-host-devbox")
	status, body := ts.launcher(t, herKey, hers, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "box-" + t.Name(), "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"session_id": session,
	})
	if status != http.StatusCreated {
		t.Fatalf("the first principal's POST /v1/enrollments = %d, want 201: %s", status, body)
	}

	theirs, theirKey := ts.mintLauncherCredential(t, "mallory@example.com", "example-host-devbox-m")
	status, body = ts.launcher(t, theirKey, theirs, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "box-m-" + t.Name(), "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"session_id": session,
	})
	if status != http.StatusForbidden {
		t.Fatalf("the second principal's POST /v1/enrollments = %d, want 403: %s", status, body)
	}
	refusal := decode[wireError](t, body)
	if refusal.Code != "SESSION_HELD" {
		t.Fatalf("the refusal's code = %q, want SESSION_HELD: %s", refusal.Code, body)
	}
	if !strings.Contains(refusal.Error, session) {
		t.Fatalf("the refusal reads %q, want it to name the session %s so the operator knows which name is taken", refusal.Error, session)
	}
	for _, leaked := range []string{testApprover, "person:", "mallory@example.com"} {
		if strings.Contains(refusal.Error, leaked) {
			t.Fatalf("the refusal reads %q, want nothing of who holds the name in it (%q)", refusal.Error, leaked)
		}
	}
}

func TestAPairedAccountsEnrollmentTakesTheNameAndWhatItCarries(t *testing.T) {
	t.Parallel()
	const session = "implementer-session-1"
	type replaced struct {
		ts      *testServer
		daemon  launcherLogin
		grant   string
		waiting string
	}
	start := func(t *testing.T, paired bool) replaced {
		t.Helper()
		ts := newTestServer(t)
		if paired {
			ts.sessions.SetSessionPairs([][2]string{{kubernetes.Principal(workerAccount), kubernetes.Principal(otherAccount)}})
		}
		daemon := ts.serviceLogin(t)
		old := ts.enrolPodWith(t, daemon, podEnrolment{account: workerAccount, podUID: uuid.NewString(), session: session})
		grant := ts.approveAs(t, ts.askPending(t, old, "DEEL_API_KEY"), testApprover)
		waiting := ts.askPending(t, old, "SHARED_KEY").RequestID
		automatic := ts.askAs(t, old, "WORKER_TOKEN")
		if automatic.State != "granted" || automatic.GrantID == nil {
			t.Fatalf("the replaced pod's WORKER_TOKEN request = %+v, want it granted at once", automatic)
		}
		if _, err := ts.Store.Pool.Exec(context.Background(), `with withheld as (
				insert into withheld_secrets (enrollment_id, name) values ($1, 'WORKER_TOKEN')
			)
			update grants set revoked_at = now(), revoked_by = $3 where id = $2`,
			old.id, *automatic.GrantID, record.HumanActor(testApprover)); err != nil {
			t.Fatalf("the operator's revoke of the replaced pod's WORKER_TOKEN grant: %v", err)
		}
		if status, body := ts.launcher(t, daemon.key, daemon.id, http.MethodDelete, "/v1/enrollments/"+old.id, nil); status != http.StatusNoContent {
			t.Fatalf("the daemon revoking the replaced pod = %d %s, want 204", status, body)
		}
		if dormant := ts.column(t, `select (dormant_since is not null)::text from enrollments where id=$1`, old.id); len(dormant) != 1 || dormant[0] != "true" {
			t.Fatalf("the replaced pod's enrollment is dormant: %v, want true: this test measures what its successor takes from it", dormant)
		}
		return replaced{ts: ts, daemon: daemon, grant: grant, waiting: waiting}
	}
	enrolNext := func(t *testing.T, r replaced) (int, []byte, enrolled) {
		t.Helper()
		return r.ts.postPodEnrolment(t, r.daemon, podEnrolment{account: otherAccount, podUID: uuid.NewString(), session: session})
	}

	t.Run("unpaired, the next pod is refused the name", func(t *testing.T) {
		r := start(t, false)
		status, body, _ := enrolNext(t, r)
		if status != http.StatusForbidden || decode[wireError](t, body).Code != "SESSION_HELD" {
			t.Fatalf("a pod of %s enrolling %s with no pair = %d %s, want 403 SESSION_HELD: %s holds the name", otherAccount, session, status, body, workerAccount)
		}
	})

	t.Run("paired, the next pod takes the name and what the replaced pod held", func(t *testing.T) {
		r := start(t, true)
		status, body, next := enrolNext(t, r)
		if status != http.StatusCreated {
			t.Fatalf("a pod of %s enrolling %s paired with %s = %d %s, want 201: a paired account takes the name its pair holds", otherAccount, session, workerAccount, status, body)
		}

		t.Run("it reads the approved secret's value", func(t *testing.T) {
			status, body := r.ts.session(t, next.key, next.id, http.MethodPost, "/v1/grants/"+r.grant+"/values", nil)
			if status != http.StatusOK {
				t.Fatalf("the next pod releasing grant %s = %d %s, want 200: the grant follows the session to the paired account's pod", r.grant, status, body)
			}
			if values := decode[struct {
				Values map[string]string `json:"values"`
			}](t, body).Values; values["DEEL_API_KEY"] != "deel-v1" {
				t.Fatalf("the next pod released %d values from grant %s, want DEEL_API_KEY's value among them", len(values), r.grant)
			}
		})

		t.Run("the waiting request is its own to read and cancel", func(t *testing.T) {
			r.ts.wantState(t, next, r.waiting, "pending")
			r.ts.wantCancelled(t, next, r.waiting)
		})

		t.Run("the withheld secret is not served without a person", func(t *testing.T) {
			fresh := r.ts.enrolPodWith(t, r.daemon, podEnrolment{account: otherAccount, podUID: uuid.NewString(), session: "implementer-session-2"})
			if served := r.ts.askAs(t, fresh, "WORKER_TOKEN"); served.State != "granted" || served.GrantID == nil {
				t.Fatalf("a pod of %s under a name of its own asking for WORKER_TOKEN is %s (with a grant: %t), want it granted at once: nothing is withheld from that session",
					otherAccount, served.State, served.GrantID != nil)
			}
			if asked := r.ts.askAs(t, next, "WORKER_TOKEN"); asked.State != "pending" || asked.GrantID != nil || asked.RecordID == nil {
				t.Fatalf("the next pod asking for WORKER_TOKEN is %s (with a grant: %t, on a record: %t), want it pending on a record: an operator took that secret back from the session, and a move to the paired account does not give it back",
					asked.State, asked.GrantID != nil, asked.RecordID != nil)
			}
		})
	})
}
