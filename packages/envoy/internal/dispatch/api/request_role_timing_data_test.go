package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	requestRolePerson      = "seed@dispatch.invalid"
	requestRoleHandoffID   = "ca9d2c70-6168-4a10-8000-000000000001"
	requestRoleHandoffBody = `{"summary":"Deterministic request-role timing fixture","checks":[]}`
)

type requestRoleRow struct {
	count           int64
	pattern, target string
}

func requestRoleMode(value string) (string, error) {
	switch value {
	case "", "public":
		return "public", nil
	case "content":
		return "content", nil
	default:
		return "", fmt.Errorf("DISPATCH_BENCH_MODE must be public or content, got %q", value)
	}
}

func readRequestRoleRows(input io.Reader) ([]requestRoleRow, error) {
	reader := csv.NewReader(input)
	reader.Comma = '\t'
	reader.FieldsPerRecord = 2
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) != 20 {
		return nil, fmt.Errorf("top20 input has %d rows; exactly 20 are required", len(records))
	}
	rows := make([]requestRoleRow, 0, len(records))
	seen := make(map[string]bool, len(records))
	for index, record := range records {
		count, err := strconv.ParseInt(record[0], 10, 64)
		pattern := record[1]
		if err != nil || count <= 0 {
			return nil, fmt.Errorf("row %d has an invalid positive access count %q", index+1, record[0])
		}
		if index > 0 && count > rows[index-1].count {
			return nil, fmt.Errorf("row %d is not in descending access-count order", index+1)
		}
		if !(strings.HasPrefix(pattern, "/api/v1/") || strings.HasPrefix(pattern, "/api/v2/")) ||
			strings.ContainsAny(pattern, "?\r\n\t ") || seen[pattern] {
			return nil, fmt.Errorf("row %d has an invalid or duplicate normalized API route %q", index+1, pattern)
		}
		seen[pattern] = true
		rows = append(rows, requestRoleRow{count: count, pattern: pattern})
	}
	return rows, nil
}

func bindRequestRoleRows(rows []requestRoleRow, subjects map[string]string) ([]requestRoleRow, error) {
	p, i, a := url.PathEscape(subjects["project"]), url.PathEscape(subjects["issue"]), url.PathEscape(subjects["artifact"])
	session := url.PathEscape(subjects["session"])
	targets := map[string]string{
		"/api/v1/agents/{session_id}/answers":      "/api/v1/agents/" + session + "/answers?since=" + url.QueryEscape(subjects["answers_since"]),
		"/api/v1/issues/{key}":                     "/api/v1/issues/" + i,
		"/api/v1/issues/{key}/comments":            "/api/v1/issues/" + i + "/comments",
		"/api/v2/events":                           "/api/v2/events?after=0&limit=200",
		"/api/v1/whoami":                           "/api/v1/whoami",
		"/api/v1/references":                       "/api/v1/references?to=" + url.QueryEscape("dispatch://"+subjects["reference_issue"]) + "&since=0",
		"/api/v1/issues/{key}/events":              "/api/v1/issues/" + i + "/events?after=0&limit=200",
		"/api/v1/issues/{key}/handoffs":            "/api/v1/issues/" + i + "/handoffs",
		"/api/v1/issues/{key}/handoffs/bodies":     "/api/v1/issues/" + i + "/handoffs/bodies?ids=" + url.QueryEscape(subjects["handoff"]),
		"/api/v1/agents/states":                    "/api/v1/agents/states?id=" + url.QueryEscape(subjects["session"]),
		"/api/v1/artifacts/{id}/text":              "/api/v1/artifacts/" + a + "/text",
		"/api/v1/asks/open":                        "/api/v1/asks/open?project=" + url.QueryEscape(subjects["project"]),
		"/api/v2/issues/{key}":                     "/api/v2/issues/" + i,
		"/api/v1/issues/{key}/coverage":            "/api/v1/issues/" + i + "/coverage",
		"/api/v1/issues/{key}/references":          "/api/v1/issues/" + i + "/references?versions=latest",
		"/api/v1/artifacts/{id}/versions/{number}": "/api/v1/artifacts/" + a + "/versions/" + url.PathEscape(subjects["version"]),
		"/api/v2/projects/{key}/issues":            "/api/v2/projects/" + p + "/issues?limit=20",
		"/api/v1/comments/{id}":                    "/api/v1/comments/" + url.PathEscape(subjects["comment"]),
		"/api/v1/issues/{key}/asks":                "/api/v1/issues/" + i + "/asks?thread=1",
		"/api/v1/events/log":                       "/api/v1/events/log?after=0&limit=200",
	}
	bound := slices.Clone(rows)
	for index := range bound {
		row := &bound[index]
		target, supported := targets[row.pattern]
		if !supported {
			return nil, fmt.Errorf("top20 route %s has no seeded target; no row may be omitted", row.pattern)
		}
		if !sendsItsRow(row.pattern, target) {
			return nil, fmt.Errorf("seeded target %s does not reach GET %s", target, row.pattern)
		}
		row.target = target
	}
	return bound, nil
}

