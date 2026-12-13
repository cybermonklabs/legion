package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

func TestAgentRosterReadsFollowTheirReadersSight(t *testing.T) {
	t.Parallel()
	visible := statesSession(sendsOutside, statesSeen, "public-roster-role")
	private := statesSession(sendsHidden, statesSeen+1_000, "private-roster-role")
	private["machine_id"], private["capabilities"] = "private-roster-machine", []string{"private-roster-capability"}
	encoded := func() string {
		t.Helper()
		body, err := json.Marshal([]map[string]any{visible, private})
		if err != nil {
			t.Fatalf("encode listener roster: %v", err)
		}
		return string(body)
	}
	w := newSendsWorld(t, encoded(), nil)
	placeSessions(t, w.database, rlsHush, sendsHidden)
	lists := []sightList{}
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version
		lists = append(lists,
			sightList{version, prefix + "/agents"},
			sightList{version, prefix + "/agents/states?id=" + sendsOutside + "&id=" + sendsHidden},
			sightList{version, prefix + "/agents/states?role=public-roster-role&role=private-roster-role"})
	}
	shows := func(t *testing.T, list sightList, response *httptest.ResponseRecorder, wantVisible, wantPrivate bool) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want a populated eligible roster", list.target, response.Code, response.Body.String())
		}
		var rows []map[string]any
		if list.version == "v1" && strings.HasSuffix(list.target, "/agents") {
			rows = decodeBody[[]map[string]any](t, response)
		} else {
			answer := decodeBody[statesAnswer](t, response)
			rows = answer.Items
			if answer.Total != len(rows) {
				t.Errorf("%s total %d differs from its %d rows", list.target, answer.Total, len(rows))
			}
		}
		wantIDs := []string{}
		for _, item := range []struct {
			session map[string]any
			seen    bool
		}{{visible, wantVisible}, {private, wantPrivate}} {
			id := item.session["session_id"].(string)
			index := slices.IndexFunc(rows, func(row map[string]any) bool { return row["session_id"] == id })
			if !item.seen {
				for _, mark := range []string{id, item.session["title"].(string), item.session["dir"].(string), item.session["host"].(string)} {
					if strings.Contains(response.Body.String(), mark) {
						t.Errorf("%s exposes hidden roster metadata %q: %s", list.target, mark, response.Body.String())
					}
				}
				continue
			}
			wantIDs = append(wantIDs, id)
			if index < 0 {
				t.Errorf("%s misses eligible session %s", list.target, id)
				continue
			}
			row := rows[index]
			for _, key := range []string{"title", "dir", "machine_id", "host", "state"} {
				if row[key] != item.session[key] {
					t.Errorf("%s %s.%s = %v, want %v", list.target, id, key, row[key], item.session[key])
				}
			}
			for _, key := range []string{"roles", "capabilities"} {
				got, err := json.Marshal(row[key])
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(item.session[key])
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s %s.%s = %s, want %s", list.target, id, key, got, want)
				}
			}
		}
		gotIDs := []string{}
		for _, row := range rows {
			id, _ := row["session_id"].(string)
			gotIDs = append(gotIDs, id)
		}
		slices.Sort(gotIDs)
		slices.Sort(wantIDs)
		if !slices.Equal(gotIDs, wantIDs) {
			t.Errorf("%s lists %v, want exactly %v", list.target, gotIDs, wantIDs)
		}
		if !wantPrivate {
			for _, mark := range []string{"private-roster-role", "private-roster-machine", "private-roster-capability"} {
				if strings.Contains(response.Body.String(), mark) {
					t.Errorf("%s exposes hidden metadata %q", list.target, mark)
				}
			}
		}
	}
	t.Run("eligible_visible_and_hidden_sessions", func(t *testing.T) {
		for _, list := range lists {
			shows(t, list, w.readHolding(t, rlsMember, list.target, ""), true, false)
			shows(t, list, w.readHolding(t, rlsOwner, list.target, ""), true, true)
		}
	})
	t.Run("only_private_session_state_changes_keep_bobs_tags", func(t *testing.T) {
		held, bodies, ownerTags := map[string]string{}, map[string][]byte{}, map[string]string{}
		for _, list := range lists {
			first := w.readHolding(t, rlsMember, list.target, "")
			shows(t, list, first, true, false)
			held[list.target] = listETagOf(t, first, "bob's "+list.target)
			bodies[list.target] = bytes.Clone(first.Body.Bytes())
			ownerTags[list.target] = listETagOf(t, w.readHolding(t, rlsOwner, list.target, ""), "alice's "+list.target)
		}
		private["state"] = envoy.StateUnresponsive
		w.listener.mu.Lock()
		w.listener.sessions = encoded()
		w.listener.mu.Unlock()
		expireStoredRoster(t, w.served)
		for _, list := range lists {
			changed := w.readHolding(t, rlsOwner, list.target, ownerTags[list.target])
			shows(t, list, changed, true, true)
			if changed.Header().Get("ETag") == ownerTags[list.target] {
				t.Errorf("%s did not observe the private state change for alice", list.target)
			}
			requireNotModified(t, w.readHolding(t, rlsMember, list.target, held[list.target]), held[list.target], "bob's "+list.target+" after only the private session changed")
			plain := w.readHolding(t, rlsMember, list.target, "")
			shows(t, list, plain, true, false)
			if !bytes.Equal(plain.Body.Bytes(), bodies[list.target]) {
				t.Errorf("%s changes bob's body for a private-only state change", list.target)
			}
		}
	})
	t.Run("held_tags_follow_session_sight", func(t *testing.T) {
		w.requireNoShortcutOutlivesTheSight(t, rlsMember, lists, func(t *testing.T, list sightList, response *httptest.ResponseRecorder, seen bool) {
			shows(t, list, response, seen, false)
		}, func(t *testing.T) { placeSessions(t, w.database, rlsHush, sendsOutside) })
	})
	t.Run("all_public_roster_is_unchanged", func(t *testing.T) {
		w.exec(t, `update projects set visibility = 'public' where key = $1`, rlsHush)
		for _, list := range lists {
			response := w.readHolding(t, rlsMember, list.target, "")
			shows(t, list, response, true, true)
			tag := listETagOf(t, response, "all-public "+list.target)
			requireNotModified(t, w.readHolding(t, rlsMember, list.target, tag), tag, "unchanged all-public "+list.target)
			owner := w.readHolding(t, rlsOwner, list.target, "")
			if !bytes.Equal(response.Body.Bytes(), owner.Body.Bytes()) {
				t.Errorf("all-public %s differs between full readers", list.target)
			}
		}
	})
}
