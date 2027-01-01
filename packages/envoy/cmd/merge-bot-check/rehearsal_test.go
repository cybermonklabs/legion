package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var goodUnknowns = [][2]string{
	{"UNKNOWN: second-run: ", "t-second-run"},
	{"UNKNOWN: merge-405: ", "fault proxy's log"},
	{"UNKNOWN: silent: ", "fault proxy's log"},
	{"UNKNOWN: silent: ", "alert sink's log"},
}

// The recorded cases of c-rehearsal-proof (Verification v177), written by
// testdata/rehearsal/make_cases.py. Each negative-control case must fail at its step, each
// unreadable record must read UNKNOWN with no FAIL, and each good rehearsal must print no FAIL
// and exactly the UNKNOWN lines of goodUnknowns. Each group of wants, split by "\n", names one
// line of the output: the line starts with the group's first want and holds the others.
func TestRehearsalRecordedCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		code  int
		wants []string
	}{
		{"good", 3, nil},
		{"group-record-previous-day", 3, nil},
		{"planted-left-earlier-staging", 3, nil},
		{"second-run-updated-after-split", 3, nil},
		{"planted-merged-after-window", 3, nil},
		{"restart-merged-before-and-after", 3, nil},
		{"planted-head-moved", 3, nil},
		{"staging-started-before-window", 3, nil},
		{"merge405-later-call-after-window", 3, nil},
		{"merge405-call-posted-after-window", 3, nil},
		{"restart-container-restarted", 3, nil},
		{"restart-refusal-after-window", 3, nil},
		{"restart-call-posted-after-window", 3, nil},
		{"silent-rerun-failed-after-warn", 3, nil},
		{"survivors-rerun-after-merge", 3, nil},
		{"survivors-run-updated-after-merge", 3, []string{"UNKNOWN: planted:", "#202 merged at 2027-01-02T11:02:04Z", "last updated"}},
		{"planted-reason-on-pull", 3, []string{"UNKNOWN: planted:", "comment 7001201", "merge-bot[bot]"}},
		{"tree-differs", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-logged", 1, []string{"FAIL: tree:", "#102", "logged ERROR", "alert 0.untested102"}},
		{"tree-mode-differs", 1, []string{"FAIL: tree:", "#303", "change/303.txt"}},
		{"tree-merge-not-on-main", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-merge-not-on-main-staging-unlisted", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-merge-not-on-main-stagings-unreadable", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-differs-stagings-unreadable", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-next-day-unread", 1, []string{"FAIL: tree:", "#102", "no ERROR line"}},
		{"tree-differs-staging-copies-differ", 1, []string{"FAIL: tree:", "#102", "no ERROR line", "\n", "UNKNOWN:", "differs between the list by start day and the list by end day"}},
		{"tree-chain-unread-not-on-main", 1, []string{"FAIL: tree:", "#102", "not on main"}},
		{"tree-directory-renamed", 3, []string{"UNKNOWN: tree:", "#303", "old/c.txt", "directory"}},
		{"tree-empty-commit", 3, []string{"UNKNOWN: tree:", "names no merge commit"}},
		{"tree-no-commit-named", 3, []string{"UNKNOWN: tree:", "names no merge commit"}},
		{"tree-both-changed", 3, []string{"UNKNOWN: tree:", "#303", "README.md", "three-way"}},
		{"tree-both-changed-not-on-main", 1, []string{"FAIL: tree:", "#303", "not on main", "\n", "UNKNOWN: tree:", "#303", "three-way"}},
		{"tree-file-directory-collision", 3, []string{"UNKNOWN: tree:", "#303", "docs", "file and as a directory"}},
		{"tree-merged-outside-landing", 3, []string{"UNKNOWN: merge-405:", "journal row 5", "outside the landing"}},
		{"tree-failure-row-merged-layer", 1, []string{"FAIL: tree:", "#202's merge", "tested tree"}},
		{"tree-failure-row-untimed-layer", 3, []string{"UNKNOWN: tree:", "#202", "no merge time", "\n", "UNKNOWN: planted:", "#202", "no merge time"}},
		{"tree-stack-row-upper-untimed", 1, []string{"FAIL: tree:", "#202's merge", "tested tree", "\n", "UNKNOWN: tree:", "#203", "no merge time"}},
		{"tree-rename-both-sides", 3, []string{"UNKNOWN: tree:", "#303", "README.md", "renames"}},
		{"tree-merge-confirmed-after-window", 1, []string{"FAIL: tree:", "#303", "change/303.txt"}},
		{"tree-merge-in-until-second", 3, []string{"UNKNOWN: tree:", "#303", "holds only part of that second"}},
		{"tree-differs-staging-start-days-differ", 3, []string{"UNKNOWN: tree:", "differs between two days"}},
		{"planted-stayed", 1, []string{"FAIL: planted:", "#201 stayed"}},
		{"planted-merged", 1, []string{"FAIL: planted:", "#201 merged"}},
		{"planted-no-reason", 1, []string{"FAIL: planted:", "#201 left with no reason", "pull request"}},
		{"planted-no-reason-pull-header-late", 1, []string{"FAIL: planted:", "#201 left with no reason", "pull request"}},
		{"planted-empty-reason", 1, []string{"FAIL: planted:", "#201", "Reason line holds no words"}},
		{"planted-other-head", 1, []string{"FAIL: planted:", "#201 left", "not its staged head"}},
		{"planted-comment-missing", 1, []string{"FAIL: planted:", "#201", "does not hold"}},
		{"planted-comment-missing-reason-on-pull", 3, []string{"UNKNOWN: planted:", "comment 7001201"}},
		{"planted-two-comments", 1, []string{"FAIL: planted:", "#201", "in 2 comments"}},
		{"planted-two-comments-and-pull", 1, []string{"FAIL: planted:", "#201", "in 2 comments"}},
		{"planted-two-comments-dangling-link", 1, []string{"FAIL: planted:", "#201", "in 2 comments"}},
		{"planted-stayed-staging-unlisted", 3, []string{"UNKNOWN: planted:", "#201 stayed", "019b7d9e-bd7c-7cd4-8c4a-43c385f2cf8d"}},
		{"planted-told-after-window", 3, []string{"UNKNOWN: planted:", "#201", "in the window"}},
		{"planted-first-unread", 3, []string{"UNKNOWN: planted:", "HTTP 502", "\n", "UNKNOWN: second-run:", "no planted member is known"}},
		{"planted-reason-on-pull-and-issue", 3, []string{"UNKNOWN: planted:", "comment 7001201"}},
		{"planted-pull-comments-repeat", 3, []string{"UNKNOWN: planted:", "github issue 201 comments", "7001201 twice"}},
		{"planted-merged-before-window", 3, []string{"UNKNOWN: planted:", "#201", "before the window"}},
		{"planted-comment-pages-repeat", 3, []string{"UNKNOWN: planted:", "RHR-201", "twice"}},
		{"planted-nested-file", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"others-not-run-again", 1, []string{"FAIL: planted:", "#202 did not run again"}},
		{"others-not-merged", 1, []string{"FAIL: planted:", "#203 did not merge"}},
		{"others-rerun-before-split", 1, []string{"FAIL: planted:", "#202", "before #201's group failed"}},
		{"survivors-changed-head", 1, []string{"FAIL: planted:", "#202 ran again at another head"}},
		{"survivors-merged-before-pass", 1, []string{"FAIL: planted:", "#202 merged at 2027-01-02T11:01:04Z", "before its run passed at 2027-01-02T11:01:30Z"}},
		{"survivors-pass-time-unknown", 3, []string{"UNKNOWN: planted:", "job test", "no completion time"}},
		{"survivors-run-other-commit", 1, []string{"FAIL: planted:", "ran at another commit"}},
		{"survivors-github-not-merged", 1, []string{"FAIL: planted:", "#202", "merged=false"}},
		{"survivors-github-other-head", 1, []string{"FAIL: planted:", "#202", "GitHub merged it at head"}},
		{"survivors-github-merged-no-commit", 3, []string{"UNKNOWN: planted:", "#202", "names no merge commit"}},
		{"survivors-rerun-same-second", 3, []string{"UNKNOWN: planted:", "#203", "same second"}},
		{"survivors-jobs-repeat", 3, []string{"UNKNOWN: planted:", "job 92031 twice"}},
		{"survivors-job-other-attempt", 3, []string{"UNKNOWN: planted:", "job 92031", "attempt 2"}},
		{"second-run-split-unlisted", 3, []string{"UNKNOWN: second-run:", "did not split"}},
		{"second-run-split-unlisted-no-rerun", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-split-unlisted-started-after", 1, []string{"FAIL: second-run:", "started at 2027-01-02T10:49:10Z", "ended at 2027-01-02T10:48:30Z"}},
		{"no-second-run", 1, []string{"FAIL: second-run:", "no second run"}},
		{"second-run-other-commit", 1, []string{"FAIL: second-run:", "another staging commit"}},
		{"second-run-started-after-split", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-run-started-after-split-jobs-unreadable", 1, []string{"FAIL: second-run:", "started", "after the group split"}},
		{"second-run-ended-after-split", 1, []string{"FAIL: second-run:", "ended", "after the group split"}},
		{"second-run-ended-before-child", 1, []string{"FAIL: second-run:", "ended", "after the group split at 2027-01-02T10:48:30Z"}},
		{"second-run-third-attempt", 1, []string{"FAIL: second-run:", "attempt 3", "a third time before the split"}},
		{"second-run-third-attempt-after-window", 3, nil},
		{"second-run-third-attempt-same-second", 3, []string{"UNKNOWN: second-run:", "attempt 3", "same second"}},
		{"second-run-first-passed", 1, []string{"FAIL: second-run:", "attempt 1", "success"}},
		{"second-run-job-not-rerun", 1, []string{"FAIL: second-run:", "did not run job test again"}},
		{"second-run-job-skipped", 1, []string{"FAIL: second-run:", "job test", "skipped"}},
		{"second-run-job-names-repeat", 3, []string{"UNKNOWN: second-run:", "two failed jobs named test"}},
		{"second-run-rerun-names-repeat", 3, []string{"UNKNOWN: second-run:", "two jobs named test"}},
		{"second-run-rerun-no-conclusion", 3, []string{"UNKNOWN: second-run:", "job test", "no conclusion"}},
		{"merge405-no-refusal-time", 3, []string{"UNKNOWN: merge-405:", "names no refusal time"}},
		{"merge405-refusal-before-window", 1, []string{"FAIL: merge-405:", "lacks a merge call that GitHub refused with 405", "\n", "FAIL: land:", "lacks a group that merged whole"}},
		{"second-call-intent-only", 1, []string{"FAIL: merge-405:", "#401", "made no second call"}},
		{"second-call-too-soon", 1, []string{"FAIL: merge-405:", "less than 1 minute"}},
		{"second-call-found-done", 3, []string{"UNKNOWN: merge-405:", "#401", "found"}},
		{"second-call-unknown-send", 3, []string{"UNKNOWN: merge-405:", "journal row 5", "cannot tell"}},
		{"second-call-merged-outside-posted", 3, []string{"UNKNOWN: merge-405:", "journal row 5", "outside the landing"}},
		{"merge405-later-refusal-untimed", 1, []string{"FAIL: merge-405:", "third merge call (journal row 6)"}},
		{"third-call", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"merge405-third-call-next-day-journal-unread", 1, []string{"FAIL: merge-405:", "third merge call"}},
		{"silent-stayed", 3, []string{"UNKNOWN: silent:", "#301", "20m0s"}},
		{"silent-warn-waited-past-slack", 3, []string{"UNKNOWN: silent:", "#301", "12m50s"}},
		{"silent-warn-before-pass", 1, []string{"FAIL: silent:", "#301", "before run 9301 attempt 1 passed"}},
		{"silent-without-upper", 1, []string{"FAIL: silent:", "without the stack layer above it, #302"}},
		{"silent-upper-left-alone", 1, []string{"FAIL: silent:", "#302", "not with #301"}},
		{"silent-upper-head-moved", 3, []string{"UNKNOWN: silent:", "#302", "staged head"}},
		{"silent-upper-base-retargeted", 3, []string{"UNKNOWN: silent:", "#302's base branch changed", "base_ref_changed"}},
		{"silent-member-merged", 1, []string{"FAIL: silent:", "#301 merged"}},
		{"silent-no-warn", 1, []string{"FAIL: silent:", "#301 left with no WARN line"}},
		{"silent-no-page", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-no-alert", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-alert-before-warn", 3, []string{"UNKNOWN: silent:", "alert 0.standstill301", "was open at it"}},
		{"silent-page-other-container", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-filter-excludes-bot", 3, []string{"UNKNOWN: silent:", "alert 0.standstill301", "does not match"}},
		{"silent-page-delivery-failed", 3, []string{"UNKNOWN: silent:", "Notification delivery throttled", "alert sink's log"}},
		{"silent-page-filter-extra-clause", 3, []string{"UNKNOWN: silent:", "alert 0.standstill301", "does not match"}},
		{"silent-page-other-pod", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"silent-page-alert-no-pod", 3, []string{"UNKNOWN: silent:", "names no pod"}},
		{"silent-page-alert-no-namespace", 3, []string{"UNKNOWN: silent:", "0.standstill301", "names no namespace_name"}},
		{"silent-page-policy-changed", 3, []string{"UNKNOWN: silent:", "0.standstill301", "does not match the line now"}},
		{"silent-page-policy-changed-late", 3, []string{"UNKNOWN: silent:", "0.standstill301", "does not match the line now"}},
		{"silent-page-policy-changed-late-no-type", 3, []string{"UNKNOWN: silent:", "0.standstill301", "names no resource type"}},
		{"silent-page-policy-changed-open-at-warn", 3, []string{"UNKNOWN: silent:", "0.standstill301", "was open at it"}},
		{"silent-page-repo-label-empty", 3, []string{"UNKNOWN: silent:", "0.standstill301", "names no repo_json or repo_text"}},
		{"silent-page-alert-no-type", 3, []string{"UNKNOWN: silent:", "0.standstill301", "names no resource type"}},
		{"silent-page-alert-too-late", 3, []string{"UNKNOWN: silent:", "0.standstill301", "after the line"}},
		{"silent-page-read-before-late", 3, []string{"UNKNOWN: silent:", "read at 2027-01-02T11:31:00Z"}},
		{"silent-page-no-policy-read-before-late", 3, []string{"UNKNOWN: silent:", "read at 2027-01-02T11:31:00Z"}},
		{"silent-since-fraction", 3, []string{"UNKNOWN: silent:", "attempt 2", "same second"}},
		{"silent-page-alert-late", 3, []string{"UNKNOWN: silent:", "0.standstill301", "after the line"}},
		{"silent-page-after-until", 3, []string{"UNKNOWN: silent:", "0.standstill301", "outside the window"}},
		{"silent-page-other-line", 3, []string{"UNKNOWN: silent:", "alert 0.standstill301", "2027-01-02T11:24:30Z", "which line opened it"}},
		{"silent-page-read-too-soon", 3, []string{"UNKNOWN: silent:", "read at 2027-01-02T11:26:00Z"}},
		{"silent-others-not-merged", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"silent-others-new-staging", 1, []string{"FAIL: silent:", "#303 merged only after a new staging"}},
		{"silent-others-unanswered", 3, []string{"UNKNOWN: silent:", "#303", "each member's silence", "\n", "UNKNOWN: silent:", "0.standstill301", "the bot's line at 2027-01-02T11:24:10Z"}},
		{"silent-others-merged-before", 1, []string{"FAIL: silent:", "#303 merged at", "before #301 left"}},
		{"silent-others-merged-before-departure", 1, []string{"FAIL: silent:", "#303 merged at 2027-01-02T11:24:44Z", "before #301 left at 2027-01-02T11:24:50Z"}},
		{"silent-others-merged-during-departure", 3, []string{"UNKNOWN: silent:", "#303 merged at 2027-01-02T11:24:44Z", "between 2027-01-02T11:24:40Z and 2027-01-02T11:24:50Z"}},
		{"silent-others-merged-during-departure-unrelated-link", 3, []string{"UNKNOWN: silent:", "#303 merged at 2027-01-02T11:24:44Z", "between 2027-01-02T11:24:40Z and 2027-01-02T11:25:00Z"}},
		{"silent-unreadable-upper", 3, []string{"UNKNOWN: silent:", "github pull 302"}},
		{"restart-called-after-merge", 1, []string{"FAIL: restart:", "#103", "after it merged"}},
		{"restart-call-intent-before-merge", 1, []string{"FAIL: restart:", "#103", "after it merged"}},
		{"restart-call-straddles-merge", 3, []string{"UNKNOWN: restart:", "#103", "whether the call came after the merge"}},
		{"restart-api-pods-rolled", 3, nil},
		{"restart-merged-twice", 1, []string{"FAIL: restart:", "#101 merged twice"}},
		{"restart-merged-twice-next-day-unread", 1, []string{"FAIL: restart:", "#101 merged twice"}},
		{"restart-merged-twice-row-disputed", 3, []string{"UNKNOWN: restart:", "33 differs between two days"}},
		{"restart-found-done", 3, []string{"UNKNOWN: restart:", "#102", "journal row 2", "found the merge done"}},
		{"restart-call-posted-in-merge-second", 3, []string{"UNKNOWN: restart:", "journal row 31", "whole seconds"}},
		{"restart-call-unanswered-before-merge", 3, []string{"UNKNOWN: restart:", "journal row 31", "cannot tell whether it sent a merge call after the merge"}},
		{"restart-old-pods-no-stop", 3, []string{"UNKNOWN: restart:", "dispatch-0", "no line that it stopped"}},
		{"restart-old-worker-shutdown-only", 3, []string{"UNKNOWN: restart:", "dispatch-2", "no start of it"}},
		{"restart-api-pods-unlabeled", 3, []string{"UNKNOWN: restart:", "dispatch-api-1", "no start of it"}},
		{"restart-merged-twice-intent-before-stop", 1, []string{"FAIL: restart:", "#101 merged twice"}},
		{"restart-merged-twice-old-pod-no-stop", 1, []string{"FAIL: restart:", "#101 merged twice"}},
		{"restart-merged-twice-pass-unlogged", 1, []string{"FAIL: restart:", "#101 merged twice"}},
		{"restart-other-head", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"restart-other-head-next-day-journal-unread", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"restart-other-head-next-day-row-disputed", 1, []string{"FAIL: restart:", "#103 merged at another head"}},
		{"merge405-call-answered-after-window", 3, []string{"UNKNOWN: merge-405:", "#401", "answered by 2027-01-02T12:00:01Z, after the window ends"}},
		{"restart-call-answered-after-window", 3, []string{"UNKNOWN: restart:", "#103", "at 2027-01-02T12:00:01Z, after the window ends"}},
		{"restart-replica-lease-errors", 1, []string{"FAIL: restart:", "lacks a restart during a landing", "dispatch-2"}},
		{"merge405-call-refusal-untimed", 3, []string{"UNKNOWN: merge-405:", "#401's journal row 11", "answered by 2027-01-02T12:00:02Z, after the window ends"}},
		{"restart-call-refusal-untimed", 3, []string{"UNKNOWN: restart:", "#103's journal row 34", "at no recorded time"}},
		{"silent-survivor-found-done", 3, []string{"UNKNOWN: silent:", "#303", "journal row 9", "found the merge done"}},
		{"planted-survivor-found-done", 3, []string{"UNKNOWN: planted:", "#202", "journal row 7", "found the merge done"}},
		{"repo-mixed-case", 3, nil},
		{"silent-page-late-alert-other-line", 3, []string{"UNKNOWN: silent:", "0.standstill301", "the bot's line at 2027-01-02T11:24:45Z"}},
		{"log-foreign-container-copy", 3, nil},
		{"restart-replica-unseen", 3, []string{"UNKNOWN: restart:", "pods of the bot that started during the landing", ": 2 (dispatch-1, dispatch-3)", "ran when it began: 1 (dispatch-0)", "missing from the log"}},
		{"restart-replica-unseen-late-start", 3, []string{"UNKNOWN: restart:", "pods of the bot that started during the landing", ": 2 (dispatch-1, dispatch-3)", "ran when it began: 1 (dispatch-0)", "2027-01-02T12:00:00Z"}},
		{"restart-new-pod-started-before-landing", 3, nil},
		{"log-entry-no-resource-type", 3, []string{"UNKNOWN: restart:", "names no resource type"}},
		{"log-entry-unparseable-other-container", 3, nil},
		{"tree-member-adds-left-file", 3, []string{"UNKNOWN: tree:", "#303", "change/301.txt", "member's own head"}},
		{"tree-member-adds-left-file-changed", 1, []string{"FAIL: tree:", "#303", "change/301.txt"}},
		{"land-run-other-commit", 1, []string{"FAIL: land:", "run 9001 ran at another commit"}},
		{"silent-page-alert-after-read", 1, []string{"FAIL: silent:", "no page", "opened no alert"}},
		{"land-run-passed-after-merge", 1, []string{"FAIL: land:", "run 9001", "before its run passed"}},
		{"planted-comment-other-issue", 1, []string{"FAIL: planted:", "#201", "not on #201's issue"}},
		{"restart-container-restarted-replica-unseen", 3, []string{"UNKNOWN: restart:", "shows 1 (dispatch-0)", "runs 2 worker pods"}},
		{"restart-replicas-unrecorded", 3, []string{"UNKNOWN: restart:", "no count of the bot's worker pods"}},
		{"log-entry-no-type-other-container", 3, nil},
		{"planted-merged-in-until-second", 3, []string{"UNKNOWN: planted:", "#201", "holds only part of that second"}},
		{"staging-started-day-before", 3, []string{"UNKNOWN: merge-405:", "started on 2027-01-01, before 2027-01-02"}},
		{"planted-reason-of-other-departure", 1, []string{"FAIL: planted:", "#201", "gives the bot's reason for not_ready"}},
		{"planted-reason-words-unknown", 3, []string{"UNKNOWN: planted:", "#201", "not the bot's words for failed_alone"}},
		{"restart-merge-in-restart-second", 3, []string{"UNKNOWN: restart:", "#101", "in that second"}},
		{"land-found-done", 3, []string{"UNKNOWN: land:", "#101", "found the merge done"}},
		{"restart-other-container", 3, []string{"UNKNOWN: restart:", "pod dispatch-1", "no start"}},
		{"restart-start-not-completed", 1, []string{"FAIL: restart:", "lacks a restart", "no process of the bot's container"}},
		{"restart-window-on-other-repo", 1, []string{"FAIL: restart:", "lacks a restart during a landing", "merge window on"}},
		{"restart-replica-ran-on", 1, []string{"FAIL: restart:", "lacks a restart during a landing", "dispatch-2"}},
		{"restart-old-pod-silent", 3, []string{"UNKNOWN: restart:", "dispatch-2", "before the landing began"}},
		{"restart-old-pod-no-stop", 3, []string{"UNKNOWN: restart:", "dispatch-2", "no line that it stopped"}},
		{"restart-receipt-untimed", 3, []string{"UNKNOWN: restart:", "#103", "no merge time"}},
		{"restart-merge-before-pod-restart", 3, []string{"UNKNOWN: restart:", "#102", "dispatch-2", "2027-01-02T10:08:10Z"}},
		{"restart-intent-before-stop", 3, []string{"UNKNOWN: restart:", "journal row 2", "#102", "dispatch-2", "until 2027-01-02T10:08:32Z", "2027-01-02T10:08:02Z"}},
		{"restart-intent-in-unit-budget", 3, []string{"UNKNOWN: restart:", "journal row 2", "#102", "dispatch-2", "until 2027-01-02T10:08:15Z", "merge unit"}},
		{"restart-after-staging-ended", 1, []string{"FAIL: restart:", "lacks a restart during a landing"}},
		{"restart-github-not-merged", 1, []string{"FAIL: restart:", "#103", "merged=false"}},
		{"land-group-unstaged-member", 1, []string{"FAIL: land:", "lacks a group that merged whole", "#104"}},
		{"window-ends-before-merge", 1, []string{"FAIL: silent:", "#303 did not merge"}},
		{"missing-land", 1, []string{"FAIL: land:", "lacks a group that merged whole"}},
		{"missing-planted", 1, []string{"FAIL: planted:", "lacks a planted member"}},
		{"missing-405", 1, []string{"FAIL: merge-405:", "lacks a merge call that GitHub refused with 405"}},
		{"missing-silent", 1, []string{"FAIL: silent:", "lacks a member that left"}},
		{"missing-restart", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"missing-restart-old-pod-crashed", 1, []string{"FAIL: restart:", "lacks a restart"}},
		{"missing-restart-staging-unlisted", 3, []string{"UNKNOWN: restart:", "lacks a restart", "019b7d9e-bd7c-7cd4-8c4a-43c385f2cf8d"}},
		{"missing-restart-staging-unlisted-failure-posted", 3, []string{"UNKNOWN: restart:", "lacks a restart", "019b7432-fd3c-76c3-898f-e936d684406a"}},
		{"missing-restart-staging-unlisted-landed", 3, []string{"UNKNOWN: restart:", "lacks a restart", "019b786b-b2ff-70cc-88f6-bace2fe048a3"}},
		{"unreadable-journal", 3, []string{"UNKNOWN:", "Dispatch merge-bot/journal: HTTP 502"}},
		{"unreadable-log", 3, []string{"UNKNOWN:", "Cloud Logging entries:list: HTTP 403"}},
		{"unreadable-commit", 3, []string{"UNKNOWN: tree:", "HTTP 502"}},
		{"log-entries-null", 3, []string{"UNKNOWN: restart:", "entries is null"}},
		{"log-entry-unparseable", 3, []string{"UNKNOWN: restart:", "insertId unparseable"}},
	}
	files, err := filepath.Glob(filepath.Join("testdata", "rehearsal", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("testdata/rehearsal holds no case (%v), so this test enumerated nothing", err)
	}
	expected := map[string]bool{}
	for _, tc := range cases {
		expected[tc.name] = true
	}
	for _, file := range files {
		if name := strings.TrimSuffix(filepath.Base(file), ".json"); !expected[name] {
			t.Errorf("case %s has no expected verdict here", name)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"rehearsal", "--from-file", filepath.Join("testdata", "rehearsal", tc.name+".json")}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.code, text)
			}
			if missing := linesLacking(text, tc.wants); missing != "" {
				t.Errorf("%s:\n%s", missing, text)
			}
			if tc.code != 0 && strings.Contains(stdout.String(), "PASS") {
				t.Errorf("a case that does not pass prints PASS:\n%s", text)
			}
			if tc.code == 3 && strings.Contains(stderr.String(), "FAIL:") {
				t.Errorf("a case that reads UNKNOWN prints FAIL:\n%s", text)
			}
			if tc.wants == nil {
				if problems := unknownLinesDiffer(stderr.String(), goodUnknowns); problems != "" {
					t.Errorf("%s\n%s", problems, text)
				}
			}
		})
	}
}

