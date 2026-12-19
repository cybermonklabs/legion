// enrolled_key_test.go is the one way a trade writes under a session name another principal
// holds and leaves it theirs: a machine's own trade whose token names no person, with a DPoP proof
// signed with the key the holder's own live session enrollment of that name holds
// (oauthstore.ExchangeClaim.Key). A person's launcher enrols a box's key under the box's session
// name, which binds the name to the person, and the box then trades its machine's Google identity
// under that name. Every other process of the machine holds the same identity token and not the
// key, and is refused.
package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// enrolledBox is a person's box as its host's launcher enrols it: the enrollment service over the
// fixture's database, the person's launcher credential, and the enrollment of the box's key under
// the box's own session name.
type enrolledBox struct {
	svc  *enroll.Service
	cred enroll.Credential
	enr  enroll.Enrollment
}

// enrolsBox enrols key under session with a launcher credential of person, as a host's helper
// enrols a box it starts for that session (enroll.Service.Create): the name is then person's.
func (f *signInFixture) enrolsBox(t *testing.T, key *ecdsa.PrivateKey, session string) enrolledBox {
	t.Helper()
	svc := &enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}
	operator := person
	cred := enroll.Credential{ID: uuid.MustParse(f.newCredential(t)), Operator: &operator, Host: "example-host"}
	enr, err := svc.Create(context.Background(), cred, enroll.Enrollment{
		Kind: "session", RuntimeID: "session-" + session, Thumbprint: thumbprint(t, key), SessionID: &session,
	})
	if err != nil {
		t.Fatalf("the person's launcher enrols the box's key under %s: %v", session, err)
	}
	if got, want := f.holderOf(t, session), exchange.PersonPrincipal(person); got != want {
		t.Fatalf("the name %s is held by %q after the box's enrollment, want %q: the enrollment binds its name to its person", session, got, want)
	}
	return enrolledBox{svc: svc, cred: cred, enr: enr}
}

// holderOf is the principal oauth_session_bindings records for session, "" for none.
func (f *signInFixture) holderOf(t *testing.T, session string) string {
	t.Helper()
	var principal string
	if err := f.pool.QueryRow(context.Background(),
		`select coalesce((select principal from oauth_session_bindings where session = $1), '')`, session).Scan(&principal); err != nil {
		t.Fatalf("read the holder of %s: %v", session, err)
	}
	return principal
}

// boxTrade is the machine's own trade as the box's client sends it: account's Google identity
// token under session, declining the launcher credential.
func (f *signInFixture) boxTrade(t *testing.T, account, session string) url.Values {
	t.Helper()
	form := exchangeForm(f.machineToken(t, account, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	return form
}

// TestABoxWritesUnderItsSessionNameWithTheKeyItsPersonEnrolled: the box trades its machine's
// identity under the session name its person's enrollment holds, proved with the key that
// enrollment holds, and is answered a token of that session that names the machine's fleet and
// no person. The name stays the person's.
func TestABoxWritesUnderItsSessionNameWithTheKeyItsPersonEnrolled(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	box := newKey(t)
	const session = "box-session"
	f.enrolsBox(t, box, session)

	token := f.exchanged(t, f.boxTrade(t, signInMachine, session), box)
	answer, err := f.provider.Introspect(context.Background(), token)
	if err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	if !answer.Active || answer.Session != session || answer.Person != "" || answer.Service != signInFleet {
		t.Fatalf("Introspect = %+v, want a live token of %s naming the fleet %s and no person: the trade's own claims, and nothing of the enrollment's person", answer, session, signInFleet)
	}
	if answer.Thumbprint != thumbprint(t, box) {
		t.Errorf("Introspect answered thumbprint %q, want the box's enrolled key %q", answer.Thumbprint, thumbprint(t, box))
	}
	if got, want := f.holderOf(t, session), exchange.PersonPrincipal(person); got != want {
		t.Fatalf("the name %s is held by %q after the box's trade, want %q still: the trade writes under the name and takes it from nobody", session, got, want)
	}
}

// TestOnlyTheKeyAPersonEnrolledUnderTheNameWritesUnderIt holds the write to the one key the
// holder put under the name. Each arm is refused the name as any other principal is, and leaves it
// as it was: a process of the same machine with a key of its own, the person's key of another
// session, a key whose enrollment has ended or lapsed, a key under the name no enrollment of the
// holder's binds, a name the configuration holds, and a name that moved to another holder.
func TestOnlyTheKeyAPersonEnrolledUnderTheNameWritesUnderIt(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	ctx := context.Background()
	refused := func(t *testing.T, key *ecdsa.PrivateKey, session string) {
		t.Helper()
		status, body := f.exchange(t, f.boxTrade(t, signInMachine, session), key)
		refusedTheName(t, status, body, session)
		if got, want := f.holderOf(t, session), exchange.PersonPrincipal(person); got != want {
			t.Errorf("the name %s is held by %q after the refusal, want %q still", session, got, want)
		}
	}

	t.Run("a process of the machine with a key of its own", func(t *testing.T) {
		const session = "box-own-key"
		f.enrolsBox(t, newKey(t), session)
		refused(t, newKey(t), session)
	})

	t.Run("the key the person enrolled under another session", func(t *testing.T) {
		const session, other = "box-first", "box-second"
		f.enrolsBox(t, newKey(t), session)
		second := newKey(t)
		f.enrolsBox(t, second, other)
		refused(t, second, session)
		// Control: the same key writes under the name it was enrolled under.
		f.exchanged(t, f.boxTrade(t, signInMachine, other), second)
	})

	t.Run("the key of an enrollment its launcher revoked", func(t *testing.T) {
		const session = "box-revoked"
		key := newKey(t)
		box := f.enrolsBox(t, key, session)
		// Control: the key writes while the enrollment is live.
		f.exchanged(t, f.boxTrade(t, signInMachine, session), key)
		if err := box.svc.Revoke(ctx, box.cred, box.enr.ID.String(), "launcher"); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		refused(t, key, session)
	})

	t.Run("the key of an enrollment whose lease lapsed", func(t *testing.T) {
		const session = "box-lapsed"
		key := newKey(t)
		box := f.enrolsBox(t, key, session)
		if _, err := f.pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 minute' where id = $1`, box.enr.ID); err != nil {
			t.Fatalf("lapse the enrollment's lease: %v", err)
		}
		refused(t, key, session)
	})

	t.Run("the key under the name of an enrollment the name's holder did not make", func(t *testing.T) {
		// No route makes this row: Create binds an enrollment's name to the principal that made
		// it and refuses one another principal holds. It is written by hand to show that the
		// holder's own enrollment, and not any enrollment of the name, is what admits the key.
		const session = "box-other-principal"
		key := newKey(t)
		box := f.enrolsBox(t, key, session)
		if _, err := f.pool.Exec(ctx, `update enrollments set carry_principal = $2 where id = $1`,
			box.enr.ID, exchange.PersonPrincipal(otherPerson)); err != nil {
			t.Fatalf("rewrite the enrollment's principal: %v", err)
		}
		refused(t, key, session)
	})

	t.Run("a name the configuration holds", func(t *testing.T) {
		const session = "box-pinned"
		key := newKey(t)
		f.enrolsBox(t, key, session)
		if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = 'infinity' where session = $1`, session); err != nil {
			t.Fatalf("hold the name with no expiry: %v", err)
		}
		refused(t, key, session)
	})

	t.Run("a name that moved from the person to another holder", func(t *testing.T) {
		// As a declared handover moves a name from a person to a pod's account: the person's
		// enrollment of the name is no longer the holder's, and its key admits nothing.
		const session = "box-handed-over"
		key := newKey(t)
		f.enrolsBox(t, key, session)
		moved := kubernetes.Principal(otherAccount)
		if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set principal = $2 where session = $1`, session, moved); err != nil {
			t.Fatalf("move the name to another holder: %v", err)
		}
		status, body := f.exchange(t, f.boxTrade(t, signInMachine, session), key)
		refusedTheName(t, status, body, session)
		if got := f.holderOf(t, session); got != moved {
			t.Errorf("the name %s is held by %q after the refusal, want %q still", session, got, moved)
		}
	})
}

