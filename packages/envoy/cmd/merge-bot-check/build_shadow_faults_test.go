package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const shadowOther = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"

// Each case plants one fault of the check text's negative controls in a passing world and reads
// it live through the stand-ins and again from the recording: both give the same exit and output.
func TestBuildShadowNegativeControls(t *testing.T) {
	t.Parallel()
	const (
		g       = shadowGroupStaging
		p       = shadowPlantedStaging
		comment = "no comment on INFRA-7964 written before the planted group " + shadowPlantedStaging + " started at 2026-12-24T11:00:00Z names "
	)
	setPart := setShadowPart
	left := func(w *shadowWorld, entries ...dispatchStagingLeft) {
		w.staging(p).Left = append([]dispatchStagingLeft{}, entries...)
	}
	own := func(number int, head, test string) dispatchStagingLeft {
		return dispatchStagingLeft{Number: number, Head: sha(head), Reason: mergebot.LeftOwnFailure, Test: test, Told: true}
	}
	several := severalLines{
		"first-run-omits-a-test":                                             {3, "the test's report also claims a result and output that its part no longer holds"},
		"second-runs-that-name-other-pushes":                                 {2, "the counted second run also names another first run"},
		"first-run-timeout-with-a-stale-failed-entry":                        {2, "the stale FAILED entry reads UNKNOWN beside the omission it cannot excuse"},
		"train-parts-swap-their-declared-labels":                             {6, "each part has two or one results it does not declare, and lacks the results of the labels it does"},
		"merge-call-beside-an-unread-first-run":                              {2, "the first run's unread BEP reads UNKNOWN beside the merge call"},
		"merge-call-beside-a-base-run-part-at-another-commit":                {2, "the base's unknown records read UNKNOWN beside the merge call"},
		"merge-call-beside-an-unread-head-check":                             {2, "the unread merge-bot check runs read UNKNOWN beside the merge call"},
		"merge-call-beside-unread-window-actions":                            {2, "the unread Actions runs read UNKNOWN beside the merge call"},
		"github-tester-staging-beside-an-unread-journal":                     {5, "each of the four unread journal days reads UNKNOWN beside the tester's FAIL"},
		"audit-row-of-another-identity-beside-an-unread-test-xml":            {2, "the unread test.xml reads UNKNOWN beside the audit row's FAIL"},
		"train-part-at-another-commit-beside-an-unread-part":                 {2, "the unread train part reads UNKNOWN beside the other part's FAIL"},
		"github-tester-group-fewer-than-its-size":                            {2, "the size rule still judges a group the build service did not test"},
		"github-tester-group-verdict-differs-from-the-train":                 {2, "the train rules still judge a group the build service did not test"},
		"github-tester-planted-group-passed":                                 {2, "the planted rules still judge a group the build service did not test"},
		"report-with-missing-output-and-no-result":                           {2, "one line for each member"},
		"report-with-missing-output-and-no-result-beside-an-unread-test-xml": {3, "one line for each member, beside the other part's unread test.xml"},
		"full-second-run-after-a-first-run-test-with-no-output":              {2, "one line for each member"},
		"second-run-has-no-result-of-a-named-target": {4, "the report of //a:a_test claims a result and output that the part lacks (2 lines), and with no " +
			"result no failure is left, so the train's new failure is on one side only"},
		"github-tester-group-beside-an-unread-planted-day": {3, "the unread day that would hold the planted staging reads UNKNOWN beside the group's FAIL, and with the group " +
			"tested by GitHub the build service's run rules judged no staging"},
		"merge-call-beside-an-unread-journal-day":                 {2, "the unread journal day reads UNKNOWN beside the merge call on a day that was read"},
		"group-in-land-mode-beside-an-unread-group-day":           {2, "the unread group day reads UNKNOWN beside the mode read on the start day"},
		"part-json-at-another-commit-beside-an-unread-test-xml":   {2, "the unread test.xml reads UNKNOWN beside the part.json that was read"},
		"train-part-at-another-commit-with-an-unread-archive":     {2, "the unread archive reads UNKNOWN beside the run record's commit"},
		"first-run-size-filter-beside-an-unread-query":            {2, "the unread list of //... reads UNKNOWN beside the size filter"},
		"failed-group-with-a-passing-train-beside-an-unread-base": {2, "the unread base reads UNKNOWN beside the verdict a passing train disproves"},
		"staging-holds-a-member-twice": {6, "the repeated member, the ready pull request left out, and a repeated member in the selection and in the report of each of " +
			"the three tests"},
		"first-run-part-with-no-cache-beside-an-unread-test-xml": {2, "the unread test.xml reads UNKNOWN beside the part's missing remote cache"},
		"train-bep-at-another-commit-beside-an-unread-log":       {2, "the unread test.log reads UNKNOWN beside the commit its BEP names"},
		"github-tester-group-with-a-merge-and-a-post":            {3, "the tester, the merge call and its post each FAIL"},
		"both-groups-tested-by-github":                           {3, "each tester FAILs, and the build service's run rules judged no staging"},
		"train-record-at-another-commit-with-no-evidence":        {2, "the record's commit FAILs beside its unread archive"},
		"first-run-omits-a-test-beside-an-unread-test-xml":       {2, "coverage FAILs beside another part's unread test.xml"},
		"reports-of-an-unlisted-staging-at-the-planted-commit":   {2, "each of the planted staging's two runs finds the reports of a staging that Dispatch does not list"},
	}
	mergeCall := func(w *shadowWorld) {
		w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
			IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
	}
	githubTester := func(w *shadowWorld) {
		w.resetPushes(g)
		s := w.staging(g)
		s.Tester = "github"
		s.Pushes = []buildPush{{N: 1, Ref: "checks/staged/" + g + "/1", Reason: "first", IntendedAt: s.StartedAt}}
	}
	trainFailsA := func(w *shadowWorld) {
		w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
	}
	omitsB := "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit
	trainKeepsB := "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //b:b_test"
	baseExtra := func(w *shadowWorld, events ...string) {
		part := w.parts["mbm-0000-1-p1"]
		part.extra = append(append([]string{}, part.extra...), events...)
		w.parts["mbm-0000-1-p1"] = part
	}
	also := map[string]string{
		"both-groups-tested-by-github":                    "UNKNOWN: no selected staging was tested by the build service, so its run rules judged nothing",
		"train-record-at-another-commit-with-no-evidence": "UNKNOWN: train run " + shadowTrainRun + " was not read: its run record names no gs:// evidence object with a SHA-256",
		"first-run-omits-a-test-beside-an-unread-test-xml": "UNKNOWN: run " + g + "/1: test.xml: //c:c_test[0] is unreadable: part mbb-0001-1-p2's object " +
			"testlogs/c/c_test/test.xml at " + stubObjects + "rk-mbb-0001-1-p2/testlogs/c/c_test/test.xml#",
		"first-run-part-with-no-cache-beside-an-unread-test-xml": "UNKNOWN: run " + g + "/1: test.xml: //a:a_test[0] is unreadable: part mbb-0001-1-p1's object " +
			"testlogs/a/a_test/test.xml at " + stubObjects + "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml#",
		"train-bep-at-another-commit-beside-an-unread-log": "UNKNOWN: train run " + shadowTrainRun + " was not read: its archive " +
			"gs://train-runs/out/legion/run-1/artifacts.tar.gz lacks ordinary/testlogs/b/b_test/test.log",
		"github-tester-group-with-a-merge-and-a-post": "FAIL: GitHub holds merge-bot check run 9 of App 42 at #101's head " + sha("a1a1") + ", a member of stage group " + g +
			", started at 2026-12-24T10:21:00Z, before 2026-12-26T12:00:00Z: it is the post of merge journal entry 3, for stage group " + g,
		"merge-call-beside-an-unread-first-run": "UNKNOWN: run " + g + "/1: part mbb-0001-1-p1's object bep.json at " + stubObjects + "rk-mbb-0001-1-p1/bep.json#",
		"merge-call-beside-a-base-run-part-at-another-commit": "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1 tested " + shadowOther +
			", so the base's failure records are unknown",
		"merge-call-beside-an-unread-head-check":         "UNKNOWN: GitHub's merge-bot check runs at #101's head " + sha("a1a1") + " were not read: ",
		"merge-call-beside-unread-window-actions":        "UNKNOWN: GitHub's Actions runs created from 2026-12-24T10:00:00Z to 2026-12-26T12:00:00Z were not read: ",
		"github-tester-staging-beside-an-unread-journal": "UNKNOWN: the bot's merge journal of 2026-12-23 was not read: ",
		"audit-row-of-another-identity-beside-an-unread-test-xml": "UNKNOWN: run " + g + "/1: test.xml: //a:a_test[0] is unreadable: part mbb-0001-1-p1's object " +
			"testlogs/a/a_test/test.xml at " + stubObjects + "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml#",
		"train-part-at-another-commit-beside-an-unread-part": "UNKNOWN: train run " + shadowTrainRun + " was not read: exit status 1",
		"github-tester-group-fewer-than-its-size":            "FAIL: staging " + g + " was tested by github, not the build service",
		"github-tester-group-verdict-differs-from-the-train": "FAIL: staging " + g + " was tested by github, not the build service",
		"github-tester-planted-group-passed":                 "FAIL: staging " + p + " was tested by github, not the build service",
		"report-with-missing-output-and-no-result": "FAIL: run " + g + "/1: //a:a_test has no result for #102 at " + sha("a2a2") +
			": its report holds no result, and its output is missing",
		"report-with-missing-output-and-no-result-beside-an-unread-test-xml": "FAIL: run " + g + "/1: //a:a_test has no result for #102 at " + sha("a2a2") +
			": its report holds no result, and its output is missing",
		"github-tester-group-beside-an-unread-planted-day": "UNKNOWN: Dispatch's stagings of 2026-12-25 were not read: ",
		"merge-call-beside-an-unread-journal-day":          "UNKNOWN: the bot's merge journal of 2026-12-25 was not read: ",
		"group-in-land-mode-beside-an-unread-group-day":    "UNKNOWN: Dispatch's groups of 2026-12-23 were not read: ",
		"part-json-at-another-commit-beside-an-unread-test-xml": "UNKNOWN: run " + g + "/1: test.xml: //a:a_test[0] is unreadable: part mbb-0001-1-p1's object " +
			"testlogs/a/a_test/test.xml at " + stubObjects + "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml#",
		"train-part-at-another-commit-with-an-unread-archive": "UNKNOWN: train run gs://train-runs/out/legion/run-2/run-record.json was not read: its archive " +
			"gs://train-runs/out/legion/run-2/artifacts.tar.gz was not read: exit status 1",
		"first-run-size-filter-beside-an-unread-query": "UNKNOWN: no list of //... at " + shadowGroupCommit + " was given (--query-dir)",
		"failed-group-with-a-passing-train-beside-an-unread-base": "UNKNOWN: the run of main at " + shadowBaseCommit + " was not read: part mbm-0000-1-p1's object bep.json at " +
			stubObjects + "rk-mbm-0000-1-p1/bep.json#",
		"staging-holds-a-member-twice": "FAIL: group " + shadowGroupID + " holds 1 member, fewer than its size 2, while #102 was ready",
		"full-second-run-after-a-first-run-test-with-no-output": "staging " + g + ": the second run, push 2, repeats the whole run and names no test, as the bot does " +
			"when a test of its first run, //c:c_test, has no output",
	}
	unusedBase := "UNKNOWN: main's run at base " + shadowBaseCommit + " failed, but the bot could not use its failure records for staging " + g +
		", so the train's new failures are unknown: part "
	noGraph := unusedBase + "mbm-0000-1-p1 has a failed-targets.json that names no packages or no global files, so a removed or global file could reach a target unseen"
	for name, line := range map[string]string{
		"set-omits-a-target-whose-base-file-lists-targets-only":    unusedBase + "mbm-0000-1-p1 has a failed-targets.json that lists targets only",
		"set-omits-a-target-whose-base-run-has-a-lost-part":        unusedBase + "Job mbm-0000-1-p2 ended lost",
		"set-omits-a-target-whose-base-run-lost-every-part":        unusedBase + "Job mbm-0000-1-p1 ended lost",
		"set-omits-a-target-whose-base-file-has-no-graph":          noGraph,
		"set-omits-a-target-whose-base-file-names-no-global-files": noGraph,
		"set-omits-a-target-whose-base-run-lacks-a-test-output":    unusedBase + "mbm-0000-1-p1 holds no whole test.xml output of //b:b_test",
		"set-omits-a-target-whose-record-is-at-another-commit":     "UNKNOWN: Dispatch lists no accepted run of main at base " + shadowBaseCommit + " that ended before the bot decided on staging " + g + ", so the train's new failures are unknown",
		"set-omits-a-target-whose-base-run-was-accepted-after-the-second-run": "UNKNOWN: Dispatch lists no accepted run of main at base " + shadowBaseCommit +
			" that ended before the bot decided on staging " + g + " at 2026-12-24T10:02:00Z: its accepted run with Job mbm-0000-1-p1 ended at 2026-12-24T10:05:00Z, so the train's new failures are unknown",
		"second-run-omits-a-target-of-its-set": "UNKNOWN: Dispatch lists 2 accepted runs of main at base " + shadowBaseCommit + " that ended before the bot decided on staging " + g +
			", and the bot uses none, so the train's new failures are unknown",
	} {
		several[name] = struct {
			lines int
			why   string
		}{2, "the set rule FAILs, and with no base the bot used, the train's new failures read UNKNOWN"}
		also[name] = line
	}
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		edit  func(*shadowWorld)
		code  int
		fault string
	}{
		{"first-group-fewer-than-its-size-while-one-was-ready", nil, func(w *shadowWorld) {
			w.groupSizes[shadowGroupID] = 3
			w.groupOf(shadowGroupID).LeftOut = []goalLeftOut{{Number: 105, Head: sha("a5a5"), Reason: "beyond_size"}}
		}, 1, "group " + shadowGroupID + " holds 2 members, fewer than its size 3, while #105 was ready"},
		{"first-group-misses-a-member-of-its-group", nil, func(w *shadowWorld) {
			w.groupSizes[shadowGroupID] = 4
			grp := w.groupOf(shadowGroupID)
			grp.Members = append(grp.Members, goalMember{Number: 105, Head: sha("a5a5")}, goalMember{Number: 106, Head: sha("a6a6")})
		}, 1, "group " + shadowGroupID + " holds 2 members, fewer than its size 4, while #105, #106 were ready"},
		{"first-group-above-its-size", nil, func(w *shadowWorld) { w.groupSizes[shadowGroupID] = 1 }, 1,
			"group " + shadowGroupID + " holds 2 members, more than its size 1"},
		{"github-tester-group-fewer-than-its-size", nil, func(w *shadowWorld) {
			githubTester(w)
			w.groupSizes[shadowGroupID] = 3
			w.groupOf(shadowGroupID).LeftOut = []goalLeftOut{{Number: 105, Head: sha("a5a5"), Reason: "beyond_size"}}
		}, 1, "group " + shadowGroupID + " holds 2 members, fewer than its size 3, while #105 was ready"},
		{"github-tester-group-verdict-differs-from-the-train", nil, func(w *shadowWorld) {
			githubTester(w)
			trainFailsA(w)
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //a:a_test"},
		{"github-tester-planted-group-passed", nil, func(w *shadowWorld) {
			w.resetPushes(p)
			s := w.staging(p)
			s.Tester = "github"
			s.Pushes = []buildPush{{N: 1, Ref: "checks/staged/" + p + "/1", Reason: "first", IntendedAt: s.StartedAt}}
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
		}, 1, "the bot passed the planted group " + p},

		{"verdict-differs-from-the-train", nil, func(w *shadowWorld) {
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //a:a_test"},
		{"left-failed-test-differs-from-the-train", newShadowWorldB, func(w *shadowWorld) {
			w.trainRun(map[string]string{shadowB: "FAILED", shadowC: "FAILED"}, map[string]string{shadowB: "base-b", shadowC: "new-c"})
		}, 1, "the failed tests left after the second run of staging " + g + " differ from the train's new failures: //a:a_test only after the second run; //c:c_test only in the train's full run"},

		{"planted-group-passed", nil, func(w *shadowWorld) {
			w.resetPushes(p)
			w.push(p, 1, "first", nil, 0, map[string]string{shadowC: "FAILED"}, map[string][]string{shadowC: {"planted-c"}})
			w.push(p, 2, "second_run", []string{shadowC}, 1, nil, nil)
			s := w.staging(p)
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
		}, 1, "the bot passed the planted group " + p},
		{"planted-group-failed-with-another-member", nil, func(w *shadowWorld) { left(w, own(103, "a3a3", shadowC)) }, 1,
			comment + "#103 and //c:c_test: comment c-1 names //c:c_test but not #103"},
		{"planted-group-failed-with-two-members", nil, func(w *shadowWorld) { left(w, own(103, "a3a3", shadowC), own(104, "a4a4", shadowC)) }, 1,
			"the bot failed the planted group " + p + " with members #103, #104"},
		{"planted-group-failed-naming-no-member", nil, func(w *shadowWorld) { left(w) }, 1,
			"the bot failed the planted group " + p + " and named no member"},
		{"planted-group-failed-with-another-test", nil, func(w *shadowWorld) { left(w, own(104, "a4a4", shadowB)) }, 1,
			"the bot named //b:b_test, which did not fail in the second run of the planted group " + p},
		{"planted-group-failed-with-a-member-outside-the-staging", nil, func(w *shadowWorld) {
			left(w, own(999, "a9a9", shadowC))
			w.comments[0].Body = "Planted break for the rehearsal: #999 makes //c:c_test fail."
		}, 1, "the bot failed the planted group " + p + " with #999 at " + sha("a9a9") + ", which is not a member of the staging"},
		{"planted-group-failed-naming-a-test-that-passed-in-the-second-run", nil, func(w *shadowWorld) {
			w.resetPushes(p)
			w.push(p, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowC: "FAILED"}, map[string][]string{shadowA: {"planted-a"}, shadowC: {"planted-c"}})
			w.push(p, 2, "second_run", []string{shadowA, shadowC}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"planted-a"}})
		}, 1, "the bot named //c:c_test, which did not fail in the second run of the planted group " + p},
		{"planted-group-failed-naming-no-test", nil, func(w *shadowWorld) { left(w, own(104, "a4a4", "")) }, 1,
			"the bot failed the planted group " + p + " with #104 and named no failed test"},
		{"planted-group-of-one-member", nil, func(w *shadowWorld) {
			w.resetPushes(p)
			w.staging(p).Members = []goalMember{{Number: 104, Head: sha("a4a4")}}
			w.groupOf(shadowPlantedGroupID).Members = []goalMember{{Number: 104, Head: sha("a4a4")}}
			w.push(p, 1, "first", nil, 0, map[string]string{shadowC: "FAILED"}, map[string][]string{shadowC: {"planted-c"}})
			w.push(p, 2, "second_run", []string{shadowC}, 1, map[string]string{shadowC: "FAILED"}, map[string][]string{shadowC: {"planted-c"}})
		}, 1, "the planted staging " + p + " holds #104; it must hold at least two pull requests, so that the bot shows which member broke the group"},

		{"no-comment-before-the-start", nil, func(w *shadowWorld) { w.comments[0].CreatedAt = shadowTime("2026-12-24T11:30:00Z") }, 1,
			comment + "#104 and //c:c_test\n"},
		{"comment-written-at-the-start", nil, func(w *shadowWorld) { w.comments[0].CreatedAt = shadowTime("2026-12-24T11:00:00Z") }, 1,
			comment + "#104 and //c:c_test\n"},
		{"comment-edited-after-the-start", nil, func(w *shadowWorld) { w.comments[0].EditedAt = new(shadowTime("2026-12-24T11:05:00Z")) }, 1,
			comment + "#104 and //c:c_test: comment c-1 was edited at 2026-12-24T11:05:00Z, at or after the start"},
		{"comment-deleted", nil, func(w *shadowWorld) { w.comments[0].DeletedAt = new(shadowTime("2026-12-24T10:40:00Z")) }, 1,
			comment + "#104 and //c:c_test: comment c-1 was deleted at 2026-12-24T10:40:00Z"},
		{"comment-names-another-member", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: #103 makes //c:c_test fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names //c:c_test but not #104"},
		{"comment-names-a-longer-number", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: #1040 makes //c:c_test fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names //c:c_test but not #104"},
		{"comment-names-the-member-before-letters", nil, func(w *shadowWorld) {
			w.comments[0].Body = "Planted break: #104version2 makes //c:c_test fail."
		}, 1, comment + "#104 and //c:c_test: comment c-1 names //c:c_test but not #104"},
		{"comment-names-the-member-after-a-letter", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: PR#104 makes //c:c_test fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names //c:c_test but not #104"},
		{"comment-names-another-test", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: #104 makes //c:c_test2 fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names #104 but not //c:c_test"},

		{"comment-names-the-test-with-a-dash-suffix", nil, func(w *shadowWorld) {
			w.comments[0].Body = "Planted break: #104 makes //c:c_test-version2 fail."
		}, 1, comment + "#104 and //c:c_test: comment c-1 names #104 but not //c:c_test"},
		{"comment-names-a-path-below-the-test", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: #104 makes //c:c_test/x fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names #104 but not //c:c_test"},
		{"comment-names-the-test-before-a-comma", nil, func(w *shadowWorld) {
			w.comments[0].Body = "Planted break: #104 makes //c:c_test,version2 fail."
		}, 1, comment + "#104 and //c:c_test: comment c-1 names #104 but not //c:c_test"},
		{"comment-names-the-test-in-parentheses", nil, func(w *shadowWorld) { w.comments[0].Body = "Planted break: #104 makes (//c:c_test) fail." }, 1,
			comment + "#104 and //c:c_test: comment c-1 names #104 but not //c:c_test"},
		{"comment-from-another-issue", nil, func(w *shadowWorld) {
			other := "INFRA-1"
			w.comments[0].IssueKey = &other
		}, 1, comment + "#104 and //c:c_test: comment c-1 is on INFRA-1, not INFRA-7964"},

		{"merge-call-for-a-stage-group", nil, func(w *shadowWorld) {
			w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g + ": a stage-mode group gets no merge call and no merge-bot post"},
		{"merge-bot-post-for-a-stage-group", nil, func(w *shadowWorld) {
			w.journal = append(w.journal, dispatchJournalEntry{ID: 4, Staging: p, Action: mergebot.MergeFailurePosted, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T11:21:00Z")})
		}, 1, "the merge journal holds entry 4, a merge-bot post (action failure_posted), for stage group " + p},
		{"merge-call-beside-an-unread-first-run", nil, func(w *shadowWorld) {
			w.failOn = "mbb-0001-1-p1/bep.json"
			w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"merge-call-beside-an-unread-head-check", nil, func(w *shadowWorld) {
			mergeCall(w)
			w.answer = func(rw http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/repos/acme/widgets/commits/"+sha("a1a1")+"/check-runs" {
					return false
				}
				http.Error(rw, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
				return true
			}
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"merge-call-beside-unread-window-actions", nil, func(w *shadowWorld) {
			mergeCall(w)
			w.answer = func(rw http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/repos/acme/widgets/actions/runs" || !r.URL.Query().Has("created") {
					return false
				}
				http.Error(rw, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
				return true
			}
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"merge-bot-check-run-at-a-member-head", nil, func(w *shadowWorld) {
			w.checks[sha("a1a1")] = []shadowCheckRun{{ID: 9, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:21:00Z")}}
			w.checks[sha("a1a1")][0].App.ID = 42
		}, 1, "GitHub holds merge-bot check run 9 of App 42 at #101's head " + sha("a1a1") + ", a member of stage group " + g +
			", started at 2026-12-24T10:21:00Z, before 2026-12-26T12:00:00Z, and its external ID \"\" names no merge journal entry of another group and no sweep of #101"},
		{"merge-bot-check-run-before-a-later-run-at-a-member-head", nil, func(w *shadowWorld) {
			w.journal = append(w.journal, dispatchJournalEntry{ID: 5, Staging: shadowLandStaging, Action: "success_posted", MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
			later := "merge-bot-merge-5"
			w.checks[sha("a1a1")] = []shadowCheckRun{
				{ID: 9, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:21:00Z")},
				{ID: 10, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:40:00Z"), ExternalID: &later},
			}
			w.checks[sha("a1a1")][0].App.ID = 42
		}, 1, "GitHub holds merge-bot check run 9 of App 42 at #101's head " + sha("a1a1") + ", a member of stage group " + g +
			", started at 2026-12-24T10:21:00Z, before 2026-12-26T12:00:00Z, and its external ID \"\" names no merge journal entry of another group and no sweep of #101"},

		{"job-of-another-identity", nil, func(w *shadowWorld) { w.principals["mbb-0001-1-p1"] = "someone@example.com" }, 1,
			"run " + g + "/1: Job mbb-0001-1-p1 (UID uid-mbb-0001-1-p1) was created by someone@example.com, not Dispatch's principal " + shadowPrincipal},
		{"audit-row-of-another-identity-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			w.principals["mbb-0001-1-p1"] = "someone@example.com"
			w.failOn = "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml"
		}, 1, "run " + g + "/1: Job mbb-0001-1-p1 (UID uid-mbb-0001-1-p1) was created by someone@example.com, not Dispatch's principal " + shadowPrincipal},

		{"first-run-part-on-another-commit", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's BEP names commit \"" + shadowOther + "\", not the staging commit " + shadowGroupCommit},
		{"first-run-part-json-at-another-commit", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.spec = map[string]any{"commit": shadowOther}
			w.parts["mbb-0001-1-p1"] = part
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's part.json names commit \"" + shadowOther + "\", not the staging commit " + shadowGroupCommit},
		{"first-run-omits-a-target", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { r.BEP.Built = []string{shadowA, shadowB} })
		}, 1, "run " + g + "/1: no part built //a:lib, a target of //..."},
		{"first-run-omits-a-test", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p2", func(r *buildPartRead) {
				r.BEP.Built = []string{}
				delete(r.BEP.Tests, shadowC)
				r.TestXML = map[string][]testCase{}
			})
		}, 1, "run " + g + "/1: no part tested //c:c_test, a test of //..."},
		{"first-run-omits-a-test-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) {
				r.BEP.Built = []string{shadowA, "//a:lib"}
				delete(r.BEP.Tests, shadowB)
				r.TestXML = map[string][]testCase{shadowA: r.TestXML[shadowA]}
			})
			w.failOn = "rk-mbb-0001-1-p2/testlogs/c/c_test/test.xml"
		}, 1, "run " + g + "/1: no part tested //b:b_test, a test of //..."},

		{"first-run-part-with-a-size-filter", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { r.BEP.SizeFilters = []string{"small"} })
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's Bazel command holds the size filter --test_size_filters=small"},

		{"staging-with-no-accepted-result", nil, func(w *shadowWorld) {
			w.resetPushes(g)
			w.noResult(g, 1, "first", nil, 0)
		}, 1, "staging " + g + " ended with no result"},

		{"failed-first-run-with-a-set-and-no-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
		}, 1, "the first run of staging " + g + " failed with target set //a:a_test and has no second run"},
		{"second-run-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
		}, 1, "run " + g + "/2: part mbb-0001-2-p1's BEP names commit \"" + shadowOther + "\", not the staging commit " + shadowGroupCommit},
		{"second-run-omits-a-target-of-its-set", newShadowWorldC, func(w *shadowWorld) {
			w.mainRun(2, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
			w.resetPushes(g)
			w.firstRunB(1)
			w.secondRunB(2, 1)
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		{"second-run-runs-a-target-outside-its-set", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			w.push(g, 2, "second_run", []string{shadowA, shadowC}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the second run runs //c:c_test outside its set"},
		{"second-run-tests-a-target-it-does-not-name", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) {
				r.BEP.Tests[shadowB] = bepTest{Status: "PASSED", Ran: true}
				r.BEP.Built = []string{shadowA, shadowB}
			})
		}, 1, "staging " + g + ": the second run tested //b:b_test outside its set"},
		{"second-run-has-no-result-of-a-named-target", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) {
				r.BEP.Tests = map[string]bepTest{}
				r.TestXML = map[string][]testCase{}
			})
		}, 1, "staging " + g + ": the second run has no result of //a:a_test of its set"},
		{"set-omits-a-target-with-no-matching-base-record", newShadowWorldB, func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, nil, nil)
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit},
		{"set-omits-a-new-failure-in-a-target-that-failed-at-the-base", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"new-b"}})
			w.secondRunB(2, 1)
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		{"set-omits-a-target-whose-second-entry-has-a-new-record", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) {
				f.Targets = append(f.Targets, mergebot.FailedTarget{Label: shadowB, Status: "FAILED", Inputs: []string{}, Class: "sh_test", Records: []string{"new-b"}})
			}
			w.parts["mbb-0001-1-p1"] = part
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		{"set-omits-a-target-whose-base-file-lists-targets-only", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbm-0000-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) { f.TargetsOnly = true }
			w.parts["mbm-0000-1-p1"] = part
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-run-has-a-lost-part", newShadowWorldB, func(w *shadowWorld) {
			w.staging(shadowLandStaging).MainRuns[0].Build.Jobs[1].End = "lost"
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-run-lost-every-part", newShadowWorldB, func(w *shadowWorld) {
			jobs := w.staging(shadowLandStaging).MainRuns[0].Build.Jobs
			for i := range jobs {
				jobs[i].End = "lost"
			}
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-first-run-file-marks-infrastructure", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) { f.Infrastructure = "oom" }
			w.parts["mbb-0001-1-p1"] = part
			trainFailsA(w)
		}, 1, "staging " + g + ": the set omits //b:b_test, whose failure in part mbb-0001-1-p1 the bot does not compare with the base (its failed-targets.json marks infrastructure \"oom\")"},
		{"set-omits-a-target-whose-base-run-was-accepted-after-the-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.staging(shadowLandStaging).MainRuns[0].Build.Result.RecordedAt = new(shadowTime("2026-12-24T10:05:00Z"))
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-record-is-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
			w.staging(shadowLandStaging).MainRuns[0].Commit = sha("c1c1")
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit},
		{"set-omits-a-target-with-more-records-than-the-base", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b", "base-b"}})
			w.secondRunB(2, 1)
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		{"second-run-omits-a-flaky-test-of-its-set", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FLAKY"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.secondRunB(2, 1)
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		{"two-second-runs-with-results", newShadowWorldB, func(w *shadowWorld) {
			w.secondRunB(3, 1)
		}, 1, "staging " + g + " has 2 second runs with results, pushes 2 and 3; the bot runs the failed tests once more"},
		{"second-run-before-its-first-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.secondRunB(1, 2)
			w.firstRunB(2)
		}, 1, "staging " + g + ": the second run, push 1, comes before its first run, push 2"},
		{"two-accepted-runs-that-name-no-target", nil, func(w *shadowWorld) { w.push(g, 2, "runs_again", nil, 0, nil, nil) }, 1,
			"staging " + g + " has 2 accepted runs that name no target, pushes 1 and 2; the bot runs //... once"},
		{"second-run-names-a-target-twice", newShadowWorldB, func(w *shadowWorld) {
			w.staging(g).Pushes[1].Named = []string{shadowA, shadowA}
		}, 1, "staging " + g + ": the second run names //a:a_test twice"},
		{"second-run-reason-with-no-target", nil, func(w *shadowWorld) { w.push(g, 2, "second_run", nil, 1, nil, nil) }, 1,
			"staging " + g + ": push 2 is a second run, but the first run left an empty target set"},
		{"first-run-timeout-with-a-stale-failed-entry", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "TIMEOUT"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			part := w.parts["mbb-0001-1-p1"]
			for i := range part.targets {
				part.targets[i].Status = "FAILED"
			}
			w.parts["mbb-0001-1-p1"] = part
			w.secondRunB(2, 1)
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		{"merge-call-beside-a-base-run-part-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
			w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"second-run-with-an-empty-set", nil, func(w *shadowWorld) { w.push(g, 2, "second_run", []string{shadowA}, 1, nil, nil) }, 1,
			"staging " + g + ": push 2 is a second run, but the first run left an empty target set"},
		// The bot repeats the whole run only when the names of the set do not fit in its command
		// (secondRunPlan and namedListFits in the bot's build jobs), or when a test of the first
		// run has no output.
		{"second-run-that-repeats-the-whole-run-although-the-names-fit", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			w.push(g, 2, "second_run", nil, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, 1, "staging " + g + ": the second run, push 2, repeats the whole run, although the names of its set of 1 test fit in its command"},
		// The report of the first run's //c:c_test holds no result and no output: that FAILs by
		// the reports, and the whole second run it causes is the bot's, whatever the size of the set.
		{"full-second-run-after-a-first-run-test-with-no-output", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			setPart(w, "mbb-0001-1-p2", func(r *buildPartRead) { r.TestXML = map[string][]testCase{} })
			report := &w.reports[shadowGroupCommit][0].Reports[2]
			report.Result, report.MissingOutput, report.Cases = "", true, []testCase{}
			w.push(g, 2, "second_run", nil, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, 1, "run " + g + "/1: //c:c_test has no result for #101 at " + sha("a1a1") + ": its report holds no result, and its output is missing"},
		{"second-run-of-another-first-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			w.secondRunB(2, 3)
		}, 1, "staging " + g + ": the second run names push 3 as its first run, not push 1"},
		{"second-runs-that-name-other-pushes", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			w.noResult(g, 2, "second_run", []string{shadowA}, 1)
			w.push(g, 3, "runs_again", []string{shadowA}, 2, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": push 3 names //a:a_test of push 2, but push 2 names //a:a_test of push 1"},

		{"target-without-result-for-a-member", nil, func(w *shadowWorld) {
			batch := &w.reports[shadowGroupCommit][0]
			batch.Reports[0].Members = batch.Reports[0].Members[:1]
		}, 1, "run " + g + "/1: //a:a_test has no report for member #102 at " + sha("a2a2")},
		{"second-run-target-without-result-for-a-member", newShadowWorldB, func(w *shadowWorld) {
			batch := &w.reports[shadowGroupCommit][1]
			batch.Reports[0].Members = batch.Reports[0].Members[1:]
		}, 1, "run " + g + "/2: //a:a_test has no report for member #101 at " + sha("a1a1")},
		{"report-with-missing-output-and-no-result", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) {
				r.TestXML = map[string][]testCase{shadowB: r.TestXML[shadowB]}
			})
			report := &w.reports[shadowGroupCommit][0].Reports[0]
			report.Result, report.MissingOutput, report.Cases = "", true, []testCase{}
		}, 1, "run " + g + "/1: //a:a_test has no result for #101 at " + sha("a1a1") + ": its report holds no result, and its output is missing"},
		{"report-with-missing-output-and-no-result-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) {
				r.TestXML = map[string][]testCase{shadowB: r.TestXML[shadowB]}
			})
			report := &w.reports[shadowGroupCommit][0].Reports[0]
			report.Result, report.MissingOutput, report.Cases = "", true, []testCase{}
			w.failOn = "rk-mbb-0001-1-p2/testlogs/c/c_test/test.xml"
		}, 1, "run " + g + "/1: //a:a_test has no result for #101 at " + sha("a1a1") + ": its report holds no result, and its output is missing"},

		{"actions-run-on-a-test-branch", nil, func(w *shadowWorld) {
			w.refRuns["checks/staged-build/"+g+"/1"] = []workflowRun{{ID: 77, Path: ".github/workflows/ci.yaml"}}
		}, 1, "GitHub Actions run 77 (.github/workflows/ci.yaml) ran on checks/staged-build/" + g + "/1, a ref of the build-service tester"},
		{"actions-run-on-a-test-branch-the-journal-does-not-hold", nil, func(w *shadowWorld) {
			branch := "checks/staged-build/01a2a77e-4900-7000-8000-000000000009/1"
			w.window = []shadowWindowRun{{ID: 78, Path: ".github/workflows/ci.yaml", HeadBranch: &branch}}
		}, 1, "GitHub Actions run 78 (.github/workflows/ci.yaml) ran on checks/staged-build/01a2a77e-4900-7000-8000-000000000009/1, a ref of the build-service tester"},

		{"two-remote-caches", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0002-1-p1", func(r *buildPartRead) { r.BEP.Options["remote_cache"] = "grpcs://other-cache.example" })
		}, 1, `the parts name 2 remote caches, "grpcs://cache.example" and "grpcs://other-cache.example", not one shared cache`},
		{"second-run-part-with-no-remote-cache", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) { delete(r.BEP.Options, "remote_cache") })
		}, 1, "run " + g + "/2: part mbb-0001-2-p1's Bazel command names no remote cache, so it did not use the shared cache"},

		{"github-tester-staging", nil, githubTester, 1, "staging " + g + " was tested by github, not the build service"},
		{"github-tester-staging-beside-an-unread-journal", nil, func(w *shadowWorld) {
			githubTester(w)
			failRead(w, func(r *http.Request) bool { return r.URL.Path == "/api/v2/merge-bot/journal" })
		}, 1, "staging " + g + " was tested by github, not the build service"},
		{"staging-row-with-no-tester", nil, func(w *shadowWorld) { w.noTester[g] = true }, 1,
			"staging " + g + " was tested by github, not the build service"},
		{"group-in-land-mode", nil, func(w *shadowWorld) { w.groupOf(shadowGroupID).Mode = "land" }, 1,
			"group " + shadowGroupID + " of staging " + g + " was admitted in land mode, not stage"},

		{"train-part-at-another-commit", nil, func(w *shadowWorld) {
			w.train[0].commit = shadowOther
			w.train[0].bep.Commit = shadowOther
		}, 1, "train run " + shadowTrainRun + " tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"train-bep-at-another-commit", nil, func(w *shadowWorld) { w.train[0].bep.Commit = shadowOther }, 1,
			"train run " + shadowTrainRun + " tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"train-part-at-another-commit-beside-an-unread-part", nil, func(w *shadowWorld) {
			w.failOn = "run-1/run-record.json"
			w.train[1].commit = shadowOther
			w.train[1].bep.Commit = shadowOther
		}, 1, "train run gs://train-runs/out/legion/run-2/run-record.json tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"train-part-names-a-target-that-is-not-a-test", nil, func(w *shadowWorld) { w.train[0].labels = append(w.train[0].labels, "//a:lib") }, 1,
			"train part " + shadowTrainRun + " names //a:lib, which is not a test of //... at the staging commit"},
		{"train-parts-swap-their-declared-labels", nil, func(w *shadowWorld) {
			w.train[0].labels, w.train[1].labels = w.train[1].labels, w.train[0].labels
		}, 1, "train part " + shadowTrainRun + " has a result for //a:a_test, which it does not declare"},
		{"a-failed-shard-with-a-changed-record", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "changed-b", status: "FAILED", run: 1, shard: 1, attempt: 1}}
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //b:b_test"},
		{"a-new-failure-in-an-earlier-attempt", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{
				{path: "test_attempts/attempt_1.log", text: "new-b", status: "FAILED", run: 1, shard: 1, attempt: 1},
				{path: "test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 2},
			}
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //b:b_test"},
		{"github-tester-group-beside-an-unread-planted-day", nil, func(w *shadowWorld) {
			githubTester(w)
			s := w.staging(p)
			s.StartedAt = shadowTime("2026-12-25T11:00:00Z")
			ended := shadowTime("2026-12-25T12:00:00Z")
			s.EndedAt = &ended
			failRead(w, func(r *http.Request) bool {
				q := r.URL.Query()
				return r.URL.Path == "/api/v2/merge-bot/staging" && q.Get("day") == "2026-12-25" && !q.Has("by")
			})
		}, 1, "staging " + g + " was tested by github, not the build service"},
		{"merge-call-beside-an-unread-journal-day", nil, func(w *shadowWorld) {
			mergeCall(w)
			failRead(w, func(r *http.Request) bool {
				return r.URL.Path == "/api/v2/merge-bot/journal" && r.URL.Query().Get("day") == "2026-12-25"
			})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"group-in-land-mode-beside-an-unread-group-day", nil, func(w *shadowWorld) {
			w.groupOf(shadowGroupID).Mode = "land"
			failRead(w, func(r *http.Request) bool {
				return r.URL.Path == "/api/v2/merge-bot/groups" && r.URL.Query().Get("day") == "2026-12-23"
			})
		}, 1, "group " + shadowGroupID + " of staging " + g + " was admitted in land mode, not stage"},
		{"part-json-at-another-commit-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.spec = map[string]any{"commit": shadowOther}
			w.parts["mbb-0001-1-p1"] = part
			w.failOn = "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml"
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's part.json names commit \"" + shadowOther + "\", not the staging commit " + shadowGroupCommit},
		{"train-part-at-another-commit-with-an-unread-archive", nil, func(w *shadowWorld) {
			w.failOn = "run-2/artifacts.tar.gz"
			w.train[1].commit = shadowOther
			w.train[1].bep.Commit = shadowOther
		}, 1, "train run gs://train-runs/out/legion/run-2/run-record.json tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"first-run-size-filter-beside-an-unread-query", nil, func(w *shadowWorld) {
			delete(w.queries, shadowGroupCommit)
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { r.BEP.SizeFilters = []string{"small"} })
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's Bazel command holds the size filter --test_size_filters=small"},
		{"failed-group-with-a-passing-train-beside-an-unread-base", newShadowWorldB, func(w *shadowWorld) {
			w.trainRun(nil, nil)
			w.failOn = "rk-mbm-0000-1-p1/bep.json"
		}, 1, "the bot gave group " + g + " failed, but the train's full run gives passed: new failures none"},
		{"staging-holds-a-member-twice", nil, func(w *shadowWorld) {
			w.resetPushes(g)
			s := w.staging(g)
			s.Members = []goalMember{{Number: 101, Head: sha("a1a1")}, {Number: 101, Head: sha("a1a1")}}
			w.push(g, 1, "first", nil, 0, nil, nil)
		}, 1, "staging " + g + " holds #101 2 times; a group holds each pull request once"},
		{"train-test-with-results-in-two-parts", nil, func(w *shadowWorld) {
			third := w.train[1]
			third.url, third.archive = "gs://train-runs/out/legion/run-3/run-record.json", "gs://train-runs/out/legion/run-3/artifacts.tar.gz"
			w.train = append(w.train, third)
		}, 1, "the train's full run has results of //c:c_test in 2 parts"},
		{"set-omits-a-target-whose-base-file-has-no-graph", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbm-0000-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) { f.Packages, f.GlobalNames = []string{}, []string{} }
			w.parts["mbm-0000-1-p1"] = part
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-file-names-no-global-files", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbm-0000-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) { f.GlobalNames = []string{} }
			w.parts["mbm-0000-1-p1"] = part
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-run-lacks-a-test-output", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbm-0000-1-p1"]
			part.read.TestXML = maps.Clone(part.read.TestXML)
			delete(part.read.TestXML, shadowB)
			w.parts["mbm-0000-1-p1"] = part
			trainFailsA(w)
		}, 1, omitsB},
		// The bot excuses a test that Bazel halted before testing and aborted when the part
		// failed in build setup alone (build_result.go:968-978, 1016-1022 and 1064 at
		// 524814f048df). The check does not read that setup, so it cannot tell whether the bot
		// used the file.
		{"base-file-leaves-out-a-test-bazel-halted-and-aborted", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) {
				r.Exit = new(1)
				r.BEP.Built = slices.DeleteFunc(slices.Clone(r.BEP.Built), func(label string) bool { return label == "//a:lib" })
				r.BEP.Failed = map[string]string{shadowB: "INCOMPLETE: the build was interrupted"}
				r.BEP.Tests[shadowB] = bepTest{Status: "TOOL_HALTED_BEFORE_TESTING", Ran: true}
			})
			part := w.parts["mbm-0000-1-p1"]
			part.extra = []string{buildFailedEvent("//a:lib")}
			w.parts["mbm-0000-1-p1"] = part
			w.withFile("mbm-0000-1-p1", func(f *mergebot.FailedTargetsFile) {
				f.Targets = []mergebot.FailedTarget{{Label: "//a:lib", Status: "FAILED_TO_BUILD", Inputs: []string{}, Class: "go_library"}}
			})
		}, 3, "main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1's failed-targets.json leaves out //b:b_test, a test that Bazel halted before " +
			"testing and aborted; the bot excuses such a test only when the part failed in build setup alone, which the check does not read, so the base's " +
			"failure records are unknown"},
		// The bot compares the second run's failures with the base through that run's own files:
		// one that leaves out a failure keeps each failure of its part.
		{"second-run-file-that-leaves-out-a-failure-keeps-a-base-failure", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.firstRunB(1)
			w.withFile("mbb-0001-1-p1", func(f *mergebot.FailedTargetsFile) { f.TargetsOnly = true })
			w.push(g, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.withFile("mbb-0001-2-p1", leaveOut(shadowA))
		}, 1, "the failed tests left after the second run of staging " + g + " differ from the train's new failures: //b:b_test only after the second run"},
		{"accepted-second-run-with-no-first-run", newShadowWorldB, func(w *shadowWorld) {
			s := w.staging(g)
			s.Pushes = s.Pushes[1:]
			var kept []targetReportBatch
			for _, batch := range w.reports[s.SHA] {
				if batch.Run != g+"/1" {
					kept = append(kept, batch)
				}
			}
			w.reports[s.SHA] = kept
		}, 1, "staging " + g + " has an accepted second run, push 2, but no push that names no target has an accepted result"},
		{"first-run-part-with-no-cache-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { delete(r.BEP.Options, "remote_cache") })
			w.failOn = "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml"
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's Bazel command names no remote cache, so it did not use the shared cache"},
		{"train-bep-at-another-commit-beside-an-unread-log", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].bep.Commit = shadowOther
			w.train[0].logs[shadowB][0].missing = true
		}, 1, "train run " + shadowTrainRun + " tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"train-summary-counts-more-runs-than-results", newShadowWorldD, func(w *shadowWorld) { w.train[0].runs = map[string]int{shadowB: 2} }, 1, trainKeepsB},
		{"train-duplicate-attempt-hides-a-missing-one", newShadowWorldD, func(w *shadowWorld) {
			log := failedLog("base-b")
			again := log
			again.missing = true
			w.train[0].logs[shadowB] = []shadowTrainLog{log, again}
		}, 1, trainKeepsB},
		{"train-attempt-reported-twice-stays-a-new-failure", newShadowWorldD, func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b", "base-b"}})
			log := failedLog("base-b")
			again := log
			again.missing = true
			w.train[0].logs[shadowB] = []shadowTrainLog{log, again}
			w.train[0].runs = map[string]int{shadowB: 1}
		}, 1, trainKeepsB},
		{"train-timeout-in-a-second-configuration-stays-a-new-failure", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].extra = []string{
				`{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"arm"}}},"testResult":{"status":"TIMEOUT"}}`,
				`{"id":{"testSummary":{"label":"//b:b_test","configuration":{"id":"arm"}}},"testSummary":{"overallStatus":"TIMEOUT","totalRunCount":1}}`,
			}
		}, 1, trainKeepsB},
		{"part-summary-counts-more-runs-than-results", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.runs = map[string]int{shadowB: 2}
			w.parts["mbb-0001-1-p1"] = part
		}, 1, "staging " + g + ": the set omits //b:b_test, whose failure in part mbb-0001-1-p1 the bot does not compare with the base (its BEP holds 1 distinct attempt " +
			"of //b:b_test in configuration k8, but its summary counts 2 runs, so the bot's writer gives it no failure records)"},
		{"set-omits-a-target-whose-base-test-is-short-in-one-of-two-configurations", newShadowWorldB, func(w *shadowWorld) {
			baseExtra(w,
				`{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"arm"}}},"testResult":{"status":"FAILED"}}`,
				`{"id":{"testSummary":{"label":"//b:b_test","configuration":{"id":"arm"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":2}}`)
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-built-and-run-in-a-configuration-with-no-summary", newShadowWorldB, func(w *shadowWorld) {
			baseExtra(w,
				`{"id":{"targetCompleted":{"label":"//b:b_test","configuration":{"id":"arm"}}},"completed":{"success":true}}`,
				`{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"arm"}}},"testResult":{"status":"FAILED"}}`)
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-attempt-repeats", newShadowWorldB, func(w *shadowWorld) {
			baseExtra(w, `{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1,"configuration":{"id":"k8"}}},"testResult":{"status":"FAILED"}}`)
			trainFailsA(w)
		}, 1, omitsB},
		{"set-omits-a-target-whose-base-attempt-is-below-one", newShadowWorldB, func(w *shadowWorld) {
			baseExtra(w, `{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":0,"configuration":{"id":"k8"}}},"testResult":{"status":"FAILED"}}`)
			part := w.parts["mbm-0000-1-p1"]
			part.runs = map[string]int{shadowB: 2}
			w.parts["mbm-0000-1-p1"] = part
			trainFailsA(w)
		}, 1, omitsB},
		{"github-tester-group-with-a-merge-and-a-post", nil, func(w *shadowWorld) {
			githubTester(w)
			mergeCall(w)
			post := "merge-bot-merge-3"
			w.checks[sha("a1a1")] = []shadowCheckRun{{ID: 9, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:21:00Z"), ExternalID: &post}}
			w.checks[sha("a1a1")][0].App.ID = 42
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"largest-group-ends-not-ready", nil, func(w *shadowWorld) { w.staging(g).Verdict = "not_ready" }, 1,
			"staging " + g + " ended with verdict not_ready, which gives its group no pass or fail verdict"},
		{"planted-group-ends-cancelled-three-times", nil, func(w *shadowWorld) { w.staging(shadowPlantedStaging).Verdict = "cancelled_three_times" }, 1,
			"staging " + shadowPlantedStaging + " ended with verdict cancelled_three_times, which gives its group no pass or fail verdict"},
		{"both-groups-tested-by-github", nil, func(w *shadowWorld) {
			githubTester(w)
			w.resetPushes(p)
			s := w.staging(p)
			s.Tester = "github"
			s.Pushes = []buildPush{{N: 1, Ref: "checks/staged/" + p + "/1", Reason: "first", IntendedAt: s.StartedAt}}
		}, 1, "staging " + p + " was tested by github, not the build service"},
		{"train-summary-repeated-in-one-configuration-stays-a-new-failure", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].extra = []string{`{"id":{"testSummary":{"label":"//b:b_test","configuration":{"id":"k8"}}},"testSummary":{"overallStatus":"FAILED","totalRunCount":1}}`}
		}, 1, trainKeepsB},
		{"train-build-result-repeated-in-one-configuration-stays-a-new-failure", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].extra = []string{`{"id":{"targetCompleted":{"label":"//b:b_test","configuration":{"id":"k8"}}},"completed":{"success":true}}`}
		}, 1, trainKeepsB},
		{"second-run-leaves-a-failure-the-train-matches-at-the-base", newShadowWorldF4, func(*shadowWorld) {}, 1,
			"the failed tests left after the second run of staging " + g + " differ from the train's new failures: //b:b_test only after the second run"},
		{"train-record-at-another-commit-with-no-evidence", nil, func(w *shadowWorld) {
			w.train[0].commit = shadowOther
			w.train[0].noEvidence = true
		}, 1, "train run " + shadowTrainRun + " tested " + shadowOther + ", not the staging commit " + shadowGroupCommit},
		{"planted-staging-holds-a-member-twice", nil, func(w *shadowWorld) {
			s := w.staging(p)
			s.Members = append(s.Members, s.Members[0])
		}, 1, "staging " + p + " holds #103 2 times; a group holds each pull request once"},
		{"group-staging-at-another-commit", nil, func(w *shadowWorld) { w.extra = []string{"--group-staging", shadowLandStaging} }, 1,
			"staging " + shadowLandStaging + " (--group-staging) is at commit " + shadowBaseCommit + ", not at the --group commit " + shadowGroupCommit},
		{"reports-of-an-unlisted-staging-at-the-planted-commit", nil, func(w *shadowWorld) {
			w.plantedRetry()
			w.extra = []string{"--group-staging", g, "--planted-staging", p}
			stranger := w.reports[shadowPlantedCommit][0]
			stranger.Run = "01a2a77e-4900-7000-8000-000000000009/1"
			w.reports[shadowPlantedCommit] = append(w.reports[shadowPlantedCommit], stranger)
		}, 1, "target reports at the staging commit " + shadowPlantedCommit + " belong to run 01a2a77e-4900-7000-8000-000000000009/1, not the run " + p + "/1 that Dispatch accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			world := tc.world
			if world == nil {
				world = newShadowWorld
			}
			w := world(t)
			tc.edit(w)
			text := checkShadowWorld(t, w, fixtureCase{tc.name, tc.code, tc.fault}, several)
			if want := also[tc.name]; want != "" && !strings.Contains(text, want) {
				t.Errorf("output does not name %q:\n%s", want, text)
			}
		})
	}
}

