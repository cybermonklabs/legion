package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAskCanOnlyBeAddressedToAPersonWhoReadsItsProject(t *testing.T) {
	t.Parallel()
	const (
		outsider = "bob@example.com"
		limited  = "carol@example.com"
		unknown  = "nobody@example.com"
	)
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "Ask recipient access", nil)
	doc := createProjectDocument(t, rig.handler, privateTestProject, "recipient-notes.md", "# Recipient notes\n")
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", privateTestProject)
	// Place outsider in the project's visible comment history while the project is public so
	// projectNamedPeople recognizes them for the limited member even after losing project access.
	requireTaken(t, "seed a visible comment by the later outsider",
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Earlier comment before the project became private."}, outsider),
		http.StatusCreated)
	rig.makePrivate(t)

	openSeed := func(t *testing.T, target string) string {
		t.Helper()
		created := rig.asPerson(t, http.MethodPost, target, map[string]any{
			"question": "Seeded ask for hand-on?", "asked_of": limited,
		})
		requireTaken(t, "seed an open ask", created, http.StatusCreated)
		return decodeBody[model.Ask](t, created).ID
	}
	issueAskV1 := openSeed(t, "/api/v1/issues/"+issue+"/asks")
	issueAskV2 := openSeed(t, "/api/v1/issues/"+issue+"/asks")
	docAskV1 := openSeed(t, "/api/v1/artifacts/"+doc.ID+"/asks")
	docAskV2 := openSeed(t, "/api/v1/artifacts/"+doc.ID+"/asks")

	type surface struct {
		name, method, path string
		body               func(string) map[string]any
		ok                 int
	}
	createBody := func(who string) map[string]any {
		return map[string]any{"question": "Can this recipient read the question?", "asked_of": who}
	}
	handBody := func(who string) map[string]any { return map[string]any{"asked_of": who} }
	surfaces := []surface{
		{"v1/issue-create", http.MethodPost, "/api/v1/issues/" + issue + "/asks", createBody, http.StatusCreated},
		{"v2/issue-create", http.MethodPost, "/api/v2/issues/" + issue + "/asks", createBody, http.StatusCreated},
		{"v1/doc-create", http.MethodPost, "/api/v1/artifacts/" + doc.ID + "/asks", createBody, http.StatusCreated},
		{"v2/doc-create", http.MethodPost, "/api/v2/artifacts/" + doc.ID + "/asks", createBody, http.StatusCreated},
		{"v1/issue-hand-on", http.MethodPut, "/api/v1/asks/" + issueAskV1 + "/asked-of", handBody, http.StatusOK},
		{"v2/issue-hand-on", http.MethodPatch, "/api/v2/asks/" + issueAskV2, handBody, http.StatusOK},
		{"v1/doc-hand-on", http.MethodPut, "/api/v1/asks/" + docAskV1 + "/asked-of", handBody, http.StatusOK},
		{"v2/doc-hand-on", http.MethodPatch, "/api/v2/asks/" + docAskV2, handBody, http.StatusOK},
	}

	snapshot := func(t *testing.T) (int, int, string) {
		t.Helper()
		var asks, events int
		var askedOf string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select (select count(*) from asks),
			       (select count(*) from events where type in ('ask.opened', 'ask.asked_of')),
			       coalesce((select string_agg(id::text || '=' || coalesce(asked_of, ''), ',' order by id) from asks), '')
		`).Scan(&asks, &events, &askedOf); err != nil {
			t.Fatal(err)
		}
		return asks, events, askedOf
	}

	for _, s := range surfaces {
		t.Run("refused/"+s.name, func(t *testing.T) {
			asksBefore, eventsBefore, askedBefore := snapshot(t)
			refused := rig.asPerson(t, s.method, s.path, s.body(outsider))
			requireTaken(t, "owner names outsider on "+s.name, refused, http.StatusBadRequest)
			code, message := refusalOf(t, refused)
			if code != apicode.AssigneeNotAllowed.V1Name() || !strings.Contains(message, "cannot read this project") {
				t.Fatalf("%s owner refusal = (%s, %q), want ASSIGNEE_NOT_ALLOWED saying cannot read this project", s.name, code, message)
			}
			// Limited member naming a visible-in-history outsider must receive the exact same
			// generic unavailable-assignee refusal as for an unknown email (including mixed case).
			limOut := dispatchRequest(t, rig.handler, s.method, s.path, s.body(strings.ToUpper(outsider)), limited)
			limUnk := dispatchRequest(t, rig.handler, s.method, s.path, s.body(strings.ToUpper(unknown)), limited)
			requireTaken(t, "limited names outsider on "+s.name, limOut, http.StatusBadRequest)
			requireTaken(t, "limited names unknown on "+s.name, limUnk, http.StatusBadRequest)
			normOut := strings.ReplaceAll(limOut.Body.String(), strings.ToUpper(outsider), "<email>")
			normUnk := strings.ReplaceAll(limUnk.Body.String(), strings.ToUpper(unknown), "<email>")
			if normOut != normUnk || !strings.Contains(normOut, "is not an available assignee on this project") {
				t.Fatalf("%s limited refusal mismatch:\noutsider: %s\nunknown:  %s", s.name, normOut, normUnk)
			}
			asksAfter, eventsAfter, askedAfter := snapshot(t)
			if asksAfter != asksBefore || eventsAfter != eventsBefore || askedAfter != askedBefore {
				t.Fatalf("%s wrote on refusal: asks %d->%d events %d->%d asked_of %q->%q",
					s.name, asksBefore, asksAfter, eventsBefore, eventsAfter, askedBefore, askedAfter)
			}
		})
	}

	accessWrite(t, rig.database, "grant outsider access to the private project", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, "person", outsider,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	for _, s := range surfaces {
		t.Run("accepted/"+s.name, func(t *testing.T) {
			accepted := rig.asPerson(t, s.method, s.path, s.body(outsider))
			requireTaken(t, "owner names newly granted member on "+s.name, accepted, s.ok)
		})
	}
}