// TestOnlyAMachinesPersonlessTradeWritesWithTheKey: the enrolled key admits a machine's own trade
// whose token names no person, and nothing else. A machine whose entry names a person, the holder
// or anyone else, mints tokens acting for that person, and a pod's token is another kind of
// credential; each is refused the holder's name with the same key, as any other principal is.
// Control: the fleet whose entry names no person writes under the name with that key.
func TestOnlyAMachinesPersonlessTradeWritesWithTheKey(t *testing.T) {
	t.Parallel()
	const (
		holdersMachine = "example-ada-box@example-project.iam.gserviceaccount.com"
		othersMachine  = "example-mallory-box@example-project.iam.gserviceaccount.com"
		personlessPod  = "system:serviceaccount:example-ns:example-personless"
		session        = "box-trades-of-every-kind"
	)
	access := newFakeAccess()
	access.sees[person] = []string{project}
	access.sees[otherPerson] = []string{project}
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access },
		listing([]kubernetes.AccountEntry{{Account: personlessPod}}, nil,
			google.GoogleEntry{Account: signInMachine, Service: signInFleet},
			google.GoogleEntry{Account: holdersMachine, Service: "example-ada-fleet", Project: project, Person: person},
			google.GoogleEntry{Account: othersMachine, Service: "example-mallory-fleet", Project: project, Person: otherPerson}))
	key := newKey(t)
	f.enrolsBox(t, key, session)
	// The pod is registered for the name, so what refuses it is the claim alone.
	f.registers(t, personlessPod, "pod-uid-personless", session)

	for _, trade := range []struct {
		name string
		form url.Values
	}{
		{"a machine whose entry names the name's holder", f.boxTrade(t, holdersMachine, session)},
		{"a machine whose entry names another person", f.boxTrade(t, othersMachine, session)},
		{"a pod whose entry names no person", exchangeForm(f.podTokenOf(t, personlessPod, "pod-uid-personless"), oauthwire.SubjectTokenTypeKubernetes, session)},
	} {
		t.Run(trade.name, func(t *testing.T) {
			status, body := f.exchange(t, trade.form, key)
			refusedTheName(t, status, body, session)
		})
	}
	f.exchanged(t, f.boxTrade(t, signInMachine, session), key)
	if got, want := f.holderOf(t, session), exchange.PersonPrincipal(person); got != want {
		t.Fatalf("the name %s is held by %q, want %q still", session, got, want)
	}
}
