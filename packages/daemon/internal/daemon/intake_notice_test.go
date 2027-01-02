package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestIntakeGiveUpNoticeReachesOnlyItsRecipient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, event string
		role                 claim.Role
		token, exact         claim.Token
	}{
		{name: "agent", session: "ses_grader_2", event: "wake-27", role: "grader",
			token: "legion-legion-legion-2-grader-2", exact: "legion-legion-legion-2-grader-2"},
		{name: "issue architect", session: "ses_child_architect", event: "dispatch-28", role: claim.RoleArchitect,
			token: "legion-legion-legion-2-architect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const issue = "LEGION-2"
			now := time.Now().UTC()
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			root := noticeTree(t, runner.pool, runner.records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_parent_architect")
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_child_architect")
			if tc.exact != "" {
				for _, c := range []struct {
					token   claim.Token
					session string
				}{{"legion-legion-legion-2-grader", "ses_grader_1"}, {tc.exact, tc.session}} {
					if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
						Token: c.token, Project: "legion", Tree: root.Key, Issue: issue,
						Role: tc.role, Session: c.session, State: supervise.StateWorking,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			runner.supervisor = sup
			listener.answer(tc.session, notify.StateLive)
			row := mustOutboxRow(t, issue, record.Notice{
				Kind: record.EventGivenUpNotice, Role: tc.role, Claim: tc.exact,
				Reason: "Legion could not process event " + tc.event,
			}, now)
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				return runner.records.Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			published := listener.publishes()
			if len(published) != 1 || published[0].Topic != notify.RoleTopicPrefix+string(tc.token) || published[0].Payload == nil {
				t.Fatalf("accepted publications = %+v, want exactly one to %s", published, tc.token)
			}
			if attempts := listener.attemptedTopics(); len(attempts) != 1 || attempts[0] != published[0].Topic {
				t.Fatalf("publish attempts = %v, want only the accepted one", attempts)
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(*published[0].Payload), &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Kind != record.EventGivenUpNotice || notice.Role != tc.role || notice.Claim != tc.exact || !strings.Contains(notice.Reason, tc.event) {
				t.Fatalf("accepted notice = %+v, want the failure of %s to %s", notice, tc.event, tc.token)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows remain after the recipient took the notice", rows)
			}
			exception := listenerwire.RoleLaneException{
				OriginalTopic: notify.RoleTopicPrefix + "legion-legion-legion-1-architect", DedupeKey: published[0].DedupeKey,
				PayloadSummary: published[0].Message, Payload: *published[0].Payload, Reason: "receipt_timeout",
			}
			if _, found, err := runner.exceptionNotice(ctx, exception); err != nil || found {
				t.Fatalf("another recipient's exception = found %t, %v, want it ignored", found, err)
			}
			exception.OriginalTopic = published[0].Topic
			if got, found, err := runner.exceptionNotice(ctx, exception); err != nil || !found || got.issue != issue ||
				got.notice.Kind != record.EventGivenUpNotice || got.notice.Claim != tc.exact {
				t.Fatalf("the original recipient's exception = %+v, found %t, %v; want the give-up notice of %s to %s", got, found, err, issue, tc.token)
			}
		})
	}
}