func setShadowPart(w *shadowWorld, job string, edit func(*buildPartRead)) {
	part, ok := w.parts[job]
	if !ok {
		panic("no part " + job)
	}
	bep := *part.read.BEP
	bep.Options, bep.Tests = maps.Clone(bep.Options), maps.Clone(bep.Tests)
	part.read.BEP = &bep
	edit(&part.read)
	w.parts[job] = part
}

// Evidence that cannot be read reads UNKNOWN, naming what was not read.
func TestBuildShadowUnreadEvidenceIsUnknown(t *testing.T) {
	t.Parallel()
	setPart := setShadowPart
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		edit  func(*shadowWorld)
		fault string
	}{
		{"staging-commit-not-found-in-14-days", nil, func(w *shadowWorld) {
			w.staging(shadowGroupStaging).StartedAt = shadowTime("2026-12-12T10:00:00Z")
			w.groupOf(shadowGroupID).PassAt = shadowTime("2026-12-12T09:59:00Z")
		}, "UNKNOWN: Dispatch lists no staging at the --group commit " + shadowGroupCommit + " on any day from 2026-12-13 through 2026-12-26"},
		{"two-stagings-at-one-commit", nil, func(w *shadowWorld) {
			s := *w.staging(shadowLandStaging)
			s.ID, s.SHA, s.MainRuns = "01a2a77e-4300-7000-8000-00000000000f", shadowPlantedCommit, nil
			w.stagings = append(w.stagings, s)
		}, "UNKNOWN: Dispatch lists 2 stagings at the --planted commit " + shadowPlantedCommit + " (01a2a77e-4300-7000-8000-00000000000f, " + shadowPlantedStaging + "), not one; --planted-staging names one"},
		{"group-staging-not-listed", nil, func(w *shadowWorld) { w.extra = []string{"--group-staging", "01a2a77e-4900-7000-8000-000000000009"} },
			"UNKNOWN: Dispatch lists no staging 01a2a77e-4900-7000-8000-000000000009 (--group-staging) on any day from 2026-12-13 through 2026-12-26"},
		{"part-object-unread", nil, func(w *shadowWorld) { w.failOn = "mbb-0001-1-p1/bep.json" },
			"UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1's object bep.json at " + stubObjects + "rk-mbb-0001-1-p1/bep.json#"},
		{"failed-part-lists-no-failed-targets", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.targets = nil
			w.parts["mbb-0001-1-p1"] = part
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1 failed, and its failed-targets.json was not read, so the second run's target set is unread"},
		{"base-run-object-unread", newShadowWorldB, func(w *shadowWorld) { w.failOn = "mbm-0000-1-p1/bep.json" },
			"UNKNOWN: the run of main at " + shadowBaseCommit + " was not read: part mbm-0000-1-p1's object bep.json at " + stubObjects + "rk-mbm-0000-1-p1/bep.json#"},
		{"train-url-unread", nil, func(w *shadowWorld) { w.failOn = "run-1/run-record.json" },
			"UNKNOWN: train run " + shadowTrainRun + " was not read: exit status 1"},
		{"train-archive-unread", nil, func(w *shadowWorld) { w.failOn = "run-1/artifacts.tar.gz" },
			"UNKNOWN: train run " + shadowTrainRun + " was not read: its archive " + shadowTrainArchive + " was not read: exit status 1"},
		{"train-failed-test-without-a-log", nil, func(w *shadowWorld) {
			w.trainRun(map[string]string{shadowA: "FAILED"}, nil)
		}, "UNKNOWN: train part " + shadowTrainRun + " has no test.log of failed test //a:a_test"},
		{"train-failed-shard-log-missing-from-the-archive", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1, missing: true}}
		}, "UNKNOWN: train run " + shadowTrainRun + " was not read: its archive " + shadowTrainArchive +
			" lacks ordinary/testlogs/b/b_test/shard_1_of_2/test.log, the test.log of the FAILED result run 1 shard 1 attempt 1 of //b:b_test"},
		{"first-run-part-exits-0-with-a-flaky-test", nil, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowB: "FLAKY"}, nil)
			s := w.staging(shadowGroupStaging)
			s.Pushes[0].Build.Result.Outcome = "passed"
			s.Pushes[0].Build.Jobs[1].GroupExit = "0"
			part := w.parts["mbb-0001-1-p1"]
			part.read.Exit, part.targets = new(0), nil
			w.parts["mbb-0001-1-p1"] = part
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1 exited 0, but its BEP gives //b:b_test status FLAKY, so the run has no result"},
		{"base-run-part-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			land := w.staging(shadowLandStaging)
			land.MainRuns[0].Build.Jobs = land.MainRuns[0].Build.Jobs[:1]
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1 tested " + shadowOther + ", so the base's failure records are unknown"},
		// The names of 800 long tests beside //a:a_test do not fit in the bot's command, so a whole
		// second run is the bot's; it names no first run.
		{"full-second-run-with-no-first-run", func(t *testing.T) *shadowWorld { return newShadowWorldLong(t, 800) }, func(w *shadowWorld) {
			w.push(shadowGroupStaging, 2, "second_run", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, "UNKNOWN: staging " + shadowGroupStaging + ": push 2 is a second run, but names no first run (named_of)"},
		// The names of 520 long tests beside //a:a_test take about 97 KiB of the bot's command: with
		// its scripts and settings, which the check does not read, they may or may not fit.
		{"full-second-run-whose-names-may-fit", func(t *testing.T) *shadowWorld { return newShadowWorldLong(t, 520) }, func(w *shadowWorld) {
			w.push(shadowGroupStaging, 2, "second_run", nil, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, "UNKNOWN: staging " + shadowGroupStaging + ": the second run, push 2, repeats the whole run: with the names of its set of 521 tests, " +
			"the lines of the command that the check knows take "},
		{"staging-has-not-ended", nil, func(w *shadowWorld) {
			s := w.staging(shadowGroupStaging)
			s.EndedAt, s.Verdict = nil, ""
		}, "UNKNOWN: staging " + shadowGroupStaging + " has not ended; the bot's verdict is not recorded"},
		{"base-commit-date-unread", nil, func(w *shadowWorld) { delete(w.baseDates, shadowBaseCommit) },
			"UNKNOWN: the runs of main at the base " + shadowBaseCommit + " were not read: "},
		{"train-part-interrupted", nil, func(w *shadowWorld) { w.train[0].exit = new(8) },
			"UNKNOWN: train part " + shadowTrainRun + " ended with exit 8 and no result"},
		{"train-part-exits-0-with-a-failed-test", nil, func(w *shadowWorld) {
			w.train[0].bep.Tests[shadowA] = bepTest{Status: "FAILED", Ran: true}
			w.train[0].exit = new(0)
		}, "UNKNOWN: train part " + shadowTrainRun + " exited 0, but its BEP gives //a:a_test status FAILED"},
		{"train-part-exits-3-with-no-failed-test", nil, func(w *shadowWorld) { w.train[0].exit = new(3) },
			"UNKNOWN: train part " + shadowTrainRun + " exited 3, but its BEP gives no failed target"},
		{"comments-unread", nil, func(w *shadowWorld) {
			w.answer = func(rw http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/api/v2/issues/INFRA-7964/comments" {
					return false
				}
				http.Error(rw, "unavailable", http.StatusServiceUnavailable)
				return true
			}
		}, "UNKNOWN: the comments of INFRA-7964 were not read: "},
		{"group-size-unread", nil, func(w *shadowWorld) { delete(w.groupSizes, shadowGroupID) },
			"UNKNOWN: group " + shadowGroupID + " of staging " + shadowGroupStaging + " records no size"},
		{"group-mode-unread", nil, func(w *shadowWorld) { w.groupOf(shadowGroupID).Mode = "" },
			"UNKNOWN: group " + shadowGroupID + " of staging " + shadowGroupStaging + " records no mode"},
		{"group-not-listed", nil, func(w *shadowWorld) { w.groupOf(shadowGroupID).PassAt = shadowTime("2026-12-22T10:00:00Z") },
			"UNKNOWN: Dispatch's groups of 2026-12-23 and 2026-12-24 hold no group " + shadowGroupID + " of staging " + shadowGroupStaging},
		{"second-run-with-no-result", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
		}, "UNKNOWN: staging " + shadowGroupStaging + ": no push of the second run has an accepted result, so its tests are unread"},
		{"staging-day-unread", nil, func(w *shadowWorld) {
			failRead(w, func(r *http.Request) bool {
				q := r.URL.Query()
				return r.URL.Path == "/api/v2/merge-bot/staging" && q.Get("day") == "2026-12-19" && !q.Has("by")
			})
		}, "UNKNOWN: Dispatch's stagings of 2026-12-19 were not read: "},
		{"query-lists-fewer-targets-than-its-run", nil, func(w *shadowWorld) {
			w.queries[shadowGroupCommit] = shadowQuery[:3]
			w.queryCounts[shadowGroupCommit] = 4
		}, "UNKNOWN: the list of //... at " + shadowGroupCommit + " holds 3 targets, but bazel query listed 4: the list is partial"},
		{"second-run-built-test-with-no-result-beside-a-partial-query", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) {
				r.BEP.Tests = map[string]bepTest{}
				r.TestXML = map[string][]testCase{}
			})
			w.queries[shadowGroupCommit] = shadowQuery[:3]
			w.queryCounts[shadowGroupCommit] = 4
		}, "UNKNOWN: the list of //... at " + shadowGroupCommit + " holds 3 targets, but bazel query listed 4: the list is partial"},
		{"query-with-no-test-target", nil, func(w *shadowWorld) {
			w.queries[shadowGroupCommit] = []queryTarget{}
			w.train = w.train[:1]
			w.train[0].labels, w.train[0].logs = []string{}, map[string][]shadowTrainLog{}
			w.train[0].bep = &bepRead{Complete: true, Command: "test", Commit: shadowGroupCommit, Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}
		}, "UNKNOWN: the list of //... at " + shadowGroupCommit + " holds no test target"},
		{"first-run-bep-not-read-whole", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p2", func(r *buildPartRead) {
				r.BEP.Complete = false
				r.BEP.Built = []string{}
				delete(r.BEP.Tests, shadowC)
				r.TestXML = map[string][]testCase{}
			})
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p2's BEP was not read whole"},
		{"base-run-bep-not-read-whole", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) { r.BEP.Complete = false })
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1's BEP was not read whole, so the base's failure records are unknown"},
		{"train-run-record-and-bep-exits-differ", nil, func(w *shadowWorld) {
			w.train[0].exit, w.train[0].bepExit = new(0), new(1)
		}, "UNKNOWN: train part " + shadowTrainRun + ": its run record gives exit 0, but its BEP ends with exit 1, so it has no result"},
		{"part-group-exit-and-bep-exit-differ", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0002-1-p2"]
			part.bepExit = new(0)
			w.parts["mbb-0002-1-p2"] = part
		}, "UNKNOWN: run " + shadowPlantedStaging + "/1: part mbb-0002-1-p2's group.exit gives 3, but its BEP ends with exit 0, so the run has no result"},
		{"base-run-with-no-result-time", newShadowWorldB, func(w *shadowWorld) { w.staging(shadowLandStaging).MainRuns[0].Build.Result.RecordedAt = nil },
			"UNKNOWN: main's run at base " + shadowBaseCommit + " has no time of its accepted result, so the base's failure records are unknown"},
		{"first-run-unread-with-no-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.firstRunB(1)
			w.failOn = "rk-mbb-0001-1-p1/bep.json"
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1's object bep.json at " + stubObjects + "rk-mbb-0001-1-p1/bep.json#"},
		{"train-run-record-names-no-commit", nil, func(w *shadowWorld) { w.train[0].commit = "" },
			"UNKNOWN: train part " + shadowTrainRun + " names no commit"},
		{"train-bep-names-no-commit", nil, func(w *shadowWorld) { w.train[0].bep.Commit = "" },
			"UNKNOWN: train part " + shadowTrainRun + ": its BEP names no commit"},
		{"train-parts-not-covering-a-test", nil, func(w *shadowWorld) { w.train = w.train[:1] },
			"UNKNOWN: the train's full run: no read part tested //c:c_test, a test of //...; a --train-run may be missing"},
		{"base-commit-dated-after-the-read", nil, func(w *shadowWorld) { w.baseDates[shadowBaseCommit] = shadowTime("2026-12-27T00:00:00Z") },
			"UNKNOWN: the runs of main at the base " + shadowBaseCommit + " were not read: GitHub dates the base commit at 2026-12-27T00:00:00Z, after the read at 2026-12-26T12:00:00Z"},
		{"named-push-with-no-first-run", newShadowWorldB, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[1].NamedOf = nil },
			"UNKNOWN: staging " + shadowGroupStaging + ": push 2 is a second run, but names no first run (named_of)"},
		{"push-reason-outside-the-producer-values", nil, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[0].Reason = "bogus" },
			"UNKNOWN: Dispatch's stagings of 2026-12-24 were not read: Dispatch staging for 2026-12-24: stagings[0].pushes[0].reason is not one of first, outside_cancel, runs_again, retry, second_run"},
		{"push-outcome-outside-the-producer-values", nil, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[0].Build.Result.Outcome = "bogus" },
			"UNKNOWN: Dispatch's stagings of 2026-12-24 were not read: Dispatch staging for 2026-12-24: stagings[0].pushes[0].build.result.outcome is not one of passed, failed, none"},
		{"job-role-outside-the-producer-values", nil, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[0].Build.Jobs[0].Role = "bogus" },
			"UNKNOWN: Dispatch's stagings of 2026-12-24 were not read: Dispatch staging for 2026-12-24: stagings[0].pushes[0].build.jobs[0].role is not one of plan, part"},
		{"job-end-outside-the-producer-values", nil, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[0].Build.Jobs[0].End = "bogus" },
			"UNKNOWN: Dispatch's stagings of 2026-12-24 were not read: Dispatch staging for 2026-12-24: stagings[0].pushes[0].build.jobs[0].end is not one of running, complete, lost"},
		{"staging-base-not-a-full-commit", nil, func(w *shadowWorld) { w.staging(shadowGroupStaging).BaseSHA = "b0b0" },
			"UNKNOWN: staging " + shadowGroupStaging + " names base \"b0b0\", not a full commit"},
		// A bep.json of 0 bytes is whole evidence of nothing only for a part that the bot gave no
		// target and that exited 4: one that names a target, a part.json with no share (as an
		// older bot's), or another exit leaves the part's BEP unread.
		{"a-part-with-a-share-and-an-empty-bep", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0002-2-p1"]
			part.share = []string{shadowA}
			w.parts["mbb-0002-2-p1"] = part
		}, "UNKNOWN: run " + shadowPlantedStaging + "/2: part mbb-0002-2-p1's BEP was not read whole"},
		{"a-part-json-with-no-share-and-an-empty-bep", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0002-2-p1"]
			part.share = nil
			w.parts["mbb-0002-2-p1"] = part
		}, "UNKNOWN: run " + shadowPlantedStaging + "/2: part mbb-0002-2-p1's BEP was not read whole"},
		{"an-empty-part-that-exits-0", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0002-2-p1"]
			part.read.Exit = new(0)
			w.parts["mbb-0002-2-p1"] = part
			w.staging(shadowPlantedStaging).Pushes[1].Build.Jobs[1].GroupExit = "0"
		}, "UNKNOWN: run " + shadowPlantedStaging + "/2: part mbb-0002-2-p1's BEP was not read whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			world := tc.world
			if world == nil {
				world = newShadowWorld
			}
			w := world(t)
			tc.edit(w)
			checkShadowWorld(t, w, fixtureCase{tc.name, 3, tc.fault}, nil)
		})
	}
}

