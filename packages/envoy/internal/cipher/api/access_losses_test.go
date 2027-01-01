package api_test

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lossBob = "bob@example.com"

// lossTokens are the tokens and the grants that a test of the losses holds, by a name that says what each is.
type lossTokens struct {
	*testServer
	pinned context.Context
	names  map[string]string
}

func newLossTokens(t *testing.T, adjust func(*api.Deps)) *lossTokens {
	t.Helper()
	ts := newTestServerWith(t, adjust)
	pinned, err := ts.sessions.PinIssuer(accesscount.Track(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	return &lossTokens{testServer: ts, pinned: pinned, names: map[string]string{}}
}

func personIn(person string, projects ...string) oauthwire.Claims {
	return oauthwire.Claims{Session: "session-of-" + person, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
}

func serviceIn(projects ...string) oauthwire.Claims {
	return oauthwire.Claims{Session: "session-of-a-service", Service: "example-service", ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
}

func machineIn(heldFor string, projects ...string) oauthwire.Claims {
	return oauthwire.Claims{Session: "session-of-a-machine", HeldFor: heldFor, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
}

func (l *lossTokens) token(t *testing.T, name, scope string, claims oauthwire.Claims) string {
	t.Helper()
	client, err := l.sessions.GetClient(l.pinned, oauthwire.ExchangeClientID)
	if err != nil {
		t.Fatal(err)
	}
	session := oauthstore.NewExchangeSession()
	session.SetClaims(claims)
	session.SetDPoPJWKThumbprint("thumbprint-of-" + name)
	session.SetExpiresAt(oauth2.AccessToken, time.Now().Add(time.Hour))
	request := oauth2.NewRequest()
	request.Client, request.Session = client, session
	request.SetRequestedScopes([]string{scope})
	request.GrantScope(scope)
	if err := l.sessions.CreateAccessTokenSession(l.pinned, uuid.NewString(), request); err != nil {
		t.Fatalf("store the token %q: %v", name, err)
	}
	l.names[request.GetID()] = name
	return request.GetID()
}

func (l *lossTokens) grant(t *testing.T, name string, claims oauthwire.Claims) {
	t.Helper()
	l.names[storetest.Grant(t, l.sessions, oauthstore.MintedGrant{Session: claims.Session, Claims: claims, ExpiresAt: time.Now().Add(time.Hour)}).ID] = name
}

type recordLosses func(context.Context, []wire.AccessLoss) error

func (record recordLosses) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
	return record(ctx, losses)
}

func TestAccessLossesUseTheConfiguredSource(t *testing.T) {
	t.Parallel()
	seen := make(chan []wire.AccessLoss, 1)
	l := newLossTokens(t, func(d *api.Deps) {
		d.AccessLosses = recordLosses(func(_ context.Context, losses []wire.AccessLoss) error {
			seen <- losses
			return context.DeadlineExceeded
		})
	})
	hold := newLoss(signInAda, "")
	hold.Held = true
	loss := newLoss(lossBob, "ACME")
	want := []wire.AccessLoss{hold, loss}
	for i := range want {
		want[i].RecordedAt = want[i].RecordedAt.UTC()
	}
	status, body := l.ui(t, http.MethodPost, "/v1/access-losses", wire.AccessLosses{Losses: want})
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "DATABASE_UNAVAILABLE") {
		t.Errorf("losses sent to an unavailable source = %d %s, want 503 DATABASE_UNAVAILABLE", status, body)
	}
	select {
	case got := <-seen:
		if !slices.Equal(got, want) {
			t.Errorf("the source received losses %+v, want %+v in one batch", got, want)
		}
	default:
		t.Error("the configured hold source received no notes")
	}
}

func TestInvalidMarkedAccessLossRejectsWholeBatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		person  string
		project string
		limited bool
		detail  string
	}{
		{name: "no person", detail: "person"},
		{name: "names a project", person: lossBob, project: "ACME", detail: "project"},
		{name: "sets limited", person: lossBob, limited: true, detail: "limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLossTokens(t, func(*api.Deps) {})
			valid := newLoss(signInAda, "")
			invalid := newLoss(tc.person, tc.project)
			valid.Held, invalid.Held, invalid.Limited = true, true, tc.limited

			status, body := l.ui(t, http.MethodPost, "/v1/access-losses", wire.AccessLosses{Losses: []wire.AccessLoss{valid, invalid}})
			if status != http.StatusBadRequest || !strings.Contains(string(body), "INVALID_LOSSES") ||
				!strings.Contains(string(body), "losses[1]") || !strings.Contains(string(body), tc.detail) {
				t.Errorf("batch containing a malformed hold (%s) returned %d %s, want 400 INVALID_LOSSES naming losses[1] and %s",
					tc.name, status, body, tc.detail)
			}
			if stored := l.column(t, `select id::text from access_losses where id in ($1, $2)`, valid.ID, invalid.ID); len(stored) != 0 {
				t.Errorf("the refused batch persisted %v, want no loss rows", stored)
			}
			if held := l.column(t, `select person from person_standing where held and person in ($1, $2)`, signInAda, lossBob); len(held) != 0 {
				t.Errorf("the refused batch held %v, want no holds", held)
			}
		})
	}
}

