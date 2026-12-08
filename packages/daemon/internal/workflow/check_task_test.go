package workflow

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkTaskLookID is the look id the tests give checkTask: 26 base32 characters, the form
// crypto/rand's Text makes in startLook.
const checkTaskLookID = "Q3VZ7KXNM2HD5WRTB4PLJ6CYAF"

// The task opens with the line a resumed session tells a production check's task from its last
// phase task by, which the skills and the legion tool's description quote. It gives the check's
// identity and the look's id in the form the report sends each back: check_opened_at as RFC 3339
// with its microseconds, and then, on a line of its own after the line that gives
// check_opened_at, the look id. The id is on that line alone, the last look's task included.
func TestTheCheckTaskNamesItsCheckInTheFormAReportSendsBack(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 10, 19, 6, 0, 0, 123456000, time.UTC)
	issue := record.Issue{Key: "LEGION-208", Title: "a production check"}
	for _, last := range []bool{false, true} {
		task := checkTask(issue, record.ProductionCheck{Issue: issue.Key, OpenedAt: opened, Looks: 2}, checkTaskLookID, "merge", "merge-43", last, nil, "", "")
		if lead := "Production check of LEGION-208: a production check.\n"; !strings.HasPrefix(task, lead) {
			t.Fatalf("the task (last %t) opens %q, want it to open %q", last, task, lead)
		}
		_, value, ok := strings.Cut(task, "check_opened_at `")
		if !ok {
			t.Fatal("the task gives no check identity to report")
		}
		value, _, ok = strings.Cut(value, "`")
		if !ok {
			t.Fatal("the task gives no closing delimiter for the check identity")
		}
		got, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || !got.Equal(opened) {
			t.Fatalf("reported check identity %q = %s (%v), want %s", value, got, err, opened)
		}
		if value != "2026-10-19T06:00:00.123456Z" {
			t.Fatalf("wire identity = %q, want RFC3339 with its microseconds", value)
		}
		_, id, _ := strings.Cut(task, "look id `")
		id, _, ok = strings.Cut(id, "`")
		if !ok || id != checkTaskLookID {
			t.Fatalf("the task (last %t) gives the look id %q (%t), want %q", last, id, ok, checkTaskLookID)
		}
		lines := strings.Split(task, "\n")
		idLine := intake.LookIDLine(checkTaskLookID)
		at := slices.Index(lines, idLine)
		if at < 1 || !strings.Contains(lines[at-1], "check_opened_at `"+value+"`") {
			t.Fatalf("the task (last %t) = %q, want the line %q right after the line that gives check_opened_at", last, task, idLine)
		}
		if strings.Count(task, checkTaskLookID) != 1 {
			t.Fatalf("the task (last %t) gives the look id %d times, want once, on its own line", last, strings.Count(task, checkTaskLookID))
		}
	}
}

// A look's bound reaches its agent as a sentence says it: production_check_hours takes a decimal
// number of hours, so one hour and 90 minutes reach the task as well as whole days.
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
