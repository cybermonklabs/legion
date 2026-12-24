//go:build e2e

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const identifierRefusalBuildClassCommit = "d00d0711341df8d9c0551ca3261a506646c8ac75"

var identifierRefusalBuildKinds = map[string][]string{
	"DELETE /api/v1/messages/{id}":                                   {"message.deleted"},
	"DELETE /api/v2/artifacts/{id}":                                  {"artifact.removed"},
	"DELETE /api/v2/messages/{id}":                                   {"message.deleted"},
	"PATCH /api/v1/artifacts/{id}":                                   {"artifact.renamed"},
	"PATCH /api/v1/issues/{key}":                                     {"issue.updated"},
	"PATCH /api/v1/messages/{id}":                                    {"message.edited"},
	"PATCH /api/v1/priorities/{id}":                                  {"priority.updated"},
	"PATCH /api/v2/artifacts/{id}":                                   {"artifact.renamed"},
	"PATCH /api/v2/messages/{id}":                                    {"message.edited"},
	"PATCH /api/v2/priorities/{id}":                                  {"priority.updated"},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":             {"decision.kept"},
	"POST /api/v1/artifacts/{id}/comments":                           {"comment.created"},
	"POST /api/v1/artifacts/{id}/edits":                              {"artifact.version"},
	"POST /api/v1/artifacts/{id}/plan-reviews":                       {"artifact.approved"},
	"POST /api/v1/artifacts/{id}/rebuild":                            {"artifact.version"},
	"POST /api/v1/artifacts/{id}/reviews":                            {"artifact.changes_requested"},
	"POST /api/v1/artifacts/{id}/versions":                           {"artifact.version"},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":          {"artifact.changes_requested"},
	"POST /api/v1/comments/{id}/accept":                              {"artifact.version", "suggestion.accepted"},
	"POST /api/v1/comments/{id}/reject":                              {"suggestion.rejected"},
	"POST /api/v1/comments/{id}/reopen":                              {"comment.reopened"},
	"POST /api/v1/comments/{id}/reply":                               {"comment.answered"},
	"POST /api/v1/comments/{id}/resolve":                             {"comment.resolved"},
	"POST /api/v1/issues":                                            {"issue.created"},
	"POST /api/v1/issues/{key}/artifacts":                            {"artifact.created"},
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":               {"artifact.version"},
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":   {"document.retired"},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":            {"artifact.version"},
	"POST /api/v1/issues/{key}/claim":                                {"issue.claimed"},
	"POST /api/v1/issues/{key}/comments":                             {"comment.created"},
	"POST /api/v1/issues/{key}/handoffs/{phase}":                     {"handoff.recorded"},
	"POST /api/v1/issues/{key}/messages":                             {"message.created"},
	"POST /api/v1/issues/{key}/results":                              {"result.recorded"},
	"POST /api/v1/issues/{key}/status-change":                        {"issue.updated"},
	"POST /api/v1/issues/{key}/status-writes":                        {"issue.updated"},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":         {"message.accepted"},
	"POST /api/v1/messages/{id}/reply":                               {"message.answered"},
	"POST /api/v1/priorities":                                        {"priority.updated"},
	"POST /api/v1/projects":                                          {"project.created"},
	"POST /api/v1/projects/{key}/artifacts":                          {"artifact.created"},
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":             {"artifact.version"},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":          {"artifact.version"},
	"POST /api/v1/results/{id}/retract":                              {"result.retracted"},
	"POST /api/v2/artifacts/{id}/comments":                           {"comment.created"},
	"POST /api/v2/artifacts/{id}/edits":                              {"artifact.version"},
	"POST /api/v2/artifacts/{id}/plan-reviews":                       {"artifact.approved"},
	"POST /api/v2/artifacts/{id}/rebuilds":                           {"artifact.version"},
	"POST /api/v2/artifacts/{id}/reviews":                            {"artifact.changes_requested"},
	"POST /api/v2/artifacts/{id}/versions":                           {"artifact.version"},
	"POST /api/v2/comments/{id}/replies":                             {"comment.answered"},
	"POST /api/v2/issues":                                            {"issue.created"},
	"POST /api/v2/issues/{key}/artifacts":                            {"artifact.created"},
	"POST /api/v2/issues/{key}/comments":                             {"comment.created"},
	"POST /api/v2/issues/{key}/handoffs":                             {"handoff.recorded"},
	"POST /api/v2/issues/{key}/messages":                             {"message.created"},
	"POST /api/v2/issues/{key}/results":                              {"result.recorded"},
	"POST /api/v2/issues/{key}/status-writes":                        {"issue.updated"},
	"POST /api/v2/messages/{id}/replies":                             {"message.answered"},
	"POST /api/v2/priorities":                                        {"priority.updated"},
	"POST /api/v2/projects":                                          {"project.created"},
	"POST /api/v2/projects/{key}/artifacts":                          {"artifact.created"},
	"PUT /api/v1/issues/{key}/plans/{id}":                            {"plan.recorded"},
	"PUT /api/v1/issues/{key}/role-holders":                          {"issue.role_holders_changed"},
	"PUT /api/v1/issues/{key}/steps/{id}":                            {"step.recorded"},
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                 {"step.recorded"},
	"PUT /api/v1/issues/{key}/steps/{id}/experiment":                 {"step.recorded"},
	"PUT /api/v1/issues/{key}/steps/{id}/rating":                     {"step.recorded"},
	"PUT /api/v1/me/agents/{session_id}/state":                       {"user_agent_state.updated"},
	"PUT /api/v1/me/asks/{id}/snooze":                                {"user_state.updated"},
	"PUT /api/v1/me/issues/{key}/state":                              {"user_state.updated"},
	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}": {"settings.architecture_source.updated"},
	"PUT /api/v1/projects/{key}/default-assignee":                    {"settings.project_default_assignee.updated"},
	"PUT /api/v1/projects/{key}/default-repository":                  {"project.updated"},
	"PUT /api/v1/projects/{key}/gated-steps":                         {"project.updated"},
	"PUT /api/v1/projects/{key}/proven-sessions":                     {"project.updated"},
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":         {"settings.spec_source.updated"},
	"PUT /api/v2/issues/{key}/claim":                                 {"issue.claimed"},
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state":            {"decision.kept"},
	"PUT /api/v2/issues/{key}/plans/{id}":                            {"plan.recorded"},
	"PUT /api/v2/issues/{key}/role-holder-session-set":               {"issue.role_holders_changed"},
	"PUT /api/v2/issues/{key}/role-holder-set":                       {"issue.role_holders_changed"},
	"PUT /api/v2/issues/{key}/steps/{id}":                            {"step.recorded"},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set":                 {"step.recorded"},
	"PUT /api/v2/issues/{key}/steps/{id}/experiment":                 {"step.recorded"},
	"PUT /api/v2/issues/{key}/steps/{id}/rating":                     {"step.recorded"},
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state":           {"message.accepted"},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {"settings.architecture_source.updated"},
	"PUT /api/v2/results/{id}/state":                                 {"result.retracted"},
}

