package workflow

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// checkTaskLookID is the look id the tests give a check's look: 26 base32 characters, the form
// crypto/rand's Text makes in startLook.
const checkTaskLookID = "Q3VZ7KXNM2HD5WRTB4PLJ6CYAF"

// The look names its check and its own id in the form a report sends each back: the time the check
// opened, to the microsecond, as RFC 3339 (check_opened_at), and then, on the line right after it,
// the look id (look_id). A report gives both from this task as the identity of the check and of
// the look it is of. The id is on that line alone, the last look's task included.
func TestTheCheckTaskNamesItsCheckInTheFormAReportSendsBack(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 19, 6, 0, 0, 123456000, time.UTC)
	issue := record.Issue{Key: "LEGION-208", Title: "a production check"}
	for _, last := range []bool{false, true} {
		check := record.ProductionCheck{Issue: issue.Key, OpenedAt: opened, Looks: 2, LookID: checkTaskLookID}
		look := CheckLook(issue, check, wakeMerge, "merge-43", last, nil)
		if look.CheckOpenedAt != "2026-10-19T06:00:00.123456Z" || look.LookID != checkTaskLookID {
			t.Fatalf("the look (last %t) names the check opened at %s and the look id %q, want %s and %q", last, look.CheckOpenedAt, look.LookID,
				opened.Format(time.RFC3339Nano), checkTaskLookID)
		}
		task := checkTask(issue, check, checkTaskLookID, wakeMerge, "merge-43", last, nil, "", "")
		read := readTaskOf(t, task)
		if value := read.fields["check_opened_at"]; value != "2026-10-19T06:00:00.123456Z" {
			t.Fatalf("wire identity = %q, want RFC3339 with its microseconds", value)
		}
		if id := read.fields["look_id"]; id != checkTaskLookID {
			t.Fatalf("the task (last %t) gives the look id %q, want %q", last, id, checkTaskLookID)
		}
		openedAt := slices.IndexFunc(read.lines, func(line string) bool { return strings.HasPrefix(line, "check_opened_at: ") })
		if idLine := slices.Index(read.lines, "look_id: "+checkTaskLookID); openedAt < 0 || idLine != openedAt+1 {
			t.Fatalf("the task (last %t) = %q, want the look_id line right after the check_opened_at line", last, task)
		}
		if strings.Count(task, checkTaskLookID) != 1 {
			t.Fatalf("the task (last %t) gives the look id %d times, want once, on its own line", last, strings.Count(task, checkTaskLookID))
		}
	}
}

// A check's bound reaches the bound's wake as a sentence says it (record.ProductionCheck
// LastWakeDetail, which the check's view shows): production_check_hours takes a decimal number of
// hours, so one hour and 90 minutes reach that wake as well as whole days.
func TestBoundTextSaysTheBoundAsASentenceDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		bound time.Duration
		want  string
	}{
		{14 * 24 * time.Hour, "14 days"},
		{24 * time.Hour, "1 day"},
		{36 * time.Hour, "36 hours"},
		{time.Hour, "60 minutes"},
		{90 * time.Minute, "90 minutes"},
	} {
		if got := boundText(tc.bound); got != tc.want {
			t.Errorf("boundText(%s) = %q, want %q", tc.bound, got, tc.want)
		}
	}
}

// checkTaskWakes are the four wakes a look can have, each written as its own caller writes it:
// the merge that opened the check (openCheck, the merge commit as the detail), the wake the
// checking agent named on a pending report (checkReported, the report's summary), the retry of a
// look nobody reported (endLook, retryOfLook and the cause it was given), and the check's bound
// (checkBound). The last three are the ones a reader of the task must tell apart, so each case
// names the fields the task has to carry for it.
var checkTaskWakes = []struct {
	name    string
	cause   string
	detail  string
	wokenBy string
	retryOf string
	summary string
}{
	{"the merge", wakeMerge, "merge-43", texts.WokenByMerge, "", ""},
	{"the agent's own wake", wakeNamed, "production runs yesterday's build; the release train runs at 09:00", texts.WokenByNamed, "",
		"production runs yesterday's build; the release train runs at 09:00"},
	{"the retry of a look nobody reported", wakeRetry, retryOfLook + "look bound", texts.WokenByRetry, "look bound", ""},
	{"the bound", wakeBound, boundText(14*24*time.Hour) + " since the check opened", texts.WokenByBound, "", ""},
}

