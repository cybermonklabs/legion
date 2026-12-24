package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A tester's pass on a test record that carries a check states serial is stored under main's key,
// its verdict segment as sent, and the passing state moves the issue to reviewing. With the
// tester's row and the test record turned into what the release before left for that completion
// (resendAfterStatesMove), the same completion sent again with no handoff id or version is
// answered 409 HANDOFF_ALREADY_RECORDED by that key and changes nothing.
func TestAResendAfterAStatesPassAnswersAlreadyRecordedByMainsKey(t *testing.T) {
	resendAfterStatesMove(t, "pass", "yes", phase.Reviewing)
}

// A tester's fail on a test record that carries a check states serial is stored under main's key,
// its verdict segment as sent, and the failing state sends the issue back to implementing. With
// the tester's row and the test record turned into what the release before left for that
// completion (resendAfterStatesMove), the same completion sent again with no handoff id or version
// is answered 409 HANDOFF_ALREADY_RECORDED by that key and changes nothing.
func TestAResendAfterAStatesFailAnswersAlreadyRecordedByMainsKey(t *testing.T) {
	resendAfterStatesMove(t, "fail", "no", phase.Implementing)
}

func resendAfterStatesMove(t *testing.T, verdict, state string, reached phase.Phase) {
	t.Helper()
	const issue = "LEGION-208"
	h, facts, workflow := statesHarness(t)
	h.handoffs.testSerial = new(int64(2))
	seedIssueAt(t, h, issue, phase.Testing)
	seedPullRequest(t, h, issue, headSHA)
	tester := newLiveClaim(t, h, issue, claim.RoleTester)
	check := intake.DispatchCheckState{Check: "k1", State: state, Roles: []string{"tester"}, Checks: []string{"k1"}}
	applyStates(t, h, workflow, issue, "acme/widgets", headSHA, 1, check)
	report := tester.report("test", 1)
	req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: verdict, Commit: headSHA, Report: report}
	completion(t, h.complete(req))
	assertIssuePhase(t, h, phase.Testing)
	written := h.writtenRecord(report)
	if written.CheckStatesSerial == nil || *written.CheckStatesSerial != 2 {
		t.Fatalf("the test record = %+v, want it to carry check states serial 2", written)
	}
	key := mainsKey(t, h, lastCompletion(t, facts), req)

	applyStates(t, h, workflow, issue, "acme/widgets", headSHA, 2, check)
	assertIssuePhase(t, h, reached)
	if keys := completionKeys(t, h, issue); !slices.Equal(keys, []string{key}) {
		t.Fatalf("the completion keys = %q, want main's key %q alone", keys, key)
	}
	notices := testerNotices(t, h, issue)
	if len(notices) != 2 || !notices[0].waits || notices[1].waits {
		t.Fatalf("the tester's phase-finished notices after the move = %+v, want the completion's wait for the serial, then the move's", notices)
	}

	tag, err := h.store.Pool().Exec(context.Background(), "update phases set states_serial = 0, verdict = $2 where issue = $1 and role = 'tester'", issue, verdict)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stand the tester's row as the release before left it: %d rows, %v; want one", tag.RowsAffected(), err)
	}
	for i := range h.handoffs.written {
		if h.handoffs.written[i].record.ID == written.ID {
			h.handoffs.written[i].record.CheckStatesSerial = nil
		}
	}
	row := phaseRowOf(t, h, issue, claim.RoleTester)
	if row == nil || row.HandoffRecord != written.ID || row.Verdict != verdict || !serialIs(row.StatesSerial, 0) {
		t.Fatalf("the tester's row = %+v, want its completion naming %s at serial 0 with the verdict %s", row, written.ID, verdict)
	}
	records := slices.Clone(h.handoffs.written)

	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	assertIssuePhase(t, h, reached)
	if after := phaseRowOf(t, h, issue, claim.RoleTester); after == nil || !reflect.DeepEqual(*after, *row) {
		t.Fatalf("the tester's row after the resend = %+v, want it as it stood before, %+v", after, *row)
	}
	if keys := completionKeys(t, h, issue); !slices.Equal(keys, []string{key}) {
		t.Fatalf("the completion keys after the resend = %q, want main's key %q alone", keys, key)
	}
	if !reflect.DeepEqual(h.handoffs.written, records) {
		t.Fatalf("the handoff records after the resend = %+v, want those before it, %+v", h.handoffs.written, records)
	}
	if newest := records[len(records)-1].record; newest.ID != written.ID || newest.Version != written.Version || newest.CheckStatesSerial != nil {
		t.Fatalf("the newest handoff record = %+v, want %s version %d with no serial", newest, written.ID, written.Version)
	}
	if after := testerNotices(t, h, issue); !slices.Equal(after, notices) {
		t.Fatalf("the tester's phase-finished notices after the resend = %+v, want those before it, %+v", after, notices)
	}
}

type testerNotice struct {
	payload string
	waits   bool
}

func testerNotices(t *testing.T, h *harness, issue string) []testerNotice {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload::text, payload ? 'waits_for' from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'phase-finished' and payload->>'role' = $2 order by id`,
		issue, string(claim.RoleTester))
	if err != nil {
		t.Fatalf("read the tester's phase-finished notices on %s: %v", issue, err)
	}
	notices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (testerNotice, error) {
		var notice testerNotice
		err := row.Scan(&notice.payload, &notice.waits)
		return notice, err
	})
	if err != nil {
		t.Fatalf("read the tester's phase-finished notices on %s: %v", issue, err)
	}
	return notices
}

func mainsKey(t *testing.T, h *harness, fact intake.HandoffComplete, req HandoffCompleteRequest) string {
	t.Helper()
	issue := readIssue(t, h, fact.Issue)
	if issue == nil {
		t.Fatalf("no record of %s", fact.Issue)
	}
	root := readIssue(t, h, issue.Tree)
	if root == nil {
		t.Fatalf("no record of %s's tree root %s", fact.Issue, issue.Tree)
	}
	pass, found := 0, false
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, fact.Issue, issue.Generation)
		if err != nil || stored == nil {
			return err
		}
		for _, task := range stored.Tasks {
			if task.Task == fact.Task {
				pass, found = task.Counts.Pass, true
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", fact.Issue, err)
	}
	if !found {
		t.Fatalf("the plan of %s holds no task %q", fact.Issue, fact.Task)
	}
	who := completionWho(credential.Grant{Issue: fact.Issue, Role: fact.Role, Claim: fact.Claim})
	return fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%d:%s:%s", fact.Issue, root.TreeRun(), issue.Generation, fact.Serving, who, issue.Phase,
		fact.Task, pass, fact.Entry, req.Commit, req.Verdict)
}
