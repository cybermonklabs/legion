package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	machineAccountEmail = "example-fleet@example-project.iam.gserviceaccount.com"
	machineFleet        = "example-fleet"
)

func issueMachineCredential(t *testing.T, svc *Service, subject, thumbprint string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	id, err := svc.IssueTokenLoginTx(ctx, tx, TokenLogin{
		Subject:      subject,
		Service:      machineFleet,
		Host:         "example-project/example-zone-a/example-machine-1",
		TokenExpires: time.Now().Add(time.Hour),
		Thumbprint:   thumbprint,
		JWK:          json.RawMessage(`{"kty":"EC"}`),
		Expires:      time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("IssueTokenLoginTx(%s): %v", subject, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id.String()
}

func machineCredentialFor(t *testing.T, svc *Service, subject, thumbprint string) Credential {
	t.Helper()
	id := issueMachineCredential(t, svc, subject, thumbprint)
	cred, err := svc.CredentialForKey(context.Background(), id, thumbprint)
	if err != nil {
		t.Fatalf("CredentialForKey(%s): %v", subject, err)
	}
	return cred
}

func TestAMachinesCredentialAuthenticatesWhileItsAccountIsListed(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	onInstance := google.MachineSubject(google.Identity{
		Account: machineAccountEmail,
		Compute: google.ComputeEngine{Project: "example-project", Zone: "example-zone-a", Instance: "example-machine-1", InstanceID: "1"},
	}, "tp-on-instance")

	keyed := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-pool-machine")

	for _, subject := range []string{onInstance, keyed} {
		id := issueMachineCredential(t, svc, subject, "tp-"+subject)
		thumbprint, live, err := svc.AuthenticateLauncher(ctx, id)
		if err != nil || !live || thumbprint != "tp-"+subject {
			t.Fatalf("AuthenticateLauncher(%s) = %q, %t, %v; want its key and live", subject, thumbprint, live, err)
		}
		svc.Policy = fleets(map[string]string{machineAccountEmail: "another-service"})
		if _, live, err := svc.AuthenticateLauncher(ctx, id); err != nil || live {
			t.Errorf("AuthenticateLauncher(%s) with the account listed for another service = %t, %v; want it no longer live", subject, live, err)
		}
		svc.Policy = fleets(map[string]string{})
		if _, live, err := svc.AuthenticateLauncher(ctx, id); err != nil || live {
			t.Errorf("AuthenticateLauncher(%s) with the account dropped = %t, %v; want it no longer live", subject, live, err)
		}
		svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	}
}

func TestAMachinesSecondExchangeMovesItsOneCredential(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	subject := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-one")

	first := issueMachineCredential(t, svc, subject, "tp-one")
	again := issueMachineCredential(t, svc, subject, "tp-one-rotated")
	if again != first {
		t.Fatalf("the machine's second exchange = credential %s, want the one it already holds, %s", again, first)
	}
	thumbprint, live, err := svc.AuthenticateLauncher(ctx, first)
	if err != nil || !live || thumbprint != "tp-one-rotated" {
		t.Fatalf("AuthenticateLauncher after the second exchange = %q, %t, %v; want the key it last proved", thumbprint, live, err)
	}
	other := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-two")
	if second := issueMachineCredential(t, svc, other, "tp-two"); second == first {
		t.Fatalf("a second machine of %s took the first's credential %s; each key holds its own", machineAccountEmail, first)
	}
}

func TestACredentialReadByItsKeyIsGoneOnceThatKeyMoves(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	subject := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-one")
	id := issueMachineCredential(t, svc, subject, "tp-proved")

	cred, err := svc.CredentialForKey(ctx, id, "tp-proved")
	if err != nil || cred.ID.String() != id {
		t.Fatalf("CredentialForKey under the proved key = %+v, %v; want the row it names", cred, err)
	}
	if again := issueMachineCredential(t, svc, subject, "tp-moved"); again != id {
		t.Fatalf("the second login = credential %s, want the one row %s this test turns on", again, id)
	}
	if _, err := svc.CredentialForKey(ctx, id, "tp-proved"); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("CredentialForKey under a key the row has left = %v, want ErrNoCredential", err)
	}
	if _, err := svc.CredentialForKey(ctx, id, "tp-moved"); err != nil {
		t.Fatalf("CredentialForKey under the key the row holds now: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAMachineEnrolsASessionThatActsForItsFleetAndNoPerson(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	subject := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-machine")

	cred := machineCredentialFor(t, svc, subject, "tp-machine")
	if cred.Operator != nil || cred.Service == nil || *cred.Service != machineFleet {
		t.Fatalf("the machine's credential = operator %v, service %v; want its fleet's service and no person", cred.Operator, cred.Service)
	}
	enrolled, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "machine-1", Thumbprint: "tp-session"})
	if err != nil {
		t.Fatalf("a machine's session enrollment: %v", err)
	}
	if enrolled.Operator != nil {
		t.Errorf("the enrollment's operator = %v, want none: a machine acts for its fleet, never for a person", *enrolled.Operator)
	}
	if enrolled.Subject == nil || *enrolled.Subject != subject {
		t.Fatalf("the enrollment's subject = %v, want the credential's %q: it is what proves the fleet", enrolled.Subject, subject)
	}
}

func TestOnlyAMachinesOwnCredentialEnrolsItsSession(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	svc.ServiceLogins = map[string]ServiceLogin{"system:serviceaccount:example:example-daemon": {Service: "legion-daemon"}}

	daemon, err := svc.CredentialForKey(ctx, func() string {
		tx, err := svc.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		id, err := svc.IssueTokenLoginTx(ctx, tx, TokenLogin{
			Subject: "system:serviceaccount:example:example-daemon", Service: "legion-daemon",
			Host: "example/example-daemon", TokenExpires: time.Now().Add(time.Hour),
			Thumbprint: "tp-daemon", JWK: json.RawMessage(`{"kty":"EC"}`), Expires: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("IssueTokenLoginTx(the daemon): %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return id.String()
	}(), "tp-daemon")
	if err != nil {
		t.Fatalf("CredentialForKey: %v", err)
	}
	if _, err := svc.Create(ctx, daemon, Enrollment{Kind: "session", RuntimeID: "daemon-1", Thumbprint: "tp-daemon-session"}); !errors.Is(err, ErrOperatorMismatch) {
		t.Fatalf("a Kubernetes service login's session enrollment = %v, want ErrOperatorMismatch: it enrols the pods its tokens prove", err)
	}

	one := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-one")
	two := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-two")
	credOne := machineCredentialFor(t, svc, one, "tp-one")
	credTwo := machineCredentialFor(t, svc, two, "tp-two")
	enrolled, err := svc.Create(ctx, credOne, Enrollment{Kind: "session", RuntimeID: "machine-one", Thumbprint: "tp-session-one"})
	if err != nil {
		t.Fatalf("the first machine's session enrollment: %v", err)
	}
	if err := svc.Revoke(ctx, credTwo, enrolled.ID.String(), "launcher:two"); !errors.Is(err, ErrNotEnrollingCredential) {
		t.Fatalf("another machine's revoke of this one's session = %v, want ErrNotEnrollingCredential", err)
	}
	if err := svc.Revoke(ctx, credOne, enrolled.ID.String(), "launcher:one"); err != nil {
		t.Fatalf("the machine's own revoke of its session: %v", err)
	}
}

func TestAMachineSessionRenewsOnlyWhileItsMachineLoginIsLive(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	subject := google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-machine")
	cred := machineCredentialFor(t, svc, subject, "tp-machine")
	enrolled, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "machine-1", Thumbprint: "tp-session"})
	if err != nil {
		t.Fatalf("a machine's session enrollment: %v", err)
	}
	id := enrolled.ID.String()
	if _, err := svc.Renew(ctx, id, ""); err != nil {
		t.Fatalf("the first renewal of a live machine's session: %v; want it renewed", err)
	}

	svc.Policy = fleets(map[string]string{})
	if _, err := svc.Renew(ctx, id, ""); !errors.Is(err, ErrMachineLoginEnded) {
		t.Fatalf("the renewal of a delisted machine's session = %v, want ErrMachineLoginEnded", err)
	}
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	if _, err := svc.Renew(ctx, id, ""); err != nil {
		t.Fatalf("the renewal after the account was listed again: %v; want it renewed", err)
	}

	if err := svc.RetireCredential(ctx, cred.ID.String(), "broker"); err != nil {
		t.Fatalf("RetireCredential: %v", err)
	}
	if _, err := svc.Renew(ctx, id, ""); !errors.Is(err, ErrMachineLoginEnded) {
		t.Fatalf("the renewal of a session whose machine login has lapsed = %v, want ErrMachineLoginEnded", err)
	}
}

func TestALossNamesTheTokensOfARetiredLogin(t *testing.T) {
	const person = "ada@example.com"
	for name, loss := range map[string]wire.AccessLoss{
		"a person loses a project":  {Person: person, Project: "ACME"},
		"a person becomes limited":  {Person: person, Limited: true},
		"a project becomes private": {Project: "ACME"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			svc := newService(t)
			credential := machineCredentialFor(t, svc, google.MachineSubject(google.Identity{Account: machineAccountEmail}, "tp-machine"), "tp-machine").ID.String()
			if _, err := svc.Store.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
				values ('one', 'the-token', jsonb_build_object('session', jsonb_build_object('extra', jsonb_build_object('session', 'example-session', 'person', $2::text, 'projects', 'ACME'))), $1, now() + interval '10 minutes')`, credential, person); err != nil {
				t.Fatal(err)
			}
			if err := svc.RetireCredential(ctx, credential, "broker"); err != nil {
				t.Fatalf("RetireCredential: %v", err)
			}
			var active int
			if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from oauth_access_tokens where active`).Scan(&active); err != nil || active != 0 {
				t.Errorf("%d tokens of the retired login are good (%v), want none", active, err)
			}
			tokens := oauthstore.New(svc.Store.Pool)
			loss.ID, loss.RecordedAt = uuid.NewString(), time.Now()
			if err := tokens.EndLost(ctx, []wire.AccessLoss{loss}); err != nil {
				t.Fatalf("EndLost: %v", err)
			}
			if ends, err := tokens.UnwrittenEnds(ctx); err != nil || len(ends) != 1 || !slices.Equal(ends[0].Tokens, []string{"the-token"}) {
				t.Errorf("the loss names the connections %v (%v), want those of the retired login's token", ends, err)
			}
		})
	}
}

