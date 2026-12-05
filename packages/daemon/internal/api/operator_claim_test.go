package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The operator claim view of a claim that holds a look's task writes the task's text with
// `<look id withheld>` where the text gives the look id, keeps the rest of the text as it is, and
// has no field that carries the id, before the task is sent and after (R3 of
// dispatch://INFRA-3518, D8 of its plan). The listing and the answer of a route about the one
// claim (its suspension) are both read: every operator route renders a claim through
// operatorView. A task that gives the id more than once has each of them withheld.
func TestTheOperatorClaimViewWithholdsTheLookID(t *testing.T) {
	for _, sent := range []bool{false, true} {
		name := "before the send"
		if sent {
			name = "after the send"
		}
		t.Run(name, func(t *testing.T) {
			f := newLookIDFixture(t, sent)
			want := strings.ReplaceAll(f.task, hiddenLookID, lookIDWithheld)
			if !strings.Contains(want, "\n"+intake.LookIDLine(lookIDWithheld)) || strings.Count(f.task, hiddenLookID) != 1 {
				t.Fatalf("the fixture's task %q does not give the look id once on its own line", f.task)
			}
			withheld := func(label string, rec *httptest.ResponseRecorder, view OperatorClaim) {
				t.Helper()
				if strings.Contains(rec.Body.String(), hiddenLookID) {
					t.Fatalf("%s carries the look id %q: %s", label, hiddenLookID, rec.Body)
				}
				if view.Pending == nil || view.Pending.ID != "outbox:look-1" {
					t.Fatalf("%s shows the pending task %+v, want the look's task outbox:look-1", label, view.Pending)
				}
				if view.Pending.Task != want {
					t.Fatalf("%s shows the task\n%q\nwant the look's task with its look id withheld and the rest of it whole\n%q", label, view.Pending.Task, want)
				}
			}

			listed := f.h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
			if listed.Code != http.StatusOK {
				t.Fatalf("the listing = %d, want 200: %s", listed.Code, listed.Body)
			}
			var claims OperatorClaims
			if err := json.Unmarshal(listed.Body.Bytes(), &claims); err != nil {
				t.Fatalf("decode the listing: %v", err)
			}
			var view *OperatorClaim
			for i := range claims.Claims {
				if claims.Claims[i].Token == f.token {
					view = &claims.Claims[i]
				}
			}
			if view == nil {
				t.Fatalf("the listing has no claim %s: %s", f.token, listed.Body)
			}
			withheld("the listing", listed, *view)

			suspended := f.h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(f.token)+"/suspend", nil)
			if suspended.Code != http.StatusOK && suspended.Code != http.StatusAccepted {
				t.Fatalf("the suspension = %d, want 200 or 202: %s", suspended.Code, suspended.Body)
			}
			var answered OperatorClaim
			decodeInto(t, suspended, &answered)
			withheld("the suspension's answer", suspended, answered)
		})
	}

	t.Run("a task that gives the look id twice", func(t *testing.T) {
		task := "Look id: `" + hiddenLookID + "`. Report with look_id `" + hiddenLookID + "`."
		view := operatorView(supervise.Claim{Token: "legion-legion-legion-209-tester", Pending: &supervise.Delivery{ID: "outbox:look-1", Task: task, LookID: hiddenLookID}},
			supervise.StepRecord{})
		encoded, err := json.Marshal(view)
		if err != nil {
			t.Fatalf("encode the view: %v", err)
		}
		if strings.Contains(string(encoded), hiddenLookID) {
			t.Fatalf("the view carries the look id: %s", encoded)
		}
		if want := "Look id: `" + lookIDWithheld + "`. Report with look_id `" + lookIDWithheld + "`."; view.Pending.Task != want {
			t.Fatalf("the view shows the task %q, want %q", view.Pending.Task, want)
		}
	})

	// A look's task whose delivery holds no look id, or another look's — one the release before
	// wrote after a rollback (withheldTask) — still gives the look's id on its look-id line
	// (intake.LookIDLine), and that id is withheld by the line's form.
	for _, tc := range []struct{ name, lookID string }{
		{name: "a look's task whose delivery holds no look id"},
		{name: "a look's task whose delivery holds another look's id", lookID: "ANOTHERLOOKIDOFLOOKONEABCD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := func(id string) string {
				return "Production check of LEGION-209: child.\n" + intake.LookIDLine(id) + "\nReport the look."
			}
			view := operatorView(supervise.Claim{Token: "legion-legion-legion-209-tester", Pending: &supervise.Delivery{ID: "outbox:look-2",
				Task: line(hiddenLookID), CheckLook: supervise.CheckLook{Look: 2}, LookID: tc.lookID}}, supervise.StepRecord{})
			encoded, err := json.Marshal(view)
			if err != nil {
				t.Fatalf("encode the view: %v", err)
			}
			if strings.Contains(string(encoded), hiddenLookID) {
				t.Fatalf("the view carries the look id its task's line gives: %s", encoded)
			}
			if want := line(lookIDWithheld); view.Pending.Task != want {
				t.Fatalf("the view shows the task %q, want %q", view.Pending.Task, want)
			}
		})
	}
}

