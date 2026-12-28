package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEditShowsNothingHiddenOfTheAnchorsItRefreshes: the step that refreshes a document's anchors reads each question and comment
// on it as the tables' owner.
func TestAnEditShowsNothingHiddenOfTheAnchorsItRefreshes(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "A public issue", map[string]any{"spec": "The quick brown fox jumps."})
	spec := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil)).PrimaryArtifactID
	rig.makePrivate(t)
	const outsider = "bob"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")

	at := "/api/v1/issues/" + issue
	onTheFox := func(body map[string]any) map[string]any {
		body["anchor"] = map[string]any{"artifact": "spec", "quote": "brown fox"}
		return body
	}
	hiddenWriter := hiddenWriterWrites(t, rig)
	readable := []string{
		createdID(t, rig.asPerson(t, http.MethodPost, at+"/comments", onTheFox(map[string]any{"body": "A remark for everybody."}))),
		createdID(t, hiddenWriter(http.MethodPost, at+"/comments", onTheFox(map[string]any{"body": "A remark of the agent."}), http.StatusCreated)),
		createdID(t, hiddenWriter(http.MethodPost, at+"/asks", onTheFox(map[string]any{"question": "Which fox?"}), http.StatusCreated)),
	}
	const own = "A remark for its writer alone."
	alone := createdID(t, rig.asPerson(t, http.MethodPost, at+"/comments", onTheFox(map[string]any{"body": own, "visibility": "author"})))

	edited := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "brown", "with": "red"}}}, outsider)
	requireTaken(t, "edit the document as the outsider", edited, http.StatusOK)

	type event struct {
		ID      int64  `json:"id"`
		Type    string `json:"type"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	eventsOf := func(login, version string) (string, []event) {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/issues/"+issue+"/events?limit=200", nil, login)
		requireTaken(t, login+" reads the events", response, http.StatusOK)
		if version == "v1" {
			return response.Body.String(), decodeBody[[]event](t, response)
		}
		return response.Body.String(), decodeBody[page[event]](t, response).Items
	}
	refreshed := func(events []event) []string {
		var ids []string
		for _, event := range events {
			if strings.HasSuffix(event.Type, ".anchor_refreshed") {
				ids = append(ids, event.Payload.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	everything := append(slices.Clone(readable), alone)
	slices.Sort(everything)
	slices.Sort(readable)
	testwait.Until(t, "the refresh of every anchor, as their writer reads it", func() ([]string, bool) {
		_, events := eventsOf(brokerTestPerson, "v1")
		return refreshed(events), slices.Equal(refreshed(events), everything)
	})
	for _, version := range []string{"v1", "v2"} {
		if body, _ := eventsOf(brokerTestPerson, version); namesHiddenWriter(body) == "" || !strings.Contains(body, own) {
			t.Fatalf("%s: a member of both projects reads neither the agent nor the remark, so the outsider's silence proves nothing: %s", version, body)
		}
		body, events := eventsOf(outsider, version)
		if got := refreshed(events); !slices.Equal(got, readable) {
			t.Errorf("%s: the outsider reads the refresh of %q, want %q", version, got, readable)
		}
		if named := namesHiddenWriter(body); named != "" || strings.Contains(body, own) || strings.Contains(body, alone) {
			t.Errorf("%s: the outsider's events name the hidden writer (%q) or the remark for its writer alone: %s", version, named, body)
		}
	}
	answer := edited.Body.String()
	if named := namesHiddenWriter(answer); named != "" || strings.Contains(answer, own) || strings.Contains(answer, alone) {
		t.Errorf("the edit's answer names the hidden writer (%q) or the remark for its writer alone: %s", named, answer)
	}
	if recipients := decodeBody[writeRecipientFields](t, edited).Recipients; recipients != nil {
		_, events := eventsOf(outsider, "v1")
		for _, id := range recipients.EventIDs {
			if !slices.ContainsFunc(events, func(event event) bool { return event.ID == id }) {
				t.Errorf("the edit's answer gives the outsider the event %d, which the outsider cannot read", id)
			}
		}
	}
}