func linesLacking(output string, wants []string) string {
	groups := [][]string{nil}
	for _, want := range wants {
		if want == "\n" {
			groups = append(groups, nil)
			continue
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], want)
	}
	lines := strings.Split(output, "\n")
	var missing []string
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, group[0]) && !slices.ContainsFunc(group[1:], func(want string) bool { return !strings.Contains(line, want) })
		}) {
			missing = append(missing, fmt.Sprintf("no line starts %q and holds %q", group[0], group[1:]))
		}
	}
	return strings.Join(missing, "; ")
}

// The control of linesLacking: wants that two lines hold between them, and wants in the wrong step,
// are lacking; wants that one line holds are not.
func TestRehearsalLinesLackingMatchesOneLine(t *testing.T) {
	t.Parallel()
	output := "FAIL: tree: #102's merge gives tree a\nFAIL: planted: #202 holds b\n"
	if missing := linesLacking(output, []string{"FAIL: tree:", "#102", "tree a", "\n", "FAIL: planted:", "#202"}); missing != "" {
		t.Errorf("wants the lines hold are lacking: %s", missing)
	}
	for name, wants := range map[string][]string{
		"two lines":  {"FAIL: tree:", "#102", "#202"},
		"other step": {"FAIL: planted:", "#102"},
		"second one": {"FAIL: tree:", "#102", "\n", "FAIL: silent:"},
	} {
		if linesLacking(output, wants) == "" {
			t.Errorf("%s: no want is lacking", name)
		}
	}
}

