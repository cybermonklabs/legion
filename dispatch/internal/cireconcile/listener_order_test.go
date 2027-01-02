package cireconcile

import "testing"

func TestAHeadWhoseCheckOnItsPullRefListsAnotherPullRequestIsReadAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	listed, unlisted := fakePull{number: 7, sha: headSHA}, head(8)
	h.listHeads(listed, unlisted)
	inSuite := func(pull fakePull, run object, id, listedPR int64) object {
		run = listsPulls(atHead(gitHubRepository, pull.sha, run), gitHubRepository, listedPR)
		run["check_suite"] = object{"id": id}
		return run
	}
	listedSuite := func(conclusion, at string) object {
		suite := atHead(gitHubRepository, listed.sha, checkSuite(907, "completed", conclusion, githubActionsApp, at))
		suite["head_branch"] = "refs/pull/7/head"
		suite["latest_check_runs_count"] = 1
		return listsPulls(suite, gitHubRepository, 41)
	}
	h.github.setCheckRuns(gitHubRepository, listed.sha,
		inSuite(listed, checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z"), 907, 41))
	h.github.setCheckSuites(gitHubRepository, listed.sha, listedSuite("failure", "2026-11-05T03:01:00Z"))
	unlistedSuite := atHead(gitHubRepository, unlisted.sha, checkSuite(908, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	unlistedSuite["head_branch"] = "refs/pull/8/head"
	unlistedSuite["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, unlisted.sha,
		inSuite(unlisted, checkRun(1, "test", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"), 908, 42))
	h.github.setCheckSuites(gitHubRepository, unlisted.sha, unlistedSuite)

	h.pass()

	for _, pull := range []fakePull{listed, unlisted} {
		if asked := len(h.github.sincePath(0, runsOf(pull))); asked != 1 {
			t.Errorf("the first pass read the check runs of #%d %d times, want once", pull.number, asked)
		}
		if read := h.ciRow(gitHubRepository, pull.number).read; read != "" {
			t.Errorf("the head of #%d, whose check on its pull request's ref lists another pull request, is stamped at %q, want it unread to read again",
				pull.number, read)
		}
	}
	wantStampLines(t, h, map[int64]string{})
	if line := h.passLine(); number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 2 {
		t.Errorf("the pass line is %v, want no head answered and two waiting", line)
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the record of #7 after the first read is %+v (held %t), want test failing", state, ok)
	}

	rerun := func() object {
		return inSuite(listed, checkRun(3, "test", "completed", "success", githubActionsApp, "2026-11-05T04:01:00Z"), 907, 41)
	}
	h.github.setCheckRuns(gitHubRepository, listed.sha, rerun())
	h.github.setCheckSuites(gitHubRepository, listed.sha, listedSuite("success", "2026-11-05T04:01:00Z"))
	delivered := rerun()
	delivered["check_suite"] = object{"id": 907, "head_branch": "refs/pull/7/head"}
	h.post("check_run", webhookBody("check_run", delivered), "rerun-listed-41")
	if state := h.stateAt(gitHubRepository, 41, listed.sha); state == nil || state.Checks["test"].CheckRunID != 3 {
		t.Fatalf("the listener's record of #41 after the rerun's webhook is %+v, want run 3: the test's premise is that the listener attributes the rerun to #41", state)
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "failure" {
		t.Fatalf("the listener wrote the rerun into the record of #7 (%+v, held %t), want it to leave #7's record as the first read left it", state, ok)
	}
	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()

	for _, pull := range []fakePull{listed, unlisted} {
		if asked := len(h.github.sincePath(sent, runsOf(pull))); asked != 1 {
			t.Errorf("the pass after UnrecordedRetry read the check runs of #%d %d times, want once (ci_read_sha %q)",
				pull.number, asked, h.ciReadSHA(gitHubRepository, pull.number))
		}
	}
	if state, _, ok := h.record(); !ok || state.Checks["test"].Conclusion != "success" || state.Checks["test"].CheckRunID != 3 {
		t.Errorf("the record of #7 after the wait is %+v (held %t), want the green rerun, run 3", state, ok)
	}
}

func TestARunNamesItsPullRequestOnlyThroughItsOwnSuite(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	run := checkRun(1, "test", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")
	run["pull_requests"] = []any{}
	suite := checkSuite(902, "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	suite["head_branch"] = "refs/pull/7/head"
	suite["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, suite)

	h.pass()

	if asked := h.github.sincePath(0, checkRunsPath); len(asked) != 1 {
		t.Fatalf("the first pass read the head's check runs %d times, want once", len(asked))
	}
	if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
		t.Errorf("the head whose run's own suite the answer does not show on refs/pull/7/head is stamped at %q, want it unread to read again", read)
	}
	wantStampLines(t, h, map[int64]string{})
	if line := h.passLine(); number(t, line, "heads_answered") != 0 || number(t, line, "heads_waiting") != 1 {
		t.Errorf("the pass line is %v, want no head answered and one waiting", line)
	}

	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()

	if asked := h.github.sincePath(sent, checkRunsPath); len(asked) != 1 {
		t.Errorf("the pass after UnrecordedRetry read the head's check runs %d times, want once (ci_read_sha %q)",
			len(asked), h.ciReadSHA(gitHubRepository, 7))
	}
}

func TestACompletedReadKeepsTheListenerAttributionOfEachCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	const completed = "2026-11-05T03:01:00Z"
	refListsOther, branchListsHead := head(9), head(12)
	h.listHeads(refListsOther, branchListsHead)

	suite := listsPulls(atHead(gitHubRepository, refListsOther.sha, checkSuite(909, "completed", "success", githubActionsApp, completed)), gitHubRepository, 43)
	suite["head_branch"] = "refs/pull/9/head"
	suite["latest_check_runs_count"] = 1
	run := atHead(gitHubRepository, refListsOther.sha, checkRun(1, "test", "completed", "success", githubActionsApp, completed))
	run["pull_requests"] = []any{}
	run["check_suite"] = object{"id": 909}
	h.github.setCheckSuites(gitHubRepository, refListsOther.sha, suite)
	h.github.setCheckRuns(gitHubRepository, refListsOther.sha, run)

	suite = listsPulls(atHead(gitHubRepository, branchListsHead.sha, checkSuite(912, "completed", "success", githubActionsApp, completed)), gitHubRepository, 12)
	suite["head_branch"] = "ordinary"
	suite["latest_check_runs_count"] = 1
	run = atHead(gitHubRepository, branchListsHead.sha, checkRun(2, "test", "completed", "success", githubActionsApp, completed))
	run["pull_requests"] = []any{}
	run["check_suite"] = object{"id": 912}
	h.github.setCheckSuites(gitHubRepository, branchListsHead.sha, suite)
	h.github.setCheckRuns(gitHubRepository, branchListsHead.sha, run)

	h.pass()
	for _, pull := range []fakePull{refListsOther, branchListsHead} {
		if got := len(h.github.sincePath(0, runsOf(pull))); got != 1 {
			t.Errorf("the first pass read the check runs of #%d %d times, want once", pull.number, got)
		}
		if read := h.ciReadSHA(gitHubRepository, pull.number); read != "" {
			t.Errorf("the head of #%d is stamped at %q, want it unread", pull.number, read)
		}
	}
	wantStampLines(t, h, map[int64]string{})

	advance(UnrecordedRetry)
	sent := h.github.count()
	h.pass()
	for _, pull := range []fakePull{refListsOther, branchListsHead} {
		if got := len(h.github.sincePath(sent, runsOf(pull))); got != 1 {
			t.Errorf("the pass after UnrecordedRetry read the check runs of #%d %d times, want once", pull.number, got)
		}
	}
}
