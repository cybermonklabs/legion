//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/envoy"
	"github.com/cybermonklabs/legion/internal/contracts"
)

const (
	routeToHidden    = "role:legion-hidden-planner"
	routeToNoProject = "role:legion-nowhere-planner"
	routeToOwnRole   = "role:legion-hidden-scribe"
)

type heldRoute struct {
	route, issue, ask string
	seen, unseen      string
}

func (w *reasonWorld) read(t *testing.T, reader reasonReader, path string) *httptest.ResponseRecorder {
	t.Helper()
	request := w.request(t, reader, http.MethodGet, path, nil, "")
	response := w.Rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s: %d %s", reader.name, path, response.Code, response.Body)
	}
	return response
}

func (w *reasonWorld) routedIssues(t *testing.T, routes []*heldRoute) {
	t.Helper()
	for _, held := range routes {
		held.issue = apitest.CreatedIssue(t, "file the issue of "+held.route, w.Rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": apitest.SightSeen, "title": "Routed work", "force": true})).Key
		apitest.RequireTaken(t, "route to "+held.route,
			w.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+held.issue, map[string]string{"route": held.route}), http.StatusOK)
		held.ask = testserver.SeededID(t, w.Rig, "ask", "/api/v1/issues/"+held.issue+"/asks",
			map[string]any{"question": "Which way?", "options": []map[string]string{{"label": "Left"}, {"label": "Right"}}})
	}
}

func objectsIn(t *testing.T, body []byte, visit func(map[string]any)) {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			visit(value)
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(answer)
}

func reachesIn(t *testing.T, body []byte) map[string]string {
	t.Helper()
	reaches := map[string]string{}
	objectsIn(t, body, func(object map[string]any) {
		reach := object
		if nested, held := object["reach"].(map[string]any); held {
			reach = nested
		}
		route, routed := object["route"].(string)
		status, judged := reach["route_status"].(string)
		if !routed || !judged {
			return
		}
		var holder *string
		if named, held := reach["route_holder"].(string); held {
			holder = &named
		}
		reaches[route] = apitest.ReachText(&status, holder)
	})
	return reaches
}

