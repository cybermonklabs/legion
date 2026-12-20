package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestEachRecoveryPointRoundTripsThroughItsHandle(t *testing.T) {
	t.Parallel()
	t.Run("message, broadcast and comment", func(t *testing.T) {
		listener, _ := newBroadcastListener(t, broadcastSessions)
		handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
		issue := createTestIssue(t, handler, "KEYS", "Recovery point round trips")
		for _, tc := range []struct {
			key, path string
			body      map[string]any
		}{
			{"message", "/api/v2/issues/" + issue + "/messages", map[string]any{"body": "A message"}},
			{"broadcast", "/api/v2/broadcasts", map[string]any{
				"body": "A broadcast", "delivery": "steer", "session_ids": []string{"planner", "reviewer"},
			}},
			{"comment", "/api/v2/issues/" + issue + "/comments", map[string]any{"body": "A comment"}},
		} {
			t.Run(tc.key, func(t *testing.T) {
				send := keyedSend(t, handler, http.MethodPost, tc.path, tc.body)
				first := send(tc.key)
				if first.Code != http.StatusCreated {
					t.Fatalf("write answered %d %s, want 201", first.Code, first.Body)
				}
				// Lose the answer without changing what the writer committed. The next request
				// must recover the same resource without running the writer again.
				tag, err := database.Pool.Exec(t.Context(), `
					update request_keys set status = null, headers = null, response = null, leased_at = null
					where login = 'alice' and idempotency_key = $1
				`, tc.key)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("lose the answer for %s: %d rows, %v", tc.key, tag.RowsAffected(), err)
				}
				again := send(tc.key)
				if again.Code != http.StatusCreated || !replayed(again) {
					t.Fatalf("repeat answered %d %s, want a replayed 201", again.Code, again.Body)
				}
				type created struct{ ID, Body string }
				original := decodeBody[created](t, first)
				if got := decodeBody[created](t, again); got != original || got.ID == "" || got.Body != tc.body["body"] {
					t.Errorf("replayed resource = %+v, want original %+v", got, original)
				}
				if tc.key == "broadcast" {
					want := decodeBody[broadcastResponse](t, first).Excluded
					if got := decodeBody[broadcastResponse](t, again).Excluded; len(want) != 1 || !slices.Equal(got, want) {
						t.Errorf("replayed exclusions = %+v, want the original exclusion %+v", got, want)
					}
					awaitBroadcastDeliveries(t, handler, original.ID)
				}
				changed := maps.Clone(tc.body)
				changed["body"] = "Not the original"
				other := keyedRequest(t, handler, http.MethodPost, tc.path, changed, "alice", tc.key)
				if code, _ := refusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != apicode.KeyReused.Name() {
					t.Errorf("reuse answered %d %s, want 422 KEY_REUSED", other.Code, other.Body)
				}
			})
		}
	})

	t.Run("status change refusal, resume and replay", func(t *testing.T) {
		rig := newRepeatRig(t)
		named := rig.file(t, "A parent that will close", "in_progress", "")
		child := rig.file(t, "A child that will close first", "todo", named)
		write := ruleWrite{http.MethodPatch, "/api/v2/issues/" + named, map[string]any{
			"status": "done", "include_children": true,
		}}
		const key = "resume-status-change"
		before := rig.clockBeforeTake(t)
		release := rig.stopAfterStep(t, write, key, 0)
		rig.renewHeldLease(t, key, before)

		held := rig.keyedStatusChange(t, write, key)
		refusal := decodeBody[statusChangeRefusal](t, held)
		if held.Code != http.StatusConflict || refusal.Code != apicode.KeyInFlight.Name() ||
			len(refusal.Changed) != 1 || refusal.Changed[0].Key != child || refusal.Changed[0].Status != "done" {
			t.Fatalf("in-flight repeat answered %d %s, want KEY_IN_FLIGHT with the child's committed step", held.Code, held.Body)
		}

		rig.lapse(t, key)
		resumed := rig.keyedStatusChange(t, write, key)
		if resumed.Code != http.StatusOK || replayed(resumed) {
			t.Fatalf("takeover answered %d %s, want an unreplayed 200", resumed.Code, resumed.Body)
		}
		answer := decodeBody[statusChangeAnswer](t, resumed)
		if answer.Issue.Key != named || len(answer.Changed) != 2 ||
			answer.Changed[0].Key != child || answer.Changed[1].Key != named ||
			answer.Changed[1].Status != "done" || !reflect.DeepEqual(answer.Changed[0], refusal.Changed[0]) {
			t.Fatalf("takeover answered %s, want the original child step followed by the parent's close", resumed.Body)
		}
		if stopped := release(); stopped.Code != http.StatusConflict {
			t.Fatalf("previous holder answered %d %s after losing its key, want 409", stopped.Code, stopped.Body)
		}
		again := rig.keyedStatusChange(t, write, key)
		if again.Code != http.StatusOK || !replayed(again) || !jsonEqual(t, again.Body.Bytes(), resumed.Body.String()) {
			t.Fatalf("finished repeat answered %d %s, want the resumed answer %s replayed", again.Code, again.Body, resumed.Body)
		}
		requireEachClosedOnce(t, rig.database, named, child)
	})
}

