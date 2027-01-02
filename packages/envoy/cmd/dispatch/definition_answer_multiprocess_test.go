//go:build multiprocess

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnAgentsAnswerHasItsProjectWithoutARecordOfTheSession: the built server cannot record the use of an agent's session in
// time, because its first-use lock is held, and goes on without the record. The lock is free again before the server records
// whose session it is, which it does not go on without. The answer is stored in the row of somebody else's item,
// so without the agent's project whoever sees that item would read it. The control empties the setting by which the handler
// gives the trigger that project.
func TestAnAgentsAnswerHasItsProjectWithoutARecordOfTheSession(t *testing.T) {
	t.Parallel()
	const given, control = "9e000000-0000-4000-8000-000000000001", "9e000000-0000-4000-8000-000000000002"
	const project, session = "EXAMPLE", "ses_answers_a_definition"
	dispatchSlots.reserve(t, 1)
	rig := newBrokerRig(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := rig.MintToken(cipherfake.Token{
		Session: session, Person: "ada@example.com", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project},
		Scope: cipheroauth.ScopeDispatch, Thumbprint: ciphertokentest.NewCallerWith(t, key).JKT(),
	})
	database := storetest.Open(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('ASKED', 'Asked', 'carol'), ('` + project + `', 'The agent', 'carol')`)
	exec(`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('9b000000-0000-4000-8000-000000000001', 'ASKED', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"carol"}')`)
	exec(`insert into key_fills (table_name, started_at) values ('definitions', now()), ('agent_sessions', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	exec(`insert into definitions (id, person, artifact_id, words, writer, agent_question) select id::uuid, 'carol', '9b000000-0000-4000-8000-000000000001', array['plan ' || id], $1, 'What is the plan?' from unnest(array['`+given+`', '`+control+`']) id`, session)
	exec(`create function empties_the_setting() returns trigger language plpgsql as $$ begin perform set_config('dispatch.viewer_project', '', true); return new; end $$`)
	exec(`create trigger empties_the_setting before update on definitions for each row when (old.id = '` + control + `') execute function empties_the_setting()`)

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_DEV_SIGNIN":                       "1",
		"DISPATCH_DEV_SIGNIN_SHARED_KEY":            "definition-answer",
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "",
		"DISPATCH_INSECURE_COOKIE":                  "1",
		"DISPATCH_SERVER_URL":                       revokeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", brokerAccountToken),
	}})
	process.waitHealthy(t)
	const goesOn = "was not recorded, so the request goes on without the record"
	type answered struct {
		answer httpAnswer
		err    error
	}
	for index, c := range []struct{ name, definition, project string }{
		{"the handler's setting", given, project},
		{"control: without it", control, ""},
	} {
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock($1, hashtext($2::text))`, store.SessionLockNamespace, session); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/messages/" + c.definition + "/reply"
		headers, done := brokerHeaders(t, key, token, http.MethodPost, path), make(chan answered, 1)
		go func() {
			answer, err := revokeSend(process, http.MethodPost, path, `{"attempt":1,"body":"It is the plan of the agent's project."}`, headers)
			done <- answered{answer, err}
		}()
		testwait.Eventually(t, "the server to go on without the record", func() bool { return strings.Count(process.Output.String(), goesOn) > index })
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the end of the agent's request", done); got.err != nil || got.answer.status != http.StatusAccepted {
			t.Fatalf("%s: the agent's answer: %v %s, want it kept", c.name, got.err, got.answer)
		}
		var recorded bool
		var projects string
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from agent_sessions where id = writer), array_to_string(copied_project_keys, ',') from definitions where id = $1 and agent_answer is not null`, c.definition).Scan(&recorded, &projects); err != nil {
			t.Fatal(err)
		}
		if recorded || projects != c.project {
			t.Errorf("%s: the answer's row has the second projects %q and the session a record: %t, want %q and none", c.name, projects, recorded, c.project)
		}
	}
}