func failRead(w *shadowWorld, match func(r *http.Request) bool) {
	w.answer = func(rw http.ResponseWriter, r *http.Request) bool {
		if !match(r) {
			return false
		}
		http.Error(rw, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
		return true
	}
}

// Each case edits a live recording and replays it: evidence that the record lacks or that
// contradicts itself reads UNKNOWN, and a value that names the wrong push FAILs.
func TestBuildShadowReplayEditsAreJudged(t *testing.T) {
	t.Parallel()
	g := shadowGroupStaging
	push := func(t *testing.T, r map[string]any, staging string, n int) map[string]any {
		for _, v := range r["pushes"].([]any) {
			if m := v.(map[string]any); m["staging"] == staging && m["push"] == float64(n) {
				return m
			}
		}
		t.Fatalf("the record holds no push %d of staging %s", n, staging)
		return nil
	}
	stagingAt := func(t *testing.T, r map[string]any, id string) int {
		for i, v := range r["stagings"].([]any) {
			if v.(map[string]any)["id"] == id {
				return i
			}
		}
		t.Fatalf("the record holds no staging %s", id)
		return -1
	}
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		edit  func(*testing.T, map[string]any)
		code  int
		one   bool
		want  string
	}{
		{"a first-run part's BEP with no exit", newShadowWorld, func(t *testing.T, r map[string]any) {
			delete(stackValue(push(t, r, g, 1), "evidence", "parts", 0, "bep").(map[string]any), "exit")
		}, 3, false, "UNKNOWN: run " + g + "/1: part mbb-0001-1-p1's BEP records no exit, so the run has no result"},
		{"a train part's BEP with no exit", newShadowWorld, func(t *testing.T, r map[string]any) {
			delete(stackValue(r, "train", 0, "bep").(map[string]any), "exit")
		}, 3, true, "UNKNOWN: train part " + shadowTrainRun + ": its BEP records no exit, so it has no result"},
		{"a base part's BEP with no exit", newShadowWorldB, func(t *testing.T, r map[string]any) {
			delete(stackValue(r, "base_runs", 0, "parts", 0, "bep").(map[string]any), "exit")
		}, 3, true, "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1's BEP records no exit, so the base's failure records are unknown"},
		{"a base part with no group exit", newShadowWorldB, func(t *testing.T, r map[string]any) {
			stackSet(r, nil, "base_runs", 0, "parts", 0, "exit")
		}, 3, true, "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1's Bazel exit was not read, so the base's failure records are unknown"},
		{"a train test with no attempts", newShadowWorldF4, func(t *testing.T, r map[string]any) {
			delete(stackValue(r, "train", 0, "bep", "tests", shadowB).(map[string]any), "attempts")
		}, 3, true, "UNKNOWN: train part " + shadowTrainRun + ": its recorded BEP holds no attempts of //b:b_test, so the check cannot tell whether //b:b_test has failure records"},
		{"a second push with no query and no reports", newShadowWorld, func(t *testing.T, r map[string]any) {
			second := push(t, r, shadowPlantedStaging, 2)
			delete(second, "query")
			delete(second, "batches")
		}, 3, true, "UNKNOWN: the list of //... at " + shadowPlantedCommit + " holds 0 targets, but bazel query listed 4: the list is partial"},
		{"a base commit dated after the read with no days", newShadowWorld, func(t *testing.T, r map[string]any) {
			stackSet(r, "2026-12-27T00:00:00Z", "base_commits", 0, "committed_at")
			stackSet(r, []any{}, "base_commits", 0, "days")
		}, 3, true, "UNKNOWN: the runs of main at the base " + shadowBaseCommit + " were not read: the record dates the base commit at 2026-12-27T00:00:00Z, after the read at 2026-12-26T12:00:00Z"},
		{"a second run whose named_of is 0", newShadowWorldB, func(t *testing.T, r map[string]any) {
			stackSet(r, 0, "stagings", stagingAt(t, r, g), "pushes", 1, "named_of")
		}, 1, false, "staging " + g + ": the second run names push 0 as its first run, not push 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, record, _ := tc.world(t).live(t)
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			tc.edit(t, r)
			code, text := replayShadowRecord(t, r)
			fc := fixtureCase{tc.name, tc.code, tc.want}
			checkResult(t, fc, code, text)
			if tc.one {
				checkVerdictLines(t, fc, text, nil)
			}
		})
	}
}

