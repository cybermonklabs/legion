package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestEveryIssueReadAnswersTheUnmetBlockersItsReaderSees files an issue of SEEN blocked by an open
// issue of HIDDEN, an open issue of SEEN and a closed issue of SEEN, beside the fixture's issue of
// SEEN blocked by HIDDEN's alone. It reads both through the v2 project list, key= and
// changed_after=, the v1 and v2 issue reads, a status change's dry run, a title patch's reply and
// the v2 events. eligible is the rule admission reads (store.IssueUnmetBlockersOf) over every
// blocker, whoever reads it, so HIDDEN's open issue holds both issues for every reader.
// unmet_blockers names the unmet blockers its reader sees: a member who sees HIDDEN gets every
// one, and a member who does not gets none of HIDDEN's, in an answer or in an event's payload.
func TestEveryIssueReadAnswersTheUnmetBlockersItsReaderSees(t *testing.T) {
	t.Parallel()
	var waiting, openBlocker, closedBlocker string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		file := func(title string, body map[string]any) string {
			body["project"], body["title"] = sightSeen, title
			return createdIssue(t, "file "+title, f.rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		openBlocker = file("An open blocker", map[string]any{})
		closedBlocker = file("A closed blocker", map[string]any{})
		wantStatus(t, "close "+closedBlocker, f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+closedBlocker,
			map[string]any{"status": "done"}), http.StatusOK)
		waiting = file("Waiting on three", map[string]any{
			"blocked_by": []string{f.hidden.issue, openBlocker, closedBlocker}, "force": true,
		})
	})
	every := map[string][]string{}
	for _, key := range []string{waiting, f.seenWaiting} {
		var unmet []string
		if err := f.rig.database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), key).Scan(&unmet); err != nil {
			t.Fatalf("read the unmet blockers of %s: %v", key, err)
		}
		every[key] = unmet
	}
	if !slices.Contains(every[waiting], f.hidden.issue) || !slices.Contains(every[waiting], openBlocker) ||
		!slices.Equal(every[f.seenWaiting], []string{f.hidden.issue}) {
		t.Fatalf("the unmet blockers are %v, want %s and %s among %s's and %s's alone, or no read could show the one or leak the other",
			every, f.hidden.issue, openBlocker, waiting, f.seenWaiting)
	}
	for _, reader := range []struct {
		login string
		sees  bool
	}{{sightControl, true}, {sightOutsider, false}} {
		send := func(method, target string, body any) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.rig.handler, method, target, body, reader.login)
		}
		get := func(target string) *httptest.ResponseRecorder { return send(http.MethodGet, target, nil) }
		check := func(what, key string, got model.IssueEligibility) {
			t.Helper()
			want := slices.DeleteFunc(slices.Clone(every[key]), func(blocker string) bool { return !reader.sees && blocker == f.hidden.issue })
			eligible := len(every[key]) == 0
			if got.Eligible == nil || *got.Eligible != eligible || !slices.Equal(got.UnmetBlockers, want) {
				t.Errorf("%s as %s answers %s eligible %v and unmet_blockers %v, want eligible %t and unmet_blockers %v",
					what, reader.login, key, got.Eligible, got.UnmetBlockers, eligible, want)
			}
		}
		project := "/api/v2/projects/" + sightSeen + "/issues"
		listed, _ := fetchAllV2IssuePages(t, get, project, 50)
		for _, key := range []string{waiting, f.seenWaiting} {
			keyed := "/api/v2/issues?key=" + key
			reads := map[string][]v2IssueListTestItem{project: listed}
			reads[keyed], _ = fetchAllV2IssuePages(t, get, keyed, 50)
			reads[fromCursor(keyed, 0)], _ = readChangedPages(t, func(target string) v2ChangedAfterTestPage {
				return decodeChangedAfterPage(t, get(target))
			}, keyed, 0)
			for target, items := range reads {
				at := slices.IndexFunc(items, func(item v2IssueListTestItem) bool { return item.Key == key })
				if at < 0 {
					t.Errorf("GET %s as %s lists no %s", target, reader.login, key)
					continue
				}
				check("GET "+target, key, items[at].IssueEligibility)
			}
			for _, target := range []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key} {
				check("GET "+target, key, decodeBody[model.IssueEligibility](t, wantStatus(t, "GET "+target+" as "+reader.login,
					get(target), http.StatusOK)))
			}
			statusChange := "/api/v1/issues/" + key + "/status-change"
			check("POST "+statusChange+" (dry run)", key, decodeBody[struct {
				Issue model.IssueEligibility `json:"issue"`
			}](t, wantStatus(t, "POST "+statusChange+" as "+reader.login,
				send(http.MethodPost, statusChange, map[string]any{"status": "todo", "dry_run": true}), http.StatusOK)).Issue)
			patch := "/api/v1/issues/" + key
			check("PATCH "+patch, key, decodeBody[model.IssueEligibility](t, wantStatus(t, "PATCH "+patch+" as "+reader.login,
				send(http.MethodPatch, patch, map[string]any{"title": "Retitled by " + reader.login}), http.StatusOK)))
			events := "/api/v2/issues/" + key + "/events"
			named := false
			for _, event := range decodeBody[struct {
				Items []struct {
					Type    string                 `json:"type"`
					Payload model.IssueEligibility `json:"payload"`
				} `json:"items"`
			}](t, wantStatus(t, "GET "+events+" as "+reader.login, get(events), http.StatusOK)).Items {
				names := slices.Contains(event.Payload.UnmetBlockers, f.hidden.issue)
				named = named || names
				if names && !reader.sees {
					t.Errorf("GET %s as %s answers a %s event whose unmet_blockers %v name %s",
						events, reader.login, event.Type, event.Payload.UnmetBlockers, f.hidden.issue)
				}
			}
			if reader.sees && !named {
				t.Errorf("GET %s as %s answers no event whose unmet_blockers name %s, so no read of them could leak it",
					events, reader.login, f.hidden.issue)
			}
		}
	}
}
