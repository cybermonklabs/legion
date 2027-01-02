package issues

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEveryEventTypeIsOnceAWriteOrNone(t *testing.T) {
	t.Parallel()
	decided := map[string]int{}
	for _, kind := range slices.Concat(timelineWriteTypes, timelineNoWriteTypes) {
		decided[kind]++
	}
	var undecided, unknown, twice []string
	for _, kind := range contracts.DispatchEventTypes {
		if decided[kind] == 0 {
			undecided = append(undecided, kind)
		}
	}
	for kind, times := range decided {
		if !slices.Contains(contracts.DispatchEventTypes, kind) {
			unknown = append(unknown, kind)
		}
		if times > 1 {
			twice = append(twice, kind)
		}
	}
	slices.Sort(unknown)
	slices.Sort(twice)
	if len(undecided)+len(unknown)+len(twice) != 0 {
		t.Errorf("event types neither a write nor none: %q; not types Dispatch writes: %q; in both lists or twice in one: %q",
			undecided, unknown, twice)
	}
}

func outsideSpanWords(spans []timelineOutsideWrites) string {
	var parts []string
	for _, span := range spans {
		parts = append(parts, fmt.Sprintf("%s %d-%d×%d", span.SessionID, span.From.Unix(), span.To.Unix(), span.Writes))
	}
	return strings.Join(parts, ", ")
}

func omittedWords(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

func TestOutsideWritesJoinOneSessionsWritesOnOneIssueWhileTheyComeLessThanTwoHoursApart(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return time.Unix(int64(seconds), 0).UTC() }
	write := func(issue, session string, seconds int) timelineOutsideWrite {
		return timelineOutsideWrite{issue: issue, session: session, at: at(seconds)}
	}
	gap := int(timelineOutsideWriteGap.Seconds())
	for _, tc := range []struct {
		name   string
		writes []timelineOutsideWrite
		want   string
	}{
		{"writes a second under the gap apart join", []timelineOutsideWrite{write("R-1", "s", 0), write("R-1", "s", gap-1)},
			fmt.Sprintf("s 0-%d×2", gap-1)},
		{"writes the gap apart split", []timelineOutsideWrite{write("R-1", "s", 0), write("R-1", "s", gap)},
			fmt.Sprintf("s 0-0×1, s %d-%d×1", gap, gap)},
		{"the gap counts from the last write of the span", []timelineOutsideWrite{
			write("R-1", "s", 0), write("R-1", "s", gap-1), write("R-1", "s", 2*gap-2),
		}, fmt.Sprintf("s 0-%d×3", 2*gap-2)},
		{"another session keeps its own span", []timelineOutsideWrite{write("R-1", "s", 0), write("R-1", "t", 10)},
			"s 0-0×1, t 10-10×1"},
		{"the session's writes on another issue make no span of this one", []timelineOutsideWrite{
			write("R-1", "s", 0), write("R-2", "s", 10), write("R-3", "s", 20),
		}, "s 0-0×1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := issueTimeline{IssueKey: "R-1"}
			answer.setOutsideWrites(tc.writes, nil)
			if got := outsideSpanWords(answer.OutsideWrites); got != tc.want || omittedWords(answer.OmittedOutsideWrites) != "0" {
				t.Errorf("spans %q with %s omitted, want %q with none omitted", got, omittedWords(answer.OmittedOutsideWrites), tc.want)
			}
		})
	}
}

