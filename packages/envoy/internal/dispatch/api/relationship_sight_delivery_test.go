package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	sightWalkSeeds = append(sightWalkSeeds, relationshipSeedReadControls, relationshipSeedDeliveryReads)
}

func relationshipSeedDeliveryReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), tour.database.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed the relationship delivery settings: %v", err)
	}
	at, err := time.Parse(time.RFC3339, pipelineAt)
	if err != nil {
		t.Fatal(err)
	}
	from := at.AddDate(0, 0, -7)
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {at.Format(time.RFC3339)}}.Encode()
	for _, place := range []struct {
		of       projectFixture
		values   map[string]string
		number   int
		checks   int64
		deploy   int64
		openedAt time.Time
		sessions []string
	}{
		{f.hidden, f.walkValues, 7007, 87001, 87002, at.Add(-6 * time.Hour), []string{f.hiddenSession}},
		{f.seen, f.seenValues, 7008, 88001, 88002, at.Add(-30 * time.Hour), nil},
	} {
		merged := place.openedAt.Add(time.Hour)
		head := fmt.Sprintf("%040x", place.number)
		seedRelationshipHead(t, tour.database, settings.DeployRepo, place.number, head, place.of.issue)
		seedExec(t, tour.database, "the relationship delivery pull request's merge", `
			update pull_request_heads set state = 'merged', merged_at = $3, attribution_rule = $4
			where repo = $1 and number = $2`, settings.DeployRepo, place.number, merged, delivery.AttributionRuleVersion)
		prURL := fmt.Sprintf("https://github.com/%s/pull/%d", settings.DeployRepo, place.number)
		if err := delivery.UpsertPullRequest(t.Context(), tour.database.Pool, delivery.DeliveryPullRequest{
			Repo: settings.DeployRepo, Number: place.number, Title: "Ship " + place.of.issue,
			URL: prURL, Author: settings.PopulationAuthors[0], CreatedAt: new(place.openedAt), MergedAt: new(merged),
			FirstCommitAt: new(place.openedAt), MergeCommitSHA: new(head), Additions: new(3), Deletions: new(1),
			IssueKey: new(place.of.issue), Sessions: place.sessions,
		}); err != nil {
			t.Fatalf("seed %s's delivery pull request: %v", place.of.key, err)
		}
		checksAt := place.openedAt.Add(10 * time.Minute)
		seedPipelineRun(t, tour.database.Pool, delivery.DeliveryRun{
			RunID: place.checks, RunAttempt: new(1), Kind: delivery.DeliveryRunKindPRChecks, PRNumber: new(place.number),
			StartedAt: checksAt, CreatedAt: new(checksAt), CompletedAt: new(checksAt.Add(20 * time.Minute)),
			Conclusion: new(delivery.DeliveryRunConclusionFailure), HeadBranch: new("legion/work"), Event: new("pull_request"),
		}, []pipelineFixtureJob{
			{name: "build / " + place.of.issue, conclusion: "failure", start: checksAt, end: checksAt.Add(20 * time.Minute)},
			{name: *settings.PRChecksRollupJobName, conclusion: "failure", start: checksAt, end: checksAt.Add(20 * time.Minute)},
		})
		deployAt := merged.Add(30 * time.Minute)
		seedPipelineRun(t, tour.database.Pool, delivery.DeliveryRun{
			RunID: place.deploy, RunAttempt: new(1), Kind: delivery.DeliveryRunKindDeploy,
			StartedAt: deployAt, CreatedAt: new(deployAt), CompletedAt: new(deployAt.Add(time.Hour)),
			Conclusion: new(delivery.DeliveryRunConclusionSuccess), HeadBranch: new("main"), Event: new("push"),
		}, []pipelineFixtureJob{
			{name: "build / " + place.of.issue, conclusion: "success", start: deployAt, end: deployAt.Add(5 * time.Minute)},
			{name: *settings.StagingApplyJobName, conclusion: "success", start: deployAt.Add(5 * time.Minute), end: deployAt.Add(15 * time.Minute)},
			{name: *settings.StagingE2EJobName, conclusion: "success", start: deployAt.Add(15 * time.Minute), end: deployAt.Add(45 * time.Minute)},
			{name: settings.ProductionJobNames[0], conclusion: "success", start: deployAt.Add(45 * time.Minute), end: deployAt.Add(time.Hour)},
		})
		seedExec(t, tour.database, "the relationship deploy's commit identity", `
			update delivery_runs set head_sha = $3 where repo = $1 and run_id = $2`,
			settings.DeployRepo, place.deploy, fmt.Sprintf("%040x", place.deploy))
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, family := range []string{"timeline", "measures"} {
				place.values["GET "+version+"/delivery/"+family+" ?"] = window
			}
			place.values["GET "+version+"/delivery/pipeline ?"] = url.Values{"at": {pipelineAt}}.Encode()
			place.values["GET "+version+"/deploys ?"] = url.Values{"repo": {settings.DeployRepo}}.Encode()
			head := ciVerificationHead()
			head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
			place.values["GET "+version+"/ci-verification ?"] = ciVerificationQueryValues(place.of.issue, head).Encode()
		}
		place.values["GET /api/v1/delivery/runs/{id} {id}"] = strconv.FormatInt(place.checks, 10)
		place.values["GET /api/v2/deploy-runs/{id} {id}"] = strconv.FormatInt(place.checks, 10)
		if place.of.key == sightHidden {
			f.walkMarkers = append(f.walkMarkers, prURL, fmt.Sprintf("%040x", place.deploy))
			for _, run := range []int64{place.checks, place.deploy} {
				f.walkMarkers = append(f.walkMarkers, fmt.Sprintf("https://github.com/%s/actions/runs/%d", settings.DeployRepo, run))
			}
		}
	}
	if _, err := delivery.RecordProductionDeploys(t.Context(), tour.database.Pool, tour.served.deps.Events, settings); err != nil {
		t.Fatalf("record the relationship production deploys: %v", err)
	}
	if _, err := linearhistory.ShipLinearly(t.Context(), tour.database.Pool, settings); err != nil {
		t.Fatalf("attribute the relationship delivery history: %v", err)
	}
	f.walkValues["GET /api/v2/me/marks ?"] = "kind=issue"
	f.walkValues["GET /api/v2/me/marks/{kind}/{id} {kind}"] = "document"
	f.walkValues["GET /api/v2/me/marks/{kind}/{id} {id}"] = f.hidden.document
	f.seenValues["GET /api/v2/me/marks ?"] = "kind=issue"
	f.seenValues["GET /api/v2/me/marks/{kind}/{id} {kind}"] = "document"
	f.seenValues["GET /api/v2/me/marks/{kind}/{id} {id}"] = f.seen.document
	for _, name := range []string{
		"GET /api/v2/merge-bot/groups", "GET /api/v2/merge-bot/journal", "GET /api/v2/merge-bot/shadow",
		"GET /api/v2/merge-bot/staging", "GET /api/v2/merge-bot/tree-checks",
		"GET /api/v2/merge-window/labels", "GET /api/v2/merge-window/decisions",
	} {
		read, err := url.Parse(readRowDrives[name].target)
		if err != nil || read.RawQuery == "" {
			t.Fatalf("the canonical aggregate request for %s has no query: %v", name, err)
		}
		f.walkValues[name+" ?"], f.seenValues[name+" ?"] = read.RawQuery, read.RawQuery
	}
	read, err := url.Parse(readRowDrives["GET /api/v2/merge-bot/groups"].target)
	if err != nil {
		t.Fatal(err)
	}
	owner, name, _ := strings.Cut(read.Query().Get("repo"), "/")
	for _, values := range []map[string]string{f.walkValues, f.seenValues} {
		values["GET /api/v1/merge-window/repos/{owner}/{name}/tail {owner}"] = owner
		values["GET /api/v1/merge-window/repos/{owner}/{name}/tail {name}"] = name
	}
}