func TestARouteThatAHiddenAgentHoldsReachesNobodyForWhoMayNotSeeIt(t *testing.T) {
	t.Parallel()
	const nobody = "no_holder null"
	live, silent := "live "+apitest.SightHiddenSession, "holder_unresponsive "+reasonOtherAgent
	routes := []*heldRoute{
		{route: "role:hidden-live", seen: live, unseen: nobody},
		{route: "session:" + apitest.SightHiddenSession, seen: live, unseen: nobody},
		{route: "role:hidden-silent", seen: silent, unseen: nobody},
		{route: "session:" + reasonOtherAgent, seen: silent, unseen: nobody},
		{route: routeToHidden, seen: "live " + reasonOpenAgent, unseen: nobody},
		{route: routeToNoProject, seen: "live " + reasonOpenAgent, unseen: nobody},
		{route: routeToOwnRole, unseen: nobody},
		{route: "role:open", seen: "live " + reasonOpenAgent, unseen: "live " + reasonOpenAgent},
		{route: "role:vacant", seen: nobody, unseen: nobody},
	}
	trace := &apitest.ListReadStatements{}
	asksWhomTheReaderSees := func(w *reasonWorld) bool {
		trace.Take()
		w.read(t, w.outsider, "/api/v1/issues?project="+apitest.SightSeen)
		return slices.ContainsFunc(trace.Take(), func(statement apitest.ListReadStatement) bool { return statement.Sql == access.RosterSessionsSQL })
	}
	check := func(w *reasonWorld, when string, told func(reasonReader, string) bool) {
		t.Helper()
		for _, reader := range []reasonReader{w.member, w.outsider, w.restricted, w.inside, w.agent} {
			want, kept := map[string]string{}, map[string][]string{"live": {}, "holder_unresponsive": {}, "no_holder": {}}
			for _, held := range routes {
				reach := held.unseen
				if told(reader, held.route) {
					reach = held.seen
				}
				status, _, _ := strings.Cut(reach, " ")
				want[held.route], kept[status] = reach, append(kept[status], held.issue)
			}
			for _, held := range routes {
				for _, path := range []string{
					"/api/v1/issues/" + held.issue, "/api/v2/issues/" + held.issue + "?include=reach",
					"/api/v1/asks/" + held.ask, "/api/v2/asks/" + held.ask + "?include=thread",
				} {
					if got := reachesIn(t, w.read(t, reader, path).Body.Bytes())[held.route]; got != want[held.route] {
						t.Errorf("%s, %s reads %s on %s as %q, want %q", when, reader.name, held.route, path, got, want[held.route])
					}
				}
			}
			issueLists := []string{"/api/v2/issues?project=" + apitest.SightSeen, "/api/v2/issues?claim=takeable&project=" + apitest.SightSeen}
			if reader.name != w.restricted.name {
				issueLists = append(issueLists, "/api/v1/issues?project="+apitest.SightSeen)
			}
			lists := slices.Clone(issueLists)
			if reader.name != w.restricted.name {
				lists = append(lists, "/api/v2/asks?include=thread&project="+apitest.SightSeen)
			}
			if reader.caller == nil && reader.name != w.restricted.name {
				lists = append(lists, "/api/v1/inbox?project="+apitest.SightSeen)
			}
			for _, path := range lists {
				got := reachesIn(t, w.read(t, reader, path).Body.Bytes())
				for _, held := range routes {
					if got[held.route] != want[held.route] {
						t.Errorf("%s, %s reads %s in %s as %q, want %q", when, reader.name, held.route, path, got[held.route], want[held.route])
					}
				}
			}
			for status, issues := range kept {
				slices.Sort(issues)
				for _, list := range issueLists {
					path := list + "&route_status=" + status
					var listed []string
					objectsIn(t, w.read(t, reader, path).Body.Bytes(), func(object map[string]any) {
						if key, isIssue := object["key"].(string); isIssue && object["title"] != nil {
							listed = append(listed, key)
						}
					})
					slices.Sort(listed)
					if !slices.Equal(listed, issues) {
						t.Errorf("%s, %s reads %s as %v, want %v", when, reader.name, path, listed, issues)
					}
				}
			}
		}
	}
	w := newReasonWorld(t, trace, func(w *reasonWorld) {
		w.listener.set(func(l *reasonListener) {
			l.titles[w.agent.session] = reasonOpenTitle
			l.roles = map[string][]string{
				apitest.SightHiddenSession: {"hidden-live"}, reasonOtherAgent: {"hidden-silent"}, w.agent.session: {strings.TrimPrefix(routeToOwnRole, "role:")},
				reasonOpenAgent: {"open", strings.TrimPrefix(routeToHidden, "role:"), strings.TrimPrefix(routeToNoProject, "role:")},
			}
			l.states = map[string]reasonState{reasonOtherAgent: {state: envoy.StateUnresponsive, seen: time.Now()}}
		})
		apitest.SeedSession(t, w.Rig.Database, w.agent.session, apitest.SightSeen)
		for _, held := range routes {
			if held.route == routeToOwnRole {
				held.seen = "live " + w.agent.session
			}
		}
		w.routedIssues(t, routes)
		check(w, "while nothing is private", func(reader reasonReader, _ string) bool { return reader.name != w.restricted.name })
		if asksWhomTheReaderSees(w) {
			t.Error("a list reads which agents its reader sees while nothing is private")
		}
	})
	check(w, "while the agents' project is private", func(reader reasonReader, route string) bool {
		switch route {
		case routeToNoProject:
			return false
		case routeToOwnRole:
			return reader.told || reader.name == w.agent.name
		}
		return reader.told
	})
	if !asksWhomTheReaderSees(w) {
		t.Error("a list does not read which agents its reader sees while a project is private")
	}
}

