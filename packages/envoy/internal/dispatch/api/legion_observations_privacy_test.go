package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestLegionObservationsNameNothingHidden stores what a visible project's daemon reported of an issue and an ask of another
// project, in each field that can name one, in a member and in a field that Dispatch does not know, and in a known field with
// another form. While both projects are public every reader gets each value as it is stored. Once the other project is private,
// a reader outside it finds neither its issue nor its ask, and still finds the visible issue in the same values. The number of
// P0 holders is left out of both admissions for them, also of the one that names nothing hidden, and the daemon's reason for having
// no rank, which names the other project, is one fixed sentence. A member of both keeps the answer.
func TestLegionObservationsNameNothingHidden(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden work", nil)
	seen := rig.issue(t, brokerTestProject, "Visible work", nil)
	hiddenAsk := createReferenceAPIAsk(t, rig.handler, hidden, "Which way does the hidden work go?").ID
	seenAsk := createReferenceAPIAsk(t, rig.handler, seen, "Which way does the visible work go?").ID
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for index, row := range []struct{ issue, field, value string }{
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap": 2, "p0Holders": 2, "active": [%[1]q, %[2]q], "waiting": [%[1]q, %[2]q], "trees": [%[1]q],
			"blocked": [{"issue": %[2]q, "blockedBy": [%[1]q]}], "held": [{"issue": %[1]q, "reason": "design_gate"}],
			"rank": {"order": [%[1]q, %[2]q], "readAt": null, "unread": {"reason": "The Dispatch consumer cannot hear rank updates for [%[3]s] yet.",
			"since": "2026-12-20T08:30:00Z"}}, "unknownMember": %[1]q}`, hidden, seen, privateTestProject)},
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap": 2, "p0Holders": 1, "active": [%q]}`, seen)},
		{legion.AdmissionKey, legion.FieldSettings, `{"marker": "a setting"}`},
		{hidden, legion.FieldPhase, `"implementing"`},
		{seen, legion.FieldPhase, `"testing"`},
		{seen, legion.FieldPhase, fmt.Sprintf(`{"issue": %q}`, hidden)},
		{seen, legion.FieldTree, fmt.Sprintf(`%q`, hidden)},
		{seen, legion.FieldTree, fmt.Sprintf(`%q`, seen)},
		{seen, legion.FieldTree, `null`},
		{seen, legion.FieldSlot, `1`},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "ask", "ask": %q}`, hiddenAsk)},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "ask", "ask": %q, "unknownMember": %q}`, seenAsk, hidden)},
		{seen, legion.ClaimFieldPrefix + "implementer", `"running"`},
		{seen, legion.InTurnFieldPrefix + "implementer", `true`},
		{seen, "unknown_field", fmt.Sprintf(`{"issue": %q}`, hidden)},
	} {
		seedLegionObservation(t, rig.database, brokerTestProject, row.issue, row.field, row.value, at.Add(time.Duration(index)*time.Second))
	}
	stored, err := rig.database.Pool.Query(t.Context(), `select value::text from legion_observations where project = $1 order by observed_at, id`, brokerTestProject)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(stored, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	read := func(version, query string, inside bool) (string, page[legionObservationItem]) {
		t.Helper()
		path := "/api/" + version + "/projects/" + brokerTestProject + "/legion/observations?from=2026-12-20T08:00:00Z&to=2026-12-20T10:00:00Z" + query
		response := rig.send(t, scopedToken, http.MethodGet, path, nil)
		if inside {
			response = rig.asPerson(t, http.MethodGet, path, nil)
		}
		requireTaken(t, "GET "+path, response, http.StatusOK)
		return response.Body.String(), decodeBody[page[legionObservationItem]](t, response)
	}
	public := map[string]string{}
	for _, version := range []string{"v1", "v2"} {
		for _, inside := range []bool{true, false} {
			body, answer := read(version, "", inside)
			if len(answer.Items) != len(values) {
				t.Fatalf("%s gives %d changes while both projects are public, want %d: %s", version, len(answer.Items), len(values), body)
			}
			for index, item := range answer.Items {
				var want bytes.Buffer
				if err := json.Compact(&want, []byte(values[index])); err != nil {
					t.Fatal(err)
				}
				if string(item.Value) != want.String() {
					t.Errorf("%s gives %s of %q as %s while both projects are public, want the stored %s", version, item.Field, item.Issue, item.Value, want.String())
				}
			}
			public[version] = body
		}
	}

	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		if body, _ := read(version, "", true); body != public[version] {
			t.Errorf("%s changes the answer of a member of both projects: %s, want %s", version, body, public[version])
		}
		body, answer := read(version, "", false)
		for _, named := range []string{hidden, hiddenAsk, "[" + privateTestProject + "]"} {
			if strings.Contains(body, named) {
				t.Errorf("%s names %s to a reader outside its project: %s", version, named, body)
			}
		}
		if answer.Total != len(values)-1 || len(answer.Items) != len(values)-1 {
			t.Fatalf("%s gives %d changes to a reader outside, want all but the hidden issue's of %d: %s", version, len(answer.Items), len(values), body)
		}
		got := make([]string, len(answer.Items))
		for index, item := range answer.Items {
			got[index] = item.Field + " " + string(item.Value)
		}
		want := []string{
			fmt.Sprintf(`admission {"cap":2,"active":[%[1]q],"waiting":[%[1]q],"blocked":[{"issue":%[1]q}],"rank":{"order":[%[1]q],"readAt":null,"unread":{"reason":"The daemon has no current delivery rank.","since":"2026-12-20T08:30:00Z"}}}`, seen),
			fmt.Sprintf(`admission {"cap":2,"active":[%q]}`, seen),
			`settings {"marker":"a setting"}`, `phase "testing"`, `phase null`, `tree null`, fmt.Sprintf(`tree %q`, seen), `tree null`, `slot 1`,
			`waiting_on null`, fmt.Sprintf(`waiting_on {"kind":"ask","ask":%q}`, seenAsk), `claim.implementer "running"`, `in_turn.implementer true`, `unknown_field null`,
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s gives a reader outside\n%s\nwant\n%s", version, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if last, paged := read(version, "&limit=1&offset=13", false); len(paged.Items) != 1 || paged.Items[0].Field != "unknown_field" {
			t.Errorf("%s gives a reader outside %s as the fourteenth change, want the last one that they see", version, last)
		}
	}
}