func relationshipDeliveryEmptyValues(f *sightFixture) map[string]string {
	values := map[string]string{
		"GET /api/v1/delivery/runs/{id} {id}":                        "899999",
		"GET /api/v2/deploy-runs/{id} {id}":                          "899999",
		"GET /api/v2/me/marks ?":                                     "kind=issue&id=" + url.QueryEscape(f.empty.issue),
		"GET /api/v2/me/marks/{kind}/{id} {kind}":                    "document",
		"GET /api/v2/me/marks/{kind}/{id} {id}":                      f.empty.document,
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail {owner}": "acme",
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail {name}":  "relationship-empty",
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, family := range []string{"timeline", "measures"} {
			values["GET "+version+"/delivery/"+family+" ?"] = "from=2026-08-25T12%3A00%3A00Z&to=2026-09-01T12%3A00%3A00Z"
		}
		values["GET "+version+"/delivery/pipeline ?"] = "at=2026-09-01T12%3A00%3A00Z"
		values["GET "+version+"/deploys ?"] = "repo=acme%2Frelationship-empty"
		head := ciVerificationHead()
		head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
		values["GET "+version+"/ci-verification ?"] = ciVerificationQueryValues(f.empty.issue, head).Encode()
	}
	for _, family := range []string{
		"merge-bot/groups", "merge-bot/journal", "merge-bot/shadow", "merge-bot/staging",
		"merge-bot/tree-checks", "merge-window/labels", "merge-window/decisions",
	} {
		values["GET /api/v2/"+family+" ?"] = "repo=" + url.QueryEscape(driveWindowRepo) + "&day=2026-12-08"
	}
	return values
}