func TestValidMarkedAccessLossIsStored(t *testing.T) {
	t.Parallel()
	l := newLossTokens(t, func(*api.Deps) {})
	l.token(t, "ada's live token", oauthwire.Scope, personIn(signInAda, "ACME"))
	note := newLoss(signInAda, "")
	note.Held = true

	l.told(t, note)
	wantNames(t, "people held by the marked note", l.column(t, `select person from person_standing where held`), []string{signInAda})
	wantNames(t, "tokens named for cuts", l.toCut(t, note.ID), []string{"ada's live token"})
	wantNames(t, "tokens left live after the hold", l.live(t), []string{"ada's live token"})
}

func (l *lossTokens) told(t *testing.T, losses ...wire.AccessLoss) {
	t.Helper()
	if status, body := l.ui(t, http.MethodPost, "/v1/access-losses", wire.AccessLosses{Losses: losses}); status != http.StatusNoContent {
		t.Fatalf("POST /v1/access-losses = %d %s, want 204", status, body)
	}
}

func (l *lossTokens) named(t *testing.T, query string, args ...any) []string {
	t.Helper()
	var names []string
	for _, id := range l.column(t, query, args...) {
		names = append(names, cmp.Or(l.names[id], id))
	}
	slices.Sort(names)
	return names
}

func (l *lossTokens) live(t *testing.T) []string {
	t.Helper()
	return l.named(t, `select request_id from oauth_access_tokens where active union all select request_id from oauth_narrowed_access_tokens where active
		union all select id::text from result_grants union all select id::text from approve_grants`)
}

func (l *lossTokens) toCut(t *testing.T, loss string) []string {
	t.Helper()
	return l.named(t, `select unnest(tokens) from access_losses where id = $1`, loss)
}

func newLoss(person, project string) wire.AccessLoss {
	return wire.AccessLoss{ID: uuid.NewString(), Person: person, Project: project, RecordedAt: time.Now()}
}

// loses stores loss as the copy of the broker does that Dispatch tells of it.
func (ts *testServer) loses(t *testing.T, loss wire.AccessLoss) {
	t.Helper()
	if err := oauthstore.New(ts.Store.Pool).EndLost(context.WithoutCancel(t.Context()), []wire.AccessLoss{loss}); err != nil {
		t.Errorf("EndLost at the other copy: %v", err)
	}
}

func without(names []string, gone ...string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(gone, name) })
}