func TestEveryRouteThatKeepsARecoveryPointTakesItsWriterAndReaderFromOneBinding(t *testing.T) {
	t.Parallel()
	want := map[string]bool{
		"POST /api/v1/agents/{session_id}/artifacts": false,
		"POST /api/v1/agents/{session_id}/messages":  false,
		"POST /api/v1/artifacts/{id}/comments":       false,
		"POST /api/v1/broadcasts":                    false,
		"POST /api/v1/definitions":                   false,
		"POST /api/v1/issues/{key}/artifacts":        false,
		"POST /api/v1/issues/{key}/comments":         false,
		"POST /api/v1/issues/{key}/messages":         false,
		"POST /api/v1/issues/{key}/status-change":    true,
		"POST /api/v1/projects/{key}/artifacts":      false,
		"POST /api/v2/agents/{session_id}/artifacts": false,
		"POST /api/v2/agents/{session_id}/messages":  false,
		"POST /api/v2/artifacts/{id}/comments":       false,
		"POST /api/v2/broadcasts":                    false,
		"POST /api/v2/definitions":                   false,
		"POST /api/v2/issues/{key}/artifacts":        false,
		"POST /api/v2/issues/{key}/comments":         false,
		"POST /api/v2/issues/{key}/messages":         false,
		"POST /api/v2/projects/{key}/artifacts":      false,
		"POST /api/v2/projects/{key}/legion-outages": false,
		"PATCH /api/v2/issues/{key}":                 true,
	}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		resumes, keepsPoint := want[name]
		delete(want, name)
		request := httptest.NewRequest(route.Method, route.Pattern, nil)
		if name == "PATCH /api/v2/issues/{key}" {
			plain := route.keyed(withDecodedV2(request, &v2Request{bodyRead: true, body: patchIssueV2Input{}}))
			if plain.replay != nil || plain.refuse != nil || plain.resumes {
				t.Errorf("%s: a plain PATCH uses status change recovery", name)
			}
			includeChildren := true
			request = withDecodedV2(request, &v2Request{bodyRead: true, body: patchIssueV2Input{IncludeChildren: &includeChildren}})
		}
		keyed := route.keyed(request)
		if (keyed.replay != nil) != keepsPoint || (keyed.refuse != nil) != resumes || keyed.resumes != resumes {
			t.Errorf("%s: replay=%t refusal=%t resumes=%t, want %t/%t/%t",
				name, keyed.replay != nil, keyed.refuse != nil, keyed.resumes, keepsPoint, resumes, resumes)
		}
		if (route.Recovery.handler != nil) != keepsPoint || (keepsPoint && (route.Handler != nil || !keyedMethod(route))) {
			t.Errorf("%s: recovery handler=%t separate handler=%t keyed=%t, want one recovery binding=%t",
				name, route.Recovery.handler != nil, route.Handler != nil, keyedMethod(route), keepsPoint)
		}
	}
	for name := range want {
		t.Errorf("the server mounts no recovery route %s", name)
	}
}