// checkTaskFor is the task of a look woken by cause with detail, last marking the bound's look.
// One issue and one check for every case, so two tasks differ only in their wake, the check's
// bound 14 days from its opening.
func checkTaskFor(cause, detail string, last bool) (texts.CheckLookRecord, string) {
	issue := record.Issue{Key: "LEGION-208", Title: "A production check"}
	check := record.ProductionCheck{Issue: issue.Key, Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		OpenedAt: checkOpened, BoundAt: checkOpened.Add(14 * 24 * time.Hour), Looks: 2, Role: claim.RoleTester, LookID: checkTaskLookID}
	return CheckLook(issue, check, cause, detail, last, nil), checkTask(issue, check, checkTaskLookID, cause, detail, last, nil, "", "")
}

// The task tells the checking agent what woke this look, and nothing else does: the session may be
// a fresh one on a woken pod, with no memory of the report it sent. A look the agent's own wake
// started carries the summary that report gave in a block by the checking role, and one the retry
// started names the retry and its cause, so a reader can tell the look it asked for from the look
// it was given after saying nothing. The first line is the one a resumed session tells the check
// from its last phase task by, and the legion tool's description quotes it.
func TestTheCheckTaskNamesWhatWokeItsOwnLook(t *testing.T) {
	t.Parallel()
	for _, tc := range checkTaskWakes {
		t.Run(tc.name, func(t *testing.T) {
			look, task := checkTaskFor(tc.cause, tc.detail, false)
			read := readTaskOf(t, task)
			if want := "Production check of LEGION-208: A production check."; read.lines[0] != want {
				t.Errorf("the task of a look woken by %s opens %q, want it to open %q", tc.name, read.lines[0], want)
			}
			if look.WokenBy != tc.wokenBy || look.RetryOf != tc.retryOf || read.fields["woken_by"] != tc.wokenBy {
				t.Errorf("the look woken by %s names woken_by %q and retry_of %q, want %q and %q", tc.name, look.WokenBy, look.RetryOf, tc.wokenBy, tc.retryOf)
			}
			if tc.summary == "" {
				if len(read.blocks) != 0 {
					t.Errorf("the look woken by %s carries the blocks %+v, want none", tc.name, read.blocks)
				}
				return
			}
			if block := read.block(t, "summary"); block.text != tc.summary || block.attrs["by"] != string(claim.RoleTester) {
				t.Errorf("the summary block is %+v, want the report's summary by the tester", block)
			}
		})
	}
}

// The look names its facts: the look, whether it is the last, the rule of every look's verdict
// (not_met_requirement and unobserved_requirement, dispatch://INFRA-4533 R1, whose R3 holds R7 for
// the task of each look before the last too) and, on the last alone, the rest of that rule
// (pending) and that a last look nobody reported closes the check as not run (unreported, R7's
// second sentence), the pull request, the merge commit (none where the record holds none, which
// the reader then reads from GitHub), the check's bound in whole days with the time of the look at
// that bound, the time the check opened, which names the check a report is of
// (check_opened_at), and the look's own id (look_id).
func TestTheCheckTaskNamesTheFactsOfItsLook(t *testing.T) {
	t.Parallel()
	look, _ := checkTaskFor(wakeBound, boundText(14*24*time.Hour)+" since the check opened", true)
	want := texts.CheckLookRecord{Issue: "LEGION-208", Title: "A production check", Kind: texts.CheckLook, Look: 2, WokenBy: texts.WokenByBound,
		Last: true, NotMetRequirement: texts.LookNotMetRequirement, UnobservedRequirement: texts.LookUnobservedRequirement, Pending: texts.LastLookPending,
		Unreported: texts.LastLookUnreported, PullRequest: "sjawhar/legion#43", MergeCommit: "merge-43", BoundDays: 14, LastLook: checkOpened.Add(14 * 24 * time.Hour).UTC(),
		CheckOpenedAt: checkOpened.UTC().Format(time.RFC3339Nano), LookID: checkTaskLookID, NoChecks: true}
	if !reflect.DeepEqual(look, want) {
		t.Fatalf("the bound's look = %+v, want %+v", look, want)
	}
	for _, tc := range checkTaskWakes {
		before, task := checkTaskFor(tc.cause, tc.detail, false)
		if before.Pending != "" || before.Unreported != "" || readTaskOf(t, task).fields["pending"] != "" || readTaskOf(t, task).fields["unreported"] != "" {
			t.Fatalf("a look before the last, woken by %s, = %+v, want no pending or unreported rule, which only the last look states:\n%s", tc.name, before, task)
		}
		read := readTaskOf(t, task)
		if before.NotMetRequirement != texts.LookNotMetRequirement || read.fields["not_met_requirement"] != texts.LookNotMetRequirement ||
			before.UnobservedRequirement != texts.LookUnobservedRequirement || read.fields["unobserved_requirement"] != texts.LookUnobservedRequirement {
			t.Fatalf("a look before the last, woken by %s, = %+v, want the rule of every look's verdict (not_met_requirement: %s, unobserved_requirement: %s):\n%s",
				tc.name, before, texts.LookNotMetRequirement, texts.LookUnobservedRequirement, task)
		}
	}
	issue := record.Issue{Key: "LEGION-208", Title: "A production check"}
	unknown := checkTask(issue, record.ProductionCheck{Issue: issue.Key, Repo: "sjawhar/legion", Number: 43, Looks: 1}, checkTaskLookID, wakeMerge, "", false, nil, "", "")
	if read := readTaskOf(t, unknown); read.fields["merge_commit"] != "" || strings.Contains(unknown, "merge_commit") {
		t.Fatalf("the look of a check whose record holds no merge commit = %q, want no merge commit named", unknown)
	}
}