var identifierRefusalBuildNoEvent = []string{
	"DELETE /api/v2/credential-grants/{id}",
	"DELETE /api/v2/machine-logins/{id}",
	"DELETE /api/v2/me/agent-tokens/{id}",
	"DELETE /api/v2/me/signins/{id}",
	"PATCH /api/v1/delivery/session-groups/{id}",
	"PATCH /api/v1/me/agent-tokens/{id}",
	"PATCH /api/v2/me/agent-tokens/{id}",
	"PATCH /api/v2/session-groups/{id}",
	"POST /api/v1/delivery/session-groups",
	"POST /api/v1/issues/{key}/constraints",
	"POST /api/v1/issues/{key}/lenses",
	"POST /api/v1/issues/{key}/nodes/{id}/findings",
	"POST /api/v1/issues/{key}/nodes/{id}/pointers",
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	"POST /api/v1/issues/{key}/risks",
	"POST /api/v1/me/agent-tokens",
	"POST /api/v2/issues/{key}/lenses",
	"POST /api/v2/me/agent-tokens",
	"POST /api/v2/session-groups",
	"PUT /api/v1/asks/{id}/agreement",
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/design-gates",
	"PUT /api/v1/me/documents/{id}/read",
	"PUT /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v1/settings/delivery",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/projects/{key}/legion/daemon",
	"PUT /api/v2/settings/delivery",
}

type identifierRefusalBuildChoice struct {
	Kinds  []string
	Body   bool
	Choose func(path map[string]string, body map[string]any) ([]string, error)
}

