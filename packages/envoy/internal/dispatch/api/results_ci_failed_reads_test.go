package api

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type twoFailedReadsCIEvidence struct{}

func (twoFailedReadsCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	run := func(id int64, name string, suite int64) cievidence.CheckRun {
		return cievidence.CheckRun{ID: id, AppID: 15368, AppSlug: "github-actions", Name: name, Status: cievidence.RunCompleted,
			Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: suite}
	}
	return cievents.Head{
		Known: true,
		Runs:  []cievidence.CheckRun{run(411, ciCheckRun, 41), run(421, "lint", 42)},
		Missing: []cievents.Gap{
			{SuiteID: 41, Name: ciCheckRun, Reason: cievents.GapGone},
			{SuiteID: 42, Name: "lint", Reason: cievents.GapRepairGaveUp},
		},
	}, nil
}

// TestEachFailedReadOfGitHubAtOneHeadIsACauseOfItsOwn: at #70's head Dispatch's CI record holds a
// passing go-test run of GitHub Actions suite 41 and a passing lint run of suite 42, and two reads
// of GitHub it holds as failed: GitHub answered 404 or 410 to the read of suite 41's go-test run, and
// the CI repair gave up its read of suite 42's lint run. c1 (ci_check go-test) and c2 (ci_check lint)
// read unread for read_failed, and so does c3 (ci_check build), which the CI checks map of
// acme/widgets gives go-test and lint in its place. In both routes the read writes two cause lines of
// the head's check runs, one for each failed read, each naming its own error and only the checks it
// left unread: the 404 c1 and c3, the given-up repair c2 and c3. Control: the cause keyed by the
// head alone, where one line names the first error for all three checks.
func TestEachFailedReadOfGitHubAtOneHeadIsACauseOfItsOwn(t *testing.T) {
	t.Parallel()
	head := ciRecordSHA(70)
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.ciEvidence = twoFailedReadsCIEvidence{}
	logged := &logtest.Buffer{}
	options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESTF", "acme/widgets", "Two failed reads at one head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept)+"\n"+
		ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`)+"\n"+
		ciCheckBlock("c3", `negative_control="`+ciCheckNegativeControl+`" ci_check="build"`))
	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{"build": {ciCheckRun, "lint"}})
	writeHead(t, database, "acme/widgets", 70, head, "open", issue.Key)
	fields := map[string]any{"repo": "acme/widgets", "commit": head}
	for _, route := range ciReadsRoutes {
		checks, lines, logID := route.checksLogged(t, handler, logged, issue.Key)
		for id, run := range map[string]string{"c1": ciCheckRun, "c2": "lint", "c3": "build"} {
			assertCI(t, checks[id], run, model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf(id, run, ciCaseReadFailed))
		}
		if all := causeLines(lines, logID, causeWant{dependencyCheckRuns, fields, ""}); len(all) != 2 {
			t.Errorf("%s: the read wrote %d cause lines of the head's check runs, want one for each of its two failed reads:\n%v", route.name, len(all), all)
		}
		wantCauseOnceFor(t, lines, logID, causeWant{dependencyCheckRuns, fields, "GitHub answered 404 or 410 to a read of check suite 41"}, "c1", "c3")
		wantCauseOnceFor(t, lines, logID, causeWant{dependencyCheckRuns, fields, "the CI repair gave up its read of check suite 42"}, "c2", "c3")
	}
}