func relationshipMarkReadCalls(f *sightFixture, route apiRoute, of projectFixture) []sightCall {
	session := f.hiddenSession
	if of.key != sightHidden {
		session = "relationship-empty-session"
	}
	var calls []sightCall
	for _, target := range []struct{ kind, id string }{
		{"issue", of.issue}, {"agent", session}, {"document", of.document},
		{"thread", of.comment}, {"message", of.message}, {"ask", of.ask},
	} {
		path := strings.ReplaceAll(strings.ReplaceAll(route.Pattern, "{kind}", target.kind), "{id}", url.PathEscape(target.id))
		calls = append(calls, sightCall{target: path, sent: []string{target.id}})
	}
	return calls
}

func relationshipOwnMarkScan(route apiRoute, call sightCall, status int, body []byte, session string) (string, sightCall, error) {
	list := route.Pattern == "/api/v2/me/marks"
	keyed := route.Pattern == "/api/v1/me/agents/state"
	single := route.Pattern == "/api/v2/me/marks/{kind}/{id}"
	if route.Method != http.MethodGet || (!list && !keyed && !single) {
		return string(body), call, nil
	}
	target, err := url.Parse(call.target)
	if err != nil {
		return string(body), call, err
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return string(body), call, nil
	}
	authored := []string{session, "00000000-0000-4000-8000-0000000000ff"}
	var expectedIDs []string
	limit, offset := 50, 0
	if single {
		id, agent := strings.CutPrefix(target.Path, "/api/v2/me/marks/agent/")
		if !agent || !slices.Contains(authored, id) {
			return string(body), call, nil
		}
		expectedIDs = []string{id}
	} else {
		if target.Path != route.Pattern {
			return string(body), call, nil
		}
		expectedIDs = slices.Clone(authored)
	}
	for key, values := range query {
		switch {
		case key == "session" && len(values) == 1:
		case list && key == "id":
		case list && key == "kind" && len(values) == 1 && slices.Contains([]string{"issue", "agent", "document", "thread", "message", "ask"}, values[0]):
		case list && (key == "limit" || key == "offset") && len(values) == 1:
			value, err := strconv.Atoi(values[0])
			if err != nil || (key == "limit" && (value < 1 || value > 200)) || (key == "offset" && value < 0) {
				return string(body), call, nil
			}
			if key == "limit" {
				limit = value
			} else {
				offset = value
			}
		default:
			return string(body), call, nil
		}
	}
	if list {
		if kind := query.Get("kind"); kind != "" && kind != "agent" {
			return string(body), call, nil
		}
		if ids := query["id"]; len(ids) != 0 {
			expectedIDs = slices.DeleteFunc(expectedIDs, func(id string) bool { return !slices.Contains(ids, id) })
		}
		if len(expectedIDs) == 0 {
			return string(body), call, nil
		}
		slices.Sort(expectedIDs)
	}
	if status != http.StatusOK {
		return string(body), call, fmt.Errorf("caller-owned agent read answered %d, want 200", status)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return string(body), call, err
	}
	state := func(id string) map[string]any {
		record := map[string]any{"pinned_at": "2026-12-07T10:00:00Z", "unread_replies": float64(0)}
		if !keyed {
			record["kind"], record["id"], record["pinned"] = "agent", id, true
		}
		return record
	}
	switch {
	case keyed:
		if len(decoded) != len(expectedIDs) {
			return string(body), call, fmt.Errorf("caller-owned agent states = %#v, want exactly the authored sessions", decoded)
		}
		for _, id := range expectedIDs {
			if !reflect.DeepEqual(decoded[id], state(id)) {
				return string(body), call, fmt.Errorf("caller-owned agent state %s = %#v, want %#v", id, decoded[id], state(id))
			}
		}
		for index, id := range expectedIDs {
			decoded[fmt.Sprintf("<authored agent %d>", index)] = decoded[id]
			delete(decoded, id)
		}
	case single:
		id := expectedIDs[0]
		if !reflect.DeepEqual(decoded, state(id)) {
			return string(body), call, fmt.Errorf("caller-owned agent mark = %#v, want %#v", decoded, state(id))
		}
		decoded["id"] = "<authored agent>"
	default:
		items, ok := decoded["items"].([]any)
		if !ok || decoded["limit"] != float64(limit) || decoded["offset"] != float64(offset) {
			return string(body), call, fmt.Errorf("caller-owned mark page = %#v, want items with limit %d and offset %d", decoded, limit, offset)
		}
		var agents []map[string]any
		seen := map[string]bool{}
		nonAgents := 0
		for _, value := range items {
			record, ok := value.(map[string]any)
			if !ok {
				return string(body), call, fmt.Errorf("caller-owned mark list has a non-record item: %#v", value)
			}
			kind, _ := record["kind"].(string)
			id, _ := record["id"].(string)
			key := kind + "/" + id
			if id == "" || seen[key] || (len(query["id"]) != 0 && !slices.Contains(query["id"], id)) {
				return string(body), call, fmt.Errorf("unexpected caller-owned mark identity: %#v", record)
			}
			seen[key] = true
			if kind != "agent" {
				if query.Get("kind") == "agent" || !slices.Contains([]string{"issue", "document", "thread", "message", "ask"}, kind) {
					return string(body), call, fmt.Errorf("unexpected caller-owned mark kind: %#v", record)
				}
				nonAgents++
				continue
			}
			if !slices.Contains(expectedIDs, id) || !reflect.DeepEqual(record, state(id)) {
				return string(body), call, fmt.Errorf("unexpected caller-owned agent mark: %#v", record)
			}
			agents = append(agents, record)
		}
		total := len(expectedIDs) + nonAgents
		pageIDs := expectedIDs
		if nonAgents == 0 {
			start := min(offset, total)
			pageIDs = pageIDs[start : start+min(limit, total-start)]
		} else if offset != 0 || limit < total {
			return string(body), call, fmt.Errorf("mixed-kind fixture page is incomplete: limit %d, offset %d, known rows %d", limit, offset, total)
		}
		if decoded["total"] != float64(total) || len(items) != len(pageIDs)+nonAgents || len(agents) != len(pageIDs) {
			return string(body), call, fmt.Errorf("caller-owned mark page = %#v, want total %d and %d authored agent records", decoded, total, len(pageIDs))
		}
		for index, id := range pageIDs {
			if agents[index]["id"] != id {
				return string(body), call, fmt.Errorf("caller-owned agent at %d = %#v, want %s", index, agents[index], id)
			}
		}
		for _, record := range agents {
			record["id"] = "<authored agent>"
		}
	}
	scanned, err := json.Marshal(decoded)
	if err != nil {
		return string(body), call, err
	}
	scanCall := call
	scanCall.sent = slices.DeleteFunc(slices.Clone(call.sent), func(value string) bool { return slices.Contains(authored, value) })
	return string(scanned), scanCall, nil
}

