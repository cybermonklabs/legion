package oauthstore_test

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const tokenFactsMigration = "../store/migrations/0075_oauth_token_facts.up.sql"

func beforeTokenFacts(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `drop function if exists number_oauth_uses(integer);
		drop function if exists mark_oauth_use() cascade;
		drop function if exists keep_issued_oauth_use(text,text,text,text,text,text,text[],timestamptz,boolean) cascade;
		drop function if exists record_oauth_use(text,text,text,text,text,text,text[],timestamptz,text,text[],boolean) cascade;
		drop function if exists append_oauth_use(jsonb,boolean) cascade;
		drop function if exists oauth_use_issued(bigint);
		drop function if exists oauth_use_row(jsonb);
		drop function if exists oauth_use_digest(jsonb);
		drop function if exists lock_oauth_token_facts();
		drop function if exists retain_oauth_historical_principals() cascade;
		drop function if exists refuse_oauth_use_change() cascade;
		drop function if exists oauth_use_projects(jsonb);
		drop function if exists oauth_token_requested_at(text);
		drop table if exists oauth_token_facts_delivery,oauth_dispatch_own_uses,oauth_confirmed_uses,oauth_pending_seals,oauth_restore_closures,oauth_use_costs,oauth_use_restores,oauth_use_restore_steps,oauth_historical_principals,oauth_unnumbered_uses`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `drop function keep_oauth_token_facts() cascade;
		drop table oauth_token_facts;
		drop table sessions_before_token_facts;
		drop index oauth_access_tokens_session;
		drop index oauth_narrowed_access_tokens_session`); err != nil {
		t.Fatalf("put the schema back to its state before the migration: %v", err)
	}
}

func applyTokenFacts(t testing.TB, pool *pgxpool.Pool) {
	t.Helper()
	migration, err := os.ReadFile(tokenFactsMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(migration)); err != nil {
		t.Fatalf("apply 0075: %v", err)
	}
}

const (
	fleetMachine  = "google:example-fleet@example-project.iam.gserviceaccount.com"
	secondMachine = "google:example-box@example-project.iam.gserviceaccount.com"
)