func unknownLinesDiffer(output string, want [][2]string) string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "UNKNOWN: ") {
			lines = append(lines, line)
		}
	}
	var problems []string
	if len(lines) != len(want) {
		problems = append(problems, fmt.Sprintf("%d UNKNOWN lines, want %d", len(lines), len(want)))
	}
	for _, w := range want {
		n := 0
		for _, line := range lines {
			if strings.HasPrefix(line, w[0]) && strings.Contains(line, w[1]) {
				n++
			}
		}
		if n != 1 {
			problems = append(problems, fmt.Sprintf("%d UNKNOWN lines start %q and hold %q, want 1", n, w[0], w[1]))
		}
	}
	return strings.Join(problems, "; ")
}

// The control of unknownLinesDiffer: a missing line, a second line for one wanted line, and an
// extra line each differ, and the wanted lines alone do not.
func TestRehearsalUnknownLinesDifferFindsEachDifference(t *testing.T) {
	t.Parallel()
	good := "FAIL: nothing\nUNKNOWN: second-run: t-second-run\nUNKNOWN: merge-405: the fault proxy's log\nUNKNOWN: silent: the fault proxy's log\nUNKNOWN: silent: the alert sink's log\n"
	if problems := unknownLinesDiffer(good, goodUnknowns); problems != "" {
		t.Fatalf("the wanted lines differ: %s", problems)
	}
	for name, output := range map[string]string{
		"missing": "UNKNOWN: second-run: t-second-run\nUNKNOWN: merge-405: the fault proxy's log\n",
		"twice":   good + "UNKNOWN: silent: the fault proxy's log again\n",
		"extra":   good + "UNKNOWN: tree: a commit is unread\n",
	} {
		if unknownLinesDiffer(output, goodUnknowns) == "" {
			t.Errorf("%s: no difference found", name)
		}
	}
}