func relationshipOwnAgentPairError(route apiRoute, call, missingCall sightCall, response, missing *httptest.ResponseRecorder, session string) error {
	const prefix = "/api/v2/me/marks/agent/"
	const absent = "00000000-0000-4000-8000-0000000000ff"
	if route.Method != http.MethodGet || route.Pattern != "/api/v2/me/marks/{kind}/{id}" ||
		session == "" || session == absent || call.target != prefix+url.PathEscape(session) || missingCall.target != prefix+absent {
		return fmt.Errorf("not the exact caller-owned hidden/absent single-agent pair")
	}
	bodies := [2]string{}
	headers := [2]http.Header{}
	for index, answer := range []*httptest.ResponseRecorder{response, missing} {
		request := call
		if index == 1 {
			request = missingCall
		}
		body, _, err := relationshipOwnMarkScan(route, request, answer.Code, answer.Body.Bytes(), session)
		if err != nil {
			return fmt.Errorf("agent pair response %d: %w", index, err)
		}
		header := answer.Result().Header
		if len(header.Values("Content-Encoding")) != 0 {
			return fmt.Errorf("agent pair response %d has a content coding", index)
		}
		if tags := header.Values("ETag"); len(tags) != 1 || tags[0] != bodyETag(answer.Body.Bytes()) {
			return fmt.Errorf("agent pair response %d does not carry its sole exact body-derived ETag", index)
		}
		bodies[index] = body
		headers[index] = header.Clone()
		headers[index].Del("ETag")
	}
	if bodies[0] != bodies[1] || !sightSameHeaders(headers[0], call, headers[1], missingCall) {
		return fmt.Errorf("caller-owned agent pair has different state or remaining headers")
	}
	return nil
}

