package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnOldNoticeReceiptCannotTakeANewRowWithTheSameNumber(t *testing.T) {
	t.Parallel()
	old, current, topic := sameNumberInDifferentNoticeStores(t, phaseFinished)
	for _, f := range []datedNoticeRow{old, current} {
		architectClaimOn(t, f.rig.sup, f.row.Issue, supervise.StateWorking, "ses_arch")
		f.rig.run()
	}
	oldPublishes, newPublishes := old.rig.listener.to(topic), current.rig.listener.to(topic)
	if len(oldPublishes) != 1 || len(newPublishes) != 1 {
		t.Fatalf("accepted publications: old store %+v, current store %+v; want one in each", oldPublishes, newPublishes)
	}
	apply := func(p outboxPublish) {
		t.Helper()
		role := string(architectTopicToken(t, current.row.Issue))
		fact := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: role, Key: p.key, At: current.rig.clock}
		if _, err := intake.ApplyFact(t.Context(), current.rig.pool, "envoy", "take/"+p.key, fact, noticeReports{r: current.rig.runner}); err != nil {
			t.Fatalf("apply receipt keyed %q: %v", p.key, err)
		}
		current.rig.run()
	}
	apply(oldPublishes[0])
	if _, stands := current.rig.nextAt(current.row.ID); !stands {
		t.Fatalf("the old store's receipt under %q took the new row (new publish key %q)", oldPublishes[0].key, newPublishes[0].key)
	}
	apply(newPublishes[0])
	if _, stands := current.rig.nextAt(current.row.ID); stands {
		t.Fatalf("the new row's own receipt under %q did not settle it", newPublishes[0].key)
	}
}

func TestALegacyNoticeCopyKeepsItsOriginalUndatedWireKey(t *testing.T) {
	t.Parallel()
	payload := phaseFinished
	payload.ResendOf = 207
	first, second, topic := sameNumberInDifferentNoticeStores(t, payload)
	for _, f := range []datedNoticeRow{first, second} {
		architectClaimOn(t, f.rig.sup, f.row.Issue, supervise.StateWorking, "ses_arch")
		f.rig.run()
		if got := f.rig.listener.to(topic); len(got) != 1 || got[0].key != "legion-outbox:207" {
			t.Fatalf("legacy copy created at %s published %+v, want the original undated key legion-outbox:207", f.row.CreatedAt, got)
		}
	}
}

func TestADatedNoticeCopyKeepsTheKeyTheStoreRecordedForItsOriginal(t *testing.T) {
	t.Parallel()
	payload := phaseFinished
	payload.ResendOf = 207
	old, current, topic := sameNumberInDifferentNoticeStores(t, payload)
	key := keptNoticeKey(t, current.rig.pool, payload.ResendOf, current.row.CreatedAt)
	publish := func(f datedNoticeRow, want string) outboxPublish {
		t.Helper()
		architectClaimOn(t, f.rig.sup, f.row.Issue, supervise.StateWorking, "ses_arch")
		f.rig.run()
		got := f.rig.listener.to(topic)
		if len(got) != 1 || got[0].key != want {
			t.Fatalf("copy created at %s published %+v, want the original key %q", f.row.CreatedAt, got, want)
		}
		return got[0]
	}
	publish(old, "legion-outbox:207")
	published := publish(current, key)
	if _, held := current.rig.nextAt(current.row.ID); !held {
		t.Fatal("the dated copy did not wait for a take")
	}
	current.rig.report(intake.NoticeReportTaken, topic, published.key)
	if _, held := current.rig.nextAt(current.row.ID); held {
		t.Fatal("the dated original's take did not settle its copy")
	}
}

type datedNoticeRow struct {
	rig *coreRig
	row record.OutboxRow
}

func sameNumberInDifferentNoticeStores(t *testing.T, payload record.Notice) (datedNoticeRow, datedNoticeRow, string) {
	t.Helper()
	const issue = "LEGION-1"
	create := func(created time.Time) datedNoticeRow {
		t.Helper()
		r := newCoreRig(t, false, false)
		id := r.queue(issue, payload)
		row := record.OutboxRow{ID: id, Issue: issue}
		if err := r.pool.QueryRow(t.Context(), `update outbox set created_at = $2 where id = $1 returning created_at`,
			id, created).Scan(&row.CreatedAt); err != nil {
			t.Fatalf("set and read creation time of %s row %d: %v", issue, id, err)
		}
		return datedNoticeRow{rig: r, row: row}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old, current := create(now.Add(-2*time.Minute)), create(now.Add(-time.Minute))
	if old.row.ID != current.row.ID || old.row.CreatedAt.Equal(current.row.CreatedAt) {
		t.Fatalf("fixture did not reproduce row numbering restarting: old %+v, current %+v", old.row, current.row)
	}
	return old, current, architectTopic(t, issue)
}
