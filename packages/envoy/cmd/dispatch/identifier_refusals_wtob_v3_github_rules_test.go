package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The runs-page requests census 21's r4/github cases printed in their error texts (r01-post, run
// 20261220T191637Z-eaff8cee8ce5-3f01, private answers ca997fd6ec670a6c for repeated-502-last-try,
// 0fd7a86ded80cfcb for dropped-connection and be7d790a17942412 for response-size-cap): W's query in
// W's order and B's in name order. B's texts here carry W's window times, which the case's
// pass-window binding judges after these rules.
const (
	wtobV3RunsDeploy    = "http://github-stand-in/repos/acme/r4resp/actions/workflows/.github%2Fworkflows%2Fdeploy.yml/runs?"
	wtobV3RunsWidgets   = "http://github-stand-in/repos/acme/r4widgets/actions/workflows/.github%2Fworkflows%2FGHWFAA%0DGHWFBB.yml/runs?"
	wtobV3CreatedDeploy = "created=2026-11-23T00%3A43%3A55Z..2026-12-21T00%3A43%3A55Z"
	wtobV3CreatedWidget = "created=2026-11-23T00%3A53%3A50Z..2026-12-21T00%3A53%3A50Z"
	wtobV3WidgetsHead   = "reconcile deploy workflow runs: list deploy workflow runs: .github/workflows/GHWFAA\rGHWFBB.yml workflow runs for acme/r4widgets in [2026-11-23T00:53:50Z, 2026-12-21T00:53:50Z]: "
	wtobV3SizeCapW      = "GitHub response body exceeds the 1048576-byte limit"
	wtobV3SizeCapB      = "GitHub response body of GET /repos/{owner}/{repo}/actions/workflows/{id}/runs exceeds the 1048576-byte limit"
)

// wtobV3WQuery and wtobV3BQuery are a runs page's query after created, in W's order and in B's.
const (
	wtobV3WQuery = "&per_page=10&page=1"
	wtobV3BQuery = "&page=1&per_page=10"
)

// wtobV3Recorded502 is repeated-502-last-try's github_read_attempts cause on W and on B.
var wtobV3Recorded502 = [2]string{
	"GET " + wtobV3RunsDeploy + wtobV3CreatedDeploy + wtobV3WQuery + ": status 502: try=3 R502AA\rR502BB",
	"GET " + wtobV3RunsDeploy + wtobV3CreatedDeploy + wtobV3BQuery + ": status 502: try=3 R502AA\rR502BB",
}

// wtobV3DroppedLastError is dropped-connection's delivery_settings last_error on each side, which
// prints the request URI twice, B's query in B's order at each place.
func wtobV3DroppedLastError(wQuery, bQuery string) [2]string {
	text := func(words, query string) string {
		uri := wtobV3RunsWidgets + wtobV3CreatedWidget + query
		return wtobV3WidgetsHead + words + "GET " + uri + `: Get "` + uri + `": EOF`
	}
	return [2]string{text("page 1 (after 3 attempts): ", wQuery), text("list workflow runs (page 1): ", bQuery)}
}

// wtobV3SizeCapCause is response-size-cap's github_read_attempts cause on each side, and
// wtobV3SizeCapLastError its delivery_settings last_error, with bWords B's words for the answer
// past its limit.
func wtobV3SizeCapCause(bWords string) [2]string {
	return [2]string{
		"GET " + wtobV3RunsWidgets + wtobV3CreatedWidget + wtobV3WQuery + ": " + wtobV3SizeCapW,
		"GET " + wtobV3RunsWidgets + wtobV3CreatedWidget + wtobV3BQuery + ": " + bWords,
	}
}

func wtobV3SizeCapLastError(bWords string) [2]string {
	cause := wtobV3SizeCapCause(bWords)
	return [2]string{wtobV3WidgetsHead + "page 1 (after 3 attempts): " + cause[0], wtobV3WidgetsHead + "list workflow runs (page 1): " + cause[1]}
}

// wtobV3PassWindow is a pass window whose one row of table holds text in column after it, W's and
// B's.
func wtobV3PassWindow(table, column string, text [2]string) identifierWToBCase {
	row := func(value string) r4TableRow {
		return wtobFxRow("read=delivery_reconcile", "changed", map[string]any{column: nil}, map[string]any{column: value})
	}
	return identifierWToBCase{Mode: compareWToB, CaseID: "r4/github/workflow/all-failures/dropped-connection", Answer: "window:pass",
		W: wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{table: {row(text[0])}}, nil, nil), nil),
		B: wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{table: {row(text[1])}}, nil, nil), nil)}
}