func checkRequestRoleAnswer(row requestRoleRow, status int, body []byte, subjects map[string]string) error {
	if status != http.StatusOK {
		return fmt.Errorf("GET %s answered %d, want 200: %.1000s", row.target, status, body)
	}
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		return fmt.Errorf("GET %s did not answer JSON: %w", row.target, err)
	}
	object, _ := answer.(map[string]any)
	array, _ := answer.([]any)
	if object != nil && (object["error"] != nil || object["code"] != nil) {
		return fmt.Errorf("GET %s answered an error object with status 200: %.1000s", row.target, body)
	}
	field := func(name string) []any {
		items, _ := object[name].([]any)
		return items
	}
	text := func(name string) string {
		value, _ := object[name].(string)
		return value
	}
	valid := false
	if row.pattern == "/api/v1/search/results" {
		valid = len(field("results")) > 0 && text("degraded") == "" && object["total"] != nil && text("search_id") != ""
		if subjects["search_kind"] == "vector" {
			valid = valid && bytesContainRequestRoleResult(field("results"), subjects["vector_issue"])
		}
		if !valid {
			return fmt.Errorf("GET %s did not return a nondegraded populated search: %.1000s", row.target, body)
		}
		return nil
	}
	switch row.pattern {
	case "/api/v1/whoami":
		valid = text("kind") == "user" && text("login") == requestRolePerson && text("member_kind") == "full"
	case "/api/v1/issues":
		items := field("issues")
		valid = len(items) > 0 && object["total"] != nil
		for _, item := range items {
			issue, _ := item.(map[string]any)
			key, _ := issue["key"].(string)
			valid = valid && strings.HasPrefix(key, subjects["project"]+"-") && issue["title"] != ""
		}
	case "/api/v2/issues/{key}/map":
		valid = len(field("lanes")) > 0 && object["arrows"] != nil && object["outside"] != nil && object["too_many"] == nil
	case "/api/v1/issues/{key}", "/api/v2/issues/{key}":
		valid = text("key") == subjects["issue"] && text("title") != ""
	case "/api/v1/agents/{session_id}/answers":
		valid = text("session_id") == subjects["session"] && len(field("items")) > 0
	case "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/events", "/api/v1/issues/{key}/asks", "/api/v1/events/log":
		valid = len(array) > 0
	case "/api/v2/events", "/api/v2/projects/{key}/issues", "/api/v1/agents/states":
		valid = len(field("items")) > 0
		if row.pattern == "/api/v1/agents/states" && valid {
			item, _ := field("items")[0].(map[string]any)
			valid = item["session_id"] == subjects["session"]
		}
	case "/api/v1/issues/{key}/handoffs":
		for _, item := range array {
			handoff, _ := item.(map[string]any)
			if handoff["id"] == subjects["handoff"] && handoff["issue_key"] == subjects["issue"] {
				return nil
			}
		}
	case "/api/v1/issues/{key}/handoffs/bodies":
		items := field("bodies")
		if len(items) == 1 {
			item, _ := items[0].(map[string]any)
			valid = item["id"] == subjects["handoff"] && item["body"] == requestRoleHandoffBody
		}
	case "/api/v1/artifacts/{id}/text":
		valid = text("markdown") != "" && text("token") != "" && object["version"] != nil
	case "/api/v1/artifacts/{id}/versions/{number}":
		number, err := strconv.Atoi(subjects["version"])
		valid = err == nil && text("markdown") != "" && object["number"] == float64(number)
	case "/api/v1/asks/open":
		valid = len(field("asks")) > 0
	case "/api/v1/issues/{key}/coverage":
		valid = text("issue") == subjects["issue"] && text("spec_artifact_id") != "" && object["requirements"] != nil
	case "/api/v1/issues/{key}/references":
		valid = object["links"] != nil && object["linked_from"] != nil && len(field("links"))+len(field("linked_from")) > 0
	case "/api/v1/references":
		node, _ := object["node"].(map[string]any)
		event, eventErr := strconv.ParseInt(subjects["reference_event"], 10, 64)
		if subjects["reference_issue"] != "" && subjects["reference_comment"] != "" &&
			subjects["reference_node"] != "" && subjects["reference_block"] != "" &&
			subjects["reference_excerpt"] != "" && eventErr == nil && event > 0 &&
			node["kind"] == "issue" && node["id"] == subjects["reference_issue"] && len(field("edges")) > 0 {
			for _, item := range field("edges") {
				edge, _ := item.(map[string]any)
				source, _ := edge["node"].(map[string]any)
				parent, _ := source["parent"].(map[string]any)
				excerpt, _ := edge["excerpt"].(map[string]any)
				if edge["kind"] == "mentions" && edge["direction"] == "in" &&
					edge["source_seq"] == float64(event) &&
					(source["kind"] == "block" || source["kind"] == "comment_block") &&
					source["id"] == subjects["reference_node"] && source["block_id"] == subjects["reference_block"] &&
					parent["kind"] == "comment" && parent["id"] == subjects["reference_comment"] &&
					excerpt["block_id"] == subjects["reference_block"] && excerpt["text"] == subjects["reference_excerpt"] {
					valid = true
				}
			}
		}
	case "/api/v1/comments/{id}":
		comment, _ := object["comment"].(map[string]any)
		valid = comment["id"] == subjects["comment"] && comment["body"] != ""
	}
	if !valid {
		return fmt.Errorf("GET %s did not return the required seeded content for %s: %.1000s", row.target, row.pattern, body)
	}
	return nil
}

