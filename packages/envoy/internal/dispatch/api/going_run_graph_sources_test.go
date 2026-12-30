package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

const graphSourcesCarol = "carol@d.example"

func takeOffProject(t *testing.T, w commandWitness, project, login string) {
	t.Helper()
	accessWrite(t, w.db, "take "+login+" off "+project, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, w.server.deps.Events, project, access.PrincipalPerson, login, model.Actor{Kind: "user", ID: commandWitnessAlice})
		return err
	})
}

func TestAnAnswerMadeFromALensIsKeptWhileItsReaderSeesTheLensAndItsAuthor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, author string
		restricted   []string
		keeps        bool
		lose         func(*testing.T, commandWitness)
	}{
		{name: "a full member, until the lens's project is private", author: commandWitnessAlice, keeps: true,
			lose: func(t *testing.T, w commandWitness) {
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			}},
		{name: "a full member, whatever projects the author is on", author: graphSourcesCarol, keeps: true},
		{name: "a restricted member, whom the read of the lens's references does not serve", author: commandWitnessBob,
			restricted: []string{commandWitnessProject, "VAULT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			createTestIssue(t, w.alice, "HARBOUR", "Harbour work")
			spec := createSpecIssue(t, w.alice, "VAULT", "The harbour code is "+harbourCode+".\n")
			authors := map[string]http.Handler{commandWitnessAlice: w.alice, commandWitnessBob: w.bob}
			if tc.author == graphSourcesCarol {
				if err := peoplestore.NewPgPeopleStore(w.db.Pool, testSigningKey, nil).SignIn(t.Context(), graphSourcesCarol, "fixture-refresh-token", graphSourcesCarol); err != nil {
					t.Fatal(err)
				}
				authors[graphSourcesCarol], _ = signInAgain(t, w, graphSourcesCarol)
			}
			invoked := dispatchRequest(t, authors[tc.author], http.MethodPost, "/api/v1/issues/"+spec.Key+"/lenses", map[string]any{
				"on": "dispatch://" + spec.Key + "/spec", "kind": "trade-off", "verdict": "Keep one quay.", "findings": []string{"A second quay doubles the cost."},
			}, "")
			requireCommandStatus(t, "invoke a lens on the spec", invoked, http.StatusCreated)
			lens := decodeBody[lensInvoked](t, invoked)
			if tc.author == graphSourcesCarol {
				seedMember(t, w.db, w.server.deps, graphSourcesCarol, "restricted", "HARBOUR")
			}

			run := w.claimed(t, w.bob, "what does the lens on the vault spec say, and who wrote it")
			run.reads(t, "/api/v2/references?"+url.Values{"from": {lens.Address}}.Encode(), `"kind":"person","id":"`+tc.author+`"`)
			run.finishes(t, "The lens keeps one quay at code "+harbourCode+"; "+tc.author+" wrote it.")
			for _, project := range tc.restricted {
				seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", project)
			}
			reply := barRunReply(t, w.bob, run.run.ID)
			if kept := strings.Contains(reply, tc.author); kept != tc.keeps {
				var madeFrom string
				if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg((body->'made_from')::text, ' '), '') from going_run_steps
					where run_id = $1::uuid and body ? 'made_from'`, run.run.ID).Scan(&madeFrom); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("the reader reads %q, want the answer kept %v; it is made from %s", reply, tc.keeps, madeFrom)
			}
			if !tc.keeps && (strings.Contains(reply, harbourCode) || reply != goingWordsHidden) {
				t.Fatalf("the reader reads %q, want %q", reply, goingWordsHidden)
			}
			if tc.lose == nil {
				return
			}
			tc.lose(t, w)
			if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, tc.author) || strings.Contains(reply, harbourCode) {
				t.Errorf("after the loss the reader reads %q", reply)
			}
		})
	}
}

func TestALinkedPersonWithholdsAnAnswerOnlyFromAReaderTheGraphWouldNotShowThePerson(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	for _, project := range []string{commandWitnessProject, "VAULT", "HARBOUR"} {
		createTestIssue(t, w.alice, project, project+" work")
	}
	seedMember(t, w.db, w.server.deps, graphSourcesCarol, "restricted", "HARBOUR")
	bob := model.Actor{Kind: "user", ID: commandWitnessBob, Credential: personCredential, Proven: true}
	shown := func(name, person string, want bool) {
		t.Helper()
		hidden, err := w.server.hiddenSources(t.Context(), bob, goingSources{{sourcePerson, person}: true})
		if err != nil {
			t.Fatal(err)
		}
		if seen := !hidden[goingSource{sourcePerson, person}]; seen != want || len(hidden) > 1 {
			t.Errorf("%s: %s is shown %v (hidden %v), want shown %v", name, person, seen, hidden, want)
		}
	}
	shown("a full member", graphSourcesCarol, true)
	seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", "VAULT")
	seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", "HARBOUR")
	shown("a restricted member on a project of the person", graphSourcesCarol, true)
	shown("a restricted member, of themself", commandWitnessBob, true)
	takeOffProject(t, w, "HARBOUR", commandWitnessBob)
	shown("a restricted member on no project of the person", graphSourcesCarol, false)
	shown("a restricted member on no project of the person, of themself", commandWitnessBob, true)
}
