package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// dispatchBlockLimit is Dispatch's bound on one block of a message body: 32000 characters, which
// Dispatch refuses a block over for good (CAP_EXCEEDED, "is 1 characters over the 32000-character
// block limit").
const dispatchBlockLimit = 32000

// TestANoticeWrittenOnItsIssueStaysUnderDispatchsBlockLimit: the message a moved notice is written
// on its issue as carries the whole notice as JSON where it holds more than its kind, role and
// reason (alertText), and a notice's words can be long (a catch-up's tree, an escalation's text).
// Dispatch refuses a block over its bound for good, which would leave the notice on no issue, so
// the message is cut to stay under it: each block it holds is under 32000 characters however
// Dispatch counts one (a code point or a UTF-16 unit), and the message names the notice's length
// where it is cut. A short notice is posted whole, the control.
func TestANoticeWrittenOnItsIssueStaysUnderDispatchsBlockLimit(t *testing.T) {
	t.Parallel()
	long := record.Notice{Kind: "held", Role: claim.RolePlanner, Reason: "the plan needs a person's decision",
		Escalation: strings.Repeat("a decision 𝄞 the planner cannot make alone. ", 1_200)}
	body := noticeOnIssueText("LEGION-208", notice.ControllerTarget, long)
	for i, block := range strings.Split(body, "\n\n") {
		if runes, units := len([]rune(block)), len(utf16.Encode([]rune(block))); runes >= dispatchBlockLimit || units >= dispatchBlockLimit {
			t.Fatalf("block %d of the issue message holds %d code points and %d UTF-16 units, want each under Dispatch's %d", i+1, runes, units, dispatchBlockLimit)
		}
	}
	if whole := len([]rune(alertText(long))); !strings.Contains(body, "cut") || !strings.Contains(body, strconv.Itoa(whole)) {
		t.Fatalf("the cut message does not say it is cut and name the notice's %d characters:\n%.300s", whole, body)
	}
	short := record.Notice{Kind: "held", Role: claim.RolePlanner, Reason: "the plan needs a person's decision"}
	if got := noticeOnIssueText("LEGION-208", notice.ControllerTarget, short); !strings.HasSuffix(got, alertText(short)) || strings.Contains(got, "cut") {
		t.Fatalf("a short notice's message = %q, want its words whole and nothing cut", got)
	}
}

// TestAMovedNoticesIssuePostDispatchRefusesForGoodQueuesNoMessageRefusedNotice: the message a moved
// notice is written on its issue as (record.MessagePost with Notice set) that Dispatch refuses for
// good, here an issue Dispatch no longer has, is finished with no message-refused notice: that
// notice's architect cannot take it, since its issue is gone, so the core would write it on the
// same issue, which Dispatch refuses again, once a round for ever. The moved notice's one alert went
// to the alert route already, and the refusal is logged at ERROR naming the notice and Dispatch's
// answer. The control is any other message Dispatch refuses for good, whose architect is told as
// before.
func TestAMovedNoticesIssuePostDispatchRefusesForGoodQueuesNoMessageRefusedNotice(t *testing.T) {
	t.Parallel()
	refusal := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no such issue"}
	for _, row := range []struct {
		name   string
		post   record.MessagePost
		notice bool
	}{
		{name: "case: a moved notice's issue post", post: record.MessagePost{Body: "Legion could not give this notice to the architect of LEGION-208, so it is written here.", Notice: "outbox/7"}},
		{name: "control: any other message", post: record.MessagePost{Body: "READY #42 at head"}, notice: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", row.post, now))
			logged := &syncBuffer{}
			runner := &outbox{
				dispatchProject: "LEGION", log: slog.New(slog.NewTextHandler(logged, nil)),
				pool: pool, records: records, dispatch: &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal},
				now:           func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			var notices int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = $1 and "+notStateRows, string(record.OutboxKindNotice)).Scan(&notices); err != nil {
				t.Fatalf("count the notices queued: %v", err)
			}
			if row.notice {
				if notices != 1 {
					t.Fatalf("%d notices queued for the refused message, want its architect's one", notices)
				}
				return
			}
			if notices != 0 {
				t.Fatalf("%d notices queued for the refused issue post of a moved notice, want none: its architect's notice would be written on the same issue", notices)
			}
			if text := logged.String(); !strings.Contains(text, "level=ERROR") || !strings.Contains(text, "outbox/7") || !strings.Contains(text, "ISSUE_NOT_FOUND") {
				t.Fatalf("the log holds no ERROR line naming the notice and Dispatch's answer:\n%s", text)
			}
		})
	}
}