func bytesContainRequestRoleResult(items []any, id string) bool {
	for _, item := range items {
		result, _ := item.(map[string]any)
		if result["kind"] == "issue" && result["id"] == id {
			return true
		}
	}
	return false
}

func requestRolePercentiles(durations []time.Duration) (time.Duration, time.Duration) {
	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	median := sorted[middle]
	if len(sorted)%2 == 0 {
		median = sorted[middle-1] + (sorted[middle]-sorted[middle-1])/2
	}
	return median, sorted[(99*len(sorted)+99)/100-1]
}

// TestRequestRoleTimingInputs keeps incomplete rankings and successful-looking refusals out of the timing results.
func TestRequestRoleTimingInputs(t *testing.T) {
	t.Parallel()
	for _, value := range []struct{ input, want string }{{"", "public"}, {"public", "public"}, {"content", "content"}} {
		got, err := requestRoleMode(value.input)
		if err != nil || got != value.want {
			t.Fatalf("mode %q: got %q (%v), want %q", value.input, got, err, value.want)
		}
	}
	for _, value := range []string{"private", "CONTENT", " content", "public\n"} {
		if _, err := requestRoleMode(value); err == nil {
			t.Errorf("accepted unsupported measurement mode %q", value)
		}
	}
	const ranking = "20\t/api/v1/agents/{session_id}/answers\n" +
		"19\t/api/v1/issues/{key}\n18\t/api/v1/issues/{key}/comments\n17\t/api/v2/events\n" +
		"16\t/api/v1/whoami\n15\t/api/v1/references\n14\t/api/v1/issues/{key}/events\n" +
		"13\t/api/v1/issues/{key}/handoffs\n12\t/api/v1/issues/{key}/handoffs/bodies\n" +
		"11\t/api/v1/agents/states\n10\t/api/v1/artifacts/{id}/text\n9\t/api/v1/asks/open\n" +
		"8\t/api/v2/issues/{key}\n7\t/api/v1/issues/{key}/coverage\n6\t/api/v1/issues/{key}/references\n" +
		"5\t/api/v1/artifacts/{id}/versions/{number}\n4\t/api/v2/projects/{key}/issues\n" +
		"3\t/api/v1/comments/{id}\n2\t/api/v1/issues/{key}/asks\n1\t/api/v1/events/log\n"
	rows, err := readRequestRoleRows(strings.NewReader(ranking))
	if err != nil || len(rows) != 20 || rows[0].count != 20 || rows[19].pattern != "/api/v1/events/log" {
		t.Fatalf("read the complete ranking: rows=%v error=%v", rows, err)
	}
	for _, input := range []string{
		"", strings.TrimSuffix(ranking, "1\t/api/v1/events/log\n"), ranking + "1\t/api/v1/agents\n",
		strings.Replace(ranking, "19\t", "21\t", 1), strings.Replace(ranking, "20\t", "0\t", 1),
		strings.Replace(ranking, "/api/v1/events/log\n", "/api/v1/whoami\n", 1),
		strings.Replace(ranking, "/api/v1/whoami", "unmatched", 1),
	} {
		if _, err := readRequestRoleRows(strings.NewReader(input)); err == nil {
			t.Errorf("accepted an incomplete or invalid ranking %q", input)
		}
	}
	subjects := map[string]string{"project": "SCALE", "issue": "SCALE-1", "artifact": "11111111-1111-4111-8111-111111111111",
		"session": "ses_123456789abc", "answers_since": "2025-12-28T00:00:00Z", "handoff": requestRoleHandoffID,
		"version": "1", "comment": "22222222-2222-4222-8222-222222222222",
		"reference_issue": "SCALE-3", "reference_comment": "33333333-3333-4333-8333-333333333333",
		"reference_node": "comment/33333333-3333-4333-8333-333333333333#b1", "reference_block": "b1",
		"reference_excerpt": "dispatch://SCALE-3 Existing citation.", "reference_event": "42"}
	bound, err := bindRequestRoleRows(rows, subjects)
	if err != nil || len(bound) != 20 || bound[8].target != "/api/v1/issues/SCALE-1/handoffs/bodies?ids="+requestRoleHandoffID {
		t.Fatalf("bind seeded targets: rows=%v error=%v", bound, err)
	}
	if bound[5].target != "/api/v1/references?to=dispatch%3A%2F%2FSCALE-3&since=0" ||
		bound[1].target != "/api/v1/issues/SCALE-1" || bound[2].target != "/api/v1/issues/SCALE-1/comments" {
		t.Fatalf("the reference subject must not replace the common issue or its cursor: %+v", bound)
	}
	unknown := slices.Clone(rows)
	unknown[0].pattern = "/api/v1/not-a-timing-target"
	if _, err := bindRequestRoleRows(unknown, subjects); err == nil {
		t.Error("accepted a route without a seeded target")
	}
	whoami := requestRoleRow{pattern: "/api/v1/whoami", target: "/api/v1/whoami"}
	for _, refusal := range []struct {
		status int
		body   string
	}{
		{http.StatusUnauthorized, `{"error":"unauthorized"}`},
		{http.StatusOK, `{"error":"unauthorized"}`},
		{http.StatusOK, `{"kind":"agent","owner":"seed@dispatch.invalid"}`},
		{http.StatusOK, `{}`},
		{http.StatusOK, `not JSON`},
	} {
		if err := checkRequestRoleAnswer(whoami, refusal.status, []byte(refusal.body), subjects); err == nil {
			t.Errorf("accepted a failed identity answer: %d %s", refusal.status, refusal.body)
		}
	}
	if err := checkRequestRoleAnswer(whoami, http.StatusOK,
		[]byte(`{"kind":"user","login":"seed@dispatch.invalid","member_kind":"full"}`), subjects); err != nil {
		t.Fatalf("refused the admitted full member: %v", err)
	}
	for _, refusal := range []struct{ pattern, body string }{
		{"/api/v1/issues", `{"issues":[],"total":1}`},
		{"/api/v1/issues", `{"issues":[{"key":"OTHER-1","title":"Other project"}],"total":1}`},
		{"/api/v2/issues/{key}/map", `{"lanes":[],"arrows":[],"outside":[]}`},
		{"/api/v1/search/results", `{"results":[{"kind":"issue","id":"SCALE-1"}],"total":1,"search_id":"search","degraded":"embedder_unavailable"}`},
		{"/api/v1/search/results", `{"results":[],"total":1,"search_id":"search"}`},
	} {
		row := requestRoleRow{pattern: refusal.pattern, target: refusal.pattern}
		if err := checkRequestRoleAnswer(row, http.StatusOK, []byte(refusal.body), subjects); err == nil {
			t.Errorf("accepted incomplete supplement %s: %s", refusal.pattern, refusal.body)
		}
	}
	vectorSubjects := map[string]string{"search_kind": "vector", "vector_issue": "SCALE-1"}
	search := requestRoleRow{pattern: "/api/v1/search/results", target: "/api/v1/search/results?q=probe"}
	if err := checkRequestRoleAnswer(search, http.StatusOK,
		[]byte(`{"results":[{"kind":"issue","id":"OTHER-1"}],"total":1,"search_id":"search"}`), vectorSubjects); err == nil {
		t.Error("accepted a vector search without its seeded nearest neighbour")
	}
	if err := checkRequestRoleAnswer(search, http.StatusOK,
		[]byte(`{"results":[{"kind":"issue","id":"SCALE-1"}],"total":1,"search_id":"search"}`), vectorSubjects); err != nil {
		t.Fatalf("refused a populated vector search: %v", err)
	}
	reference := requestRoleRow{pattern: "/api/v1/references", target: bound[5].target}
	const published = `{"node":{"kind":"issue","id":"SCALE-3"},"edges":[{"kind":"mentions","direction":"in","source_seq":42,"node":{"kind":"block","id":"comment/33333333-3333-4333-8333-333333333333#b1","block_id":"b1","parent":{"kind":"comment","id":"33333333-3333-4333-8333-333333333333"}},"excerpt":{"block_id":"b1","text":"dispatch://SCALE-3 Existing citation."}}]}`
	for _, invalid := range []string{
		`{"node":{"kind":"issue","id":"SCALE-3"},"edges":[]}`,
		`{"node":{"kind":"issue","id":"SCALE-3"},"edges":[{"kind":"mentions","node":{"kind":"comment","id":"unrelated"}}]}`,
		strings.Replace(published, `"id":"SCALE-3"`, `"id":"SCALE-1"`, 1),
		strings.Replace(published, `"parent":{"kind":"comment","id":"33333333-3333-4333-8333-333333333333"}`, `"parent":{"kind":"comment","id":"wrong-comment"}`, 1),
		strings.Replace(published, `"source_seq":42`, `"source_seq":null`, 1),
		strings.Replace(published, `"source_seq":42`, `"source_seq":41`, 1),
		strings.Replace(published, `"direction":"in"`, `"direction":"out"`, 1),
		strings.Replace(published, `"text":"dispatch://SCALE-3 Existing citation."`, `"text":"Different source text."`, 1),
	} {
		if err := checkRequestRoleAnswer(reference, http.StatusOK, []byte(invalid), subjects); err == nil {
			t.Errorf("accepted a reference response without the exact published citation: %s", invalid)
		}
	}
	if err := checkRequestRoleAnswer(reference, http.StatusOK, []byte(published), subjects); err != nil {
		t.Fatalf("refused the exact published citation of the separate reference issue: %v", err)
	}
	durations := make([]time.Duration, 100)
	for index := range durations {
		durations[index] = time.Duration(100-index) * time.Millisecond
	}
	median, p99 := requestRolePercentiles(durations)
	if median != 50500*time.Microsecond || p99 != 99*time.Millisecond || durations[0] != 100*time.Millisecond {
		t.Fatalf("median=%s p99=%s first input=%s; want 50.5ms, 99ms and unchanged 100ms", median, p99, durations[0])
	}
}