func TestAPersonsSignInSessionRenewsOnlyWhileItsSignInIsTraded(t *testing.T) {
	ctx := context.Background()
	const person = "ada@example.com"
	svc := newService(t)
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})

	trade := func(expires time.Time) string {
		t.Helper()
		tx, err := svc.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		credID, err := svc.IssueTokenLoginTx(ctx, tx, TokenLogin{
			Subject: google.PersonSubject(person, machineAccountEmail, "tp-box"), Service: machineFleet,
			Operator: person, Host: "example-project/example-zone-a/example-machine-1",
			TokenExpires: expires, Thumbprint: "tp-box",
			JWK: json.RawMessage(`{"kty":"EC"}`), Expires: expires,
		})
		if err != nil {
			t.Fatalf("IssueTokenLoginTx(a person's sign-in): %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return credID.String()
	}
	credID := trade(time.Now().Add(time.Hour))
	cred, err := svc.CredentialForKey(ctx, credID, "tp-box")
	if err != nil {
		t.Fatalf("CredentialForKey: %v", err)
	}
	operator := person
	before := time.Now()
	enrolled, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "box-1", Operator: &operator, Thumbprint: "tp-person-session"})
	after := time.Now()
	if err != nil {
		t.Fatalf("a person's session enrollment on a machine: %v", err)
	}
	oneLease := func(what string, answered, before, after time.Time) {
		t.Helper()
		recorded := leaseEnd(t, svc, enrolled.ID)
		within(t, "the end of the lease that "+what+" recorded", recorded, before.Add(svc.Lease).Truncate(time.Microsecond), after.Add(svc.Lease))
		if !answered.Equal(recorded) {
			t.Fatalf("%s answered a lease ending %s and recorded one ending %s", what, answered, recorded)
		}
	}
	oneLease("the enrollment", enrolled.LeaseExpires, before, after)
	id := enrolled.ID.String()
	before = time.Now()
	renewed, err := svc.Renew(ctx, id, "")
	after = time.Now()
	if err != nil {
		t.Fatalf("the renewal of a person's sign-in session while its credential is live: %v; want it renewed", err)
	}
	oneLease("the renewal", renewed.LeaseExpires, before, after)

	if _, err := svc.Store.Pool.Exec(ctx, `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, credID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Renew(ctx, id, ""); !errors.Is(err, ErrSignInCredentialEnded) {
		t.Fatalf("the renewal of a person's sign-in session past its credential's expiry = %v, want ErrSignInCredentialEnded", err)
	}

	if again := trade(time.Now().Add(time.Hour)); again != credID {
		t.Fatalf("the person's next trade on the box minted credential %s; want the same row %s moved, so the session renews on", again, credID)
	}
	if _, err := svc.Renew(ctx, id, ""); err != nil {
		t.Fatalf("the renewal after the person's identity was traded again: %v; want it renewed", err)
	}

	svc.Policy = fleets(map[string]string{})
	if _, err := svc.Renew(ctx, id, ""); !errors.Is(err, ErrSignInCredentialEnded) {
		t.Fatalf("the renewal of a person's sign-in session on a delisted box = %v, want ErrSignInCredentialEnded", err)
	}
	svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet})
	if _, err := svc.Renew(ctx, id, ""); err != nil {
		t.Fatalf("the renewal after the box's account was listed again: %v; want it renewed", err)
	}

	approved := uuid.New()
	if _, err := svc.Store.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, $2, 'example-host-devbox', 'tp-approved', '{}'::jsonb, now() + interval '1 hour')`, approved, person); err != nil {
		t.Fatal(err)
	}
	approvedCred, err := svc.CredentialForKey(ctx, approved.String(), "tp-approved")
	if err != nil {
		t.Fatalf("CredentialForKey(a machine login a person approved): %v", err)
	}
	session, err := svc.Create(ctx, approvedCred, Enrollment{Kind: "session", RuntimeID: "devbox-1", Operator: &operator, Thumbprint: "tp-approved-session"})
	if err != nil {
		t.Fatalf("a session under a machine login a person approved: %v", err)
	}
	if err := svc.RetireCredential(ctx, approved.String(), "broker"); err != nil {
		t.Fatalf("RetireCredential: %v", err)
	}
	if _, err := svc.Renew(ctx, session.ID.String(), ""); err != nil {
		t.Fatalf("the renewal of a session under an approved machine login past its expiry: %v; want it renewed", err)
	}
}