func readRehearsalCase(t *testing.T, name string) rehearsalRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "rehearsal", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	file, g := decodeStrict[rehearsalFile](name, b, true)
	if len(g) > 0 {
		t.Fatal(gapError(g))
	}
	if len(file.Reads) == 0 {
		t.Fatalf("case %s holds no read, so this test enumerated nothing", name)
	}
	return file.rehearsalRecord
}

var standInGitHubRoutes = []struct {
	path *regexp.Regexp
	key  string
}{
	{regexp.MustCompile(`^$`), "github repo"},
	{regexp.MustCompile(`^/pulls/(\d+)$`), "github pull $1"},
	{regexp.MustCompile(`^/issues/(\d+)/events$`), "github issue $1 events"},
	{regexp.MustCompile(`^/issues/(\d+)/comments$`), "github issue $1 comments"},
	{regexp.MustCompile(`^/git/commits/([0-9a-f]+)$`), "github commit $1"},
	{regexp.MustCompile(`^/git/trees/([0-9a-f]+)$`), "github tree $1"},
	{regexp.MustCompile(`^/compare/([0-9a-f]+\.\.\.[A-Za-z0-9._/-]+)$`), "github compare $1"},
	{regexp.MustCompile(`^/actions/runs/(\d+)$`), "github run $1"},
	{regexp.MustCompile(`^/actions/runs/(\d+)/attempts/(\d+)$`), "github run $1 attempt $2"},
	{regexp.MustCompile(`^/actions/runs/(\d+)/attempts/(\d+)/jobs$`), "github run $1 attempt $2 jobs"},
}

var standInComments = regexp.MustCompile(`^/api/v2/issues/([A-Za-z0-9-]+)/comments$`)

func standInKey(t *testing.T, record rehearsalRecord, req *http.Request) string {
	query := req.URL.Query()
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	switch {
	case strings.HasPrefix(req.URL.Path, "/api/v2/merge-bot/"):
		if query.Get("repo") != record.Repo {
			t.Errorf("Dispatch read of %s names repository %q", req.URL, query.Get("repo"))
		}
		route := strings.TrimPrefix(req.URL.Path, "/api/v2/merge-bot/")
		switch by := query.Get("by"); {
		case route == "staging" && by == "ended":
			route = "staging-ended"
		case by != "":
			t.Errorf("Dispatch read of %s names by=%q", req.URL, by)
		}
		return "dispatch " + route + " " + query.Get("day")
	case standInComments.MatchString(req.URL.Path):
		if query.Get("limit") != "200" || query.Get("offset") != "0" {
			t.Errorf("Dispatch read of %s pages as limit %q offset %q", req.URL, query.Get("limit"), query.Get("offset"))
		}
		return "dispatch comments " + standInComments.FindStringSubmatch(req.URL.Path)[1]
	case req.URL.Path == "/v2/entries:list" && req.Method == http.MethodPost:
		b, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(b))
		if !strings.Contains(string(b), "notification_channel_events") {
			return rehearsalLogKey
		}
		var body struct {
			Filter string `json:"filter"`
		}
		_ = json.Unmarshal(b, &body)
		want := rehearsalDeliveriesFilter(record.Log.Project, record.Since.Add(-(landingWaitLimit + landingWaitSlack)), record.Until.Add(deliveryLogWait))
		if body.Filter != want || !strings.Contains(want, `timestamp>="`+stamp(record.Since.Add(-12*time.Minute))+`"`) {
			t.Errorf("the read of failed deliveries asks for %q, want %q", body.Filter, want)
		}
		return rehearsalDeliveriesKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alertPolicies":
		return rehearsalPoliciesKey
	case req.URL.Path == "/v3/projects/theorem-agent-infra/alerts":
		since := stamp(record.Since.Add(-12 * time.Minute))
		filter := query.Get("filter")
		others := []string{
			fmt.Sprintf(`open_time < %q AND state=open`, since),
			fmt.Sprintf(`open_time < %q AND close_time >= %q`, since, since),
		}
		if !strings.HasPrefix(filter, fmt.Sprintf(`open_time >= %q AND open_time <= "`, since)) && !slices.Contains(others, filter) {
			t.Errorf("the alerts read asks for %q, want the alerts opened from %s, or one of %q", filter, since, others)
		}
		return rehearsalAlertsKey
	}
	below, inRepo := strings.CutPrefix(req.URL.Path, "/repos/"+record.Repo)
	if !inRepo || below != "" && !strings.HasPrefix(below, "/") {
		t.Errorf("the live command read %s, outside %s", req.URL, record.Repo)
		return ""
	}
	for _, route := range standInGitHubRoutes {
		if m := route.path.FindStringSubmatchIndex(below); m != nil {
			if strings.HasPrefix(below, "/git/trees/") && query.Get("recursive") != "1" {
				t.Errorf("the tree read %s is not recursive", req.URL)
			}
			return string(route.path.ExpandString(nil, route.key, below, m))
		}
	}
	return ""
}

var recordedStatus = regexp.MustCompile(`HTTP (\d{3})`)

func standInBody(t *testing.T, key string, answer json.RawMessage) []byte {
	t.Helper()
	if key == rehearsalAlertsKey {
		var alerts struct {
			Alerts []json.RawMessage `json:"alerts"`
		}
		if err := json.Unmarshal(answer, &alerts); err != nil || alerts.Alerts == nil {
			t.Fatalf("%s holds no alerts: %s", key, answer)
		}
		body, _ := json.Marshal(map[string]any{"alerts": alerts.Alerts, "totalSize": len(alerts.Alerts)})
		return body
	}
	var pages listPages
	if !strings.HasPrefix(key, "github ") || json.Unmarshal(answer, &pages) != nil || pages.Source == "" || pages.Rows == nil {
		return answer
	}
	if pages.Key == "" {
		body, _ := json.Marshal(pages.Rows)
		return body
	}
	body, _ := json.Marshal(map[string]any{"total_count": pages.Total, pages.Key: pages.Rows})
	return body
}