func wantNames(t *testing.T, what string, got, want []string) {
	t.Helper()
	if want = slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func TestANoteEndsWhatItNamesOnce(t *testing.T) {
	t.Parallel()
	limited := newLoss(signInAda, "")
	limited.Limited = true
	const endedBefore = "ada in ACME, ended before"
	for _, form := range []struct {
		name   string
		loss   wire.AccessLoss
		ended  []string
		grants []string
		count  accesscount.Name
	}{
		{"a person in a project", newLoss(signInAda, "ACME"), []string{"ada in ACME", "ada in ACME and OTHER", "ada reads ACME"},
			[]string{"ada's result in ACME"}, accesscount.Person(signInAda)},
		{"a person who is limited", limited, []string{"ada in ACME", "ada in ACME and OTHER", "ada in OTHER", "ada without a project", "ada reads ACME",
			"a machine held for ada in ACME", "a machine held for ada in capitals", "a machine held for ada reads OTHER"},
			[]string{"ada's result in ACME", "ada's approval"}, accesscount.Person(signInAda)},
		{"a project", newLoss("", "ACME"), []string{"ada in ACME", "ada in ACME and OTHER", "ada reads ACME", "bob in ACME", "a service in ACME",
			"a machine held for ada in ACME", "a machine held for bob in ACME"},
			[]string{"ada's result in ACME"}, accesscount.Project("ACME")},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			l := newLossTokens(t, func(*api.Deps) {})
			l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
			l.token(t, "ada in ACME and OTHER", oauthwire.Scope, personIn(signInAda, "ACME", "OTHER"))
			l.token(t, "ada in OTHER", oauthwire.Scope, personIn(signInAda, "OTHER"))
			l.token(t, "ada without a project", oauthwire.Scope, oauthwire.Claims{Session: "s", Person: signInAda, ProjectScope: oauthwire.ProjectScopePerson})
			l.token(t, "ada reads ACME", oauthwire.ScopeRead, personIn(signInAda, "ACME"))
			l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
			l.token(t, "bob in OTHER", oauthwire.Scope, personIn(lossBob, "OTHER"))
			l.token(t, "bob reads OTHER", oauthwire.ScopeRead, personIn(lossBob, "OTHER"))
			l.token(t, "a service in ACME", oauthwire.Scope, serviceIn("ACME"))
			l.token(t, "a service in OTHER", oauthwire.Scope, serviceIn("OTHER"))
			l.token(t, "a machine held for ada in ACME", oauthwire.Scope, machineIn(signInAda, "ACME"))
			l.token(t, "a machine held for ada in capitals", oauthwire.Scope, machineIn("Ada@Example.com", "OTHER"))
			l.token(t, "a machine held for ada reads OTHER", oauthwire.ScopeRead, machineIn(signInAda, "OTHER"))
			l.token(t, "a machine held for bob in ACME", oauthwire.Scope, machineIn(lossBob, "ACME"))
			before := l.token(t, endedBefore, oauthwire.Scope, personIn(signInAda, "ACME"))
			expired := l.token(t, "ada in ACME, expired", oauthwire.Scope, personIn(signInAda, "ACME"))
			l.grant(t, "ada's result in ACME", personIn(signInAda, "ACME"))
			l.grant(t, "bob's result in OTHER", personIn(lossBob, "OTHER"))
			credential, _ := l.mintLauncherCredential(t, signInAda, "example-host")
			approval, err := l.sessions.CreateApproveGrant(l.pinned, oauthstore.MintedGrant{ID: uuid.NewString(), Scopes: []string{},
				Claims:      oauthwire.Claims{Session: "s", Person: signInAda, ProjectScope: oauthwire.ProjectScopePerson},
				EntryDigest: strings.Repeat("a", 64), ExpiresAt: time.Now().Add(time.Hour)}, credential, "example placeholder")
			if err != nil {
				t.Fatal(err)
			}
			l.names[approval.ID] = "ada's approval"
			for _, change := range []string{
				`update oauth_access_tokens set active = false where request_id = '` + before + `'`,
				`update oauth_access_tokens set active = false, expires_at = now() - interval '2 minutes' where request_id = '` + expired + `'`,
				`delete from oauth_access_tokens where credential_id is not null`,
			} {
				if _, err := l.Store.Pool.Exec(t.Context(), change); err != nil {
					t.Fatal(err)
				}
			}
			all := l.live(t)

			l.told(t, form.loss)
			left := without(all, append(form.ended, form.grants...)...)
			wantNames(t, "live after the note", l.live(t), left)
			wantNames(t, "tokens whose connections are to be cut", l.toCut(t, form.loss.ID), append([]string{endedBefore}, form.ended...))
			if kept, found, err := l.Store.KeptMemberKind(t.Context(), signInAda); err != nil || found != form.loss.Limited || found && kept.Kind != projectaccess.MemberRestricted {
				t.Errorf("the kept member kind after the note = %+v, %t, %v; want one, %s, only after a note that limits the person", kept, found, err, projectaccess.MemberRestricted)
			}

			l.token(t, "a new one of ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
			l.told(t, form.loss)
			wantNames(t, "live after the note came again", l.live(t), append(left, "a new one of ada in ACME"))
			wantNames(t, "tokens to be cut after the note came again", l.toCut(t, form.loss.ID), append([]string{endedBefore}, form.ended...))
			if count, err := accesscount.Read(t.Context(), l.Store.Pool, form.count); err != nil || count[form.count] != 1 {
				t.Errorf("the count of %v after the note came twice is %d (%v), want 1", form.count, count[form.count], err)
			}
		})
	}
}

