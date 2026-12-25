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
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const dispatchBlockLimit = 32000

// TestANoticeWrittenOnItsIssueStaysUnderDispatchsBlockLimit: the message a moved notice is written
// on its issue as carries the whole notice as JSON where it holds more than its kind, role and
// reason (alertText), and a notice's words can be long (a catch-up's tree, an escalation's text).
// Dispatch refuses a block over its bound for good, which would leave the notice on no issue, so
// the message is cut to fit: each block uses at most 32000 code points or UTF-16 units, and
// the message names the notice's length where it is cut. A short notice is posted whole.
func TestANoticeWrittenOnItsIssueStaysUnderDispatchsBlockLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		notice record.Notice
	}{
		{"UTF-16 text", record.Notice{Kind: "held", Role: claim.RolePlanner, Reason: "the plan needs a person's decision",
			Escalation: strings.Repeat("a decision 𝄞 the planner cannot make alone. ", 1_200)}},
		{"long run of backticks", record.Notice{Kind: "held", Reason: "an opening reason " +
			strings.Repeat("`", 20_000) + strings.Repeat("𝄞", 20_000)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := noticeOnIssueText("LEGION-208", notice.ControllerTarget, tc.notice)
			for i, block := range strings.Split(body, "\n\n") {
				if units := len(utf16.Encode([]rune(block))); units > dispatchBlockLimit {
					t.Fatalf("block %d of the issue comment holds %d UTF-16 units including fences, want at most %d", i+1, units, dispatchBlockLimit)
				}
			}
			if whole := len(utf16.Encode([]rune(alertText(tc.notice)))); !strings.Contains(body, "cut: the notice is "+strconv.Itoa(whole)+" UTF-16 units") {
				t.Fatalf("the cut comment does not state the notice's full length of %d UTF-16 units:\n%.300s", whole, body)
			}
		})
	}
	short := record.Notice{Kind: "held", Role: claim.RolePlanner, Reason: "the plan needs a person's decision"}
	if got := noticeOnIssueText("LEGION-208", notice.ControllerTarget, short); !strings.Contains(got, alertText(short)+"\n") || strings.Contains(got, "cut") {
		t.Fatalf("a short notice's message = %q, want its words whole and nothing cut", got)
	}
}

// A permanent refusal ends the issue post without an alert, a controller copy,
// or a message-refused notice to the architect.
func TestAMovedNoticesIssuePostDispatchRefusesForGoodQueuesNoMessageRefusedNotice(t *testing.T) {
	t.Parallel()
	refusal := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no such issue"}
	for _, row := range []struct {
		name   string
		post   record.MessagePost
		notice bool
	}{
		{name: "case: a moved notice's issue post"},
		{name: "control: any other message", post: record.MessagePost{Body: "READY #42 at head"}, notice: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			if row.notice {
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", row.post, now))
			} else {
				registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.ControllerNotice{
					Kind: "held", Role: claim.RoleArchitect, Phase: phase.Implementing, Reason: "A report nobody can take."}, now))
			}
			id := noticeRowID(t, pool)
			logged := &syncBuffer{}
			runner := &outbox{
				dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logged, nil)),
				pool: pool, records: records, dispatch: &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal},
				now:           func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
			}
			listener := &outboxPublisher{err: notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "notice too large"}}
			listener.holds(legionController, "ses_controller")
			runner.project, runner.notices = "legion", listener
			alertSink := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, logged, alertSink)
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
			lines := loggedLines(t, logged.String(), "outbox notice issue post refused for good; no further post")
			if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["row"] != float64(id) ||
				lines[0]["issue"] != "LEGION-208" || lines[0]["code"] != refusal.Code || lines[0]["status"] != float64(refusal.Status) {
				t.Fatalf("refusal lines = %+v, want one warning for row %d with Dispatch's %s result", lines, id, refusal.Code)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("%d rows after Dispatch permanently refused row %d's issue post, want none", rows, id)
			}
			if got := listener.topics(); len(got) != 1 || got[0] != controllerRoleTopic {
				t.Fatalf("Envoy publish attempts %v, want only the refused controller publish", got)
			}
			requireNoFallbackAlerts(t, alertSink)
		})
	}
}
