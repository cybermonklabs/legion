package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAnswerAboutAnEndedSessionIsWithheldFromAPersonWhoLostItsProject(t *testing.T) {
	t.Parallel()
	const session = "ses_rekeys_the_harbour"
	for _, tc := range []struct {
		name, project   string
		private, hidden bool
	}{
		{"listed for a project that was private then", "VAULT", true, true},
		{"listed for a project that was public then", "VAULT", false, true},
		{"listed for a project the person still sees", commandWitnessProject, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
			createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
			seedExec(t, w.db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
			bobInVault := "/api/v2/projects/VAULT/access/persons/" + commandWitnessBob
			if tc.private {
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
				requireCommandStatus(t, "let bob see VAULT", dispatchRequest(t, w.alice, http.MethodPut, bobInVault, nil, ""), http.StatusOK)
			}
			seedExec(t, w.db, "list the session", `insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 minute')
				on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session, tc.project)
			var listener *AgentListener
			startChangePlanner(t, w.server, &scriptedDecisions{}, "", func(_ *goingagent.Agent, a *AgentListener) { listener = a })
			reader := model.Actor{Kind: "user", ID: commandWitnessBob, Credential: personCredential, Proven: true}
			var sources goingSourceList
			before, err := w.server.viewerOf(t.Context(), reader)
			if err != nil {
				t.Fatal(err)
			}
			if err := listener.recordRead(t.Context(), &sources, reader, before, "/api/v1/agents",
				agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(`[{"session_id":"` + session + `","title":"Rekey the harbour"}]`)}); err != nil {
				t.Fatal(err)
			}
			withheld := func() bool {
				t.Helper()
				lost, err := w.server.hiddenSources(t.Context(), reader, sources.all())
				if err != nil {
					t.Fatal(err)
				}
				return len(lost) != 0
			}
			if withheld() {
				t.Fatal("an answer about a session bob sees is withheld from him while it runs")
			}
			seedExec(t, w.db, "end the session", `update route_roster set sessions = '[]'::jsonb`)
			if withheld() {
				t.Error("an answer about a session that ended is withheld from bob, who lost nothing")
			}
			if tc.private {
				requireCommandStatus(t, "take VAULT from bob", dispatchRequest(t, w.alice, http.MethodDelete, bobInVault, nil, ""), http.StatusOK)
			} else {
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			}
			if withheld() != tc.hidden {
				t.Errorf("after bob lost VAULT the answer about the ended session of %s is withheld: %t, want %t", tc.project, !tc.hidden, tc.hidden)
			}
		})
	}
}