var identifierRefusalBuildChosen = map[string]identifierRefusalBuildChoice{
	"PATCH /api/v2/issues/{key}": {Kinds: []string{"issue.updated"}, Body: true, Choose: func(_ map[string]string, body map[string]any) ([]string, error) {
		fields := slices.DeleteFunc(slices.Sorted(maps.Keys(body)), func(field string) bool { return field == "actor" })
		if slices.Equal(fields, []string{"design_gates"}) {
			return nil, nil
		}
		return []string{"issue.updated"}, nil
	}},
	"PATCH /api/v2/me/marks/{kind}/{id}": {Kinds: identifierMarkEventKinds, Choose: func(path map[string]string, _ map[string]any) ([]string, error) {
		return identifierMarkKinds(path["kind"])
	}},
	"PATCH /api/v2/me/marks": {Kinds: identifierMarkEventKinds, Body: true, Choose: func(_ map[string]string, body map[string]any) ([]string, error) {
		items, _ := body["items"].([]any)
		var kinds []string
		for _, item := range items {
			entry, _ := item.(map[string]any)
			kind, _ := entry["kind"].(string)
			written, err := identifierMarkKinds(kind)
			if err != nil {
				return nil, err
			}
			kinds = append(kinds, written...)
		}
		return kinds, nil
	}},
	"PATCH /api/v2/projects/{key}": {Kinds: []string{"settings.project_default_assignee.updated", "project.updated"}, Body: true, Choose: func(_ map[string]string, body map[string]any) ([]string, error) {
		var kinds []string
		if _, ok := body["default_assignee"]; ok {
			kinds = append(kinds, "settings.project_default_assignee.updated")
		}
		if on, _ := body["proven_sessions"].(bool); on {
			kinds = append(kinds, "project.updated")
		}
		for _, field := range []string{"gated_steps", "default_repository"} {
			if _, ok := body[field]; ok {
				kinds = append(kinds, "project.updated")
			}
		}
		return kinds, nil
	}},
	"PUT /api/v1/projects/{key}/controller":         {Kinds: []string{"project.controller_changed"}, Body: true, Choose: identifierControllerChosen},
	"PUT /api/v2/projects/{key}/controller":         {Kinds: []string{"project.controller_changed"}, Body: true, Choose: identifierControllerChosen},
	"DELETE /api/v1/projects/{key}/proven-sessions": {Choose: identifierNoEventChosen},
	"POST /api/v1/agents/{session_id}/artifacts":    {Choose: identifierNoEventChosen},
	"POST /api/v2/agents/{session_id}/artifacts":    {Choose: identifierNoEventChosen},
	"POST /api/v1/definitions":                      {Choose: identifierNoEventChosen},
	"POST /api/v2/definitions":                      {Choose: identifierNoEventChosen},
	"POST /api/v1/me/inbox/read":                    {Choose: identifierNoEventChosen},
	"POST /api/v1/me/inbox/read-by-type":            {Choose: identifierNoEventChosen},
	"POST /api/v1/me/inbox/dismiss":                 {Choose: identifierNoEventChosen},
	"POST /api/v1/me/inbox/dismiss-by-type":         {Choose: identifierNoEventChosen},
	"PUT /api/v2/comments/{id}/state": {Kinds: []string{"artifact.version", "suggestion.accepted", "comment.reopened", "suggestion.rejected", "comment.resolved"}, Body: true,
		Choose: func(_ map[string]string, body map[string]any) ([]string, error) {
			switch state, _ := body["state"].(string); state {
			case "accepted":
				return []string{"artifact.version", "suggestion.accepted"}, nil
			case "open":
				return []string{"comment.reopened"}, nil
			case "rejected":
				return []string{"suggestion.rejected"}, nil
			case "resolved":
				return []string{"comment.resolved"}, nil
			default:
				return nil, fmt.Errorf("no comment state %q", state)
			}
		}},
}

func identifierNoEventChosen(map[string]string, map[string]any) ([]string, error) { return nil, nil }

func identifierControllerChosen(_ map[string]string, body map[string]any) ([]string, error) {
	if body["session"] == nil {
		return nil, nil
	}
	return []string{"project.controller_changed"}, nil
}

var identifierMarkEventKinds = []string{"user_state.updated", "user_agent_state.updated"}

func identifierMarkKinds(kind string) ([]string, error) {
	switch kind {
	case "issue", "ask":
		return []string{"user_state.updated"}, nil
	case "agent":
		return []string{"user_agent_state.updated"}, nil
	case "document", "thread", "message":
		return nil, nil
	}
	return nil, fmt.Errorf("no mark kind %q", kind)
}

func identifierRefusalBuildPredicted(sent *identifierSentRequest) (identifierWToBPrediction, bool) {
	route := sent.Method + " " + sent.Pattern
	kinds, ok := identifierRefusalBuildKinds[route]
	if choice, chosen := identifierRefusalBuildChosen[route]; chosen {
		values, err := identifierPathValues(sent.Pattern, sent.Path)
		body := map[string]any{}
		if err != nil || (choice.Body && len(sent.Body) > 0 && json.Unmarshal(sent.Body, &body) != nil) {
			return identifierWToBPrediction{}, false
		}
		if kinds, err = choice.Choose(identifierNamedPathValues(sent.Pattern, values), body); err != nil {
			return identifierWToBPrediction{}, false
		}
		ok = true
	}
	if !ok && slices.Contains(identifierRefusalBuildNoEvent, route) {
		ok = true
	}
	if !ok {
		return identifierWToBPrediction{}, false
	}
	events := make([]identifierWToBPredictedEvent, len(kinds))
	for i, kind := range kinds {
		events[i] = wtobPredictedEventOf(kind)
	}
	return wtobPredictEvents(events...), true
}

