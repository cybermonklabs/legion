package daemon

import (
	"bytes"
	"context"
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"errors"
=======
	"encoding/json"
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
func TestAGiveUpOfALegionIssuesEventReachesItsArchitectAndNoOtherGiveUpReachesAnyone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	const project = "LEGION"
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")

	gaveUpAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var given []record.IntakeFailure
	for i, message := range []record.IntakeMessage{
		{Project: project, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-1.issue.updated",
			StreamSeq: 41, StoredAt: gaveUpAt.Add(-time.Minute), Payload: []byte(`{`)},
		{Project: project, Consumer: "legion-go-LEGION-github", Subject: "notifications.github.acme.widgets.pr.7",
			StreamSeq: 42, StoredAt: gaveUpAt.Add(-time.Minute), Payload: []byte(`{`)},
		{Project: project, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-77.issue.updated",
			StreamSeq: 43, StoredAt: gaveUpAt.Add(-time.Minute), Payload: []byte(`{`)},
=======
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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			given = append(given, failure)
			return err
		}); err != nil {
			t.Fatalf("give up %s's message %d: %v", message.Consumer, message.StreamSeq, err)
		}
	}
	if given[0].NoticeID == 0 || given[0].Dropped {
		t.Fatalf("the give-up of LEGION-1's event = %+v, want its record kept and named in a notice", given[0])
	}
	if github := given[1]; github.NoticeID != 0 || github.Dropped {
		t.Fatalf("the give-up of %s = %+v, want its record kept for an operator and no notice", github.Subject, github)
	}
	if unowned := given[2]; unowned.NoticeID != 0 || !unowned.Dropped {
		t.Fatalf("the give-up of %s = %+v, want no notice and no record: no Legion issue owns it", unowned.Subject, unowned)
	}
	var kept int
	if err := pool.QueryRow(ctx, `select count(*) from intake_failures`).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("intake_failures holds %d records (%v), want LEGION-1's and the GitHub event's", kept, err)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	publisher := &holderPublisher{}
	publisher.setAbsent()
	later := func() time.Time { return gaveUpAt.Add(2 * time.Minute) }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: project, records: records, notices: publisher, supervisor: sup,
		trees: outboxTreeStore(t, pool), project: "legion", now: later, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: later}
	for run := 0; run < 3 && outboxRows(t, pool) > 0; run++ {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}

	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") {
		t.Fatalf("the outbox published %+v, want one notice, to LEGION-1's architect", delivered)
	}
	notice, ok := delivered[0].payload.(record.Notice)
	if !ok || notice.Kind != record.MessageRefusedNotice || !strings.Contains(notice.Reason, "legion intake replay --give-up") {
		t.Fatalf("the published payload = %#v, want a message-refused notice that names what an operator runs", delivered[0].payload)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Errorf("the outbox holds %d rows after the publish, want the notice's finished", rows)
=======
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
			if got, found, err := runner.exceptionNotice(ctx, exception); err != nil || !found || got.architect != tc.token {
				t.Fatalf("the original recipient's exception = %+v, found %t, %v", got, found, err)
			}
		})
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
}
