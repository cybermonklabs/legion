package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// A result, a step and an old session group each store the id of the session that made them in a field of their own, and
// not as an item that a row policy could hide. So each of them stays for its readers, and the field has to lose the id.
func TestNoAnswerNamesAHiddenSessionInAPlainField(t *testing.T) {
	t.Parallel()
	const grouped = "session-of-a-visible-group"
	rig := newHiddenAgentRig(t)
	left := leaveAgentTraces(t, rig, "Work of a hidden session")
	awaitBackgroundWrites(t, rig.served)
	seedBroadcastSession(t, rig, grouped, brokerTestProject)
	seedGroupsTimeline(t, rig.database, []string{grouped}, nil, map[string]string{grouped: "Visible planner"})
	group := createSessionGroup(t, rig.database, "Visible crew", grouped)
	seedExec(t, rig.database, "the hidden session as the group's maker", `
		update delivery_session_groups set created_by = maker, updated_by = maker
		from (select jsonb_build_object('kind', 'session', 'id', $2::text) as maker) made where id = $1::uuid`, group.ID, privateAgent.session)
	seedExec(t, rig.database, "open the repository to the visible project",
		`update projects set default_repo = 'acme/widgets' where key = $1`, brokerTestProject)
	rig.makePrivate(t)

	from := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	view := timelineRange(from, from.Add(24*time.Hour), "")
	assertRelationshipDeliveryViewRefusal(t, rig.handler, view, limitedOutsider)
	for login, sees := range map[string]bool{brokerTestPerson: true, fullOutsider: false} {
		t.Run(login+"/the maker of a session group", func(t *testing.T) {
			sent := readRelationshipDeliveryView(t, rig.handler, view, login)
			var timeline groupsTimeline
			if err := json.Unmarshal(sent, &timeline); err != nil {
				t.Fatalf("decode the timeline: %v", err)
			}
			if groups := timeline.SessionGroups; len(groups) != 1 || groups[0].ID != group.ID || groups[0].Name != "Visible crew" ||
				!slices.Equal(groups[0].Sessions, []string{grouped}) {
				t.Fatalf("the timeline lists the groups %+v, want the one whose sessions are visible", groups)
			}
			made := timeline.SessionGroups[0]
			if named := made.CreatedBy.ID == privateAgent.session && made.UpdatedBy.ID == privateAgent.session; named != sees {
				t.Errorf("the group is made by %q and updated by %q: names the hidden session %t, want %t", made.CreatedBy.ID, made.UpdatedBy.ID, named, sees)
			}
			if !sees {
				requireNoHiddenAgent(t, "the timeline", string(sent), everyHiddenAgent)
			}
		})
	}

	stays := map[string][]string{
		"/api/v1/issues/" + left.issue + "/results": left.results,
		"/api/v2/issues/" + left.issue + "/checks":  left.results,
		"/api/v1/issues/" + left.issue + "/steps":   left.steps,
		"/api/v2/issues/" + left.issue + "/steps":   left.steps,
	}
	for _, login := range []string{fullOutsider, limitedOutsider} {
		t.Run(login+"/what the session made", func(t *testing.T) {
			for path, made := range stays {
				requireAgentsShown(t, path, dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login).Body.String(), made)
			}
			for _, path := range left.everyPath(t, rig) {
				var headers strings.Builder
				for name, values := range dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login).Header() {
					fmt.Fprintf(&headers, "%s: %s\n", name, strings.Join(values, ", "))
				}
				requireNoHiddenAgent(t, "a header of "+path, headers.String(), everyHiddenAgent)
			}
		})
	}
}