func identifierNamedPathValues(pattern string, values []string) map[string]string {
	out := map[string]string{}
	for segment := range strings.SplitSeq(pattern, "/") {
		if len(out) == len(values) {
			break
		}
		if len(segment) >= 3 && segment[0] == '{' && segment[len(segment)-1] == '}' {
			out[strings.TrimSuffix(segment[1:len(segment)-1], "...")] = values[len(out)]
		}
	}
	return out
}

func identifierRefusalBuildFixture(mode identifierComparisonMode, right identifierObservedAnswer, seeds *identifierRecipientSeeds, fixture identifierWToBFixture) (identifierWToBFixture, error) {
	sent := right.Sent
	if mode != compareWToB || sent == nil {
		return fixture, nil
	}
	route := sent.Method + " " + sent.Pattern
	p, classed := identifierRefusalBuildPredicted(sent)
	switch {
	case classed && seeds != nil:
		return fixture, fmt.Errorf("%s has a route class and the builder's recipient seeds", route)
	case seeds != nil:
		census, err := identifierRouteReach()
		if err != nil {
			return fixture, err
		}
		for _, ev := range seeds.Events {
			if !slices.Contains(census[route], ev.Kind) {
				return fixture, fmt.Errorf("%s: the builder's seeds name %s, which its handler cannot reach", route, ev.Kind)
			}
		}
		if !wtobFxSucceeded(right) {
			return fixture, nil
		}
		resolved := *seeds
		if seeds.MintedMessage != "" {
			id, err := identifierMintedMessage(right, seeds.MintedMessage)
			if err != nil {
				return fixture, fmt.Errorf("%s: %w", route, err)
			}
			resolved.Deliveries = slices.Clone(seeds.Deliveries)
			for i := range resolved.Deliveries {
				if resolved.Deliveries[i].ItemID == "" {
					resolved.Deliveries[i].ItemID = id
				}
			}
		}
		if p, err = identifierSeededPrediction(resolved); err != nil {
			return fixture, fmt.Errorf("%s: %w", route, err)
		}
	case !classed:
		return fixture, nil
	}
	fixture.Predicted = map[string]identifierWToBPrediction{"": p}
	return fixture, nil
}