// A pending on a look that is not the check's last names when the next look is due, and the route
// refuses a pending without it (CHECK_WAKE_REQUIRED). Besides that wake, only the bound's look and
// the retry of a look nobody reported start one (checkBound, endLook). On the bound's look no look
// follows, the pending closes the check as not run, and a time there is refused
// (CHECK_WAKE_UNEXPECTED). The task states which look it is: `last: true` on the bound's look
// alone.
func TestTheCheckTaskAsksForAWakeOnEveryPendingButTheLastLooks(t *testing.T) {
	t.Parallel()
	before, task := checkTaskFor(wakeMerge, "merge-43", false)
	if read := readTaskOf(t, task); before.Last || read.fields["last"] != "" {
		t.Errorf("the task of a look that is not the last = %+v, want no last field:\n%s", before, task)
	}
	last, lastTask := checkTaskFor(wakeBound, boundText(14*24*time.Hour)+" since the check opened", true)
	if read := readTaskOf(t, lastTask); !last.Last || read.fields["last"] != "true" || read.fields["pending"] != texts.LastLookPending {
		t.Errorf("the task of the bound's look = %+v, want last: true and its pending closing the check as not run:\n%s", last, lastTask)
	}
}

// bannedCheckLimits are limits of the last look that the production check's rule no longer has:
// each keeps the last look's pending, or its close as not run, for a merge that production does
// not carry. Each is joined from halves, so a search of the repository for one of them finds the
// texts that state it and never this test. internal/textcheck keeps its own copy, since a test
// package cannot import another package's test helpers.
var bannedCheckLimits = []string{
	"not carrying" + " the merge alone",
	"did not carry the merge" + " within the bound",
	"never carried" + " the merge",
}

// whetherOrNotCarried are the words that keep a fail clause's mention of production from limiting
// the fail.
const whetherOrNotCarried = "whether or not production carries the merge"

// ruleClauses are the clauses of text, a check task: each blank-line paragraph folded to one
// line, then cut after every ". " and every "; ".
func ruleClauses(text string) []string {
	var found []string
	for _, paragraph := range strings.Split(text, "\n\n") {
		for _, sentence := range strings.SplitAfter(strings.Join(strings.Fields(paragraph), " "), ". ") {
			found = append(found, strings.SplitAfter(sentence, "; ")...)
		}
	}
	return found
}

// isFailClause reports whether clause makes a requirement still unobserved a fail. A text may name
// the last look as "when no look follows this one" and call a fail a defect, so the clause holds
// "unobserved" and "fail" or "defect".
func isFailClause(clause string) bool {
	return strings.Contains(clause, "unobserved") && (strings.Contains(clause, "fail") || strings.Contains(clause, "defect"))
}

