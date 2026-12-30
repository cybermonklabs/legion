package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

type enrolledBox struct {
	svc  *enroll.Service
	cred enroll.Credential
	enr  enroll.Enrollment
}

func (f *signInFixture) enrolsBox(t *testing.T, key *ecdsa.PrivateKey, session string) enrolledBox {
	t.Helper()
	svc, err := enroll.New(&enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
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

func (f *signInFixture) machineEnrols(t *testing.T, machine google.GoogleEntry, key *ecdsa.PrivateKey, session string) {
	t.Helper()
	svc, err := enroll.New(&enroll.Service{Store: &store.Store{Pool: f.pool}, Lease: time.Hour, Sessions: f.store,
		Subjects: f.config.Registry, Policy: f.config.Registry.Policy()}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	subject := google.MachineSubject(google.Identity{Account: machine.Account}, thumbprint(t, key))
	cred := enroll.Credential{ID: uuid.MustParse(f.newCredential(t)), Service: &machine.Service, Subject: &subject, Host: "example-host"}
	if _, err := svc.Create(t.Context(), cred, enroll.Enrollment{
		Kind: "session", RuntimeID: "runtime-" + session, Thumbprint: thumbprint(t, key), SessionID: &session,
	}); err != nil {
		t.Fatalf("the machine %s enrols its session: %v", machine.Account, err)
	}
	if got, want := f.holderOf(t, session), google.Principal(machine.Account); got != want {
		t.Fatalf("the name %s is held by %q, want the machine that enrolled it, %q", session, got, want)
	}
}

func (f *signInFixture) holderOf(t *testing.T, session string) string {
	t.Helper()
	var principal string
	if err := f.pool.QueryRow(context.Background(),
		`select coalesce((select principal from oauth_session_bindings where session = $1), '')`, session).Scan(&principal); err != nil {
		t.Fatalf("read the holder of %s: %v", session, err)
	}
	return principal
}

func (f *signInFixture) boxTrade(t *testing.T, account, session string) url.Values {
	t.Helper()
	form := exchangeForm(f.machineToken(t, account, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, session)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	return form
}

// If this test fails because it is brittle, delete it.
func TestABoxWritesUnderItsSessionNameWithTheKeyItsPersonEnrolled(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	box := newKey(t)
	const session = "box-session"
	f.enrolsBox(t, box, session)

	token := f.exchanged(t, f.boxTrade(t, signInMachine, session), box)
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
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
		f.exchanged(t, f.boxTrade(t, signInMachine, other), second)
	})

	t.Run("the key of an enrollment its launcher revoked", func(t *testing.T) {
		const session = "box-revoked"
		key := newKey(t)
		box := f.enrolsBox(t, key, session)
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

func TestOnlyAMachinesPersonlessTradeWritesWithTheKey(t *testing.T) {
	t.Parallel()
	const (
		holdersMachine = "example-ada-box@example-project.iam.gserviceaccount.com"
		othersMachine  = "example-mallory-box@example-project.iam.gserviceaccount.com"
		jobBoxMachine  = "example-job-box@example-project.iam.gserviceaccount.com"
		otherFleet     = "example-other-fleet@example-project.iam.gserviceaccount.com"
		personlessPod  = "system:serviceaccount:example-ns:example-personless"
		session        = "box-trades-of-every-kind"
	)
	access := newFakeAccess()
	access.sees[person] = []string{project}
	access.sees[otherPerson] = []string{project}
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access },
		listing([]kubernetes.AccountEntry{{Account: personlessPod}}, nil,
			google.GoogleEntry{Account: signInMachine, Service: signInFleet},
			google.GoogleEntry{Account: otherFleet, Service: "example-other-fleet"},
			google.GoogleEntry{Account: holdersMachine, Service: "example-ada-fleet", Project: project, Person: person},
			google.GoogleEntry{Account: othersMachine, Service: "example-mallory-fleet", Project: project, Person: otherPerson},
			google.GoogleEntry{Account: jobBoxMachine, Service: "example-job-fleet", Job: jobList(t, project)}))
	key := newKey(t)
	f.enrolsBox(t, key, session)
	f.registers(t, personlessPod, "pod-uid-personless", session)

	for _, trade := range []struct {
		name string
		form url.Values
	}{
		{"a machine whose entry names the name's holder", f.boxTrade(t, holdersMachine, session)},
		{"a machine whose entry names another person", f.boxTrade(t, othersMachine, session)},
		{"a job entry's machine, which names no person and writes to its projects", f.boxTrade(t, jobBoxMachine, session)},
		{"a pod whose entry names no person", exchangeForm(f.podTokenOf(t, personlessPod, "pod-uid-personless"), oauthwire.SubjectTokenTypeKubernetes, session)},
	} {
		t.Run(trade.name, func(t *testing.T) {
			status, body := f.exchange(t, trade.form, key)
			refusedTheName(t, status, body, session)
		})
	}
	f.exchanged(t, f.boxTrade(t, signInMachine, session), key)
	t.Run("another listed fleet that names no person, with the enrolled key", func(t *testing.T) {
		f.exchanged(t, f.boxTrade(t, otherFleet, session), key)
	})
	if got, want := f.holderOf(t, session), exchange.PersonPrincipal(person); got != want {
		t.Fatalf("the name %s is held by %q, want %q still", session, got, want)
	}
}

func TestTheHoldersDispatchHoldStopsTheBoxsTokens(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person)
	f := newSignInFixtureWith(t, d.configure)
	key := newKey(t)
	const session = "box-held-person"
	f.enrolsBox(t, key, session)
	ctx := context.Background()

	token := f.exchanged(t, f.boxTrade(t, signInMachine, session), key)
	answer, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !answer.Active || answer.Held || answer.Person != "" {
		t.Fatalf("Introspect of the box's token before the hold = %+v, %v; want active, not held and naming no person", answer, err)
	}

	d.hold(person)
	status, body := f.exchange(t, f.boxTrade(t, signInMachine, session), key)
	refusedTheName(t, status, body, session)
	answer, err = f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !answer.Active || !answer.Held || answer.Person != "" {
		t.Fatalf("Introspect of the box's earlier token while Dispatch holds %s = %+v, %v; want active and held, naming no person", person, answer, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnlyTheEnrolledKeyAsksTheHoldersHold(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person)
	f := newSignInFixtureWith(t, d.configure)
	ctx := context.Background()
	const lapsed, kept = "box-lapsed-keyless", "box-hold-unkept"
	f.enrolsBox(t, newKey(t), lapsed)
	key := newKey(t)
	f.enrolsBox(t, key, kept)

	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 minute' where session = $1`, lapsed); err != nil {
		t.Fatalf("lapse the hold: %v", err)
	}
	token := f.exchanged(t, f.boxTrade(t, signInMachine, lapsed), newKey(t))
	if got, want := f.holderOf(t, lapsed), google.Principal(signInMachine); got != want {
		t.Fatalf("the lapsed name %s is held by %q after a trade without the key, want %q: main's rule gives a lapsed name to its claimant", lapsed, got, want)
	}
	d.hold(person)
	answer, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !answer.Active || answer.Held {
		t.Fatalf("Introspect of the keyless trade's token while Dispatch holds %s = %+v, %v; want active and not held: the trade was not the holder's key", person, answer, err)
	}

	d.loseStore()
	status, body := f.exchange(t, f.boxTrade(t, signInMachine, kept), newKey(t))
	refusedTheName(t, status, body, kept)
	status, body = f.exchange(t, f.boxTrade(t, signInMachine, kept), key)
	refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked whether the holder of this session name is held")
	if description, _ := body["error_description"].(string); strings.Contains(description, person) {
		t.Errorf("the refusal while the hold cannot be kept says %q, which names the holder %s", description, person)
	}

	d.refuseAccount()
	status, body = f.exchange(t, f.boxTrade(t, signInMachine, kept), key)
	expectTrade(t, "the box's trade with its key while Dispatch refuses the broker's account", status, body, http.StatusInternalServerError, "server_error", refusedAccount)
	status, body = f.exchange(t, f.boxTrade(t, signInMachine, kept), newKey(t))
	refusedTheName(t, status, body, kept)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestABoxsWriteUnderItsSessionNameIsLogged(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newSignInFixture(t)
	key := newKey(t)
	const session = "box-logged"
	box := f.enrolsBox(t, key, session)
	const line = "broker: the token exchange wrote under a session name with the key of its holder's own enrollment of it"
	written := func() []map[string]string {
		var lines []map[string]string
		for _, record := range capture.Records() {
			if record.Message != line {
				continue
			}
			attrs := map[string]string{"level": record.Level.String()}
			record.Attrs(func(a slog.Attr) bool {
				attrs[a.Key] = a.Value.String()
				return true
			})
			lines = append(lines, attrs)
		}
		return lines
	}

	status, body := f.exchange(t, f.boxTrade(t, signInMachine, session), newKey(t))
	refusedTheName(t, status, body, session)
	if got := written(); len(got) != 0 {
		t.Fatalf("a refused trade wrote %d lines %q, want none: %v", len(got), line, got)
	}

	f.exchanged(t, f.boxTrade(t, signInMachine, session), key)
	got := written()
	want := map[string]string{
		"level": "INFO", "session": session, "holder": exchange.PersonPrincipal(person),
		"principal": google.Principal(signInMachine), "enrollment": box.enr.ID.String(),
	}
	if len(got) != 1 || !maps.Equal(got[0], want) {
		t.Fatalf("the admitted trade wrote %v, want one line %q with %v", got, line, want)
	}
}

func TestTheConfigurationAndALapsedHoldKeepTheirOwnRules(t *testing.T) {
	t.Parallel()
	const (
		reservingPod = "system:serviceaccount:example-ns:example-reserving"
		fixedMachine = "example-fixed@example-project.iam.gserviceaccount.com"
		reservedName = "box-reserved"
		fixedName    = "box-fixed"
		lapsedName   = "box-lapsed-hold"
	)
	ctx := context.Background()
	f := newSignInFixtureWith(t, func(*oauth.Config) {},
		listing([]kubernetes.AccountEntry{{Account: reservingPod, Session: reservedName}}, nil,
			google.GoogleEntry{Account: signInMachine, Service: signInFleet},
			google.GoogleEntry{Account: fixedMachine, Service: "example-fixed-fleet", Session: fixedName}))
	keys := map[string]*ecdsa.PrivateKey{}
	for _, name := range []string{reservedName, fixedName, lapsedName} {
		keys[name] = newKey(t)
		f.enrolsBox(t, keys[name], name)
	}

	t.Run("a name an entry fixes for another principal", func(t *testing.T) {
		status, body := f.exchange(t, f.boxTrade(t, signInMachine, reservedName), keys[reservedName])
		refusedTheName(t, status, body, reservedName)
		if got, want := f.holderOf(t, reservedName), exchange.PersonPrincipal(person); got != want {
			t.Errorf("the name %s is held by %q after the refusal, want %q still", reservedName, got, want)
		}
	})

	t.Run("a machine whose entry fixes the name", func(t *testing.T) {
		f.exchanged(t, f.boxTrade(t, fixedMachine, fixedName), keys[fixedName])
		if got, want := f.holderOf(t, fixedName), google.Principal(fixedMachine); got != want {
			t.Errorf("the name %s is held by %q after the fixed claim, want %q: a fixed claim takes the name as its entry says, and the enrolled key does not keep it the person's", fixedName, got, want)
		}
	})

	t.Run("a name whose hold lapsed while its holder's enrollment is live", func(t *testing.T) {
		if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 minute' where session = $1`, lapsedName); err != nil {
			t.Fatalf("lapse the hold: %v", err)
		}
		f.exchanged(t, f.boxTrade(t, signInMachine, lapsedName), keys[lapsedName])
		if got, want := f.holderOf(t, lapsedName), exchange.PersonPrincipal(person); got != want {
			t.Errorf("the name %s is held by %q after the box's trade, want %q: the enrollment keeps a lapsed name its holder's", lapsedName, got, want)
		}
		var live bool
		if err := f.pool.QueryRow(ctx, `select expires_at > now() from oauth_session_bindings where session = $1`, lapsedName).Scan(&live); err != nil || !live {
			t.Errorf("the hold on %s is live = %t (%v) after the box's trade, want it renewed", lapsedName, live, err)
		}
	})
}