func identifierMintedMessage(right identifierObservedAnswer, member string) (string, error) {
	var value any
	if json.Unmarshal(right.Body, &value) != nil {
		return "", fmt.Errorf("B's answer is no JSON, so it names no message at %s", member)
	}
	for _, key := range strings.Split(member, ".") {
		switch node := value.(type) {
		case map[string]any:
			value = node[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(node) {
				return "", fmt.Errorf("B's answer names no message at %s", member)
			}
			value = node[i]
		default:
			return "", fmt.Errorf("B's answer names no message at %s", member)
		}
	}
	id, _ := value.(string)
	if id == "" {
		return "", fmt.Errorf("B's answer names no message at %s", member)
	}
	var added []string
	if right.RequestEffects != nil {
		for _, row := range right.RequestEffects.Tables["messages"] {
			after, _ := row.Columns["after"].(map[string]any)
			if row.Columns["operation"] == "added" && after != nil {
				added = append(added, fmt.Sprint(after["id"]))
			}
		}
	}
	if len(added) != 1 || added[0] != id {
		return "", fmt.Errorf("B's answer names message %q, but the write created %v", id, added)
	}
	return id, nil
}

var identifierRouteReachOnce struct {
	sync.Once
	reach map[string][]string
	err   error
}

func identifierRouteReach() (map[string][]string, error) {
	once := &identifierRouteReachOnce
	once.Do(func() {
		raw, err := os.ReadFile(identifierRouteEventsPath)
		if err != nil {
			once.err = err
			return
		}
		var file struct {
			BaseCommit string `json:"base_commit"`
			Routes     map[string][]struct {
				Type string `json:"type"`
			} `json:"routes"`
		}
		if err := json.Unmarshal(raw, &file); err != nil {
			once.err = fmt.Errorf("decode %s: %w", identifierRouteEventsPath, err)
			return
		}
		if file.BaseCommit != identifierRefusalBuildClassCommit {
			once.err = fmt.Errorf("the route event census was taken at %s, but the classes cite %s: take both at the tested main", file.BaseCommit, identifierRefusalBuildClassCommit)
			return
		}
		once.reach = map[string][]string{}
		for route, types := range file.Routes {
			once.reach[route] = []string{}
			for _, typ := range types {
				once.reach[route] = append(once.reach[route], typ.Type)
			}
		}
	})
	return once.reach, once.err
}

var identifierRouteEventsPath = filepath.Join("testdata", "identifier-refusals", "route-events.json")

func identifierRefusalBuildOutsideCensus(kinds map[string][]string, noEvent []string, census map[string][]string) []string {
	var out []string
	for _, route := range slices.Sorted(maps.Keys(kinds)) {
		reach, listed := census[route]
		if !listed {
			out = append(out, route+": the census lists no such route")
			continue
		}
		for _, kind := range kinds[route] {
			if !slices.Contains(reach, kind) {
				out = append(out, fmt.Sprintf("%s: predicts %s, which its handler cannot reach", route, kind))
			}
		}
	}
	for _, route := range noEvent {
		reach, listed := census[route]
		switch {
		case !listed:
			out = append(out, route+": the census lists no such route")
		case len(reach) > 0:
			out = append(out, fmt.Sprintf("%s: predicts no event, but its handler reaches %s", route, strings.Join(reach, ", ")))
		}
	}
	return out
}

// TestIdentifierRefusalBuildClassesStayInTheCensus holds every route class to the route event
// census taken at the commit the classes cite: each predicted kind is one its route's handler can
// reach, and each no-event route reaches none. A kind outside its route's reach, a route the census
// does not list and a no-event route that reaches a type each fail, naming the route.
func TestIdentifierRefusalBuildClassesStayInTheCensus(t *testing.T) {
	t.Parallel()
	census, err := identifierRouteReach()
	if err != nil {
		t.Fatal(err)
	}
	classes := maps.Clone(identifierRefusalBuildKinds)
	for route, choice := range identifierRefusalBuildChosen {
		if _, both := classes[route]; both || slices.Contains(identifierRefusalBuildNoEvent, route) {
			t.Errorf("%s has two classes", route)
		}
		classes[route] = choice.Kinds
	}
	if outside := identifierRefusalBuildOutsideCensus(classes, identifierRefusalBuildNoEvent, census); len(outside) > 0 {
		t.Fatalf("route classes outside the census:\n%s", strings.Join(outside, "\n"))
	}
	for name, c := range map[string]struct {
		kinds   map[string][]string
		noEvent []string
		names   string
	}{
		"a-kind-outside-its-route's-reach": {map[string][]string{"POST /api/v1/issues": {"comment.deleted"}}, nil, "POST /api/v1/issues: predicts comment.deleted"},
		"a-route-the-census-lacks":         {map[string][]string{"POST /api/v1/nowhere": {"issue.created"}}, nil, "POST /api/v1/nowhere: the census lists no such route"},
		"a-no-event-route-that-reaches":    {nil, []string{"POST /api/v1/issues"}, "POST /api/v1/issues: predicts no event, but its handler reaches"},
	} {
		if got := strings.Join(identifierRefusalBuildOutsideCensus(c.kinds, c.noEvent, census), "\n"); !strings.Contains(got, c.names) {
			t.Errorf("%s: got %q, want it to name %q", name, got, c.names)
		}
	}
}

// TestIdentifierRefusalBuildComparisonHoldsWB1ToTheClass drives refusal-build's W-to-B comparison
// (identifierWarningComparison) of an accepted comment create: B's answer naming the event its
// route's class appends and no recipient compares equal; a recipient, another event id, an event of
// a kind the class does not name and a write_recipients the class does not predict fail. A route
// with no class takes the builder's seeds: an ask opened on an issue, asked of a person, compares
// equal naming that person and fails without; seeds naming a kind the route cannot reach, seeds on
// a route that has a class, and seeds the selection predictor cannot follow are errors naming the
// route. A delivery of the message the write minted takes the id B's answer names where the
// request's window added that one messages row; an answer naming another message, a window that
// added two, and an answer naming none are errors naming the route and the id. B-to-H gets no
// prediction.
func TestIdentifierRefusalBuildComparisonHoldsWB1ToTheClass(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v1/issues/{key}/comments"
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/K-1/comments", Body: `{"body":"x"}`}
	created := wtobTestEvent(7, "comment.created", map[string]any{"id": "c-1"})
	w := wtobTestAnswer(0, 201, `{"id":"c-1"}`+"\n", nil)
	w.Method, w.RequestEffects = http.MethodPost, wtobTestDelta(0, map[string][]r4TableRow{"events": {created}}, nil)
	answer := func(recipients string, events ...r4TableRow) identifierObservedAnswer {
		b := wtobTestAnswer(1, 201, `{"id":"c-1","write_recipients":`+recipients+`}`+"\n", nil)
		b.Method, b.RequestEffects = http.MethodPost, wtobTestDelta(1, map[string][]r4TableRow{"events": events}, nil)
		b.Sent = &identifierSentRequest{Method: http.MethodPost, Pattern: pattern, Path: req.Path, ContentType: "application/json", Body: []byte(req.Body)}
		return b
	}
	fixtureOf := func(mode identifierComparisonMode, right identifierObservedAnswer, seeds *identifierRecipientSeeds) identifierWToBFixture {
		t.Helper()
		fixture, err := identifierRefusalBuildFixture(mode, right, seeds, identifierWToBFixture{})
		if err != nil {
			t.Fatal(err)
		}
		return fixture
	}
	compare := func(left, b identifierObservedAnswer, seeds *identifierRecipientSeeds) identifierComparisonResult {
		return identifierWarningComparison(compareWToB, "refusal-build/case/ordinary", left, b, req, req, nil, fixtureOf(compareWToB, b, seeds), newIdentifierIDBinder(), nil, identifierEffectConfig{})
	}
	if res := compare(w, answer(`{"known":true,"items":[],"event_ids":[7]}`, created), nil); !res.Equal {
		t.Fatalf("B's answer naming the class's event and no recipient must compare equal: %v", res.Differences)
	}
	delivery := wtobTestEvent(8, "comment.delivery", map[string]any{"comment_id": "c-1"})
	for name, b := range map[string]identifierObservedAnswer{
		"a-recipient":                answer(`{"known":true,"items":[{"kind":"session","id":"ses-a","state":"routed"}],"event_ids":[7]}`, created),
		"another-event-id":           answer(`{"known":true,"items":[],"event_ids":[9]}`, created),
		"an-event-of-another-kind":   answer(`{"known":true,"items":[],"event_ids":[7,8]}`, created, delivery),
		"an-unknown-audience":        answer(`{"known":false,"items":[],"event_ids":[7]}`, created),
		"no-row-of-the-class's-kind": answer(`{"known":true,"items":[],"event_ids":[8]}`, delivery),
	} {
		if res := compare(w, b, nil); res.Equal {
			t.Errorf("%s compared equal", name)
		}
	}
	sent := answer("{}").Sent
	if got := fixtureOf(compareWToB, identifierObservedAnswer{Sent: sent}, nil).Predicted; len(got) != 1 || len(got[""].Events) != 1 || got[""].Events[0].Kind != "comment.created" {
		t.Errorf("the comment create's class predicts %+v", got)
	}
	if got := fixtureOf(compareBToH, identifierObservedAnswer{Sent: sent}, nil).Predicted; got != nil {
		t.Errorf("B-to-H takes no prediction, got %+v", got)
	}
	asks := *sent
	asks.Pattern, asks.Path = "/api/v1/issues/{key}/asks", "/api/v1/issues/K-1/asks"
	if got := fixtureOf(compareWToB, identifierObservedAnswer{Sent: &asks}, nil).Predicted; got != nil {
		t.Errorf("a route with no class and no seeds takes no prediction, got %+v", got)
	}

	opened := wtobTestEvent(7, "ask.opened", map[string]any{"id": "a-1"})
	seeds := &identifierRecipientSeeds{Events: []identifierSelectEvent{{Kind: "ask.opened", Notify: true, Owned: true, OnIssue: true}},
		Actor: identifierSelectActor{Kind: "session", ID: "ses-asker"}, AskFollowers: []string{"ses-asker"}, AskPerson: "ada@example.test"}
	wAsk := wtobTestAnswer(0, 201, `{"id":"a-1"}`+"\n", nil)
	wAsk.Method, wAsk.RequestEffects = http.MethodPost, wtobTestDelta(0, map[string][]r4TableRow{"events": {opened}}, nil)
	askAnswer := func(recipients string) identifierObservedAnswer {
		b := wtobTestAnswer(1, 201, `{"id":"a-1","write_recipients":`+recipients+`}`+"\n", nil)
		b.Method, b.RequestEffects = http.MethodPost, wtobTestDelta(1, map[string][]r4TableRow{"events": {opened}}, nil)
		b.Sent = &asks
		return b
	}
	if res := compare(wAsk, askAnswer(`{"known":true,"items":[{"kind":"person","id":"ada@example.test","state":"inbox"}],"event_ids":[7]}`), seeds); !res.Equal {
		t.Fatalf("B's answer naming the person the seeded ask is asked of must compare equal: %v", res.Differences)
	}
	if res := compare(wAsk, askAnswer(`{"known":true,"items":[],"event_ids":[7]}`), seeds); res.Equal {
		t.Error("B's answer without the seeded ask's person compared equal")
	}
	unreachable := *seeds
	unreachable.Events = []identifierSelectEvent{{Kind: "issue.claimed", Notify: true, Owned: true, OnIssue: true}}
	roleRoute := *seeds
	roleRoute.Route = "role:reviewer"
	for name, c := range map[string]struct {
		sent  *identifierSentRequest
		seeds *identifierRecipientSeeds
		names string
	}{
		"a-kind-outside-the-route's-reach":  {&asks, &unreachable, "POST /api/v1/issues/{key}/asks: the builder's seeds name issue.claimed"},
		"seeds-on-a-classed-route":          {sent, seeds, "POST /api/v1/issues/{key}/comments has a route class and the builder's recipient seeds"},
		"seeds-the-predictor-cannot-follow": {&asks, &roleRoute, "POST /api/v1/issues/{key}/asks: the route \"role:reviewer\""},
	} {
		if _, err := identifierRefusalBuildFixture(compareWToB, identifierObservedAnswer{Status: http.StatusCreated, Sent: c.sent}, c.seeds, identifierWToBFixture{}); err == nil || !strings.Contains(err.Error(), c.names) {
			t.Errorf("%s: got %v, want an error naming %q", name, err, c.names)
		}
	}

	live := "ses-live"
	sendSeeds := &identifierRecipientSeeds{Events: []identifierSelectEvent{{Kind: "message.created", Targeted: true}}, Actor: identifierSelectActor{Kind: "user", ID: "ada@example.test"},
		Deliveries:    []expectedRecipientAttempt{{Target: "session:" + live, SessionID: &live, State: "pending", Delivery: "btw", Attempt: 1}},
		MintedMessage: "recipients.0.message.id"}
	broadcast := func(answered string, created ...string) identifierObservedAnswer {
		var rows []r4TableRow
		for _, id := range created {
			rows = append(rows, r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{"id": id}}})
		}
		return identifierObservedAnswer{
			Status:         http.StatusCreated,
			Sent:           &identifierSentRequest{Method: http.MethodPost, Pattern: "/api/v2/broadcasts", Path: "/api/v2/broadcasts"},
			Body:           []byte(`{"recipients":[{"session_id":"ses-live","message":{"id":"` + answered + `"}}]}`),
			RequestEffects: wtobTestDelta(1, map[string][]r4TableRow{"messages": rows}, nil),
		}
	}
	got := fixtureOf(compareWToB, broadcast("m-1", "m-1"), sendSeeds).Predicted[""]
	if len(got.Items) != 1 || len(got.Items[0].Attempts) != 1 || got.Items[0].Attempts[0].ItemID != "m-1" {
		t.Errorf("the delivery's item must be the message the write minted, got %+v", got.Items)
	}
	agentSeeds := *sendSeeds
	agentSeeds.MintedMessage = "id"
	agent := broadcast("m-1", "m-1")
	agent.Body = []byte(`{"id":"m-2"}`)
	for name, c := range map[string]struct {
		right identifierObservedAnswer
		seeds *identifierRecipientSeeds
		names string
	}{
		"an-answer-naming-another-message": {agent, &agentSeeds, `POST /api/v2/broadcasts: B's answer names message "m-2", but the write created [m-1]`},
		"a-window-that-added-two-messages": {broadcast("m-1", "m-1", "m-3"), sendSeeds, `B's answer names message "m-1", but the write created [m-1 m-3]`},
		"an-answer-naming-no-message":      {broadcast("", "m-1"), sendSeeds, "B's answer names no message at recipients.0.message.id"},
	} {
		if _, err := identifierRefusalBuildFixture(compareWToB, c.right, c.seeds, identifierWToBFixture{}); err == nil || !strings.Contains(err.Error(), c.names) {
			t.Errorf("%s: got %v, want an error naming %q", name, err, c.names)
		}
	}

	refused := broadcast("")
	refused.Status, refused.Body = http.StatusBadRequest, []byte(`{"code":"BROADCAST_INPUT","error":"x"}`+"\n")
	if f, err := identifierRefusalBuildFixture(compareWToB, refused, sendSeeds, identifierWToBFixture{}); err != nil || f.Predicted != nil {
		t.Errorf("B's refusal of a seeded write must leave the fixture unseeded, got %+v err=%v", f.Predicted, err)
	}
	if _, err := identifierRefusalBuildFixture(compareWToB, identifierObservedAnswer{Status: http.StatusBadRequest, Sent: &asks}, &unreachable, identifierWToBFixture{}); err == nil {
		t.Error("a refused write's seeds naming a kind outside the route's reach must still fail")
	}
}