func TestOutsideWritesGoToTheirIssueWithTheirLimitsAndATitleOnlyForASessionTheReaderSees(t *testing.T) {
	t.Parallel()
	at := func(hours int) time.Time { return time.Unix(int64(hours)*3*3600, 0).UTC() }
	answer := issueTimeline{IssueKey: "R-1", ChildIssues: []timelineChildIssue{
		{Key: "R-2", Status: "in_progress"}, {Key: "R-3", Status: "todo"}, {Key: "R-4", Status: "in_progress"},
		{Key: "R-5", Status: "done"},
	}}
	var writes []timelineOutsideWrite
	for i := range timelineOutsideWriteLimit + 1 {
		writes = append(writes, timelineOutsideWrite{issue: "R-1", session: "seen", title: "Seen", at: at(i)})
	}
	writes = append(writes,
		timelineOutsideWrite{issue: "R-1", session: "unseen", title: "Unseen", at: at(500)},
		timelineOutsideWrite{issue: "R-2", session: "untitled", at: at(1)},
		timelineOutsideWrite{issue: "R-3", session: "seen", at: at(2)},
		timelineOutsideWrite{issue: "R-5", session: "seen", at: at(1)})
	answer.setOutsideWrites(writes, map[string]bool{"seen": true, "untitled": true})
	if got, oldest := len(answer.OutsideWrites), answer.OutsideWrites[0]; got != timelineOutsideWriteLimit ||
		omittedWords(answer.OmittedOutsideWrites) != "2" || !oldest.From.Equal(at(2)) {
		t.Errorf("the issue keeps %d spans from %s with %s omitted, want %d from %s with the 2 oldest omitted",
			got, oldest.From, omittedWords(answer.OmittedOutsideWrites), timelineOutsideWriteLimit, at(2))
	}
	newest := answer.OutsideWrites[len(answer.OutsideWrites)-1]
	if title := answer.OutsideWrites[0].Title; title == nil || *title != "Seen" || newest.SessionID != "unseen" || newest.Title != nil {
		t.Errorf("the seen session's span has the title %v and the newest span %+v, want Seen and the unseen session's span without a title",
			title, newest)
	}
	started, folded, untouched, done := answer.ChildIssues[0], answer.ChildIssues[1], answer.ChildIssues[2], answer.ChildIssues[3]
	if len(started.OutsideWrites) != 1 || started.OutsideWrites[0].Title != nil || started.OmittedOutsideWrites == nil ||
		*started.OmittedOutsideWrites != 0 || untouched.OutsideWrites == nil || len(untouched.OutsideWrites) != 0 ||
		folded.OutsideWrites != nil || folded.OmittedOutsideWrites != nil || done.OutsideWrites != nil {
		t.Errorf("children's spans %+v, want one untitled span on the started child with 0 omitted, an empty list on the "+
			"started child without writes and null on the others", answer.ChildIssues)
	}
	if got := answer.FoldedOutsideWrites; len(got) != 2 || !got[0].From.Equal(at(1)) || !got[1].From.Equal(at(2)) ||
		omittedWords(answer.OmittedFoldedOutsideWrites) != "0" {
		t.Errorf("folded spans %+v with %s omitted, want the done and the todo child's spans in from order", got,
			omittedWords(answer.OmittedFoldedOutsideWrites))
	}
}

func TestAStartedChildKeepsItsNewestOutsideWritesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	answer := issueTimeline{IssueKey: "R-1", ChildIssues: []timelineChildIssue{{Key: "R-2", Status: "in_progress"}}}
	var writes []timelineOutsideWrite
	for i := range timelineOutsideWriteLimit + 3 {
		writes = append(writes, timelineOutsideWrite{issue: "R-2", session: "s", at: time.Unix(int64(i)*3*3600, 0).UTC()})
	}
	answer.setOutsideWrites(writes, nil)
	child := answer.ChildIssues[0]
	if len(child.OutsideWrites) != timelineOutsideWriteLimit || child.OmittedOutsideWrites == nil || *child.OmittedOutsideWrites != 3 ||
		!child.OutsideWrites[0].From.Equal(writes[3].at) {
		t.Errorf("the started child keeps %d spans from %v with %v omitted, want %d from %s with 3 omitted",
			len(child.OutsideWrites), child.OutsideWrites[0].From, child.OmittedOutsideWrites, timelineOutsideWriteLimit, writes[3].at)
	}
}

func TestFoldedOutsideWritesKeepTheNewest(t *testing.T) {
	t.Parallel()
	answer := issueTimeline{IssueKey: "R-1", ChildIssues: []timelineChildIssue{{Key: "R-2", Status: "todo"}}}
	var writes []timelineOutsideWrite
	for i := range timelineFoldedOutsideWriteLimit + 3 {
		writes = append(writes, timelineOutsideWrite{issue: "R-2", session: "s", at: time.Unix(int64(i)*3*3600, 0).UTC()})
	}
	answer.setOutsideWrites(writes, nil)
	if got := answer.FoldedOutsideWrites; len(got) != timelineFoldedOutsideWriteLimit || omittedWords(answer.OmittedFoldedOutsideWrites) != "3" ||
		!got[0].From.Equal(writes[3].at) || answer.OutsideWrites == nil || len(answer.OutsideWrites) != 0 {
		t.Errorf("%d folded spans from %v with %s omitted and the issue's own %v, want %d from %s with 3 omitted and an empty list",
			len(got), got[0].From, omittedWords(answer.OmittedFoldedOutsideWrites), answer.OutsideWrites, timelineFoldedOutsideWriteLimit, writes[3].at)
	}
}

func TestTheRunSessionsOfTheAnswerAreEveryRunsSessionAndAgent(t *testing.T) {
	t.Parallel()
	answer := issueTimeline{IssueKey: "R-1", Tasks: []timelineTask{{Runs: []timelineRun{{SessionID: "issue-run", Agent: "issue-agent"}}}}}
	runs := map[string]FirstStepRecords{
		"R-2": {Records: []model.StepRecord{{Session: "child-run", Agent: "child-agent"}, {Session: "issue-run"}}},
	}
	if got, want := strings.Join(answer.runSessions(runs), " "), "child-agent child-run issue-agent issue-run"; got != want {
		t.Errorf("run sessions %q, want %q", got, want)
	}
	if none := (&issueTimeline{IssueKey: "R-1"}).runSessions(nil); none == nil || len(none) != 0 {
		t.Errorf("the run sessions of an answer without runs are %#v, want an empty list, which the read compares with no session", none)
	}
}