// wtobV3HealthzCause is the healthz read whose delivery reconcile cause is text, W's and B's.
func wtobV3HealthzCause(t *testing.T, text [2]string) identifierWToBCase {
	body := func(value string) string {
		raw, err := json.Marshal(map[string]any{"github": map[string]any{"delivery_reconcile": map[string]any{"cause": value}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	return identifierWToBCase{Mode: compareWToB, CaseID: "r4/github/workflow/all-failures/dropped-connection", Answer: "healthz",
		W: wtobFxAnswer(http.MethodGet, http.StatusOK, body(text[0]), nil, nil, nil), B: wtobFxAnswer(http.MethodGet, http.StatusOK, body(text[1]), nil, nil, nil)}
}

// wtobV3OwnText is an R4 observation whose own table, after the case's prefix, holds text in
// column of its one row, W's and B's.
func wtobV3OwnText(mode identifierComparisonMode, table, column string, text [2]string) identifierWToBObservationCase {
	rows := func(value string) map[string][]r4TableRow {
		return map[string][]r4TableRow{"r4/github|" + table: {{Key: "row", Columns: map[string]any{column: value}}}}
	}
	return identifierWToBObservationCase{Mode: mode, CaseID: "r4/github/workflow/all-failures/dropped-connection", W: r4Observation{Tables: rows(text[0])}, B: r4Observation{Tables: rows(text[1])}}
}

// wtobV3GitHubTexts is the observation builders of WB-24 and WB-36, in the list's order.
func wtobV3GitHubTexts(c *identifierWToBObservationCase, out *identifierWToBRules) error {
	if err := wtobWB24Observation(c, out); err != nil {
		return err
	}
	return wtobWB36Observation(c, out)
}

// wtobV3TextLines is the comparison of stream's one line on each side, its error attribute text,
// under the rules build gives, the attribute judged by an exact run-scoped check that the path
// rules reach before it, as the case's own check judges it.
func wtobV3TextLines(mode identifierComparisonMode, stream string, text [2]string, build wtobFxObservationBuilder) identifierComparisonResult {
	exact := func(left, right string) error {
		if left != right {
			return fmt.Errorf("differs outside its window fragments")
		}
		return nil
	}
	observe := func(value string) r4Observation {
		return r4Observation{Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{}, Probes: map[string]int64{},
			Logs: map[string][]r4LogEntry{stream: {wtobFxLogLine("ERROR", "dispatch: delivery reconcile failed", "error", value)}}}
	}
	c := identifierWToBObservationCase{Mode: mode, CaseID: "r4/github/workflow/all-failures/dropped-connection", W: observe(text[0]), B: observe(text[1])}
	var rules identifierWToBRules
	var errs []string
	if err := build(&c, &rules); err != nil {
		errs = append(errs, "compat rule: "+err.Error())
	}
	cfg := r4ComparisonConfig{Mode: mode, LogRunScopedAttrs: map[string]func(left, right string) error{stream + ".error": exact}}
	identifierWToBApplyR4(&cfg, identifierWToBObservationRules{Observation: rules}, errs)
	return compareR4ObservationsUnrecorded(c.W, c.B, cfg)
}

// wtobV3TestWB24ErrorTexts holds the WB-24 amendment to the request URIs census 21's r4/github
// cases printed in their error texts: B's query members in name order are put back in W's order at
// each place WB-36 names, a window's row, a read's body, an observation's own row and a line, with
// WB-36's words judged after; the same rules fail in B-to-H and without WB-24's, and each near miss
// fails, by WB-24's name where its rule is chosen.
func wtobV3TestWB24ErrorTexts(t *testing.T) {
	both := []wtobFxBuilder{wtobWB24Answer, wtobWB36Answer}
	cause := wtobV3PassWindow("github_read_attempts", "cause", wtobV3Recorded502)
	wtobFxExpect(t, "the recorded repeated-502 cause", true, wtobFxEffects(compareWToB, cause, both...))
	wtobFxExpect(t, "the recorded repeated-502 cause in B-to-H", false, wtobFxEffects(compareBToH, cause, both...))
	wtobV3ExpectNamed(t, "the recorded repeated-502 cause without WB-24", "cause", wtobFxEffects(compareWToB, cause, wtobWB36Answer))
	dropped := wtobV3PassWindow("delivery_settings", "last_error", wtobV3DroppedLastError(wtobV3WQuery, wtobV3BQuery))
	wtobFxExpect(t, "the recorded dropped-connection last_error, its URI printed twice", true, wtobFxEffects(compareWToB, dropped, both...))
	wtobFxExpect(t, "the recorded dropped-connection last_error without WB-24", false, wtobFxEffects(compareWToB, dropped, wtobWB36Answer))
	wtobFxExpect(t, "the healthz read's delivery reconcile cause", true, wtobFxAnswers(compareWToB, wtobV3HealthzCause(t, wtobV3Recorded502), both...))
	wtobFxExpect(t, "the healthz read's delivery reconcile cause without WB-24", false, wtobFxAnswers(compareWToB, wtobV3HealthzCause(t, wtobV3Recorded502), wtobWB36Answer))
	for _, place := range []struct{ table, column string }{{"diagnostics", "text"}, {"pass_log", "error"}, {"github_read_attempts", "cause"}, {"delivery_settings", "last_error"}} {
		text := wtobV3DroppedLastError(wtobV3WQuery, wtobV3BQuery)
		wtobFxExpect(t, "the observation's own "+place.table, true, wtobFxR4(compareWToB, wtobV3OwnText(compareWToB, place.table, place.column, text), wtobV3GitHubTexts))
		wtobFxExpect(t, "the observation's own "+place.table+" in B-to-H", false, wtobFxR4(compareBToH, wtobV3OwnText(compareBToH, place.table, place.column, text), wtobV3GitHubTexts))
		wtobFxExpect(t, "the observation's own "+place.table+" without WB-24", false, wtobFxR4(compareWToB, wtobV3OwnText(compareWToB, place.table, place.column, text), wtobWB36Observation))
	}
	wtobFxExpect(t, "the pass-log line", true, wtobV3TextLines(compareWToB, "pass-log", wtobV3DroppedLastError(wtobV3WQuery, wtobV3BQuery), wtobV3GitHubTexts))
	wtobFxExpect(t, "the pass-log line without WB-24", false, wtobV3TextLines(compareWToB, "pass-log", wtobV3DroppedLastError(wtobV3WQuery, wtobV3BQuery), wtobWB36Observation))

	b502 := func(query string) [2]string {
		return [2]string{wtobV3Recorded502[0], "GET " + wtobV3RunsDeploy + query + ": status 502: try=3 R502AA\rR502BB"}
	}
	for name, query := range map[string]string{
		"a member W does not send":          wtobV3CreatedDeploy + "&page=1&per_page=10&x=1",
		"a member twice":                    wtobV3CreatedDeploy + "&page=1&page=1&per_page=10",
		"B's members in no order of names":  "page=1&" + wtobV3CreatedDeploy + "&per_page=10",
		"W's members without one of them":   wtobV3CreatedDeploy + "&page=1",
		"B's members in W's order reversed": "per_page=10&page=1&" + wtobV3CreatedDeploy,
	} {
		wtobV3ExpectNamed(t, name, "compat rule WB-24", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", b502(query)), both...))
	}
	wtobV3ExpectNamed(t, "another value under W's member", "cause",
		wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", b502(wtobV3CreatedDeploy+"&page=2&per_page=10")), both...))
	otherPath := [2]string{wtobV3Recorded502[0], strings.Replace(wtobV3Recorded502[1], "acme/r4resp", "acme/r4other", 1)}
	wtobV3ExpectNamed(t, "another path on B", "cause", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", otherPath), both...))
	plain := [2]string{"list workflow runs: per_page=10&page=1: status 502", "list workflow runs: page=1&per_page=10: status 502"}
	wtobV3ExpectNamed(t, "the members reordered outside a URI", "cause", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", plain), both...))
	once := wtobV3DroppedLastError(wtobV3WQuery, wtobV3BQuery)
	once[1] = once[1][:strings.Index(once[1], `: Get "`)] + ": EOF"
	wtobV3ExpectNamed(t, "B printing the URI once where W prints it twice", "last_error", wtobFxEffects(compareWToB, wtobV3PassWindow("delivery_settings", "last_error", once), both...))
}

// wtobV3TestWB36SizeCap holds the WB-36 amendment to response-size-cap's texts: B's words for an
// answer past its limit name the endpoint W's request gives, at each place WB-36 names, with
// WB-24's URI order and WB-36's page words judged beside them; the same rules fail in B-to-H and
// without WB-36's, and each near miss fails, by WB-36's name where its rule is chosen.
func wtobV3TestWB36SizeCap(t *testing.T) {
	both := []wtobFxBuilder{wtobWB24Answer, wtobWB36Answer}
	cause := wtobV3PassWindow("github_read_attempts", "cause", wtobV3SizeCapCause(wtobV3SizeCapB))
	wtobFxExpect(t, "the recorded cause", true, wtobFxEffects(compareWToB, cause, both...))
	wtobFxExpect(t, "the recorded cause in B-to-H", false, wtobFxEffects(compareBToH, cause, both...))
	wtobV3ExpectNamed(t, "the recorded cause without WB-36", "cause", wtobFxEffects(compareWToB, cause, wtobWB24Answer))
	lastError := wtobV3PassWindow("delivery_settings", "last_error", wtobV3SizeCapLastError(wtobV3SizeCapB))
	wtobFxExpect(t, "the recorded last_error, with the page's words", true, wtobFxEffects(compareWToB, lastError, both...))
	wtobFxExpect(t, "the recorded last_error without WB-36", false, wtobFxEffects(compareWToB, lastError, wtobWB24Answer))
	wtobFxExpect(t, "the healthz read's delivery reconcile cause", true, wtobFxAnswers(compareWToB, wtobV3HealthzCause(t, wtobV3SizeCapCause(wtobV3SizeCapB)), both...))
	for _, place := range []struct{ table, column string }{{"diagnostics", "text"}, {"pass_log", "error"}, {"github_read_attempts", "cause"}, {"delivery_settings", "last_error"}} {
		text := wtobV3SizeCapLastError(wtobV3SizeCapB)
		wtobFxExpect(t, "the observation's own "+place.table, true, wtobFxR4(compareWToB, wtobV3OwnText(compareWToB, place.table, place.column, text), wtobV3GitHubTexts))
		wtobFxExpect(t, "the observation's own "+place.table+" without WB-36", false, wtobFxR4(compareWToB, wtobV3OwnText(compareWToB, place.table, place.column, text), wtobWB24Observation))
	}
	wtobFxExpect(t, "the pass-log line", true, wtobV3TextLines(compareWToB, "pass-log", wtobV3SizeCapLastError(wtobV3SizeCapB), wtobV3GitHubTexts))
	wtobFxExpect(t, "the pass-log line in B-to-H", false, wtobV3TextLines(compareBToH, "pass-log", wtobV3SizeCapLastError(wtobV3SizeCapB), wtobV3GitHubTexts))

	for name, bWords := range map[string]string{
		"another limit on B":                         "GitHub response body of GET /repos/{owner}/{repo}/actions/workflows/{id}/runs exceeds the 2097152-byte limit",
		"another method on B":                        "GitHub response body of POST /repos/{owner}/{repo}/actions/workflows/{id}/runs exceeds the 1048576-byte limit",
		"another template on B":                      "GitHub response body of GET /repos/{owner}/{repo}/actions/runs exceeds the 1048576-byte limit",
		"B's text in W's words":                      wtobV3SizeCapW,
		"two answers past the limit where W has one": wtobV3SizeCapB + ": " + wtobV3SizeCapB,
	} {
		wtobV3ExpectNamed(t, name, "compat rule WB-36", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", wtobV3SizeCapCause(bWords)), both...))
	}
	swapped := wtobV3SizeCapCause(wtobV3SizeCapW)
	swapped[0] = strings.Replace(swapped[0], wtobV3SizeCapW, wtobV3SizeCapB, 1)
	wtobV3ExpectNamed(t, "the endpoint's words on W and W's on B", "cause", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", swapped), both...))
	pulls := [2]string{
		"GET http://github-stand-in/repos/acme/r4widgets/pulls/7?per_page=10&page=1: " + wtobV3SizeCapW,
		"GET http://github-stand-in/repos/acme/r4widgets/pulls/7?page=1&per_page=10: GitHub response body of GET /repos/{owner}/{repo}/pulls/{id} exceeds the 1048576-byte limit",
	}
	wtobV3ExpectNamed(t, "an endpoint the entry does not state", "compat rule WB-36", wtobFxEffects(compareWToB, wtobV3PassWindow("github_read_attempts", "cause", pulls), both...))
}