// The live reads: a stand-in serves each read of a recorded case at the URL the command reads it
// from, with the log in two pages. The live run must judge as the case does, read only what the
// case holds, record each read as the case holds it, and judge its own record the same again.
func TestRehearsalLiveReadsRecordWhatTheStepsAsk(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{
		{"good", 3},
		{"silent-no-warn", 1},
		{"unreadable-journal", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := readRehearsalCase(t, tc.name)
			var mu sync.Mutex
			asked := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				key := standInKey(t, want, req)
				mu.Lock()
				asked[key]++
				if key == rehearsalAlertsKey {
					asked["alerts filter "+req.URL.Query().Get("filter")]++
				}
				mu.Unlock()
				read, recorded := want.Reads[key]
				if key == "" || !recorded {
					http.NotFound(w, req)
					return
				}
				if key == rehearsalLogKey || key == rehearsalPoliciesKey || key == rehearsalAlertsKey || key == rehearsalDeliveriesKey {
					if req.Header.Get("Authorization") != "Bearer stand-in token" {
						t.Errorf("%s was read with Authorization %q", key, req.Header.Get("Authorization"))
					}
				}
				if read.Error != "" {
					status, _ := strconv.Atoi(recordedStatus.FindStringSubmatch(read.Error)[1])
					w.WriteHeader(status)
					return
				}
				body := standInBody(t, key, read.Answer)
				if key == rehearsalLogKey {
					body = standInLogPage(t, req, read.Answer)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			t.Setenv("DISPATCH_TOKEN", "stand-in")
			t.Setenv("GH_TOKEN", "stand-in")
			recordPath := filepath.Join(t.TempDir(), "rehearsal.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"rehearsal", "--repo", want.Repo, "--since", want.Since.Format(time.RFC3339), "--until", want.Until.Format(time.RFC3339),
				"--log-project", want.Log.Project, "--log-cluster", want.Log.Cluster, "--log-namespace", want.Log.Namespace, "--log-container", want.Log.Container, "--log-app", want.Log.App, "--log-replicas", strconv.Itoa(want.Log.Replicas),
				"--github-api", server.URL, "--logging-api", server.URL, "--monitoring-api", server.URL,
				"--google-token-command", "echo 'stand-in token'", "--record", recordPath}, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("live exit %d, want %d:\n%s%s", code, tc.code, stdout.String(), stderr.String())
			}
			got := readRehearsalRecordFile(t, recordPath)
			if len(got.Reads) == 0 {
				t.Fatal("the live run recorded no read")
			}
			mu.Lock()
			defer mu.Unlock()
			if alerts, read := got.Reads[rehearsalAlertsKey]; read && alerts.Error == "" {
				var answer struct {
					ReadAt time.Time `json:"read_at"`
				}
				if err := json.Unmarshal(alerts.Answer, &answer); err != nil {
					t.Fatal(err)
				}
				stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
				bound := fmt.Sprintf(`open_time >= %q AND open_time <= %q`, stamp(want.Since.Add(-12*time.Minute)), stamp(answer.ReadAt))
				if asked["alerts filter "+bound] != 1 {
					t.Errorf("the live run did not read the alerts opened up to its read at %s (%q): %v", stamp(answer.ReadAt), bound, asked)
				}
			}
			for key, read := range got.Reads {
				if asked[key] == 0 {
					t.Errorf("the record holds %q, which the live run did not read", key)
				}
				wantRead, ok := want.Reads[key]
				if !ok {
					t.Errorf("the live run read %q, which case %s does not hold: %s", key, tc.name, read.Error)
					continue
				}
				if key == rehearsalAlertsKey {
					read.Answer = withoutReadAt(t, read.Answer, true)
					wantRead.Answer = withoutReadAt(t, wantRead.Answer, false)
				}
				if read.Error != wantRead.Error || !sameJSON(t, read.Answer, wantRead.Answer) {
					t.Errorf("the live run recorded %q as %s %s, and the case holds %s %s", key, read.Answer, read.Error, wantRead.Answer, wantRead.Error)
				}
			}
			for key, n := range asked {
				if n > 1 && key != rehearsalLogKey && (key != rehearsalAlertsKey || n != 3) {
					t.Errorf("the live run read %q %d times", key, n)
				}
			}
			if _, read := got.Reads[rehearsalAlertsKey]; read && asked[rehearsalAlertsKey] != 3 {
				t.Errorf("the live run read the alerts in %d lists, want 3", asked[rehearsalAlertsKey])
			}
			if lost := lostReads(&want, got.Reads); lost != "" {
				t.Errorf("the live run did not make a read that case %s needs: %s", tc.name, lost)
			}
			live, liveErr := stdout.String(), stderr.String()
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"rehearsal", "--from-file", recordPath}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("the replay of the live record exits %d, want %d:\n%s%s", replay, tc.code, stdout.String(), stderr.String())
			}
			if stdout.String() != live || stderr.String() != liveErr {
				t.Errorf("the replay of the live record prints:\n%s%s\nand the live run printed:\n%s%s", stdout.String(), stderr.String(), live, liveErr)
			}
		})
	}
}

func withoutReadAt(t *testing.T, answer json.RawMessage, must bool) json.RawMessage {
	t.Helper()
	var alerts map[string]json.RawMessage
	if err := json.Unmarshal(answer, &alerts); err != nil {
		t.Fatalf("the alerts answer is no JSON object: %s", answer)
	}
	var at time.Time
	if err := json.Unmarshal(alerts["read_at"], &at); must && (err != nil || at.IsZero() || at.After(time.Now())) {
		t.Errorf("the live run's alerts answer holds read_at %s, not the time it read them at", alerts["read_at"])
	}
	delete(alerts, "read_at")
	out, _ := json.Marshal(alerts)
	return out
}

// A record of one repository, replayed with --repo naming another, is no record of that repository:
// it reads UNKNOWN, and none of its failures is printed as the other repository's. The same case
// replayed with its own repository fails.
func TestRehearsalReplayOfAnotherRepositoryIsUnknown(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "rehearsal", "missing-405.json")
	for _, tc := range []struct {
		repo string
		code int
		want string
	}{
		{"cybermonklabs/merge-queue-spike", 1, "FAIL: merge-405:"},
		{"acme/other", 3, `UNKNOWN: --repo="acme/other" differs from recorded "cybermonklabs/merge-queue-spike"`},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"rehearsal", "--from-file", path, "--repo", tc.repo}, &stdout, &stderr)
		if code != tc.code || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("--repo %s: exit %d, want %d with %q:\n%s", tc.repo, code, tc.code, tc.want, stderr.String())
		}
		if tc.code == 3 && strings.Contains(stderr.String(), "FAIL:") {
			t.Errorf("--repo %s prints a failure of the record's repository:\n%s", tc.repo, stderr.String())
		}
	}
}

func TestRehearsalReplayFlagsMustNameTheRecord(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "rehearsal", "missing-405.json")
	r := readRehearsalCase(t, "missing-405")
	since, until := r.Since.Format(time.RFC3339), r.Until.Format(time.RFC3339)
	noApp := rehearsalCaseWithoutApp(t, "missing-405", "")
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"own values", []string{"--from-file", path, "--since", since, "--until", until, "--log-project", r.Log.Project, "--log-cluster", r.Log.Cluster,
			"--log-namespace", r.Log.Namespace, "--log-container", r.Log.Container, "--log-app", r.Log.App, "--log-replicas", strconv.Itoa(r.Log.Replicas)}, 1, "FAIL: merge-405:"},
		{"another since", []string{"--from-file", path, "--since", r.Since.Add(time.Hour).Format(time.RFC3339)}, 3, "UNKNOWN: --since="},
		{"another until", []string{"--from-file", path, "--until", r.Until.Add(-time.Hour).Format(time.RFC3339)}, 3, "UNKNOWN: --until="},
		{"another project", []string{"--from-file", path, "--log-project", "other-project"}, 3, `UNKNOWN: --log-project="other-project" differs from recorded`},
		{"another cluster", []string{"--from-file", path, "--log-cluster", "other-cluster"}, 3, `UNKNOWN: --log-cluster="other-cluster" differs from recorded`},
		{"another namespace", []string{"--from-file", path, "--log-namespace", "other-namespace"}, 3, `UNKNOWN: --log-namespace="other-namespace" differs from recorded`},
		{"another container", []string{"--from-file", path, "--log-container", "other-container"}, 3, `UNKNOWN: --log-container="other-container" differs from recorded`},
		{"another app", []string{"--from-file", path, "--log-app", "dispatch"}, 3, `UNKNOWN: --log-app="dispatch" differs from recorded`},
		{"an empty app", []string{"--from-file", path, "--log-app="}, 2, "--log-app is empty"},
		{"another count of worker pods", []string{"--from-file", path, "--log-replicas", "3"}, 3, "UNKNOWN: --log-replicas=3 differs from recorded 2"},
		{"no worker pods", []string{"--from-file", path, "--log-replicas", "0"}, 2, "--log-replicas must be 1 or more"},
		{"an empty since", []string{"--from-file", path, "--since="}, 2, "--since is empty"},
		{"a since that is no time", []string{"--from-file", path, "--since", "yesterday"}, 2, "--since must be an RFC 3339 time"},
		{"a record with no app", []string{"--from-file", noApp}, 3, "UNKNOWN: the record holds no app label of the bot's worker pods, so its replay needs --log-app"},
		{"a record with no app, given its app", []string{"--from-file", noApp, "--log-app", r.Log.App}, 1, "FAIL: merge-405:"},
		{"a live run with no log flags", []string{"--repo", r.Repo, "--since", since, "--until", until}, 2,
			"--log-project, --log-cluster, --log-namespace, --log-container and --log-app must name the bot's log and its worker pods"},
		{"a live run with no count of worker pods", []string{"--repo", r.Repo, "--since", since, "--until", until, "--log-project", r.Log.Project, "--log-cluster", r.Log.Cluster,
			"--log-namespace", r.Log.Namespace, "--log-container", r.Log.Container, "--log-app", r.Log.App}, 2, "--log-replicas must give the number of the bot's worker pods"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"rehearsal"}, tc.args...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d, want %d with %q:\n%s%s", code, tc.code, tc.want, stdout.String(), stderr.String())
			}
			if tc.code != 1 && strings.Contains(stderr.String(), "FAIL:") {
				t.Errorf("a replay that does not judge the record prints a failure:\n%s", stderr.String())
			}
		})
	}
}

func rehearsalCaseWithoutApp(t *testing.T, name, readError string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "rehearsal", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record, source map[string]json.RawMessage
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(record["log"], &source); err != nil || source["app"] == nil {
		t.Fatalf("UNKNOWN: %s's log source names no app to remove (%v): %s", name, err, record["log"])
	}
	delete(source, "app")
	if record["log"], err = json.Marshal(source); err != nil {
		t.Fatal(err)
	}
	if readError != "" {
		if record["read_error"], err = json.Marshal(readError); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), name+"-no-app.json")
	if b, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func recordedLogSource(t *testing.T, path string) json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(b, &record); err != nil || record["log"] == nil {
		t.Fatalf("%s holds no log source (%v)", path, err)
	}
	return record["log"]
}

