package enroll

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An enrollment waits while another transaction gives its session's name to somebody, and is refused where
// that one did.
func TestAnEnrollmentWaitsForItsSessionsName(t *testing.T) {
	ctx, svc := testwait.Context(t), newService(t)
	sessions := svc.Sessions.(*oauthstore.Store)
	session := "name-lock-" + uuid.NewString()[:8]
	giving, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer giving.Rollback(ctx)
	if err := sessions.LockSessionName(oauthstore.WithTx(ctx, giving), session); err != nil {
		t.Fatal(err)
	}
	in := Enrollment{Kind: "session", RuntimeID: session, Thumbprint: "tp-" + session, SessionID: str(session)}
	cred := mintCredential(t, svc, str("ada@example.com"), nil, "devbox-"+session)
	done := make(chan error, 1)
	go func() {
		_, err := svc.Create(ctx, cred, in)
		done <- err
	}()
	storetest.AwaitLockWaiters(t, svc.Store.Pool, giving, 1)
	if _, err := sessions.BindSession(oauthstore.WithTx(ctx, giving), session, "person:bob@example.com", false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := giving.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the enrollment to end", done); !errors.Is(err, ErrSessionHeld) {
		t.Errorf("the enrollment of a name that another person got = %v, want %v", err, ErrSessionHeld)
	}
	if rows := enrollmentsNaming(t, svc, session); rows != 0 {
		t.Errorf("%d enrollments name the session, want none", rows)
	}
}

func TestAnAdoptionReadsItsPredecessorsUnderTheSessionsLock(t *testing.T) {
	for _, repeatableRead := range []bool{false, true} {
		name := "the server's default level"
		if repeatableRead {
			name = "REPEATABLE READ by default"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			svc := newService(t)
			issuer, key := withPodVerifier(t, svc)
			session := "session-lock-" + uuid.NewString()[:8]
			cred, old := carryEnrollment(t, svc, issuer, key, "session", session)
			if err := svc.Revoke(ctx, cred, old.ID.String(), "launcher"); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
			carry := carryPrincipalOf(t, svc, old.ID)
			if carry == "" {
				t.Fatal("the session's first box records no principal, so no adoption would match it and the row proves nothing")
			}

			revoking, err := svc.Store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer revoking.Rollback(ctx)
			if err := store.LockSession(ctx, revoking, session, carry); err != nil {
				t.Fatal(err)
			}
			if repeatableRead {
				serverDefault := svc.Store.Pool
				svc.Store.Pool = storetest.RepeatableReadByDefault(t, svc.Store)
				t.Cleanup(func() { svc.Store.Pool = serverDefault })
			}

			runtime := session + "-2"
			in := Enrollment{Kind: "session", RuntimeID: runtime, Thumbprint: "tp-" + runtime, SessionID: str(session)}
			next := mintCredential(t, svc, str("ada@example.com"), nil, "devbox-"+runtime)
			type created struct {
				enr Enrollment
				err error
			}
			done := make(chan created, 1)
			go func() {
				enr, err := svc.Create(ctx, next, in)
				done <- created{enr, err}
			}()
			storetest.AwaitLockWaiters(t, svc.Store.Pool, revoking, 1)
			if _, err := revoking.Exec(ctx, `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, old.ID, "AUTO_TOKEN"); err != nil {
				t.Fatalf("withhold the name as the revoke does: %v", err)
			}
			if err := revoking.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil {
				t.Fatalf("the enrolment of the new box: %v", got.err)
			}
			if names := withheldNames(t, svc, got.enr.ID); !slices.Equal(names, []string{"AUTO_TOKEN"}) {
				t.Errorf("the new box withholds %v; want [AUTO_TOKEN], which the revoke it waited for withheld from the session", names)
			}
		})
	}
}