// TestIdentifierRefusalBuildChosenClassesReadTheRequest holds each class whose request chooses its
// kinds to the path value or body member that chooses them, and a request it cannot read to no
// prediction.
func TestIdentifierRefusalBuildChosenClassesReadTheRequest(t *testing.T) {
	t.Parallel()
	kinds := func(method, pattern, path, body string) ([]string, bool) {
		p, ok := identifierRefusalBuildPredicted(&identifierSentRequest{Method: method, Pattern: pattern, Path: path, Body: []byte(body)})
		var out []string
		for _, ev := range p.Events {
			out = append(out, ev.Kind)
		}
		return out, ok
	}
	for _, c := range []struct {
		name, method, pattern, path, body string
		want                              []string
		predicted                         bool
	}{
		{"an-issue-field", http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/K-1", `{"actor":{"kind":"session","id":"s"},"title":"t"}`, []string{"issue.updated"}, true},
		{"design-gates-alone", http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/K-1", `{"actor":{"kind":"session","id":"s"},"design_gates":[]}`, nil, true},
		{"an-issue-mark", http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/issue/K-1", `{"pinned":true}`, []string{"user_state.updated"}, true},
		{"an-agent-mark", http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/agent/s", `{"pinned":true}`, []string{"user_agent_state.updated"}, true},
		{"a-document-mark", http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/document/d", `{"read_version":1}`, nil, true},
		{"a-kind-no-mark-has", http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/nothing/d", `{}`, nil, false},
		{"named-items", http.MethodPatch, "/api/v2/me/marks", "/api/v2/me/marks", `{"items":[{"kind":"issue","id":"K-1","pinned":true},{"kind":"thread","id":"t"}]}`, []string{"user_state.updated"}, true},
		{"a-filter", http.MethodPatch, "/api/v2/me/marks", "/api/v2/me/marks", `{"filter":{"kind":["reply"]},"set":{"read_through":"2020-01-01T00:00:00Z"}}`, nil, true},
		{"a-default-assignee", http.MethodPatch, "/api/v2/projects/{key}", "/api/v2/projects/P", `{"default_assignee":"ada@example.test"}`, []string{"settings.project_default_assignee.updated"}, true},
		{"proven-sessions-off", http.MethodPatch, "/api/v2/projects/{key}", "/api/v2/projects/P", `{"proven_sessions":false}`, nil, true},
		{"proven-sessions-on-and-gated-steps", http.MethodPatch, "/api/v2/projects/{key}", "/api/v2/projects/P", `{"proven_sessions":true,"gated_steps":["spec"]}`, []string{"project.updated", "project.updated"}, true},
		{"a-controller-session", http.MethodPut, "/api/v1/projects/{key}/controller", "/api/v1/projects/P/controller", `{"session":"s","revision":1}`, []string{"project.controller_changed"}, true},
		{"a-controller-status-session-alone", http.MethodPut, "/api/v2/projects/{key}/controller", "/api/v2/projects/P/controller", `{"session":null,"status_session":"s","revision":1}`, nil, true},
		{"an-accepted-suggestion", http.MethodPut, "/api/v2/comments/{id}/state", "/api/v2/comments/c/state", `{"state":"accepted"}`, []string{"artifact.version", "suggestion.accepted"}, true},
		{"a-state-no-comment-has", http.MethodPut, "/api/v2/comments/{id}/state", "/api/v2/comments/c/state", `{"state":"gone"}`, nil, false},
		{"a-body-that-is-no-object", http.MethodPut, "/api/v2/comments/{id}/state", "/api/v2/comments/c/state", `[1]`, nil, false},
		{"a-path-of-other-segments", http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/issue", `{}`, nil, false},
		{"a-multipart-upload", http.MethodPost, "/api/v1/agents/{session_id}/artifacts", "/api/v1/agents/s/artifacts",
			"--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nlog.txt\r\n--b--\r\n", nil, true},
		{"a-document-delete", http.MethodDelete, "/api/v2/artifacts/{id}", "/api/v2/artifacts/d", "", []string{"artifact.removed"}, true},
		{"a-token-delete", http.MethodDelete, "/api/v2/me/agent-tokens/{id}", "/api/v2/me/agent-tokens/t", "", nil, true},
		{"an-attestation", http.MethodPut, "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", "/api/v1/issues/K-1/attestations/1/t1/t1/1",
			`{"verdict":"pass"}`, nil, true},
	} {
		got, predicted := kinds(c.method, c.pattern, c.path, c.body)
		if predicted != c.predicted || !slices.Equal(got, c.want) {
			t.Errorf("%s: kinds %v predicted=%t, want %v predicted=%t", c.name, got, predicted, c.want, c.predicted)
		}
	}
}
