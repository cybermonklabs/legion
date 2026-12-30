package api

import (
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestASessionThatEndedWithholdsNothingAndOneInAHiddenProjectStillDoes(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	c := w.converse(t, w.bob)
	c.ask(t, "which agents are working", "Two sessions are working.", &scriptedDecisions{})
	run := c.last
	const wrote, ended = "ses_wrote_in_vault", "ses_gone"
	if _, err := w.db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	made := func(t *testing.T, session string) bool {
		t.Helper()
		if _, err := w.db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
			t.Fatal(err)
		}
		if _, err := w.db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
			values ($1::uuid, 1, $2, jsonb_build_object('made_from', jsonb_build_object('session', jsonb_build_array($3::text))), 'Noted what was read')`,
			run, agentwire.StepModel, session); err != nil {
			t.Fatal(err)
		}
		hidden, err := w.server.hidesRunWords(t.Context(), model.Actor{Kind: "user", ID: commandWitnessBob, Credential: personCredential, Proven: true}, run)
		if err != nil {
			t.Fatal(err)
		}
		return hidden
	}
	if _, err := w.db.Pool.Exec(t.Context(), `insert into session_projects (session_id, project_key) values ($1, 'VAULT')`, wrote); err != nil {
		t.Fatal(err)
	}
	if !made(t, wrote) {
		t.Fatal("an answer made from a session that wrote in VAULT is shown to bob, who may not see VAULT")
	}
	if made(t, ended) {
		t.Error("an answer made from a session that ended, and wrote in no project, is withheld from bob, who lost nothing")
	}
}