// A look's task of this release is the record texts renders (workflow's CheckLook), which gives
// the look's id as the field line `look_id: <id>`, in quotes where the texts encoder quotes the
// string. The delivery of such a task that the release before wrote after a rollback holds no look
// id, or another look's, so the view finds the id by the field line alone (withheldLookIDLines).
func TestTheOperatorClaimViewWithholdsTheLookIDOfALooksRecord(t *testing.T) {
	opened := time.Date(2026, 11, 27, 10, 0, 0, 123456000, time.UTC)
	render := func(lookID string) string {
		t.Helper()
		issue := record.Issue{Key: "LEGION-209", Title: "child"}
		check := record.ProductionCheck{Issue: issue.Key, Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
			OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour), Looks: 1, LookID: lookID}
		task, err := texts.Render(workflow.CheckLook(issue, check, texts.WokenByMerge, "merge-42", false, nil))
		if err != nil {
			t.Fatalf("render the look task: %v", err)
		}
		return task
	}
	for _, id := range []struct{ name, id, field string }{
		{name: "an id the encoder writes as it is", id: hiddenLookID, field: texts.LookIDKey + ": " + hiddenLookID},
		{name: "an id the encoder writes in quotes", id: "7777777777777777", field: texts.LookIDKey + `: "7777777777777777"`},
	} {
		for _, held := range []struct{ name, lookID string }{
			{name: "a delivery that holds no look id"},
			{name: "a delivery that holds another look's id", lookID: "ANOTHERLOOKIDOFLOOKONEABCD"},
		} {
			t.Run(id.name+", "+held.name, func(t *testing.T) {
				task := render(id.id)
				if !slices.Contains(strings.Split(task, "\n"), id.field) || strings.Count(task, id.id) != 1 {
					t.Fatalf("the look task\n%s\ndoes not give the look id once, on the line %q", task, id.field)
				}
				view := operatorView(supervise.Claim{Token: "legion-legion-legion-209-tester", Pending: &supervise.Delivery{ID: "outbox:look-1",
					Task: task, CheckLook: supervise.CheckLook{Look: 1, OpenedAt: opened}, LookID: held.lookID}}, supervise.StepRecord{})
				encoded, err := json.Marshal(view)
				if err != nil {
					t.Fatalf("encode the view: %v", err)
				}
				if strings.Contains(string(encoded), id.id) {
					t.Fatalf("the view carries the look id its task's field gives: %s", encoded)
				}
				if want := strings.Replace(task, id.field, texts.LookIDKey+": "+lookIDWithheld, 1); view.Pending.Task != want {
					t.Fatalf("the view shows the task\n%q\nwant the look's task with its look id withheld and the rest of it whole\n%q", view.Pending.Task, want)
				}
			})
		}
	}

	// The field line is found after any indentation, and a line with no value gives no id.
	for _, tc := range []struct{ name, line, want string }{
		{name: "a field line indented with spaces", line: "  look_id: " + hiddenLookID, want: "  look_id: " + lookIDWithheld},
		{name: "a field line indented with a tab", line: "\tlook_id: " + hiddenLookID, want: "\tlook_id: " + lookIDWithheld},
		{name: "a field line with no value", line: "look_id: ", want: "look_id: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := "Production check of LEGION-209: child.\nkind: check-look\n" + tc.line + "\nlook: 2"
			view := operatorView(supervise.Claim{Token: "legion-legion-legion-209-tester", Pending: &supervise.Delivery{ID: "outbox:look-2", Task: task}}, supervise.StepRecord{})
			if want := "Production check of LEGION-209: child.\nkind: check-look\n" + tc.want + "\nlook: 2"; view.Pending.Task != want {
				t.Fatalf("the view shows the task %q, want %q", view.Pending.Task, want)
			}
		})
	}
}