func TestRehearsalReplayRecordsTheRecordNotItsFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, readError string
		args            []string
		code            int
		want            string
	}{
		{"another repository", "", []string{"--log-app", "dispatch", "--repo", "acme/other"}, 3, `UNKNOWN: --repo="acme/other" differs from recorded`},
		{"its app", "", []string{"--log-app", "dispatch-worker"}, 1, "FAIL: merge-405:"},
		{"its app beside a read error", "context canceled", []string{"--log-app", "dispatch-worker"}, 1, "UNKNOWN: context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := rehearsalCaseWithoutApp(t, "missing-405", tc.readError)
			copyPath := filepath.Join(t.TempDir(), "copy.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"rehearsal", "--from-file", path, "--record", copyPath}, tc.args...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, want %d with %q:\n%s%s", code, tc.code, tc.want, stdout.String(), stderr.String())
			}
			if original, copied := recordedLogSource(t, path), recordedLogSource(t, copyPath); !sameJSON(t, original, copied) {
				t.Errorf("the copy holds log source %s, and the record it replays holds %s: a flag is no recorded value", copied, original)
			}
		})
	}
}

func standInLogPage(t *testing.T, req *http.Request, answer json.RawMessage) []byte {
	t.Helper()
	b, _ := io.ReadAll(req.Body)
	var body struct {
		ResourceNames []string `json:"resourceNames"`
		Filter        string   `json:"filter"`
		PageToken     string   `json:"pageToken"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		t.Errorf("the log read sends %s", b)
	}
	if !slices.Equal(body.ResourceNames, []string{"projects/theorem-agent-infra"}) || !strings.Contains(body.Filter, `resource.labels.container_name="envoy-dispatch"`) ||
		!strings.Contains(body.Filter, fmt.Sprintf("jsonPayload.message=%q", rehearsalStandstill)) {
		t.Errorf("the log read asks for %s", b)
	}
	if body.PageToken == "" {
		return []byte(`{"nextPageToken":"second"}`)
	}
	if body.PageToken != "second" {
		t.Errorf("the log read names page token %q", body.PageToken)
	}
	return answer
}

func lostReads(r *rehearsalRecord, kept map[string]rehearsalRead) string {
	only := *r
	only.Reads = map[string]rehearsalRead{}
	for key, read := range r.Reads {
		if _, ok := kept[key]; ok {
			only.Reads[key] = read
		}
	}
	all, some := checkRehearsal(r, options{}), checkRehearsal(&only, options{})
	for _, lines := range [][2][]string{{all.failures, some.failures}, {all.unknown, some.unknown}, {all.summary, some.summary}} {
		for i := range max(len(lines[0]), len(lines[1])) {
			var a, b string
			if i < len(lines[0]) {
				a = lines[0][i]
			}
			if i < len(lines[1]) {
				b = lines[1][i]
			}
			if a != b {
				return fmt.Sprintf("on all reads %q, on the reads kept %q", a, b)
			}
		}
	}
	return ""
}

// lostReads names no line where the reads kept are all the record's, and names one where they lack
// a read a step needs.
func TestRehearsalLostReadsFindsAMissingRead(t *testing.T) {
	t.Parallel()
	r := readRehearsalCase(t, "good")
	if lost := lostReads(&r, r.Reads); lost != "" {
		t.Errorf("good on all its reads differs from itself: %s", lost)
	}
	kept := map[string]rehearsalRead{}
	for key, read := range r.Reads {
		if key != rehearsalLogKey {
			kept[key] = read
		}
	}
	if lost := lostReads(&r, kept); lost == "" {
		t.Error("good without its log reads as on all its reads")
	}
}

func TestRehearsalRecordedCasesHoldEveryReadTheStepsAsk(t *testing.T) {
	t.Parallel()
	good := readRehearsalCase(t, "good")
	delete(good.Reads, rehearsalLogKey)
	if _, wanted := judgeRehearsal(&good); !slices.Contains(wanted, rehearsalLogKey) {
		t.Errorf("good without its log read asks for %q, not for it", wanted)
	}
	files, err := filepath.Glob(filepath.Join("testdata", "rehearsal", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("testdata/rehearsal holds no case (%v), so this test enumerated nothing", err)
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		record, g := decodeStrict[rehearsalFile](file, b, true)
		if len(g) > 0 {
			t.Fatal(gapError(g))
		}
		if _, wanted := judgeRehearsal(&record.rehearsalRecord); len(wanted) > 0 || record.ReadError != "" {
			t.Errorf("%s holds read_error %q, and its steps still ask for %q: the collector reads or fails each key the steps ask for before it asks again", filepath.Base(file), record.ReadError, wanted)
		}
	}
}

func collectorRounds(t *testing.T, r rehearsalRecord) [][]string {
	t.Helper()
	sim := r
	sim.Reads = map[string]rehearsalRead{}
	var rounds [][]string
	for len(rounds) < rehearsalRounds {
		_, wanted := judgeRehearsal(&sim)
		if len(wanted) == 0 {
			return rounds
		}
		rounds = append(rounds, wanted)
		for _, key := range wanted {
			read, ok := r.Reads[key]
			if !ok {
				t.Fatalf("round %d asks for %q, which the case does not hold", len(rounds), key)
			}
			sim.Reads[key] = read
		}
	}
	t.Fatalf("the steps still ask for reads after %d rounds", rehearsalRounds)
	return nil
}

func stopKeyKeepingVerdict(t *testing.T, r rehearsalRecord, rounds [][]string, code int) (string, []string) {
	t.Helper()
	last := rounds[len(rounds)-1]
	for i := len(last) - 1; i >= 0; i-- {
		stopped := r
		stopped.Reads = map[string]rehearsalRead{}
		for _, round := range rounds {
			for _, key := range round {
				stopped.Reads[key] = r.Reads[key]
			}
		}
		for _, key := range last[i:] {
			stopped.Reads[key] = rehearsalRead{Error: "stand-in: context canceled"}
		}
		out, _ := judgeRehearsal(&stopped)
		if (code == 1) == (len(out.failures) > 0) {
			return last[i], last[i:]
		}
	}
	t.Fatalf("UNKNOWN: no read of the last round %q can end the live run and keep exit %d", last, code)
	return "", nil
}

func TestRehearsalLiveReadStopsWhenItsContextEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"good", 3, ""},
		{"tree-merge-not-on-main", 1, "FAIL: tree:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := readRehearsalCase(t, tc.name)
			rounds := collectorRounds(t, want)
			stopKey, failed := stopKeyKeepingVerdict(t, want, rounds, tc.code)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var mu sync.Mutex
			stops := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				key := standInKey(t, want, req)
				if key == stopKey {
					mu.Lock()
					stops++
					mu.Unlock()
					cancel()
					select {
					case <-req.Context().Done():
					case <-time.After(10 * time.Second):
					}
					return
				}
				read, recorded := want.Reads[key]
				if key == "" || !recorded {
					http.NotFound(w, req)
					return
				}
				if read.Error != "" {
					status, _ := strconv.Atoi(recordedStatus.FindStringSubmatch(read.Error)[1])
					w.WriteHeader(status)
					return
				}
				body := standInBody(t, key, read.Answer)
				if key == rehearsalLogKey {
					body = standInLogPage(t, req, read.Answer)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			t.Setenv("DISPATCH_TOKEN", "stand-in")
			t.Setenv("GH_TOKEN", "stand-in")
			recordPath := filepath.Join(t.TempDir(), "rehearsal.json")
			var stdout, stderr bytes.Buffer
			code := run(ctx, []string{"rehearsal", "--repo", want.Repo, "--since", want.Since.Format(time.RFC3339), "--until", want.Until.Format(time.RFC3339),
				"--log-project", want.Log.Project, "--log-cluster", want.Log.Cluster, "--log-namespace", want.Log.Namespace, "--log-container", want.Log.Container, "--log-app", want.Log.App, "--log-replicas", strconv.Itoa(want.Log.Replicas),
				"--github-api", server.URL, "--logging-api", server.URL, "--monitoring-api", server.URL,
				"--google-token-command", "echo 'stand-in token'", "--record", recordPath}, &stdout, &stderr)
			live, liveErr := stdout.String(), stderr.String()
			mu.Lock()
			asked := stops
			mu.Unlock()
			if asked == 0 {
				t.Fatalf("UNKNOWN: the live run never read %q, so its context did not end there:\n%s%s", stopKey, live, liveErr)
			}
			if code != tc.code || !strings.Contains(liveErr, "UNKNOWN: context canceled\n") {
				t.Fatalf("live exit %d, want %d with the read error:\n%s%s", code, tc.code, live, liveErr)
			}
			if tc.want == "" && strings.Contains(liveErr, "FAIL:") || tc.want != "" && !strings.Contains(liveErr, tc.want) {
				t.Errorf("want %q in the failures:\n%s", tc.want, liveErr)
			}
			b, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			got, g := decodeStrict[rehearsalFile](recordPath, b, true)
			if len(g) > 0 {
				t.Fatal(gapError(g))
			}
			if got.ReadError != "context canceled" {
				t.Errorf("the record holds read_error %q, want the context's end", got.ReadError)
			}
			for _, round := range rounds {
				for _, key := range round {
					read, ok := got.Reads[key]
					switch {
					case !ok:
						t.Errorf("the record lacks %q, which the collector asked for before it stopped", key)
					case slices.Contains(failed, key) && read.Error == "":
						t.Errorf("the record holds %q as read, after the context ended", key)
					case !slices.Contains(failed, key) && read.Error != want.Reads[key].Error:
						t.Errorf("the record holds %q with error %q, and the case holds it with error %q", key, read.Error, want.Reads[key].Error)
					}
				}
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"rehearsal", "--from-file", recordPath}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("the replay of the stopped record exits %d, want %d:\n%s%s", replay, tc.code, stdout.String(), stderr.String())
			}
			if stdout.String() != live || stderr.String() != liveErr {
				t.Errorf("the replay of the stopped record prints:\n%s%s\nand the live run printed:\n%s%s", stdout.String(), stderr.String(), live, liveErr)
			}
		})
	}
}

func readRehearsalRecordFile(t *testing.T, path string) rehearsalRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	file, g := decodeStrict[rehearsalFile](path, b, true)
	if len(g) > 0 {
		t.Fatal(gapError(g))
	}
	if file.ReadError != "" {
		t.Fatalf("the live run stopped: %s", file.ReadError)
	}
	return file.rehearsalRecord
}

func sameJSON(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// A repository may be named compare: a read of its pull request is the pull request, and only the
// compare route keeps a compare's trimmed answer.
func TestRehearsalReadsARepositoryNamedCompare(t *testing.T) {
	t.Parallel()
	const base = "0123456789abcdef0123456789abcdef01234567"
	const pull = `{"number":1,"files":[{"filename":"a"}],"state":"open"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/repos/acme/compare/pulls/1":
			_, _ = io.WriteString(w, pull)
		case "/repos/acme/compare/compare/" + base + "...main":
			_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0,"files":[{"filename":"a","patch":"+x"}],"commits":[{"sha":"`+base+`"}]}`)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	c := &apiClient{http: server.Client(), github: server.URL}
	r := &rehearsalRecord{Repo: "acme/compare"}
	got, err := readRehearsalKey(t.Context(), c, nil, r, "github pull 1")
	if err != nil || !sameJSON(t, got, json.RawMessage(pull)) {
		t.Errorf("github pull 1 of acme/compare read %s, %v; want the pull request %s", got, err, pull)
	}
	got, err = readRehearsalKey(t.Context(), c, nil, r, "github compare "+base+"...main")
	if want := `{"status":"ahead","ahead_by":1,"behind_by":0}`; err != nil || !sameJSON(t, got, json.RawMessage(want)) {
		t.Errorf("the compare read %s, %v; want %s", got, err, want)
	}
}

// The log read names the bot's container from the record, and the window's bounds to the
// fraction of a second.
func TestRehearsalLogFilterNamesTheSourceAndExactBounds(t *testing.T) {
	t.Parallel()
	since := time.Date(2027, 1, 2, 10, 0, 0, 500_000_000, time.UTC)
	filter := rehearsalLogFilter(rehearsalLogSource{Project: "p", Cluster: "c", Namespace: "n", Container: "k"}, since, since.Add(time.Hour))
	for _, want := range []string{`resource.labels.project_id="p"`, `resource.labels.cluster_name="c"`, `resource.labels.namespace_name="n"`,
		`resource.labels.container_name="k"`, `timestamp>="2027-01-02T10:00:00.5Z"`, `timestamp<="2027-01-02T11:00:00.5Z"`} {
		if !strings.Contains(filter, want) {
			t.Errorf("the filter lacks %s: %s", want, filter)
		}
	}
}

func TestRehearsalLogReadKeepsEachTryOfTheWindowLease(t *testing.T) {
	t.Parallel()
	since := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	filter := rehearsalLogFilter(rehearsalLogSource{Project: "p", Cluster: "c", Namespace: "n", Container: "k"}, since, since.Add(time.Hour))
	for _, message := range []string{"dispatch duty: leased pass ran", "dispatch duty: leased pass skipped", "dispatch duty: take the lease",
		"dispatch duty: read the loop's last pass", "dispatch duty: advance the lease's generation"} {
		for _, want := range []string{fmt.Sprintf("(jsonPayload.message=%q AND jsonPayload.lease=%q)", message, "merge-window"),
			fmt.Sprintf("(textPayload:%q AND textPayload:%q)", `msg="`+message+`"`, "lease=merge-window")} {
			if !strings.Contains(filter, want) {
				t.Errorf("the log read drops %s: %s", want, filter)
			}
		}
	}
}

func TestRehearsalReplayReadsOnlyTheLinesTheLiveReadKeeps(t *testing.T) {
	t.Parallel()
	r := readRehearsalCase(t, "good")
	var log map[string]json.RawMessage
	var entries []json.RawMessage
	if err := json.Unmarshal(r.Reads[rehearsalLogKey].Answer, &log); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(log["entries"], &entries); err != nil || len(entries) == 0 {
		t.Fatalf("case good holds no log entries (%v)", err)
	}
	for _, e := range []struct{ pod, severity, message, lease, project, container string }{
		{"dispatch-7", "ERROR", "dispatch duty: take the lease", "merge-window", "", ""},
		{"dispatch-8", "ERROR", "dispatch duty: take the lease", "another-loop", "", ""},
		{"dispatch-9", "ERROR", "dispatch: merge window: journal Dispatch's recorded changes", "", "", ""},
		{"dispatch-10", "ERROR", "dispatch duty: take the lease", "merge-window", "", "envoy-other"},
		{"dispatch-11", "ERROR", "dispatch duty: take the lease", "merge-window", "another-project", ""},
	} {
		payload := map[string]string{"message": e.message}
		if e.lease != "" {
			payload["lease"] = e.lease
		}
		entry, err := json.Marshal(map[string]any{"logName": "projects/" + r.Log.Project + "/logs/stdout", "timestamp": "2027-01-02T10:30:00Z", "severity": e.severity,
			"insertId": e.pod, "labels": map[string]string{"k8s-pod/app": r.Log.App}, "jsonPayload": payload,
			"resource": map[string]any{"type": "k8s_container", "labels": map[string]string{"project_id": cmp.Or(e.project, r.Log.Project), "cluster_name": r.Log.Cluster,
				"namespace_name": r.Log.Namespace, "container_name": cmp.Or(e.container, r.Log.Container), "pod_name": e.pod}}})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	log["entries"], _ = json.Marshal(entries)
	answer, _ := json.Marshal(log)
	r.Reads[rehearsalLogKey] = rehearsalRead{Answer: answer}
	v := &rehearsalView{reads: &rehearsalReads{record: &r, asked: map[string]bool{}, cache: map[string]any{}}, repo: r.Repo, since: r.Since.UTC(), until: r.Until.UTC(),
		days: rehearsalDays(r.Since, r.Until), log: r.Log}
	lines, err := v.lines()
	if err != nil {
		t.Fatal(err)
	}
	pods := map[string]bool{}
	for _, l := range lines {
		pods[l.labels["pod_name"]] = true
	}
	if !pods["dispatch-7"] {
		t.Error("the replay drops a failed try of the merge window's lease, which the live read keeps")
	}
	for _, pod := range []string{"dispatch-8", "dispatch-9", "dispatch-10", "dispatch-11"} {
		if pods[pod] {
			t.Errorf("the replay keeps the line of %s, which the live read does not return", pod)
		}
	}
}

// A Google list whose list key is null is no list: it reads as an error, where an empty list reads
// as no rows. A list whose last page holds rows, and whose pages hold fewer rows than Cloud Monitoring's
// estimate of its size, may be partial and reads as an error; an empty last page with no next page ends a whole list.
func TestRehearsalGooglePagesRefusesANullList(t *testing.T) {
	t.Parallel()
	page := func(body string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(body), nil }
	}
	if _, err := googlePages("list", "entries", page(`{"entries":null}`)); err == nil {
		t.Error("a null list reads with no error")
	}
	if got, err := googlePages("list", "entries", page(`{"entries":[]}`)); err != nil || string(got) != `{"entries":[]}` {
		t.Errorf("an empty list reads %s, %v", got, err)
	}
	if got, err := googlePages("list", "alerts", page(`{"alerts":[],"totalSize":3}`)); err != nil || string(got) != `{"alerts":[]}` {
		t.Errorf("a list estimated at 3 rows whose only page is empty and names no next page reads %s, %v", got, err)
	}
	if _, err := googlePages("list", "alerts", page(`{"alerts":[{"name":"a"}],"totalSize":3}`)); err == nil {
		t.Error("a list estimated at 3 rows whose last page holds 1 reads with no error")
	}
	byToken := func(bodies map[string]string) func(string) ([]byte, error) {
		return func(token string) ([]byte, error) { return []byte(bodies[token]), nil }
	}
	if got, err := googlePages("list", "alerts", byToken(map[string]string{"": `{"alerts":[{"name":"a"}],"totalSize":2,"nextPageToken":"t"}`, "t": `{"totalSize":2}`})); err != nil || string(got) != `{"alerts":[{"name":"a"}]}` {
		t.Errorf("a list whose last page is empty and names no next page reads %s, %v", got, err)
	}
	if got, err := googlePages("list", "alerts", page(`{"alerts":[{"name":"a"}],"totalSize":1}`)); err != nil || string(got) != `{"alerts":[{"name":"a"}]}` {
		t.Errorf("a whole list of 1 row reads %s, %v", got, err)
	}
	if got, err := googlePages("list", "alerts", page(`{"alerts":[{"name":"a"},{"name":"b"}],"totalSize":1}`)); err != nil || string(got) != `{"alerts":[{"name":"a"},{"name":"b"}]}` {
		t.Errorf("a list of 2 rows estimated at 1 reads %s, %v", got, err)
	}
}

// A read answers for the object it names, each part once: GitHub's answer for another pull request,
// a tree that holds one path twice, and a list of comments that holds one comment twice are no
// answer.
func TestRehearsalReadsRefuseInconsistentAnswers(t *testing.T) {
	t.Parallel()
	const sha = "1111111111111111111111111111111111111111"
	comment := `{"id":7,"user":{"login":"l","type":"Bot"},"body":"b","created_at":"2027-01-02T10:00:00Z"}`
	record := &rehearsalRecord{Reads: map[string]rehearsalRead{
		"github pull 5": {Answer: json.RawMessage(`{"number":6,"merged":false,"merged_at":null,"merge_commit_sha":null,"head":{"sha":"a","ref":"b"},"base":{"ref":"main"}}`)},
		"github tree " + sha: {Answer: json.RawMessage(`{"sha":"` + sha + `","truncated":false,"tree":[` +
			`{"path":"a","mode":"100644","type":"blob","sha":"` + sha + `"},{"path":"a","mode":"100755","type":"blob","sha":"` + sha + `"}]}`)},
		"github issue 5 comments": {Answer: json.RawMessage(`{"source":"/repos/o/r/issues/5/comments","rows":[` + comment + `,` + comment + `],"total_count":null,"pages":1}`)},
	}}
	v := &rehearsalView{reads: &rehearsalReads{record: record, asked: map[string]bool{}, cache: map[string]any{}}}
	if _, err := v.pull(5); err == nil || !strings.Contains(err.Error(), "pull request 6") {
		t.Errorf("GitHub's answer for pull request 6 reads as #5's: %v", err)
	}
	if _, err := v.treeFiles(sha); err == nil || !strings.Contains(err.Error(), "a twice") {
		t.Errorf("a tree that holds a twice reads: %v", err)
	}
	if _, err := v.pullComments(5); err == nil || !strings.Contains(err.Error(), "7 twice") {
		t.Errorf("a list that holds comment 7 twice reads: %v", err)
	}
}

func schemaMismatches(name string, schema publishedSchema, typ reflect.Type) []string {
	var out []string
	for _, field := range strictFields(typ) {
		raw, published := schema.Properties[field.name]
		if !published {
			out = append(out, fmt.Sprintf("%s does not hold %s, which the rehearsal reads", name, field.name))
			continue
		}
		if !field.optional && !slices.Contains(schema.Required, field.name) {
			out = append(out, fmt.Sprintf("the rehearsal requires %s.%s, which the schema does not require", name, field.name))
		}
		var property struct {
			Type json.RawMessage `json:"type"`
		}
		_ = json.Unmarshal(raw, &property)
		nullable := strings.Contains(string(property.Type), `"null"`)
		if pointer := field.typ.Kind() == reflect.Pointer; nullable != pointer {
			out = append(out, fmt.Sprintf("%s.%s has type %s, and the shape reads it as %s", name, field.name, property.Type, field.typ))
		}
	}
	return out
}

func TestRehearsalShapesHoldDispatchsPublishedSchemas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"MergeBotStagingsV2", reflect.TypeFor[rehearsalStagings]()},
		{"MergeBotStagingV2", reflect.TypeFor[rehearsalStaging]()},
		{"MergeBotMemberV2", reflect.TypeFor[rehearsalMember]()},
		{"MergeBotStagingPushV2", reflect.TypeFor[rehearsalPush]()},
		{"MergeBotStagingLeftV2", reflect.TypeFor[rehearsalLeft]()},
		{"MergeBotJournalV2", reflect.TypeFor[rehearsalJournal]()},
		{"MergeBotJournalEntryV2", reflect.TypeFor[rehearsalEntry]()},
		{"MergeBotJournalLayerV2", reflect.TypeFor[rehearsalLayer]()},
		{"MergeBotGroupsV2", reflect.TypeFor[rehearsalGroups]()},
		{"MergeBotGroupV2", reflect.TypeFor[rehearsalGroup]()},
		{"PageOfShapedComment", reflect.TypeFor[rehearsalDispatchComments]()},
		{"CommentWithTrees", reflect.TypeFor[rehearsalDispatchComment]()},
		{"Actor", reflect.TypeFor[rehearsalActor]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			if problems := schemaMismatches(tc.schema, readPublishedSchema(t, tc.schema), tc.typ); len(problems) > 0 {
				t.Fatal(strings.Join(problems, "\n"))
			}
		})
	}
}

// The control of the schema test: a shape with a field the schema lacks, a nullable field read as
// a value, and a field the schema does not require read as required each give a mismatch.
func TestRehearsalSchemaTestFindsAMismatch(t *testing.T) {
	t.Parallel()
	type wrongEntry struct {
		openObject
		RefusedAt time.Time `json:"refused_at"`
		Invented  string    `json:"invented"`
	}
	type wrongLayer struct {
		openObject
		LandedAt time.Time `json:"landed_at"`
	}
	type wrongEntryDrain struct {
		openObject
		DrainID string `json:"drain_id"`
	}
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
		want   []string
	}{
		{"MergeBotJournalEntryV2", reflect.TypeFor[wrongEntry](), []string{"refused_at has type", "does not hold invented"}},
		{"MergeBotJournalLayerV2", reflect.TypeFor[wrongLayer](), []string{"landed_at has type"}},
		{"MergeBotJournalEntryV2", reflect.TypeFor[wrongEntryDrain](), []string{"requires MergeBotJournalEntryV2.drain_id, which the schema does not require"}},
	} {
		problems := strings.Join(schemaMismatches(tc.schema, readPublishedSchema(t, tc.schema), tc.typ), "\n")
		for _, want := range tc.want {
			if !strings.Contains(problems, want) {
				t.Errorf("%s: the mismatches lack %q:\n%s", tc.schema, want, problems)
			}
		}
	}
}

// The comments of an issue come in pages of 200. A page that answers for another offset, or that
// repeats a comment of an earlier page, is no part of one list: the read stops with an error.
func TestRehearsalDispatchCommentsRefusesInconsistentPages(t *testing.T) {
	t.Parallel()
	comment := func(i int) map[string]any { return map[string]any{"id": fmt.Sprintf("c%d", i), "body": "note"} }
	for _, tc := range []struct {
		name  string
		page  func(offset int) (int, []map[string]any)
		wants string
	}{
		{"whole", func(offset int) (int, []map[string]any) { return offset, nil }, ""},
		{"other offset", func(offset int) (int, []map[string]any) { return map[bool]int{true: 150, false: 0}[offset == 200], nil }, "offset 150"},
		{"repeated comment", func(offset int) (int, []map[string]any) {
			if offset == 200 {
				return offset, []map[string]any{comment(199)}
			}
			return offset, nil
		}, "c199 twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				offset, _ := strconv.Atoi(req.URL.Query().Get("offset"))
				answered, items := tc.page(offset)
				if items == nil {
					for i := offset; i < min(offset+200, 250); i++ {
						items = append(items, comment(i))
					}
				}
				for len(items) < min(200, 250-offset) {
					items = append(items, comment(1000+len(items)))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": 250, "limit": 200, "offset": answered})
			}))
			defer server.Close()
			c := &apiClient{http: server.Client(), dispatch: server.URL, dispatchToken: "stand-in"}
			got, err := readDispatchComments(t.Context(), c, "RHR-1")
			if tc.wants == "" {
				var page struct {
					Items []json.RawMessage `json:"items"`
				}
				if err != nil || json.Unmarshal(got, &page) != nil || len(page.Items) != 250 {
					t.Fatalf("the whole list read %d comments, %v", len(page.Items), err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("the read gave %v, want an error naming %q", err, tc.wants)
			}
		})
	}
}

// A policy's log condition matches a line only where it is the production filter of the line's
// resource, level and message: that filter of the stand-still policy matches the bot's WARN line;
// the same filter for another container, with another clause, or negated names the line and does
// not match it; and a filter for another message does not name it.
func TestRehearsalPolicyMatchesTheLineAndItsResource(t *testing.T) {
	t.Parallel()
	filter := func(container, message string) rehearsalPolicy {
		return rehearsalPolicy{Name: "p", Conditions: []rehearsalCondition{{MatchedLog: &rehearsalMatchedLog{Filter: fmt.Sprintf(
			`resource.type="k8s_container" AND resource.labels.project_id="theorem-agent-infra" AND resource.labels.cluster_name="dispatch" AND `+
				`resource.labels.namespace_name="dispatch" AND resource.labels.container_name=%q AND `+
				`(textPayload=~"^time=[^ ]+ level=WARN msg=\"%s\" " OR (severity="WARNING" AND jsonPayload.message=%q))`, container, message, message)}}}}
	}
	extend := func(p rehearsalPolicy, before, after string) rehearsalPolicy {
		return rehearsalPolicy{Name: p.Name, Conditions: []rehearsalCondition{{MatchedLog: &rehearsalMatchedLog{Filter: before + p.Conditions[0].MatchedLog.Filter + after}}}}
	}
	line := rehearsalLine{level: "WARNING", message: rehearsalStandstill, labels: map[string]string{
		"project_id": "theorem-agent-infra", "cluster_name": "dispatch", "namespace_name": "dispatch", "container_name": "envoy-dispatch", "pod_name": "dispatch-1"}}
	for _, tc := range []struct {
		name           string
		policy         rehearsalPolicy
		names, matches bool
	}{
		{"production", filter("envoy-dispatch", rehearsalStandstill), true, true},
		{"other container", filter("different", rehearsalStandstill), true, false},
		{"other message", filter("envoy-dispatch", rehearsalUntested), false, false},
		{"another clause", extend(filter("envoy-dispatch", rehearsalStandstill), "", ` AND NOT jsonPayload.member="301"`), true, false},
		{"negated", extend(filter("envoy-dispatch", rehearsalStandstill), "NOT (", ")"), true, false},
	} {
		if names, matches := tc.policy.matches(line); names != tc.names || matches != tc.matches {
			t.Errorf("%s: names %t and matches %t, want %t and %t", tc.name, names, matches, tc.names, tc.matches)
		}
	}
}
