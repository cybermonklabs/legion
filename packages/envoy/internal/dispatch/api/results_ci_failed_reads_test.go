package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

type twoFailedReadsCIEvidence struct {
	gaps []cievents.Gap
}

func (e twoFailedReadsCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	run := func(id int64, name string, suite int64) cievidence.CheckRun {
		return cievidence.CheckRun{ID: id, AppID: 15368, AppSlug: "github-actions", Name: name, Status: cievidence.RunCompleted,
			Conclusion: cievidence.ConclusionSuccess, CheckSuiteID: suite}
	}
	gaps := e.gaps
	lintSuite := int64(41)
	if gaps == nil {
		lintSuite = 42
		gaps = []cievents.Gap{
			{SuiteID: 41, Name: ciCheckRun, Reason: cievents.GapGone, ObjectKind: "check_run", ObjectID: 411},
			{SuiteID: 42, Name: "lint", Reason: cievents.GapRepairGaveUp, ObjectKind: "check_run", ObjectID: 421},
		}
	}
	return cievents.Head{
		Known:   true,
		Runs:    []cievidence.CheckRun{run(411, ciCheckRun, 41), run(421, "lint", lintSuite)},
		Missing: gaps,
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

func TestCIFailedReadIdentityIsIndependentOfItsDisplayReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		gaps string
		want map[int64][]string
		kind string
	}{
		{
			name: "two abandoned runs of one suite with the same words",
			gaps: `[{"SuiteID":41,"Name":"go-test","Reason":"repair_gave_up","ObjectKind":"check_run","ObjectID":411},
				{"SuiteID":41,"Name":"lint","Reason":"repair_gave_up","ObjectKind":"check_run","ObjectID":421}]`,
			want: map[int64][]string{411: {"c1", "c3"}, 421: {"c2", "c3"}},
			kind: "check_run",
		},
		{
			name: "one shared suite read touches direct and mapped checks",
			gaps: `[{"SuiteID":41,"Name":"go-test","Reason":"repair_gave_up","ObjectKind":"check_suite","ObjectID":41},
				{"SuiteID":41,"Name":"lint","Reason":"repair_gave_up","ObjectKind":"check_suite","ObjectID":41}]`,
			want: map[int64][]string{41: {"c1", "c2", "c3"}},
			kind: "check_suite",
		},
		{
			name: "one shared suite read with different display reasons still coalesces",
			gaps: `[{"SuiteID":41,"Name":"go-test","Reason":"repair_gave_up","ObjectKind":"check_suite","ObjectID":41},
				{"SuiteID":41,"Name":"lint","Reason":"gone","ObjectKind":"check_suite","ObjectID":41}]`,
			want: map[int64][]string{41: {"c1", "c2", "c3"}},
			kind: "check_suite",
		},
		{
			name: "failed reads after an earlier display gap still have causes",
			gaps: `[{"SuiteID":41,"Name":"go-test","Reason":"unresolved"},
				{"SuiteID":41,"Name":"go-test","Reason":"repair_gave_up","ObjectKind":"check_run","ObjectID":411},
				{"SuiteID":41,"Name":"go-test","Reason":"gone","ObjectKind":"check_run","ObjectID":412}]`,
			want: map[int64][]string{411: {"c1", "c3"}, 412: {"c1", "c3"}},
			kind: "check_run",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var gaps []cievents.Gap
			if err := json.Unmarshal([]byte(row.gaps), &gaps); err != nil {
				t.Fatal(err)
			}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{parityRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.ciEvidence = twoFailedReadsCIEvidence{gaps: gaps}
			logged := &logtest.Buffer{}
			options.logger = slog.New(slog.NewJSONHandler(logged, nil))
			handler, database, _, _ := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CICAUSE", parityRepo, row.name).Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
				ciCheckBlock("c1", ciCheckKept)+"\n"+
					ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="lint"`)+"\n"+
					ciCheckBlock("c3", `negative_control="`+ciCheckNegativeControl+`" ci_check="build"`))
			storeCIChecksMap(t, database, parityRepo, ciMapCommit, nil, nil, map[string][]string{"build": {ciCheckRun, "lint"}})
			head := ciRecordSHA(70)
			writeHead(t, database, parityRepo, 70, head, "open", issue)
			for _, route := range ciReadsRoutes {
				checks, lines, id := route.checksLogged(t, handler, logged, issue)
				for _, check := range []string{"c1", "c3"} {
					if ci := checks[check].CI; ci == nil || ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed {
						t.Errorf("%s %s CI is %+v, want unread for read_failed", route.name, check, ci)
					}
				}
				fields := map[string]any{"repo": parityRepo, "commit": head}
				if all := causeLines(lines, id, causeWant{dependencyCheckRuns, fields, ""}); len(all) != len(row.want) {
					t.Errorf("%s wrote %d CI causes, want %d actual failed reads: %v", route.name, len(all), len(row.want), all)
				}
				for object, affected := range row.want {
					wantCauseOnceFor(t, lines, id, causeWant{dependencyCheckRuns,
						map[string]any{"repo": parityRepo, "commit": head, "object_kind": row.kind, "object_id": float64(object)}, ""}, affected...)
				}
			}
		})
	}
}

func TestManyUnprovenPullRequestsBoundCIDetailWithoutDroppingCauses(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "CIBOUND", func(options *testServerOptions) { options.app = nil })
		if rig.served.deps.resultsGitHub() != nil {
			t.Fatal("the fixture holds a GitHub client, want a store-only read")
		}
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		const multibyteRepo = "acme/widgets-部品"
		if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `update issues set repo = $2 where key = $1`,
			rig.issue, multibyteRepo); err != nil {
			t.Fatal(err)
		}
		for number := 100; number < 220; number++ {
			storeUnprovenHead(t, rig.stack.rig.database, multibyteRepo, number, "open", unheadedCommit, rig.issue)
		}
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the CI read of 120 unproven pull requests at one commit")
		ci := checkOf(t, read, "c1").CI
		if ci == nil || ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed {
			t.Fatalf("CI is %+v, want unread for read_failed", ci)
		}
		if length := utf8.RuneCountInString(ci.Detail); length > ciUnreadDetailRunes || !utf8.ValidString(ci.Detail) {
			t.Errorf("CI detail has %d runes, want at most %d: %q", length, ciUnreadDetailRunes, ci.Detail)
		}
		for number := 100; number < 220; number++ {
			wantCauseOnceFor(t, lines, id, causeWant{dependencyHistory,
				map[string]any{"repo": multibyteRepo, "number": float64(number)}, ""}, "c1")
		}
		if causes := causeLines(lines, id, causeWant{dependencyHistory, map[string]any{"repo": multibyteRepo}, ""}); len(causes) != 120 {
			t.Errorf("the read wrote %d history causes, want all 120 despite the bounded detail:\n%s", len(causes), fmt.Sprint(causes))
		}
	})
}