func livenessIn(t *testing.T, body []byte, since time.Time) []string {
	t.Helper()
	var states []string
	text := func(value any) string {
		at, isText := value.(string)
		if !isText {
			return "null"
		}
		if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil && !parsed.Before(since) && !parsed.After(time.Now()) {
			return "now"
		}
		return at
	}
	objectsIn(t, body, func(object map[string]any) {
		if state, judged := object["holder_state"].(string); judged {
			states = append(states, state+" "+text(object["last_seen"])+" "+text(object["takeable_at"]))
		}
	})
	return slices.Compact(states)
}

func TestAClaimThatAHiddenAgentHoldsSaysOnlyWhetherItCanBeTaken(t *testing.T) {
	t.Parallel()
	const grace = contracts.IssueClaimUnresponsiveGrace
	start := time.Now().UTC().Truncate(time.Millisecond)
	recent, stale := start.Add(-grace/2), start.Add(-2*grace)
	at := func(when time.Time) string { return when.Format(time.RFC3339Nano) }
	states := []struct {
		name         string
		listed       *reasonState
		seen, unseen string
		takeable     bool
	}{
		{"live", &reasonState{state: envoy.StateLive, seen: recent}, "live " + at(recent) + " null", "unknown null null", false},
		{"silent for less than the grace", &reasonState{state: envoy.StateUnresponsive, seen: recent},
			"unresponsive " + at(recent) + " " + at(recent.Add(grace)), "unknown null null", false},
		{"silent for longer than the grace", &reasonState{state: envoy.StateUnresponsive, seen: stale},
			"unresponsive " + at(stale) + " " + at(stale.Add(grace)), "gone null now", true},
		{"gone", nil, "gone null now", "gone null now", true},
	}
	check := func(w *reasonWorld, when string, told func(reasonReader) bool) {
		t.Helper()
		for _, holder := range states {
			w.listener.set(func(l *reasonListener) {
				delete(l.titles, apitest.SightHiddenSession)
				if holder.listed != nil {
					l.titles[apitest.SightHiddenSession] = reasonTitle
					l.states = map[string]reasonState{apitest.SightHiddenSession: *holder.listed}
				}
			})
			for _, reader := range []reasonReader{w.member, w.outsider, w.restricted, w.inside, w.agent} {
				want := holder.unseen
				if told(reader) {
					want = holder.seen
				}
				paths := []string{
					"/api/v1/issues/" + w.Seen.Issue, "/api/v2/issues/" + w.Seen.Issue + "?include=reach", "/api/v2/issues?project=" + apitest.SightSeen,
				}
				if reader.name != w.restricted.name {
					paths = append(paths, "/api/v1/issues?project="+apitest.SightSeen)
				}
				takeable := "/api/v2/issues?claim=takeable&project=" + apitest.SightSeen
				if holder.takeable {
					paths = append(paths, takeable)
				} else if body := w.read(t, reader, takeable).Body.String(); strings.Contains(body, fmt.Sprintf(`"key":%q`, w.Seen.Issue)) {
					t.Errorf("%s, %s finds a holder that is %s on %s, want its issue left out: %s", when, reader.name, holder.name, takeable, body)
				}
				for _, path := range paths {
					body := w.read(t, reader, path).Body
					if got := livenessIn(t, body.Bytes(), start); !slices.Equal(got, []string{want}) {
						t.Errorf("%s, %s reads a holder that is %s on %s as %q, want %q", when, reader.name, holder.name, path, got, want)
					}
					if !strings.Contains(body.String(), fmt.Sprintf(`"id":%q`, apitest.SightHiddenSession)) {
						t.Errorf("%s, %s reads no holder of the claim on %s: %s", when, reader.name, path, body)
					}
				}
			}
		}
	}
	w := newReasonWorld(t, nil, func(w *reasonWorld) {
		rosters := api.ServerRostersForTest(w.Rig.Served)
		*core.RosterCacheTtlForTest(rosters), *core.RosterCacheSilenceTTLForTest(rosters) = 0, 0
		w.heldBy(t, apitest.SightHiddenSession)
		check(w, "while nothing is private", func(reader reasonReader) bool { return reader.name != w.restricted.name })
	})
	check(w, "while the agent's project is private", func(reader reasonReader) bool { return reader.told })
}
