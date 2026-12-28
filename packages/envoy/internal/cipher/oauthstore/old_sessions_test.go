package oauthstore_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func beforeTokenFacts(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `drop function keep_oauth_token_facts() cascade;
		drop table oauth_token_facts;
		drop table sessions_before_token_facts;
		drop index oauth_access_tokens_session;
		drop index oauth_narrowed_access_tokens_session`); err != nil {
		t.Fatalf("put the schema back to its state before the migration: %v", err)
	}
}

func applyTokenFacts(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	migration, err := os.ReadFile("../store/migrations/0075_oauth_token_facts.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(migration)); err != nil {
		t.Fatalf("apply 0075: %v", err)
	}
}

func seedSessions(t *testing.T, pool *pgxpool.Pool, wideSession, widePrincipal string) {
	t.Helper()
	credential := newCredential(t, pool)
	for _, row := range [][]any{
		{`insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 day')`, "bound", workflowPrincipal},
		{`insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 day')`, wideSession, widePrincipal},
		{`insert into pod_session_registrars (session_name, registrar, verified_account, verified_issuer) values ($1, 'system:serviceaccount:example-ns:example-daemon', $2, 'https://issuer.example')`,
			"pod-registered", strings.TrimPrefix(accountPrincipal, "account:")},
		{`insert into pod_session_registrars (session_name, registrar) values ($1, $2)`, "pod-unverified", "system:serviceaccount:example-ns:example-daemon"},
		{`insert into pane_session_registrars (session_name, machine) values ($1, $2)`, "pane-registered", "google:example-fleet@example-project.iam.gserviceaccount.com"},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'session', $1, $1, $4, now(), now(), $1, $2)`, "enrolled", personPrincipal, uuid.NewString(), credential},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'pod', $1, $1, $4, now(), now(), $1, $2)`, "enrolled-by-a-daemon", accountPrincipal + " launched-by " + daemonPrincipal, uuid.NewString(), credential},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'pod', $1, $1, $4, now(), now(), $1, $2)`, "enrolled-for-a-person", accountPrincipal + " pod-uid uid-1 person ada@example.com", uuid.NewString(), credential},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'pod', $1, $1, $4, now(), now(), $1, $2)`, "enrolled-by-nobody", nil, uuid.NewString(), credential},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'pod', 'no-session', 'no-session', $4, now(), now(), $1, $2)`, nil, accountPrincipal, uuid.NewString(), credential},
		{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal)
			values ($3, 'pod', $1, $1, $4, now(), now(), $1, $2)`, "bound", nil, uuid.NewString(), credential},
		{`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, session_id)
			select $2::uuid, id, 'a reason', 'cancelled', 'rules', 60, $1 from enrollments where runtime_id = 'no-session'`, "asked-for", uuid.NewString()},
		{`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, session_id)
			select $2::uuid, id, 'a reason', 'cancelled', 'rules', 60, $1 from enrollments where runtime_id = 'no-session'`, "enrolled", uuid.NewString()},
	} {
		if _, err := pool.Exec(t.Context(), row[0].(string), row[1:]...); err != nil {
			t.Fatalf("seed %v: %v", row[1], err)
		}
	}
	for signature, request := range map[string]string{
		"with-principal":    fmt.Sprintf(`{"session":{"username":%q,"extra":{"session":"token"}}}`, accountPrincipal),
		"without-principal": `{"session":{"username":"","extra":{"session":"token-of-nobody"}}}`,
		"without-session":   fmt.Sprintf(`{"session":{"username":%q,"extra":{}}}`, accountPrincipal),
	} {
		storeToken(t, pool, accessTokens, signature, request)
		storeToken(t, pool, narrowedTokens, signature, strings.ReplaceAll(request, `"token`, `"narrowed`))
	}
}

func marksOf(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select session || ' ' || coalesce(principal, '(none)') from sessions_before_token_facts`)
	if err != nil {
		t.Fatal(err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(marks)
	return marks
}

func TestTheMigrationMarksEverySessionTheBrokerKnowsWithItsPrincipals(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	if marks := marksOf(t, pool); len(marks) != 0 {
		t.Fatalf("a new database marks %q as old, want none", marks)
	}
	beforeTokenFacts(t, pool)
	wideSession, widePrincipal := incompressible(t, 2000), incompressible(t, 2000)
	seedSessions(t, pool, wideSession, widePrincipal)
	s.SetSessionPairs([][2]string{{accountPrincipal, otherPrincipal}})
	hour := time.Now().Add(time.Hour)
	if _, err := s.BindSession(t.Context(), "moved", accountPrincipal, false, hour); err != nil {
		t.Fatalf("the first account claims the session: %v", err)
	}
	storeToken(t, pool, accessTokens, "of-the-first-account", fmt.Sprintf(`{"session":{"username":%q,"extra":{"session":"moved"}}}`, accountPrincipal))
	if from, err := s.BindSession(t.Context(), "moved", otherPrincipal, false, hour); err != nil || from != accountPrincipal {
		t.Fatalf("the paired account took the session from %q (%v), want %s", from, err, accountPrincipal)
	}
	applyTokenFacts(t, pool)
	want := []string{
		wideSession + " " + widePrincipal,
		"asked-for (none)",
		"bound " + workflowPrincipal,
		"enrolled " + personPrincipal,
		"enrolled-by-a-daemon " + accountPrincipal,
		"enrolled-by-nobody (none)",
		"enrolled-for-a-person " + accountPrincipal,
		"moved " + accountPrincipal,
		"moved " + otherPrincipal,
		"narrowed " + accountPrincipal,
		"narrowed-of-nobody (none)",
		"pane-registered google:example-fleet@example-project.iam.gserviceaccount.com",
		"pod-registered " + accountPrincipal,
		"pod-unverified (none)",
		"token " + accountPrincipal,
		"token-of-nobody (none)",
	}
	slices.Sort(want)
	if marks := marksOf(t, pool); !slices.Equal(marks, want) {
		t.Errorf("the migration marked\n%s\nwant\n%s", strings.Join(marks, "\n"), strings.Join(want, "\n"))
	}
	if _, err := s.BindSession(t.Context(), "later", personPrincipal, false, hour); err != nil {
		t.Fatal(err)
	}
	if marks := marksOf(t, pool); len(marks) != len(want) {
		t.Errorf("a session of a later day was marked: %q", marks)
	}
}

func TestOldSessionsAreCountedByKindAndAccount(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	if _, err := pool.Exec(t.Context(), `insert into sessions_before_token_facts (session, principal) values
		('one', $1), ('two', $1), ('moved', $1), ('moved', $2), ('both', $1), ('both', $3), ('four', $3),
		('five', 'consented:ada@example.com:credential'), ('six', 'google:example-fleet@example-project.iam.gserviceaccount.com'),
		('seven', $4), ('eight', 'something-else'), ('nine', null), ('ten', null)`,
		accountPrincipal, otherPrincipal, personPrincipal, workflowPrincipal); err != nil {
		t.Fatal(err)
	}
	got, err := s.CountOldSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := oauthstore.OldSessions{
		Sessions: 11, SeveralPrincipals: 2, NoPrincipal: 2,
		ByKind: map[oauthstore.PrincipalKind]int{
			oauthstore.KindPod: 4, oauthstore.KindPerson: 2, oauthstore.KindSignIn: 1,
			oauthstore.KindMachine: 1, oauthstore.KindWorkflow: 1, oauthstore.KindOther: 1,
		},
		ByAccount: map[string]int{accountPrincipal: 4, otherPrincipal: 1},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("CountOldSessions = %+v, want %+v", got, want)
	}
}
