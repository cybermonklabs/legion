package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The CI job of a check at a head is read from the issue's check results, GET
// /api/v1/issues/{key}/results, in the shape Dispatch answers: the check's ci.run names the job,
// and the page is the last line starting with https:// of the observed text of the newest result
// of role ci at that head, which Dispatch lists first among the check's results. A derived
// result's observed text is the run's conclusion, its output and then its URL, so a line of the
// output that starts with https:// comes before the page and is not it. Each is "" where the
// answer holds none: a check the answer does not list, a check no CI job proves (no ci, and no
// result of role ci), a check whose results hold no result of role ci at the head, and a result
// whose observed text has no https:// line. An issue Dispatch does not know is its 404.
func TestCIJobReadsTheJobAndItsPageFromTheIssuesCheckResults(t *testing.T) {
	t.Parallel()
	const (
		head  = "1111111111111111111111111111111111111111"
		later = "2222222222222222222222222222222222222222"
		page  = "https://github.com/acme/app/actions/runs/7/job/9"
	)
	ci := func(run string) map[string]any {
		return map[string]any{"run": run, "state": "fail", "case": "failure", "detail": "CI run " + run + " concluded failure.",
			"line": "- Check k (before_merge): fail at " + head + ", from CI run " + run + ".", "commit": head, "repo": "acme/app"}
	}
	result := func(id, role, commit, observed string) map[string]any {
		return map[string]any{"id": id, "issue_key": "LEG-1", "check_block_id": "k", "role": role, "run": "unit", "observed": observed,
			"commit_sha": commit, "verdict": "fail", "screenshots": []any{}, "created_at": "2026-11-23T15:00:00Z"}
	}
	check := func(block string, ciBlock map[string]any, results ...map[string]any) map[string]any {
		answer := map[string]any{"block_id": block, "ref": "dispatch://LEG-1/artifact/verification#b-" + block, "issue_key": "LEG-1",
			"text": "The unit tests pass.", "when": "before_merge", "version": 1, "sha256": "abc", "results": results,
			"compared_with": []any{}, "pass_stands": map[string]any{}}
		if ciBlock != nil {
			answer["ci_check"] = ciBlock["run"]
			answer["ci"] = ciBlock
		}
		return answer
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/LEG-1/results" {
			writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "ISSUE_NOT_FOUND", "error": "issue not found"})
			return
		}
		writeJSON(t, w, map[string]any{
			"issue": "LEG-1", "verification_artifact_id": "artifact-v",
			"checks": []any{
				check("k-ci", ci("unit"),
					result("ci-run:12", "ci", later, "conclusion: failure\nhttps://github.com/acme/app/actions/runs/8/job/12"),
					result("ci-run:9", "ci", head, "conclusion: failure\nunit failed\nhttps://example.com/the-flake-it-names\n"+page),
					result("ci-run:5", "ci", head, "conclusion: failure\nhttps://github.com/acme/app/actions/runs/3/job/5"),
					result("result-1", "tester", head, "the tester's reading\nhttps://github.com/acme/app/pull/4")),
				check("k-manual", nil, result("result-2", "tester", head, "https://github.com/acme/app/pull/4")),
				check("k-later", ci("lint"), result("ci-run:13", "ci", later, "conclusion: failure\nhttps://github.com/acme/app/actions/runs/8/job/13"),
					result("result-3", "tester", head, "https://github.com/acme/app/pull/4")),
				check("k-no-page", ci("e2e"), result("ci-run:14", "ci", head, "conclusion: failure\nthe run's output names no page")),
			},
		})
	}))
	t.Cleanup(server.Close)
	client := New(server.URL, BearerTransport(dispatchToken, nil))

	for _, tc := range []struct {
		name, check string
		want        CIJob
	}{
		{name: "the newest result of role ci at the head names the job's page", check: "k-ci", want: CIJob{Name: "unit", URL: page}},
		{name: "a check the answer does not list", check: "k-gone"},
		{name: "a check no CI job proves", check: "k-manual"},
		{name: "no result of role ci at the head", check: "k-later", want: CIJob{Name: "lint"}},
		{name: "an observed text with no https:// line", check: "k-no-page", want: CIJob{Name: "e2e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := client.CIJob(context.Background(), "LEG-1", tc.check, head)
			if err != nil || got != tc.want {
				t.Fatalf("CIJob(LEG-1, %s, %s) = %+v, %v; want %+v", tc.check, head, got, err, tc.want)
			}
		})
	}
	if got, err := client.CIJob(context.Background(), "LEG-404", "k-ci", head); !Missing(err) {
		t.Fatalf("CIJob of an issue Dispatch does not know = %+v, %v; want Dispatch's 404", got, err)
	}
}