func TestALossFindsTheAddressInAnySpelling(t *testing.T) {
	t.Parallel()
	for name, spelled := range map[string]string{"small letters": signInAda, "capitals": " ADA@Example.com"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLossTokens(t, func(*api.Deps) {})
			l.token(t, "small letters", oauthwire.Scope, personIn(signInAda, "ACME"))
			l.token(t, "capitals", oauthwire.Scope, personIn("Ada@Example.com", "ACME"))
			l.token(t, "capitals that read", oauthwire.ScopeRead, personIn("Ada@Example.com", "ACME"))
			l.token(t, "a soft hyphen", oauthwire.Scope, personIn("ada@exam\u00adple.com", "ACME"))
			l.grant(t, "a grant in capitals", personIn("Ada@Example.com", "ACME"))
			l.told(t, newLoss(spelled, "ACME"))
			wantNames(t, "live after the note", l.live(t), []string{"a soft hyphen"})
		})
	}
}

// longName is random, since PostgreSQL compresses a text before it measures the entry of an index.
func longName(t *testing.T) string {
	t.Helper()
	name := make([]byte, 4096)
	if _, err := rand.Read(name); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(name)
}

func TestAnOddNoteHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	l := newLossTokens(t, func(*api.Deps) {})
	l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
	l.token(t, "ada in OTHER", oauthwire.Scope, personIn(signInAda, "OTHER"))
	l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
	l.token(t, "a service in ACME", oauthwire.Scope, serviceIn("ACME"))
	l.token(t, "a service without a project", oauthwire.Scope, serviceIn())
	limited, noID, both := newLoss("", "ACME"), newLoss("", "ACME"), newLoss(lossBob, "ACME")
	limited.Limited, noID.ID, both.Limited = true, "the third", true
	longLimited := newLoss(longName(t), "")
	longLimited.Limited = true
	l.told(t, newLoss("", "UNKNOWN"), newLoss("carol example.com, twice", ""), newLoss("  ", "ACME"), newLoss("\t", ""), newLoss("", ""),
		newLoss(lossBob+"\x00", ""), newLoss("", "ACME\x00"), limited, noID, both,
		newLoss(longName(t), ""), longLimited, newLoss("", longName(t)), newLoss(signInAda, "ACME"))
	wantNames(t, "live after odd losses and one of ada in ACME", l.live(t),
		[]string{"ada in OTHER", "bob in ACME", "a service in ACME", "a service without a project"})

	many := make([]wire.AccessLoss, wire.MaxAccessLosses+1)
	for i := range many {
		many[i] = newLoss(lossBob, "")
	}
	for name, body := range map[string]any{
		"no loss": wire.AccessLosses{}, "too many losses": wire.AccessLosses{Losses: many}, "a list": []string{}, "a field that no loss has": map[string]any{"losses": []map[string]string{{"team": "a"}}},
	} {
		if status, answer := l.ui(t, http.MethodPost, "/v1/access-losses", body); status != http.StatusBadRequest || !strings.Contains(string(answer), "INVALID_LOSSES") {
			t.Errorf("a body with %s = %d %s, want 400 INVALID_LOSSES", name, status, answer)
		}
	}
	if bob := l.live(t); !slices.Contains(bob, "bob in ACME") {
		t.Errorf("live after the refused bodies: %q, want bob's token among them", bob)
	}
}

// statementCount counts the statements that a pool sends, each one of a batch for itself.
type statementCount struct{ atomic.Int64 }

func (c *statementCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.Add(1)
	return ctx
}
func (*statementCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (*statementCount) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}
func (c *statementCount) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
	c.Add(1)
}
func (*statementCount) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func newCountedLossTokens(t *testing.T) (*lossTokens, *statementCount) {
	t.Helper()
	count := &statementCount{}
	return newLossTokens(t, func(d *api.Deps) {
		traced, err := store.Open(testwait.Context(t), d.MachineLogin.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = count })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(traced.Close)
		d.MachineLogin.Store = traced
		withProvider(t, nil)(d)
	}), count
}