func seedSessions(t *testing.T, pool *pgxpool.Pool, wideSession, widePrincipal string) {
	t.Helper()
	credential := newCredential(t, pool)
	for _, row := range [][]any{
		{`insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 day')`, "bound", workflowPrincipal},
		{`insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, now() + interval '1 day')`, wideSession, widePrincipal},
		{`insert into pod_session_registrars (session_name, registrar, verified_account, verified_issuer) values ($1, 'system:serviceaccount:example-ns:example-daemon', $2, 'https://issuer.example')`,
			"pod-registered", strings.TrimPrefix(accountPrincipal, "account:")},
		{`insert into pod_session_registrars (session_name, registrar) values ($1, $2)`, "pod-unverified", "system:serviceaccount:example-ns:example-daemon"},
		{`insert into pane_session_registrars (session_name, machine) values ($1, $2)`, "pane-registered", fleetMachine},
		{`insert into pane_session_registrars (session_name, machine) values ($1, $2)`, "pane-of-two-machines", fleetMachine},
		{`insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at)
			select machine, $1, 'a-key', 1, now() from unnest(array[$2, $3]) machine`, "pane-of-two-machines", fleetMachine, secondMachine},
		{`insert into oauth_pod_sessions (pod_uid, session, expires_at) values ('uid-1', $1, now())`, "pod-session"},
		{`insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
			values ($2::uuid, $1, 'actor-1', 1, 'a-registrar', 'an-owner', '', 'ada@example.com', '', '{}')`, "actor-bound", uuid.NewString()},
		{`insert into approve_grants (id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
			values ($2::uuid, repeat('a', 64), $3, 'a-subject', $1, $4, '{}', '{}', repeat('d', 64), now())`, "approve-granted", uuid.NewString(), credential, personPrincipal},
		{`insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
			values ($2::uuid, repeat('b', 64), 'a-subject', $1, $3, '{}', '{}', repeat('d', 64), now())`, "result-granted", uuid.NewString(), workflowPrincipal},
	} {
		if _, err := pool.Exec(t.Context(), row[0].(string), row[1:]...); err != nil {
			t.Fatalf("seed %v: %v", row[1], err)
		}
	}
	pod := strings.TrimPrefix(accountPrincipal, "account:")
	for runtime, row := range map[string]struct{ kind, session, carry, subject, operator string }{
		"enrolled":              {kind: "session", session: "enrolled", carry: personPrincipal},
		"by-a-daemon":           {kind: "pod", session: "enrolled-by-a-daemon", carry: accountPrincipal + " launched-by " + daemonPrincipal},
		"for-a-person":          {kind: "pod", session: "enrolled-for-a-person", carry: accountPrincipal + " pod-uid uid-1 person ada@example.com"},
		"by-nobody":             {kind: "pod", session: "enrolled-by-nobody"},
		"of-a-bound-name":       {kind: "pod", session: "bound"},
		"pod-without-carry":     {kind: "pod", session: "pod-without-carry", subject: pod, operator: "grace@example.com"},
		"moved-pod":             {kind: "pod", session: "moved-pod", subject: pod},
		"moved-pod-now":         {kind: "pod", session: "moved-pod", carry: otherPrincipal},
		"person-without-carry":  {kind: "session", session: "person-without-carry", subject: "signin:ada@example.com|example-box@example-project.iam.gserviceaccount.com#a-key", operator: strings.TrimPrefix(personPrincipal, "person:")},
		"machine-without-carry": {kind: "session", session: "machine-without-carry", subject: strings.TrimPrefix(fleetMachine, "google:") + "#a-key"},
		"instance-without-carry": {kind: "session", session: "instance-without-carry",
			subject: strings.TrimPrefix(secondMachine, "google:") + "@example-project/us-west1-a/1234567890#a-key"},
		strings.TrimPrefix(secondMachine, "google:") + "@example-project/us-west1-a/9876543210": {kind: "session", session: "machine-before-its-key",
			subject: strings.TrimPrefix(secondMachine, "google:")},
		strings.TrimPrefix(fleetMachine, "google:") + "#a-key@box": {kind: "session", session: "machine-that-chose-its-runtime",
			subject: strings.TrimPrefix(fleetMachine, "google:") + "#a-key"},
		"other-subject": {kind: "session", session: "subject-of-no-provider", subject: "a-subject-with-no-key"},
		"no-session":    {kind: "pod", carry: accountPrincipal},
	} {
		if _, err := pool.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, revoked_at, session_id, carry_principal, subject, operator)
			values (gen_random_uuid(), $1, $2, $2, $3, now(), now(), nullif($4, ''), nullif($5, ''), nullif($6, ''), nullif($7, ''))`,
			row.kind, runtime, credential, row.session, row.carry, row.subject, row.operator); err != nil {
			t.Fatalf("seed the enrollment %s: %v", runtime, err)
		}
	}
	for session, runtime := range map[string]string{"asked-for": "no-session", "asked-for-by-nobody": "by-nobody", "enrolled": "by-nobody", "pod-registered": "enrolled"} {
		if _, err := pool.Exec(t.Context(), `insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, session_id)
			select gen_random_uuid(), id, 'a reason', 'cancelled', 'rules', 60, $1 from enrollments where runtime_id = $2`, session, runtime); err != nil {
			t.Fatalf("seed the request for %s: %v", session, err)
		}
	}
	for signature, request := range map[string]string{
		"with-principal":    fmt.Sprintf(`{"session":{"username":%q,"extra":{"session":"token"}}}`, accountPrincipal),
		"without-principal": `{"session":{"username":"","extra":{"session":"token-of-nobody"}}}`,
		"without-session":   fmt.Sprintf(`{"session":{"username":%q,"extra":{}}}`, accountPrincipal),
	} {
		storeToken(t, pool, accessTokens, signature, request)
		storeToken(t, pool, narrowedTokens, signature, strings.ReplaceAll(request, `"token`, `"narrowed`))
		storeToken(t, pool, "oauth_refresh_tokens", signature, strings.ReplaceAll(request, `"token`, `"refresh`))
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
		"actor-bound (none)",
		"approve-granted " + personPrincipal,
		"asked-for " + accountPrincipal,
		"asked-for-by-nobody (none)",
		"bound " + workflowPrincipal,
		"enrolled " + personPrincipal,
		"enrolled-by-a-daemon " + accountPrincipal,
		"enrolled-by-nobody (none)",
		"enrolled-for-a-person " + accountPrincipal,
		"instance-without-carry " + secondMachine,
		"machine-before-its-key " + secondMachine,
		"machine-that-chose-its-runtime " + fleetMachine,
		"machine-without-carry " + fleetMachine,
		"moved " + accountPrincipal,
		"moved " + otherPrincipal,
		"moved-pod " + accountPrincipal,
		"moved-pod " + otherPrincipal,
		"narrowed " + accountPrincipal,
		"narrowed-of-nobody (none)",
		"pane-of-two-machines " + fleetMachine,
		"pane-of-two-machines " + secondMachine,
		"pane-registered " + fleetMachine,
		"person-without-carry " + personPrincipal,
		"pod-registered " + accountPrincipal,
		"pod-session (none)",
		"pod-unverified (none)",
		"pod-without-carry " + accountPrincipal,
		"refresh " + accountPrincipal,
		"refresh-of-nobody (none)",
		"result-granted " + workflowPrincipal,
		"subject-of-no-provider (none)",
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

func TestTheMigrationWaitsForADeletionThatHoldsTheNarrowedTokens(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	beforeTokenFacts(t, pool)
	request := fmt.Sprintf(`{"session":{"username":%q,"extra":{"session":"ending"}}}`, accountPrincipal)
	storeToken(t, pool, accessTokens, "ending", request)
	storeToken(t, pool, narrowedTokens, "ending", request)
	deletion, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer deletion.Rollback(context.Background())
	if _, err := deletion.Exec(t.Context(), `delete from oauth_narrowed_access_tokens where signature = 'ending'`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile(tokenFactsMigration)
	if err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		_, err := pool.Exec(t.Context(), string(migration))
		applied <- err
	}()
	storetest.AwaitLockWaiters(t, pool, deletion, 1)
	if _, err := deletion.Exec(t.Context(), `delete from oauth_access_tokens where signature = 'ending'`); err != nil {
		t.Fatalf("the deletion's second table while the migration waits: %v", err)
	}
	if err := deletion.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration", applied); err != nil {
		t.Fatalf("the migration after the deletion: %v", err)
	}
}

func TestOldSessionsAreCountedByKindAndAccount(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	if _, err := pool.Exec(t.Context(), `insert into sessions_before_token_facts (session, principal) values
		('one', $1), ('two', $1), ('moved', $1), ('moved', $2), ('both', $1), ('both', $3), ('four', $3),
		('five', 'consented:ada@example.com:credential'), ('six', $5),
		('seven', $4), ('eight', 'something-else'), ('nine', null), ('ten', null)`,
		accountPrincipal, otherPrincipal, personPrincipal, workflowPrincipal, fleetMachine); err != nil {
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