func TestRelationshipOwnMarkScanKeepsUnexpectedReferencesVisible(t *testing.T) {
	t.Parallel()
	const hidden = "authored-HIDDEN-session"
	const absent = "00000000-0000-4000-8000-0000000000ff"
	const list = "/api/v2/me/marks"
	const single = list + "/{kind}/{id}"
	const keyed = "/api/v1/me/agents/state"
	for _, test := range []struct {
		name, pattern, target string
		ids                   []string
		total, limit, offset  int
		mixed                 bool
	}{
		{name: "keyed", pattern: keyed, target: keyed, ids: []string{absent, hidden}},
		{name: "agents", pattern: list, target: list + "?kind=agent", ids: []string{absent, hidden}, total: 2, limit: 50},
		{name: "bare", pattern: list, target: list, ids: []string{absent, hidden}, total: 2, limit: 50},
		{name: "mixed", pattern: list, target: list, ids: []string{absent, hidden}, total: 3, limit: 50, mixed: true},
		{name: "agent-id", pattern: list, target: list + "?kind=agent&id=" + hidden, ids: []string{hidden}, total: 1, limit: 50},
		{name: "absent-id", pattern: list, target: list + "?kind=agent&id=" + absent, ids: []string{absent}, total: 1, limit: 50},
		{name: "bare-id", pattern: list, target: list + "?id=" + hidden, ids: []string{hidden}, total: 1, limit: 50},
		{name: "repeated-id", pattern: list, target: list + "?kind=agent&id=" + hidden + "&id=" + absent + "&id=" + hidden, ids: []string{absent, hidden}, total: 2, limit: 50},
		{name: "maximum-limit", pattern: list, target: list + "?kind=agent&limit=200&offset=0", ids: []string{absent, hidden}, total: 2, limit: 200},
		{name: "first-page", pattern: list, target: list + "?kind=agent&limit=1", ids: []string{absent}, total: 2, limit: 1},
		{name: "second-page", pattern: list, target: list + "?kind=agent&limit=1&offset=1", ids: []string{hidden}, total: 2, limit: 1, offset: 1},
		{name: "past-page", pattern: list, target: list + "?limit=1&offset=2", total: 2, limit: 1, offset: 2},
		{name: "single-hidden", pattern: single, target: list + "/agent/" + hidden, ids: []string{hidden}},
		{name: "single-absent", pattern: single, target: list + "/agent/" + absent, ids: []string{absent}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: test.pattern}}
			call := sightCall{target: test.target, sent: []string{hidden, "keep-sent-value", absent, hidden}, short: true, file: true}
			agent := func(id string) map[string]any {
				return map[string]any{
					"kind": "agent", "id": id, "pinned": true,
					"pinned_at": "2026-12-07T10:00:00Z", "unread_replies": float64(0),
				}
			}
			makeBody := func() map[string]any {
				if test.pattern == single {
					return agent(test.ids[0])
				}
				body := map[string]any{}
				items := []any{}
				if test.mixed {
					items = append(items, map[string]any{
						"kind": "issue", "id": "visible-issue", "pinned": true, "last_read_seq": float64(1),
						"pinned_items": []any{}, "seq": float64(1), "metadata": map[string]any{"copy": "visible-words"},
					})
				}
				for _, id := range test.ids {
					if test.pattern == keyed {
						body[id] = map[string]any{"pinned_at": "2026-12-07T10:00:00Z", "unread_replies": float64(0)}
					} else {
						items = append(items, agent(id))
					}
				}
				if test.pattern == keyed {
					return body
				}
				return map[string]any{"items": items, "total": test.total, "limit": test.limit, "offset": test.offset}
			}
			check := func(body any, status int) (string, sightCall, error, []string) {
				t.Helper()
				raw, verbatim := body.([]byte)
				if !verbatim {
					var err error
					raw, err = json.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
				}
				original := call
				original.sent = slices.Clone(call.sent)
				originalBody := slices.Clone(raw)
				scanned, scanCall, err := relationshipOwnMarkScan(route, call, status, raw, hidden)
				fields := leakedFields(scanned, []string{hidden, absent}, scanCall)
				if !reflect.DeepEqual(call, original) || !slices.Equal(raw, originalBody) {
					t.Fatal("own-mark scan changed the original call or response")
				}
				if scanCall.target != call.target || scanCall.short != call.short || scanCall.file != call.file {
					t.Error("own-mark scan changed non-sent call fields")
				}
				if err != nil && (scanned != string(raw) || !reflect.DeepEqual(scanCall, call)) {
					t.Error("rejected own-mark shape returned a partially normalized body or scan-call")
				}
				return scanned, scanCall, err, fields
			}
			scanned, scanCall, err, fields := check(makeBody(), http.StatusOK)
			if err != nil || len(fields) != 0 {
				t.Fatalf("exact caller-authored state: error %v, leaked fields %v", err, fields)
			}
			if !slices.Equal(scanCall.sent, []string{"keep-sent-value"}) {
				t.Fatalf("scan sent values = %v, want only the unrelated sent value", scanCall.sent)
			}
			if test.mixed {
				var decoded map[string]any
				if err := json.Unmarshal([]byte(scanned), &decoded); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(decoded["items"].([]any)[0], makeBody()["items"].([]any)[0]) {
					t.Error("mixed-kind scan changed or dropped the non-agent record")
				}
			}
			reject := func(name string, body any, status int) {
				t.Helper()
				_, _, err, fields := check(body, status)
				if err == nil && len(fields) == 0 {
					t.Errorf("%s escaped the own-mark assertion and recursive scan", name)
				}
			}
			for _, field := range []string{"metadata", "reply", "copy"} {
				body := makeBody()
				body[field] = map[string]any{"identity": hidden}
				reject("authored identity in extra "+field, body, http.StatusOK)
			}
			body := makeBody()
			switch test.pattern {
			case keyed:
				body["another-session"] = map[string]any{"reply": hidden}
			case single:
				body["another-record"] = map[string]any{"kind": "message", "id": hidden}
			default:
				body["items"] = append(body["items"].([]any), map[string]any{"kind": "message", "id": hidden})
				body["total"] = test.total + 1
			}
			reject("authored identity in another record", body, http.StatusOK)
			if test.mixed {
				for _, field := range []string{"metadata", "reply", "copy"} {
					body := makeBody()
					body["items"].([]any)[0].(map[string]any)[field] = map[string]any{"identity": hidden}
					_, returned, err, fields := check(body, http.StatusOK)
					if err != nil || len(fields) == 0 || !slices.Equal(returned.sent, []string{"keep-sent-value"}) {
						t.Errorf("same-ID %s in a retained non-agent row: error %v, fields %v, sent %v", field, err, fields, returned.sent)
					}
				}
			}
			if len(test.ids) > 0 {
				for _, changed := range []struct {
					field string
					value any
				}{
					{"pinned_at", "2026-12-08T10:00:00Z"}, {"unread_replies", float64(1)},
					{"cleared_before", "2026-12-07T10:00:00Z"}, {"read_through", "2026-12-07T10:00:00Z"},
					{"unread_replies", nil}, {"unread_replies", "0"},
				} {
					body := makeBody()
					record := body
					if test.pattern == keyed {
						record = body[test.ids[0]].(map[string]any)
					} else if test.pattern == list {
						at := 0
						if test.mixed {
							at = 1
						}
						record = body["items"].([]any)[at].(map[string]any)
					}
					record[changed.field] = changed.value
					reject("changed authored "+changed.field, body, http.StatusOK)
				}
				body := makeBody()
				if test.pattern == keyed {
					body[hidden+"-unwritten"] = body[test.ids[0]]
					delete(body, test.ids[0])
				} else {
					record := body
					if test.pattern == list {
						at := 0
						if test.mixed {
							at = 1
						}
						record = body["items"].([]any)[at].(map[string]any)
					}
					record["id"] = hidden + "-unwritten"
				}
				reject("unwritten authored-prefix identity", body, http.StatusOK)
				if test.pattern != keyed {
					for _, changed := range []struct {
						field string
						value any
					}{{"kind", "message"}, {"pinned", false}, {"id", "unwritten-session"}} {
						body := makeBody()
						record := body
						if test.pattern == list {
							at := 0
							if test.mixed {
								at = 1
							}
							record = body["items"].([]any)[at].(map[string]any)
						}
						record[changed.field] = changed.value
						reject("wrong authored "+changed.field, body, http.StatusOK)
					}
				}
				body = makeBody()
				if test.pattern == keyed {
					delete(body, test.ids[0])
				} else if test.pattern == single {
					delete(body, "pinned_at")
				} else {
					body["items"] = []any{}
				}
				reject("omitted authored record or field", body, http.StatusOK)
			}
			if test.pattern == list {
				for _, field := range []string{"items", "total", "limit", "offset"} {
					body := makeBody()
					delete(body, field)
					reject("missing page "+field, body, http.StatusOK)
					body = makeBody()
					body[field] = nil
					reject("null page "+field, body, http.StatusOK)
					body = makeBody()
					body[field] = "wrong"
					reject("nonmatching page "+field, body, http.StatusOK)
				}
				for _, changed := range []struct {
					field string
					value int
				}{{"total", test.total + 1}, {"limit", test.limit + 1}, {"offset", test.offset + 1}} {
					body := makeBody()
					body[changed.field] = changed.value
					reject("incorrect page "+changed.field, body, http.StatusOK)
				}
				body := makeBody()
				body["items"] = append(body["items"].([]any), nil)
				reject("non-record item", body, http.StatusOK)
				if len(test.ids) > 0 {
					body = makeBody()
					body["items"] = append(body["items"].([]any), agent(test.ids[0]))
					reject("duplicate authored record", body, http.StatusOK)
				}
			}
			for _, status := range []int{http.StatusNoContent, http.StatusNotFound, http.StatusInternalServerError} {
				for _, body := range []any{makeBody(), map[string]any{"error": "marker-free refusal"}} {
					if _, _, err, _ := check(body, status); err == nil {
						t.Errorf("known authored own read accepted status %d", status)
					}
				}
			}
			for _, raw := range []string{"{", "null", "[]", `{}`, `{"items":[]}`, `{"unexpected":"marker-free"}`} {
				if _, _, err, _ := check([]byte(raw), http.StatusOK); err == nil {
					t.Errorf("malformed or wrong-envelope own-mark response %q was accepted", raw)
				}
			}
		})
	}
	t.Run("unrelated-calls", func(t *testing.T) {
		t.Parallel()
		for _, test := range []struct {
			method, pattern, target string
			status                  int
		}{
			{http.MethodGet, single, list + "/agent/unwritten-session", http.StatusOK},
			{http.MethodGet, single, list + "/agent/unwritten-session", http.StatusInternalServerError},
			{http.MethodGet, single, list + "/issue/" + hidden, http.StatusNotFound},
			{http.MethodGet, list, list + "?kind=issue", http.StatusOK},
			{http.MethodGet, list, list + "?kind=issue", http.StatusForbidden},
			{http.MethodGet, list, list + "?kind=agent&limit=0", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&limit=201", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&limit=1&limit=2", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&limit=", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&offset=-1", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&offset=0&offset=1", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&offset=", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=agent&unknown=value", http.StatusBadRequest},
			{http.MethodGet, list, list + "?kind=unknown", http.StatusBadRequest},
			{http.MethodPatch, single, list + "/agent/" + hidden, http.StatusBadRequest},
		} {
			route := apiRoute{routeRow: routeRow{Method: test.method, Pattern: test.pattern}}
			call := sightCall{target: test.target, sent: []string{"unwritten-session"}}
			body := `{"copy":"` + hidden + `"}`
			scanned, scanCall, err := relationshipOwnMarkScan(route, call, test.status, []byte(body), hidden)
			fields := leakedFields(scanned, []string{hidden}, scanCall)
			if err != nil || scanned != body || !reflect.DeepEqual(scanCall, call) || !slices.Equal(fields, []string{"copy"}) {
				t.Errorf("%s %s: body %s, call %+v, error %v, fields %v; want unchanged normal scanning",
					test.method, test.target, scanned, scanCall, err, fields)
			}
		}
	})
	t.Run("own-mark-events", func(t *testing.T) {
		const maker = "maker@example.com"
		mark := func(change func(event, payload map[string]any)) map[string]any {
			payload := map[string]any{"login": maker, "session_id": hidden}
			event := map[string]any{"type": agentMarkEvent, "actor": map[string]any{"kind": "user", "id": maker, "proven": true},
				"project": "", "issue_key": nil, "artifact_id": nil, "payload": payload}
			change(event, payload)
			return event
		}
		for _, test := range []struct {
			name, pattern string
			held          bool
			change        func(event, payload map[string]any)
		}{
			{"the maker's event", "/api/v1/events/log", false, func(_, _ map[string]any) {}},
			{"the maker's event", "/api/v2/events", false, func(_, _ map[string]any) {}},
			{"another list", "/api/v1/issues/{key}/events", true, func(_, _ map[string]any) {}},
			{"another person's login", "/api/v2/events", true, func(_, payload map[string]any) { payload["login"] = "other@example.com" }},
			{"another person's write", "/api/v2/events", true, func(event, _ map[string]any) {
				event["actor"] = map[string]any{"kind": "user", "id": "other@example.com"}
			}},
			{"an agent's write", "/api/v2/events", true, func(event, _ map[string]any) {
				event["actor"] = map[string]any{"kind": "session", "id": maker}
			}},
			{"another type", "/api/v2/events", true, func(event, _ map[string]any) { event["type"] = "user_state.updated" }},
			{"the session's title", "/api/v2/events", true, func(_, payload map[string]any) { payload["title"] = "A title" }},
			{"the session in another field", "/api/v2/events", true, func(event, _ map[string]any) { event["issue_key"] = hidden }},
		} {
			for _, list := range []any{[]any{mark(test.change)}, map[string]any{"items": []any{mark(test.change)}}} {
				body, err := json.Marshal(list)
				if err != nil {
					t.Fatal(err)
				}
				route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: test.pattern}}
				kept := withoutOwnMarkedAgents(route, maker, string(body))
				if held := len(leakedFields(kept, []string{hidden}, sightCall{target: test.pattern})) > 0; held != test.held {
					t.Errorf("%s in %s: the scan reads the hidden session = %t, want %t: %s", test.name, test.pattern, held, test.held, kept)
				}
			}
		}
	})
	t.Run("same-state-agent-pair", func(t *testing.T) {
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: single}, Version: apiV2}
		call := sightCall{target: list + "/agent/" + hidden, sent: []string{hidden}}
		missingCall := sightCall{target: list + "/agent/" + absent, sent: []string{absent}}
		makeAnswer := func(id string) *httptest.ResponseRecorder {
			answer := httptest.NewRecorder()
			body := `{"kind":"agent","id":"` + id + `","pinned":true,"unread_replies":0,"pinned_at":"2026-12-07T10:00:00Z"}` + "\n"
			answer.Header().Set("Content-Type", "application/json")
			answer.Header().Set("ETag", bodyETag([]byte(body)))
			answer.Code = http.StatusOK
			_, _ = answer.Body.WriteString(body)
			return answer
		}
		for _, test := range []struct {
			name   string
			mutate func(*httptest.ResponseRecorder, *httptest.ResponseRecorder, *sightCall)
			reject bool
		}{
			{name: "exact"},
			{name: "wrong-tag", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Header().Set("ETag", `"wrong"`) }},
			{name: "missing-tag", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Header().Del("ETag") }},
			{name: "duplicate-tag", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Header().Add("ETag", a.Header().Get("ETag")) }},
			{name: "cross-body-tag", reject: true, mutate: func(a, b *httptest.ResponseRecorder, _ *sightCall) { a.Header().Set("ETag", b.Header().Get("ETag")) }},
			{name: "content-coding", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Header().Set("Content-Encoding", "gzip") }},
			{name: "extra-header", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Header().Set("X-Private-State", "hidden") }},
			{name: "wrong-status", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) { a.Code = http.StatusNotFound }},
			{name: "unrecognized-request", reject: true, mutate: func(_, _ *httptest.ResponseRecorder, c *sightCall) { c.target = list + "/agent/unwritten-session" }},
			{name: "changed-state", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) {
				body := strings.Replace(a.Body.String(), `"unread_replies":0`, `"unread_replies":1`, 1)
				a.Body.Reset()
				_, _ = a.Body.WriteString(body)
				a.Header().Set("ETag", bodyETag(a.Body.Bytes()))
			}},
			{name: "copied-identity", reject: true, mutate: func(a, _ *httptest.ResponseRecorder, _ *sightCall) {
				body := strings.Replace(a.Body.String(), `"pinned":true`, `"pinned":true,"copy":"`+hidden+`"`, 1)
				a.Body.Reset()
				_, _ = a.Body.WriteString(body)
				a.Header().Set("ETag", bodyETag(a.Body.Bytes()))
			}},
		} {
			t.Run(test.name, func(t *testing.T) {
				response, missing := makeAnswer(hidden), makeAnswer(absent)
				request := call
				if test.mutate != nil {
					test.mutate(response, missing, &request)
				}
				before, missingBefore := response.Body.String(), missing.Body.String()
				header, missingHeader := response.Header().Clone(), missing.Header().Clone()
				err := relationshipOwnAgentPairError(route, request, missingCall, response, missing, hidden)
				if (err != nil) != test.reject {
					t.Errorf("agent pair error=%v, want rejection=%t", err, test.reject)
				}
				if response.Body.String() != before || missing.Body.String() != missingBefore ||
					!reflect.DeepEqual(response.Header(), header) || !reflect.DeepEqual(missing.Header(), missingHeader) {
					t.Error("agent pair comparison changed an original response")
				}
			})
		}
	})
}