// toldInTime counts the statements too, since a database that is near answers many of them in time. The
// time is shorter than what the route has (wire.LossesDeadline), which is for a slow database.
func (l *lossTokens) toldInTime(t *testing.T, count *statementCount, losses ...wire.AccessLoss) {
	t.Helper()
	const most = 15
	before, began := count.Load(), time.Now()
	l.told(t, losses...)
	if took := time.Since(began); took >= wire.RelayedDeadline {
		t.Errorf("the note of %d losses took %s, want less than %s", len(losses), took, wire.RelayedDeadline)
	}
	if sent := count.Load() - before; sent == 0 || sent > most {
		t.Errorf("the note of %d losses took %d statements, want 1 to %d however many losses and tokens there are", len(losses), sent, most)
	}
}

func TestTwoHundredLossesEndInTime(t *testing.T) {
	t.Parallel()
	l, count := newCountedLossTokens(t)
	var losses []wire.AccessLoss
	for i := range 200 {
		project := fmt.Sprintf("LOST%d", i)
		l.token(t, project, oauthwire.Scope, personIn(signInAda, project))
		losses = append(losses, newLoss(signInAda, project))
	}
	l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
	l.toldInTime(t, count, losses...)
	wantNames(t, "live after 200 losses", l.live(t), []string{"ada in ACME"})
}

func TestAThousandTokensOfOneLossEndInTime(t *testing.T) {
	t.Parallel()
	l, count := newCountedLossTokens(t)
	one := l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
	l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
	for _, table := range []string{"oauth_access_tokens (signature, request_id, request, expires_at) select 'plain-'||i, 'plain-'||i, request, expires_at",
		"oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) select 'narrowed-'||i, 'narrowed-'||i, request, expires_at, 'k'"} {
		if _, err := l.Store.Pool.Exec(t.Context(), `insert into `+table+` from oauth_access_tokens, generate_series(1, 500) i where request_id = $1`, one); err != nil {
			t.Fatal(err)
		}
	}
	loss := newLoss(signInAda, "ACME")
	l.toldInTime(t, count, loss)
	wantNames(t, "live after one loss", l.live(t), []string{"bob in ACME"})
	if cut := l.toCut(t, loss.ID); len(cut) != 1001 {
		t.Errorf("%d tokens are to be cut, want 1001", len(cut))
	}
}

func TestLossesAndSignInsNeverBlockEachOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := newLossTokens(t, func(*api.Deps) {})
	credential, _ := l.mintLauncherCredential(t, signInAda, "example-host")
	l.signIn(t, signInAda, adaBoxOne, signInFleetOne)
	signIn := l.personSignIns(t, signInAda)[0].SignInID
	model := l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
	pool := l.Store.Pool
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
		select md5(i::text), 'copy-'||i, jsonb_set(request, '{session,jwk_thumbprint}', to_jsonb($2::text)), $3, expires_at
		from oauth_access_tokens, generate_series(1, 400) i where request_id = $1`, model, adaBoxOne, credential)
	enders := map[string]func(pgx.Tx) error{
		"a revoked sign-in": func(tx pgx.Tx) error {
			_, err := store.RevokePersonSignInTx(ctx, tx, signIn, signInAda)
			return err
		},
		"a revoked machine login": func(tx pgx.Tx) error {
			_, err := oauthstore.EndCredential(ctx, tx, credential)
			return err
		},
	}
	for round := range 15 {
		exec(`update oauth_access_tokens set active = true`)
		exec(`update person_signins set revoked_at = null`)
		start, done := make(chan struct{}), make(chan error, 2+len(enders))
		for _, loss := range []wire.AccessLoss{newLoss("", "ACME"), newLoss(signInAda, "")} {
			go func() {
				<-start
				err := l.sessions.EndLost(ctx, []wire.AccessLoss{loss})
				if err != nil {
					err = fmt.Errorf("a loss of %s%s: %w", loss.Person, loss.Project, err)
				}
				done <- err
			}()
		}
		for name, end := range maps.All(enders) {
			go func() {
				<-start
				err := pgx.BeginFunc(ctx, pool, end)
				if err != nil {
					err = fmt.Errorf("%s: %w", name, err)
				}
				done <- err
			}()
		}
		close(start)
		for range cap(done) {
			if err := testwait.Receive(t, "an end of tokens", done); err != nil {
				t.Errorf("round %d: %v", round, err)
			}
		}
		if live := l.live(t); len(live) != 0 {
			t.Fatalf("round %d left %d tokens live, want none", round, len(live))
		}
	}
}
