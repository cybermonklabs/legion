// results_negative_control_test.go holds R1 of dispatch://INFRA-7388/spec: a role's pass names its
// negative control, the way the check was made to fail on purpose. Each writer of a role's result,
// the record and its dry run under /api/v1 and /api/v2, refuses a pass whose negative_control is
// empty or holds only spaces, and each takes a fail that names none. The tests read the routes'
// answers as JSON, so they build at a commit before the rule and fail there on their own assertions.
package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// resultWriter is one route that takes a role's result, and the status it answers a body it takes:
// the record's 201, and its dry run's 200, which writes nothing.
type resultWriter struct {
	route string
	taken int
}

// resultWriters are the four writers of a role's result that R1 names.
var resultWriters = []resultWriter{
	{route: "/api/v1/issues/{key}/results", taken: http.StatusCreated},
	{route: "/api/v2/issues/{key}/results", taken: http.StatusCreated},
	{route: "/api/v1/issues/{key}/results/dry-run", taken: http.StatusOK},
	{route: "/api/v2/issues/{key}/results/dry-run", taken: http.StatusOK},
}

// negativeControlIssue makes an issue whose Verification document is twoChecks, and gives session
// ses-tester the issue's tester role, as the Legion daemon publishes it. It answers the issue's key.
func negativeControlIssue(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	issue := createInteractionIssue(t, handler, project, "A pass names its negative control", "A spec\n").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	holdRole(t, handler, issue, "tester", "ses-tester")
	return issue
}

// writeTesterResult sends body to writer on issue as the issue's tester, session ses-tester.
func writeTesterResult(t *testing.T, handler http.Handler, writer resultWriter, issue string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["role"] = "tester"
	body["actor"] = map[string]any{"kind": "session", "id": "ses-tester"}
	return bearerRequest(t, handler, http.MethodPost, strings.Replace(writer.route, "{key}", issue, 1), body)
}

// Each writer of a role's result refuses the tester's pass of k1 whose negative_control is empty,
// and the same pass whose negative_control holds only spaces, with 400 NEGATIVE_CONTROL_REQUIRED,
// whose message names the field and says what a control is. Nothing is written: k1 holds no row,
// and the issue's events do not move. Control: the same pass naming a control is taken by each
// writer, so each refusal is the empty control's alone.
func TestEachResultWriterRefusesAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := negativeControlIssue(t, handler, "RNCP")
	events := issueEventTypes(t, handler, issue)

	for _, writer := range resultWriters {
		for _, control := range []string{"", "   "} {
			response := writeTesterResult(t, handler, writer, issue,
				resultBody("k1", "pass", headCommit, map[string]any{"negative_control": control}))
			refused := decodeBody[errorBody](t, response)
			if response.Code != http.StatusBadRequest || refused.Code != "NEGATIVE_CONTROL_REQUIRED" {
				t.Errorf("POST %s, a pass whose negative_control is %q: status=%d body=%s, want 400 NEGATIVE_CONTROL_REQUIRED",
					writer.route, control, response.Code, response.Body.String())
				continue
			}
			if !strings.Contains(refused.Error, "negative_control") || !strings.Contains(refused.Error, "fail on purpose") {
				t.Errorf("POST %s, a pass whose negative_control is %q: the refusal says %q, want it to name negative_control and say what a control is",
					writer.route, control, refused.Error)
			}
		}
	}
	if rows := resultRowsOn(t, database, issue); rows != 0 {
		t.Fatalf("the refused passes left %d check_results rows on %s, want none", rows, issue)
	}
	if after := issueEventTypes(t, handler, issue); !slices.Equal(after, events) {
		t.Fatalf("the refused passes moved %s's events from %v to %v, want them unmoved", issue, events, after)
	}

	for _, writer := range resultWriters {
		response := writeTesterResult(t, handler, writer, issue,
			resultBody("k1", "pass", headCommit, map[string]any{"negative_control": "Broke the check and watched it fail."}))
		if response.Code != writer.taken {
			t.Fatalf("POST %s, the same pass naming a control: status=%d body=%s, want %d",
				writer.route, response.Code, response.Body.String(), writer.taken)
		}
	}
	if rows := resultRowsOn(t, database, issue); rows != 2 {
		t.Fatalf("the two records of a pass naming a control left %d check_results rows on %s, want 2", rows, issue)
	}
}

// Each writer takes the tester's fail of k1 that names no negative control, as before R1: the two
// records store it with an empty negative_control, and the two dry runs answer its line.
func TestAFailWithNoNegativeControlIsStillRecorded(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := negativeControlIssue(t, handler, "RNCF")

	for _, writer := range resultWriters {
		body := resultBody("k1", "fail", headCommit, map[string]any{"failed": 1})
		delete(body, "negative_control")
		response := writeTesterResult(t, handler, writer, issue, body)
		if response.Code != writer.taken {
			t.Fatalf("POST %s, a fail naming no negative control: status=%d body=%s, want %d",
				writer.route, response.Code, response.Body.String(), writer.taken)
		}
		if writer.taken == http.StatusOK {
			if line := decodeBody[resultDryRun](t, response).Line; !strings.HasPrefix(line, "- Check k1 (before_merge): fail at "+headCommit) {
				t.Fatalf("POST %s, a fail naming no negative control: line %q, want the fail's line", writer.route, line)
			}
			continue
		}
		if stored := decodeBody[recordedResult](t, response).Result; stored.Verdict != "fail" || stored.NegativeControl != "" {
			t.Fatalf("POST %s, a fail naming no negative control: stored %+v, want a fail with no negative control", writer.route, stored)
		}
	}
	if rows := resultRowsOn(t, database, issue); rows != 2 {
		t.Fatalf("the two records of a fail naming no control left %d check_results rows on %s, want 2", rows, issue)
	}
}