// limitFaults are the ways clause breaks the production check's rule, one message each: it states
// a limit the rule no longer has (bannedCheckLimits), or it is a fail clause (isFailClause) that
// still holds "production carries the merge" when every whetherOrNotCarried is taken out of it.
func limitFaults(clause string) []string {
	var faults []string
	for _, phrase := range bannedCheckLimits {
		if strings.Contains(clause, phrase) {
			faults = append(faults, fmt.Sprintf("says %q, a limit the rule no longer has: a requirement still unobserved at the last look is a fail %s: %q", phrase, whetherOrNotCarried, clause))
		}
	}
	if isFailClause(clause) && strings.Contains(strings.ReplaceAll(clause, whetherOrNotCarried, ""), "production carries the merge") {
		faults = append(faults, fmt.Sprintf("limits the fail of a requirement still unobserved by whether production carries the merge, but that requirement is a fail %s: %q", whetherOrNotCarried, clause))
	}
	return faults
}

// A requirement only the deploy can show that a look observes as not met is a fail on every look,
// and one still unobserved is a pending (unobserved_requirement), whose last look's pending closes
// the check as not run. The task of every wake and of both looks states the facts of its look,
// its record says whether it is the last, and no clause of it states a limit the rule no longer
// has (bannedCheckLimits) or limits a fail by whether production carries the merge (limitFaults).
func TestNoCheckTaskStatesALimitOnTheLastLooksFailOfAnUnobservedRequirement(t *testing.T) {
	t.Parallel()
	for _, tc := range checkTaskWakes {
		for _, last := range []bool{false, true} {
			look, task := checkTaskFor(tc.cause, tc.detail, last)
			if look.Last != last {
				t.Errorf("the look woken by %s (last %t) records last %t", tc.name, last, look.Last)
			}
			for _, clause := range ruleClauses(task) {
				for _, fault := range limitFaults(clause) {
					t.Errorf("the task of a look woken by %s (last %t) %s", tc.name, last, fault)
				}
			}
		}
	}
}

// The last look's pending, for a requirement still unobserved, carries no wake_at and closes the
// check as not run. The task of the last look, for every wake, says it is the last (`last: true`),
// and no clause of it keeps a pending for a merge production does not carry, the case a look before
// the last pends. The task of a look before the last says nothing of a close as not run, since its
// pending names the time of the next look.
func TestTheTaskOfTheLastLookKeepsNoPendingForAMergeProductionDoesNotCarry(t *testing.T) {
	t.Parallel()
	for _, tc := range checkTaskWakes {
		look, last := checkTaskFor(tc.cause, tc.detail, true)
		if read := readTaskOf(t, last); !look.Last || read.fields["last"] != "true" {
			t.Errorf("the last look woken by %s records last %t and its task names last %q, want true", tc.name, look.Last, read.fields["last"])
		}
		for _, clause := range ruleClauses(last) {
			if strings.Contains(clause, "pending") && strings.Contains(clause, "does not carry the merge") {
				t.Errorf("the task of the last look woken by %s keeps a pending for a merge production does not carry, but that pending is only for an issue with no requirement that only the deploy can show: %q", tc.name, clause)
			}
		}
		if _, before := checkTaskFor(tc.cause, tc.detail, false); strings.Contains(before, "closes the check as not run") {
			t.Errorf("the task of a look before the last, woken by %s, says its pending closes the check as not run, but only the last look's pending closes it: %q", tc.name, before)
		}
	}
}

