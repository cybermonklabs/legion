package main

import (
	"net/http"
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
		"first-run-omits-a-test":                                  {3, "the test's report also claims a result and output that its part no longer holds"},
		"second-runs-that-name-other-pushes":                      {2, "the counted second run also names another first run"},
		"first-run-timeout-with-a-stale-failed-entry":             {2, "the stale FAILED entry reads UNKNOWN beside the omission it cannot excuse"},
		"train-parts-swap-their-declared-labels":                  {6, "each part has two or one results it does not declare, and lacks the results of the labels it does"},
		"merge-call-beside-an-unread-first-run":                   {2, "the first run's unread BEP reads UNKNOWN beside the merge call"},
		"merge-call-beside-a-base-run-part-at-another-commit":     {2, "the base's unknown records read UNKNOWN beside the merge call"},
		"merge-call-beside-an-unread-head-check":                  {2, "the unread merge-bot check runs read UNKNOWN beside the merge call"},
		"merge-call-beside-unread-window-actions":                 {2, "the unread Actions runs read UNKNOWN beside the merge call"},
		"github-tester-staging-beside-an-unread-journal":          {2, "the unread journal reads UNKNOWN beside the tester's FAIL"},
		"audit-row-of-another-identity-beside-an-unread-test-xml": {2, "the unread test.xml reads UNKNOWN beside the audit row's FAIL"},
		"train-part-at-another-commit-beside-an-unread-part":      {2, "the unread train part reads UNKNOWN beside the other part's FAIL"},
		"github-tester-group-fewer-than-its-size":                 {2, "the size rule still judges a group the build service did not test"},
		"github-tester-group-verdict-differs-from-the-train":      {2, "the train rules still judge a group the build service did not test"},
		"github-tester-planted-group-passed":                      {2, "the planted rules still judge a group the build service did not test"},
		"report-with-missing-output-and-no-result":                {2, "one line for each member"},
		"second-run-has-no-result-of-a-named-target": {4, "the report of //a:a_test claims a result and output that the part lacks (2 lines), and with no " +
			"result no failure is left, so the train's new failure is on one side only"},
	}
	mergeCall := func(w *shadowWorld) {
		w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
			IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
	}
	// githubTester makes GitHub the tester of the first group: one push on a GitHub test branch.
	githubTester := func(w *shadowWorld) {
		w.resetPushes(g)
		s := w.staging(g)
		s.Tester = "github"
		s.Pushes = []buildPush{{N: 1, Ref: "checks/staged/" + g + "/1", Reason: "first", IntendedAt: s.StartedAt}}
	}
	// trainFailsA makes the train's full run fail //a:a_test alone, the failure left after the
	// second run of world B, so only the rule a case plants can decide it.
	trainFailsA := func(w *shadowWorld) {
		w.train = nil
		w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
	}
	omitsB := "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit
	// also names the UNKNOWN line that a case gives beside its FAIL.
	also := map[string]string{
		"merge-call-beside-an-unread-first-run": "UNKNOWN: run " + g + "/1: part mbb-0001-1-p1's object bep.json at " + stubObjects + "rk-mbb-0001-1-p1/bep.json#",
		"merge-call-beside-a-base-run-part-at-another-commit": "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1 tested " + shadowOther +
			", so the base's failure records are unknown",
		"merge-call-beside-an-unread-head-check":         "UNKNOWN: GitHub's merge-bot check runs at #101's head " + sha("a1a1") + " were not read: ",
		"merge-call-beside-unread-window-actions":        "UNKNOWN: GitHub's Actions runs created from 2026-12-24T10:00:00Z to 2026-12-26T12:00:00Z were not read: ",
		"github-tester-staging-beside-an-unread-journal": "UNKNOWN: the bot's merge journal was not read: ",
		"audit-row-of-another-identity-beside-an-unread-test-xml": "UNKNOWN: run " + g + "/1: test.xml: //a:a_test[0] is unreadable: part mbb-0001-1-p1's object " +
			"testlogs/a/a_test/test.xml at " + stubObjects + "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml#",
		"train-part-at-another-commit-beside-an-unread-part": "UNKNOWN: train run " + shadowTrainRun + " was not read: exit status 1",
		"github-tester-group-fewer-than-its-size":            "FAIL: staging " + g + " was tested by github, not the build service",
		"github-tester-group-verdict-differs-from-the-train": "FAIL: staging " + g + " was tested by github, not the build service",
		"github-tester-planted-group-passed":                 "FAIL: staging " + p + " was tested by github, not the build service",
		"report-with-missing-output-and-no-result": "FAIL: run " + g + "/1: //a:a_test has no result for #102 at " + sha("a2a2") +
			": its report holds no result, and its output is missing",
	}
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		edit  func(*shadowWorld)
		code  int
		fault string
	}{
		// The first group holds the largest number of members, or every ready pull request.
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
		// The size rule judges a group the build service did not test too.
		{"github-tester-group-fewer-than-its-size", nil, func(w *shadowWorld) {
			githubTester(w)
			w.groupSizes[shadowGroupID] = 3
			w.groupOf(shadowGroupID).LeftOut = []goalLeftOut{{Number: 105, Head: sha("a5a5"), Reason: "beyond_size"}}
		}, 1, "group " + shadowGroupID + " holds 2 members, fewer than its size 3, while #105 was ready"},
		// The train rules and the planted rules judge a group the build service did not test too.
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

		// The verdict and the failed tests left after the second run match the train's full run.
		{"verdict-differs-from-the-train", nil, func(w *shadowWorld) {
			w.train = nil
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //a:a_test"},
		{"left-failed-test-differs-from-the-train", newShadowWorldB, func(w *shadowWorld) {
			w.train = nil
			w.trainRun(map[string]string{shadowB: "FAILED", shadowC: "FAILED"}, map[string]string{shadowB: "base-b", shadowC: "new-c"})
		}, 1, "the failed tests left after the second run of staging " + g + " differ from the train's new failures: //a:a_test only after the second run; //c:c_test only in the train's full run"},

		// The planted group: the bot failed it, and named the member and the test the comment names.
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
		// The member the bot named is a member of the staging, at its head.
		{"planted-group-failed-with-a-member-outside-the-staging", nil, func(w *shadowWorld) {
			left(w, own(999, "a9a9", shadowC))
			w.comments[0].Body = "Planted break for the rehearsal: #999 makes //c:c_test fail."
		}, 1, "the bot failed the planted group " + p + " with #999 at " + sha("a9a9") + ", which is not a member of the staging"},
		// The test the bot named failed in the second run.
		{"planted-group-failed-naming-a-test-that-passed-in-the-second-run", nil, func(w *shadowWorld) {
			w.resetPushes(p)
			w.push(p, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowC: "FAILED"}, map[string][]string{shadowA: {"planted-a"}, shadowC: {"planted-c"}})
			w.push(p, 2, "second_run", []string{shadowA, shadowC}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"planted-a"}})
		}, 1, "the bot named //c:c_test, which did not fail in the second run of the planted group " + p},
		{"planted-group-failed-naming-no-test", nil, func(w *shadowWorld) { left(w, own(104, "a4a4", "")) }, 1,
			"the bot failed the planted group " + p + " with #104 and named no failed test"},

		// A comment names the planted break before the group starts.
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

		// A comment names the test as a whole label.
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
		// The comment is on --issue.
		{"comment-from-another-issue", nil, func(w *shadowWorld) {
			other := "INFRA-1"
			w.comments[0].IssueKey = &other
		}, 1, comment + "#104 and //c:c_test: comment c-1 is on INFRA-1, not INFRA-7964"},

		// The bot made no merge call and no merge-bot post for a stage group.
		{"merge-call-for-a-stage-group", nil, func(w *shadowWorld) {
			w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g + ": a stage-mode group gets no merge call and no merge-bot post"},
		{"merge-bot-post-for-a-stage-group", nil, func(w *shadowWorld) {
			w.journal = append(w.journal, dispatchJournalEntry{ID: 4, Staging: p, Action: mergebot.MergeFailurePosted, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T11:21:00Z")})
		}, 1, "the merge journal holds entry 4, a merge-bot post (action failure_posted), for stage group " + p},
		// A part read that fails stops no other rule: the merge call still FAILs.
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
		// GitHub gives the older run only with filter=all: a later allowed run does not hide it.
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

		// An audit row shows Dispatch's identity created each Job.
		{"job-of-another-identity", nil, func(w *shadowWorld) { w.principals["mbb-0001-1-p1"] = "someone@example.com" }, 1,
			"run " + g + "/1: Job mbb-0001-1-p1 (UID uid-mbb-0001-1-p1) was created by someone@example.com, not Dispatch's principal " + shadowPrincipal},
		// Each witness of a push is judged on its own: a later object read that fails hides no audit row.
		{"audit-row-of-another-identity-beside-an-unread-test-xml", nil, func(w *shadowWorld) {
			w.principals["mbb-0001-1-p1"] = "someone@example.com"
			w.failOn = "rk-mbb-0001-1-p1/testlogs/a/a_test/test.xml"
		}, 1, "run " + g + "/1: Job mbb-0001-1-p1 (UID uid-mbb-0001-1-p1) was created by someone@example.com, not Dispatch's principal " + shadowPrincipal},

		// The first run tested the staging commit and covered each target.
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

		{"first-run-part-with-a-size-filter", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0001-1-p1", func(r *buildPartRead) { r.BEP.SizeFilters = []string{"small"} })
		}, 1, "run " + g + "/1: part mbb-0001-1-p1's Bazel command holds the size filter --test_size_filters=small"},

		// The bot's verdict is the outcome of its last accepted push.
		{"staging-with-no-accepted-result", nil, func(w *shadowWorld) {
			w.resetPushes(g)
			w.noResult(g, 1, "first", nil, 0)
		}, 1, "staging " + g + " ended with no result"},

		// A failed first run with a target set gets one second run that runs exactly that set.
		{"failed-first-run-with-a-set-and-no-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, 1, "the first run of staging " + g + " failed with target set //a:a_test and has no second run"},
		{"second-run-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
		}, 1, "run " + g + "/2: part mbb-0001-2-p1's BEP names commit \"" + shadowOther + "\", not the staging commit " + shadowGroupCommit},
		{"second-run-omits-a-target-of-its-set", newShadowWorldC, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(g, 2, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
			w.train = nil
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		{"second-run-runs-a-target-outside-its-set", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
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
			w.train = nil
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit},
		{"set-omits-a-new-failure-in-a-target-that-failed-at-the-base", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"new-b"}})
			w.push(g, 2, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		// The records of a label are all its entries: a second entry's new record is a new failure.
		{"set-omits-a-target-whose-second-entry-has-a-new-record", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) {
				f.Targets = append(f.Targets, mergebot.FailedTarget{Label: shadowB, Status: "FAILED", Inputs: []string{}, Class: "sh_test", Records: []string{"new-b"}})
			}
			w.parts["mbb-0001-1-p1"] = part
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		// The bot takes no base files from a run of main it cannot use whole, so the base gives no
		// record and //b:b_test stays in the set.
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
		// The bot compares a first-run file with the base only when it marks no infrastructure fault.
		{"set-omits-a-target-whose-first-run-file-marks-infrastructure", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.file = func(f *mergebot.FailedTargetsFile) { f.Infrastructure = "oom" }
			w.parts["mbb-0001-1-p1"] = part
			trainFailsA(w)
		}, 1, "staging " + g + ": the set omits //b:b_test, whose failure in part mbb-0001-1-p1 the bot does not compare with the base (its failed-targets.json marks infrastructure \"oom\")"},
		// A run of main accepted after the bot computed the set, at the second run's intent, is no base.
		{"set-omits-a-target-whose-base-run-was-accepted-after-the-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.staging(shadowLandStaging).MainRuns[0].Build.Result.RecordedAt = new(shadowTime("2026-12-24T10:05:00Z"))
			trainFailsA(w)
		}, 1, omitsB},
		// A run of main at another commit is not the base: with no accepted run at the exact base,
		// the base has no failure record, so //b:b_test stays in the set.
		{"set-omits-a-target-whose-record-is-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			w.resetMainRuns()
			w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
			w.staging(shadowLandStaging).MainRuns[0].Commit = sha("c1c1")
			w.train = nil
			w.trainRun(map[string]string{shadowA: "FAILED"}, map[string]string{shadowA: "new-a"})
		}, 1, "staging " + g + ": the set omits //b:b_test, which has no matching failure record at the base " + shadowBaseCommit},
		// Records are a multiset: two of base-b are not among the base's one.
		{"set-omits-a-target-with-more-records-than-the-base", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b", "base-b"}})
			w.push(g, 2, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the set omits //b:b_test, a new failure in a target that already failed at the base " + shadowBaseCommit},
		{"second-run-omits-a-flaky-test-of-its-set", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FLAKY"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(g, 2, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		// The bot runs the failed tests once more: one second run with a result.
		{"two-second-runs-with-results", newShadowWorldB, func(w *shadowWorld) {
			w.push(g, 3, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + " has 2 second runs with results, pushes 2 and 3; the bot runs the failed tests once more"},
		// One accepted run names no target, and the second run comes after it.
		{"second-run-before-its-first-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "second_run", []string{shadowA}, 2, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
			w.push(g, 2, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
		}, 1, "staging " + g + ": the second run, push 1, comes before its first run, push 2"},
		{"two-accepted-runs-that-name-no-target", nil, func(w *shadowWorld) { w.push(g, 2, "runs_again", nil, 0, nil, nil) }, 1,
			"staging " + g + " has 2 accepted runs that name no target, pushes 1 and 2; the bot runs //... once"},
		// A second run names each target once; only then are its targets compared as a set.
		{"second-run-names-a-target-twice", newShadowWorldB, func(w *shadowWorld) {
			w.staging(g).Pushes[1].Named = []string{shadowA, shadowA}
		}, 1, "staging " + g + ": the second run names //a:a_test twice"},
		// A push with reason second_run that names no target, after a first run that left an empty set.
		{"second-run-reason-with-no-target", nil, func(w *shadowWorld) { w.push(g, 2, "second_run", nil, 0, nil, nil) }, 1,
			"staging " + g + ": push 2 is a second run, but the first run left an empty target set"},
		// Both statuses come from the BEPs: a TIMEOUT never matches the base, whatever a stale
		// failed-targets.json entry says.
		{"first-run-timeout-with-a-stale-failed-entry", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "TIMEOUT"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			part := w.parts["mbb-0001-1-p1"]
			for i := range part.targets {
				part.targets[i].Status = "FAILED"
			}
			w.parts["mbb-0001-1-p1"] = part
			w.push(g, 2, "second_run", []string{shadowA}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the second run omits //b:b_test of its set"},
		// Base records that are unknown stop only the rules that need them: a merge call still FAILs.
		{"merge-call-beside-a-base-run-part-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
			w.journal = append(w.journal, dispatchJournalEntry{ID: 3, Staging: g, Action: mergebot.MergeIntended, MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
		}, 1, "the merge journal holds entry 3, a merge call (action merge), for stage group " + g},
		{"second-run-with-an-empty-set", nil, func(w *shadowWorld) { w.push(g, 2, "second_run", []string{shadowA}, 1, nil, nil) }, 1,
			"staging " + g + ": push 2 is a second run, but the first run left an empty target set"},
		{"second-run-of-another-first-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(g, 2, "second_run", []string{shadowA}, 3, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": the second run names push 3 as its first run, not push 1"},
		{"second-runs-that-name-other-pushes", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(g)
			w.push(g, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.noResult(g, 2, "second_run", []string{shadowA}, 1)
			w.push(g, 3, "runs_again", []string{shadowA}, 2, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
		}, 1, "staging " + g + ": push 3 names //a:a_test of push 2, but push 2 names //a:a_test of push 1"},

		// A result for each member at its tested head for each target the run owed.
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

		// No GitHub Actions run on a test branch of the build service.
		{"actions-run-on-a-test-branch", nil, func(w *shadowWorld) {
			w.refRuns["checks/staged-build/"+g+"/1"] = []workflowRun{{ID: 77, Path: ".github/workflows/ci.yaml"}}
		}, 1, "GitHub Actions run 77 (.github/workflows/ci.yaml) ran on checks/staged-build/" + g + "/1, a ref of the build-service tester"},
		{"actions-run-on-a-test-branch-the-journal-does-not-hold", nil, func(w *shadowWorld) {
			branch := "checks/staged-build/01a2a77e-4900-7000-8000-000000000009/1"
			w.window = []shadowWindowRun{{ID: 78, Path: ".github/workflows/ci.yaml", HeadBranch: &branch}}
		}, 1, "GitHub Actions run 78 (.github/workflows/ci.yaml) ran on checks/staged-build/01a2a77e-4900-7000-8000-000000000009/1, a ref of the build-service tester"},

		// One shared remote cache.
		{"two-remote-caches", nil, func(w *shadowWorld) {
			setPart(w, "mbb-0002-1-p1", func(r *buildPartRead) { r.BEP.Options["remote_cache"] = "grpcs://other-cache.example" })
		}, 1, `the parts name 2 remote caches, "grpcs://cache.example" and "grpcs://other-cache.example", not one shared cache`},
		{"second-run-part-with-no-remote-cache", newShadowWorldB, func(w *shadowWorld) {
			setPart(w, "mbb-0001-2-p1", func(r *buildPartRead) { delete(r.BEP.Options, "remote_cache") })
		}, 1, "run " + g + "/2: part mbb-0001-2-p1's Bazel command names no remote cache, so it did not use the shared cache"},

		// The build service tested both groups, in stage mode.
		{"github-tester-staging", nil, githubTester, 1, "staging " + g + " was tested by github, not the build service"},
		// A read that fails stops no other rule.
		{"github-tester-staging-beside-an-unread-journal", nil, func(w *shadowWorld) {
			githubTester(w)
			failRead(w, func(r *http.Request) bool { return r.URL.Path == "/api/v2/merge-bot/journal" })
		}, 1, "staging " + g + " was tested by github, not the build service"},
		// Dispatch leaves tester out of older rows, and an absent tester is github.
		{"staging-row-with-no-tester", nil, func(w *shadowWorld) { w.noTester[g] = true }, 1,
			"staging " + g + " was tested by github, not the build service"},
		{"group-in-land-mode", nil, func(w *shadowWorld) { w.groupOf(shadowGroupID).Mode = "land" }, 1,
			"group " + shadowGroupID + " of staging " + g + " was admitted in land mode, not stage"},

		// The train's full run tested the first group's commit and covered each test.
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
		// Each train part has results for the labels its run record declares, and only for them.
		{"train-parts-swap-their-declared-labels", nil, func(w *shadowWorld) {
			w.train[0].labels, w.train[1].labels = w.train[1].labels, w.train[0].labels
		}, 1, "train part " + shadowTrainRun + " has a result for //a:a_test, which it does not declare"},
		{"a-failed-shard-with-a-changed-record", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "changed-b", status: "FAILED", run: 1, shard: 1, attempt: 1}}
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //b:b_test"},
		// An earlier FAILED attempt's log is evidence too, as failed_targets.sh keeps it.
		{"a-new-failure-in-an-earlier-attempt", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{
				{path: "test_attempts/attempt_1.log", text: "new-b", status: "FAILED", run: 1, shard: 1, attempt: 1},
				{path: "test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 2},
			}
		}, 1, "the bot gave group " + g + " passed, but the train's full run gives failed: new failures //b:b_test"},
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

// setShadowPart edits a copy of a part's read, so that no other part shares the edit.
func setShadowPart(w *shadowWorld, job string, edit func(*buildPartRead)) {
	part, ok := w.parts[job]
	if !ok {
		panic("no part " + job)
	}
	bep := *part.read.BEP
	bep.Options, bep.Tests = map[string]string{}, map[string]bepTest{}
	for k, v := range part.read.BEP.Options {
		bep.Options[k] = v
	}
	for k, v := range part.read.BEP.Tests {
		bep.Tests[k] = v
	}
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
		}, "UNKNOWN: Dispatch lists 2 stagings at the --planted commit " + shadowPlantedCommit + " (01a2a77e-4300-7000-8000-00000000000f, " + shadowPlantedStaging + "), not one"},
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
		{"train-test-with-results-in-two-parts", nil, func(w *shadowWorld) {
			third := w.train[1]
			third.url, third.archive = "gs://train-runs/out/legion/run-3/run-record.json", "gs://train-runs/out/legion/run-3/artifacts.tar.gz"
			w.train = append(w.train, third)
		}, "UNKNOWN: the train's full run has results of //c:c_test in 2 parts"},
		{"train-failed-test-without-a-log", nil, func(w *shadowWorld) {
			w.train = nil
			w.trainRun(map[string]string{shadowA: "FAILED"}, nil)
		}, "UNKNOWN: train part " + shadowTrainRun + " has no test.log of failed test //a:a_test"},
		{"train-failed-shard-log-missing-from-the-archive", newShadowWorldD, func(w *shadowWorld) {
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1, missing: true}}
		}, "UNKNOWN: train run " + shadowTrainRun + " was not read: its archive " + shadowTrainArchive +
			" lacks ordinary/testlogs/b/b_test/shard_1_of_2/test.log, the test.log of the FAILED result run 1 shard 1 attempt 1 of //b:b_test"},
		// The bot reads a part that exits 0 beside a test that did not pass, FLAKY too, as no result.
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
		// The one accepted run of main at the base gives its failure records only where each part
		// tested the base. Here the set and the train compare would pass with no base records.
		{"base-run-part-at-another-commit", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"},
				map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			land := w.staging(shadowLandStaging)
			land.MainRuns[0].Build.Jobs = land.MainRuns[0].Build.Jobs[:1]
			setPart(w, "mbm-0000-1-p1", func(r *buildPartRead) { r.BEP.Commit = shadowOther })
		}, "UNKNOWN: main's run at base " + shadowBaseCommit + ": part mbm-0000-1-p1 tested " + shadowOther + ", so the base's failure records are unknown"},
		{"second-run-reason-with-no-target-beside-a-target-set", newShadowWorldB, func(w *shadowWorld) {
			w.push(shadowGroupStaging, 3, "second_run", nil, 0, nil, nil)
		}, "UNKNOWN: staging " + shadowGroupStaging + ": push 3 has reason second_run, but names no target"},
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
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
		}, "UNKNOWN: staging " + shadowGroupStaging + ": no push of the second run has an accepted result, so its tests are unread"},
		{"staging-day-unread", nil, func(w *shadowWorld) {
			failRead(w, func(r *http.Request) bool {
				q := r.URL.Query()
				return r.URL.Path == "/api/v2/merge-bot/staging" && q.Get("day") == "2026-12-19" && !q.Has("by")
			})
		}, "UNKNOWN: Dispatch's stagings of 2026-12-19 were not read: "},
		// The list of //... judges only when its run gives the same count of targets.
		{"query-lists-fewer-targets-than-its-run", nil, func(w *shadowWorld) {
			w.queries[shadowGroupCommit] = shadowQuery[:3]
			w.queryCounts[shadowGroupCommit] = 4
		}, "UNKNOWN: the list of //... at " + shadowGroupCommit + " holds 3 targets, but bazel query listed 4: the list is partial"},
		// Whether a label the second run built is a test needs that list: with the list unread, a
		// built test with no test result is no FAIL.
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
		// A BEP with no last message cannot show that a target is absent.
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
		// Bazel's exit in the BEP agrees with the exit the run gives.
		{"train-run-record-and-bep-exits-differ", nil, func(w *shadowWorld) {
			w.train[0].exit, w.train[0].bepExit = new(0), new(1)
		}, "UNKNOWN: train part " + shadowTrainRun + ": its run record gives exit 0, but its BEP ends with exit 1, so it has no result"},
		{"part-group-exit-and-bep-exit-differ", nil, func(w *shadowWorld) {
			part := w.parts["mbb-0002-1-p2"]
			part.bepExit = new(0)
			w.parts["mbb-0002-1-p2"] = part
		}, "UNKNOWN: run " + shadowPlantedStaging + "/1: part mbb-0002-1-p2's group.exit gives 3, but its BEP ends with exit 0, so the run has no result"},
		// A failed test's records need every run its summary counts.
		{"train-summary-counts-more-runs-than-results", newShadowWorldD, func(w *shadowWorld) { w.train[0].runs = map[string]int{shadowB: 2} },
			"UNKNOWN: train part " + shadowTrainRun + ": its BEP's summary of //b:b_test counts 2 runs, but it holds 1 result, so //b:b_test has no records"},
		{"part-summary-counts-more-runs-than-results", newShadowWorldB, func(w *shadowWorld) {
			part := w.parts["mbb-0001-1-p1"]
			part.runs = map[string]int{shadowB: 2}
			w.parts["mbb-0001-1-p1"] = part
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1's BEP's summary of //b:b_test counts 2 runs, but it holds 1 result, so the target set is unknown"},
		{"base-run-with-no-result-time", newShadowWorldB, func(w *shadowWorld) { w.staging(shadowLandStaging).MainRuns[0].Build.Result.RecordedAt = nil },
			"UNKNOWN: main's run at base " + shadowBaseCommit + " has no time of its accepted result, so the base's failure records are unknown"},
		// With no named push, the failures left are the first run's set, known only when it is read.
		{"first-run-unread-with-no-second-run", newShadowWorldB, func(w *shadowWorld) {
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.failOn = "rk-mbb-0001-1-p1/bep.json"
		}, "UNKNOWN: run " + shadowGroupStaging + "/1: part mbb-0001-1-p1's object bep.json at " + stubObjects + "rk-mbb-0001-1-p1/bep.json#"},
		{"train-run-record-names-no-commit", nil, func(w *shadowWorld) { w.train[0].commit = "" },
			"UNKNOWN: train part " + shadowTrainRun + " names no commit"},
		{"train-bep-names-no-commit", nil, func(w *shadowWorld) { w.train[0].bep.Commit = "" },
			"UNKNOWN: train part " + shadowTrainRun + ": its BEP names no commit"},
		// A test that no read train part covers may be in a --train-run not given.
		{"train-parts-not-covering-a-test", nil, func(w *shadowWorld) { w.train = w.train[:1] },
			"UNKNOWN: the train's full run: no read part tested //c:c_test, a test of //...; a --train-run may be missing"},
		{"base-commit-dated-after-the-read", nil, func(w *shadowWorld) { w.baseDates[shadowBaseCommit] = shadowTime("2026-12-27T00:00:00Z") },
			"UNKNOWN: the runs of main at the base " + shadowBaseCommit + " were not read: GitHub dates the base commit at 2026-12-27T00:00:00Z, after the read at 2026-12-26T12:00:00Z"},
		{"named-push-with-no-first-run", newShadowWorldB, func(w *shadowWorld) { w.staging(shadowGroupStaging).Pushes[1].NamedOf = 0 },
			"UNKNOWN: staging " + shadowGroupStaging + ": push 2 names targets but no first run (named_of)"},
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

// failRead makes the world's stand-ins answer 503 to each read that match names.
func failRead(w *shadowWorld, match func(r *http.Request) bool) {
	w.answer = func(rw http.ResponseWriter, r *http.Request) bool {
		if !match(r) {
			return false
		}
		http.Error(rw, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
		return true
	}
}
