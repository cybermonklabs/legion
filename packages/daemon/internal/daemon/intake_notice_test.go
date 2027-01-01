package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			failure, recorded, err := records.RecordUndecodable(ctx, tx, message, 1, "the payload is not JSON", gaveUpAt.Add(time.Duration(i)*time.Second))
			if err == nil && !recorded {
				err = errors.New("it was recorded already")
			}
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
	}
}