// A look's checks come from the issue's newest read of its Verification document (lookChecksOf),
// and a read that holds no answer to read is told apart from an answer that names no check a look
// runs. No read stored, a read that failed and an answer that does not decode each name why, as
// the close's wait does (unreadCause, which adds " since the merge" to no read), and an empty
// answer, which the store refuses to hold (record.Postgres.PutCheckRead), reads as one that does
// not decode. A decoded answer names no cause, whether it lists a check a look runs (an
// after_merge or default_branch check that names no ci_check) or none.
func TestALookTellsAnUnusableReadOfItsChecksFromOneThatNamesNoCheck(t *testing.T) {
	t.Parallel()
	answer := func(checks ...dispatch.CheckBlock) json.RawMessage {
		encoded, err := json.Marshal(answerOf("LEGION-209", nil, checks...))
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	read := func(failure string, answer json.RawMessage) *record.CheckRead {
		return &record.CheckRead{Issue: "LEGION-209", Generation: 3, ReadAt: checkOpened, Failure: failure, Answer: answer, RecordedAt: checkOpened}
	}
	after := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification", When: dispatch.CheckAfterMerge}
	branch := dispatch.CheckBlock{BlockID: "c-branch", ArtifactID: "verification", When: dispatch.CheckDefaultBranch}
	before := dispatch.CheckBlock{BlockID: "c-before", ArtifactID: "verification", When: dispatch.CheckBeforeMerge}
	ci := dispatch.CheckBlock{BlockID: "c-after-ci", ArtifactID: "verification", When: dispatch.CheckAfterMerge, CICheck: "deploy"}
	for _, tc := range []struct {
		name   string
		read   *record.CheckRead
		checks []dispatch.CheckBlock
		unread string
	}{
		{name: "no read", unread: "no read of the checks"},
		{name: "a read that failed", read: read("502 BAD_GATEWAY", nil), unread: "the read failed: 502 BAD_GATEWAY"},
		{name: "an answer that does not decode", read: read("", json.RawMessage(`{"results": {"checks": 7}}`)), unread: "the read's answer does not decode"},
		{name: "an empty answer", read: read("", nil), unread: "the read's answer does not decode"},
		{name: "an answer whose checks are each before_merge or CI's", read: read("", answer(before, ci))},
		{name: "an answer with an after_merge and a default_branch check", read: read("", answer(before, after, ci, branch)),
			checks: []dispatch.CheckBlock{after, branch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks, unread, _ := lookChecksOf(tc.read)
			if unread != tc.unread || !reflect.DeepEqual(checks, tc.checks) {
				t.Fatalf("the look's checks of %s = %+v, unread %q; want %+v, unread %q", tc.name, checks, unread, tc.checks, tc.unread)
			}
		})
	}
}

func TestTheCheckTaskNamesAnUnusableReadAndHowToReadTheChecks(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Title: "A production check"}
	check := record.ProductionCheck{Issue: issue.Key, Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		OpenedAt: checkOpened, Looks: 2, LookID: checkTaskLookID}
	after := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification", When: dispatch.CheckAfterMerge}
	for _, last := range []bool{false, true} {
		empty := CheckLookWithRead(issue, check, wakeMerge, "merge-43", last, nil, "", "")
		if !empty.NoChecks || empty.UnreadChecks != nil || empty.FreshReadAsked || len(empty.Checks) != 0 {
			t.Fatalf("the empty decoded read (last %t) = %+v, want no_checks and no unread cause or listed check", last, empty)
		}
		listed := CheckLookWithRead(issue, check, wakeMerge, "merge-43", last, []dispatch.CheckBlock{after}, "", "")
		want := []texts.LookCheck{{Check: "c-after", When: dispatch.CheckAfterMerge, ResultAt: texts.ResultAtMergeBranch, ResultBasis: "merge-43"}}
		if listed.NoChecks || listed.UnreadChecks != nil || listed.FreshReadAsked || !reflect.DeepEqual(listed.Checks, want) {
			t.Fatalf("the listed decoded read (last %t) = %+v, want the check %+v and no unread cause", last, listed, want)
		}
		for _, unread := range []string{"no read of the checks", "the read failed: 502 BAD_GATEWAY", "the read's answer does not decode"} {
			look := CheckLookWithRead(issue, check, wakeMerge, "merge-43", last, nil, unread, "")
			if look.NoChecks || len(look.Checks) != 0 || !look.FreshReadAsked || look.UnreadChecks == nil || look.UnreadChecks.Text != unread {
				t.Fatalf("the unread look (last %t) = %+v, want unread_checks %q and a fresh read asked, not no_checks", last, look, unread)
			}
			read := readTaskOf(t, checkTask(issue, check, checkTaskLookID, wakeMerge, "merge-43", last, nil, unread, ""))
			if read.fields["no_checks"] != "" || read.fields["fresh_read_asked"] != "true" {
				t.Fatalf("the unread task names %v, want a fresh read asked and no no_checks", read.fields)
			}
			if block := read.block(t, "unread_checks"); block.text != unread {
				t.Fatalf("the unread task's cause = %+v, want %q", block, unread)
			}
		}
	}
}