// With no base the bot used, the train's new failures are unknown. The set rule still judges the
// bot's set, which omits nothing, and the summary keeps each label's row.
func TestBuildShadowTrainNeedsTheBotsBase(t *testing.T) {
	t.Parallel()
	g := shadowGroupStaging
	noRun := "UNKNOWN: Dispatch lists no accepted run of main at base " + shadowBaseCommit + " that ended before the bot decided on staging " + g
	for _, tc := range []struct {
		name string
		edit func(*shadowWorld)
		want string
	}{
		{"no-run-of-main-at-the-base", func(w *shadowWorld) { w.resetMainRuns() }, noRun + ", so the train's new failures are unknown"},
		{"a-run-of-main-that-ended-after-the-decision", func(w *shadowWorld) {
			w.staging(shadowLandStaging).MainRuns[0].Build.Result.RecordedAt = new(shadowTime("2026-12-24T10:05:00Z"))
		}, noRun + " at 2026-12-24T10:02:00Z: its accepted run with Job mbm-0000-1-p1 ended at 2026-12-24T10:05:00Z, so the train's new failures are unknown"},
		{"two-runs-of-main-before-the-decision", func(w *shadowWorld) {
			w.mainRun(2, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
		}, "UNKNOWN: Dispatch lists 2 accepted runs of main at base " + shadowBaseCommit + " that ended before the bot decided on staging " + g +
			", and the bot uses none, so the train's new failures are unknown"},
		{"a-failed-run-of-main-whose-records-the-bot-cannot-use", func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
			part := w.parts["mbm-0000-1-p1"]
			part.read.TestXML = maps.Clone(part.read.TestXML)
			delete(part.read.TestXML, shadowB)
			w.parts["mbm-0000-1-p1"] = part
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + " failed, but the bot could not use its failure records for staging " + g +
			", so the train's new failures are unknown: part mbm-0000-1-p1 holds no whole test.xml output of //b:b_test"},
		{"a-failed-run-of-main-with-no-jobs", func(w *shadowWorld) {
			run := &w.staging(shadowLandStaging).MainRuns[0]
			for _, job := range run.Build.Jobs {
				delete(w.parts, job.Name)
			}
			run.Build.Jobs = []buildJob{}
			run.Build.Result.Outcome = "failed"
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + " failed, but the bot could not use its failure records for staging " + g +
			", so the train's new failures are unknown: it lists no part Job"},
		// The bot does not use a failed-targets.json that leaves out a target that failed in its
		// part, a test or a target whose build failed (checkPartFailedTargets).
		{"a-failed-run-of-main-whose-file-leaves-out-a-failed-test", func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"base-a"}, shadowB: {"base-b"}})
			w.withFile("mbm-0000-1-p1", leaveOut(shadowA))
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + " failed, but the bot could not use its failure records for staging " + g +
			", so the train's new failures are unknown: part mbm-0000-1-p1 has a failed-targets.json that leaves out //a:a_test, which failed in the part"},
		{"a-failed-run-of-main-whose-file-leaves-out-a-target-that-failed-to-build", func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
			setShadowPart(w, "mbm-0000-1-p1", func(r *buildPartRead) {
				r.BEP.Built = slices.DeleteFunc(slices.Clone(r.BEP.Built), func(label string) bool { return label == "//a:lib" })
			})
			part := w.parts["mbm-0000-1-p1"]
			part.extra = []string{buildFailedEvent("//a:lib")}
			w.parts["mbm-0000-1-p1"] = part
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + " failed, but the bot could not use its failure records for staging " + g +
			", so the train's new failures are unknown: part mbm-0000-1-p1 has a failed-targets.json that leaves out //a:lib, which failed in the part"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newShadowWorldC(t)
			tc.edit(w)
			text := checkShadowWorld(t, w, fixtureCase{tc.name, 3, tc.want}, nil)
			for _, line := range []string{
				"staging " + g + ": the second run runs exactly its target set //a:a_test, //b:b_test",
				"//b:b_test: first run failed, second run failed, train failed, base match no",
			} {
				if !strings.Contains(text, line) {
					t.Errorf("output does not name %q:\n%s", line, text)
				}
			}
			if strings.Contains(text, "the train's full run gives") {
				t.Errorf("output counts the train's new failures with no base the bot used:\n%s", text)
			}
		})
	}
}
