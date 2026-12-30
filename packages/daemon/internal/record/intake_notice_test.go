package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func registerIntakeController(t *testing.T, st *store.Store, project string) {
	t.Helper()
	ctx := context.Background()
	token, err := claim.ProjectToken(project)
	must(t, err)
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability of %s: %v", project, err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller of %s = %t, %v", project, ok, err)
	}
}

func intakeConsumers(project string) []string {
	return []string{"legion-go-" + project + "-dispatch", "legion-go-" + project + "-github", "legion-go-" + project + "-wake"}
}

func failingMessage(project string, seq uint64) IntakeMessage {
	return IntakeMessage{
		Project:     project,
		Consumer:    intakeConsumers(project)[0],
		Subject:     fmt.Sprintf("notifications.dispatch.issue.%s-208.issue.updated", project),
		StreamSeq:   seq,
		StoredAt:    time.Date(2026, 11, 18, 4, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Millisecond),
		Headers:     IntakeHeaders(map[string][]string{"Nats-Msg-Id": {fmt.Sprintf("dispatch-%d", seq)}}),
		Payload:     []byte(fmt.Sprintf(`{"type":"issue.updated","seq":%d}`, seq)),
		EventSource: "dispatch",
		EventID:     fmt.Sprintf("dispatch-%d", seq),
	}
}

func giveUpAt(t *testing.T, st *store.Store, message IntakeMessage, now time.Time) IntakeFailure {
	t.Helper()
	ctx := context.Background()
	records := NewStore()
	var given IntakeFailure
	inTx(t, st, func(tx pgx.Tx) {
		failed, err := records.NoteFailure(ctx, tx, message, 21, "apply the fact: the database refused the write", now)
		must(t, err)
		var gaveUp bool
		given, gaveUp, err = records.GiveUpIntakeMessage(ctx, tx, message.Project, failed.ID, GiveUpBound, failed.LastError, now)
		must(t, err)
		if !gaveUp {
			t.Fatalf("the give-up of the open failure %d gave nothing up", failed.ID)
		}
	})
	whole, found := failureOf(t, st, given.ID)
	if !found || !reflect.DeepEqual(given, asAnswered(whole)) {
		t.Fatalf("GiveUpIntakeMessage answered\n%#v\nwant the record it left without the message's bytes\n%#v", given, asAnswered(whole))
	}
	return whole
}

func noticeGiveUps(n int) []NoticeGiveUp {
	giveUps := make([]NoticeGiveUp, n)
	for i := range giveUps {
		giveUps[i] = NoticeGiveUp{ID: int64(i + 1), Consumer: "legion-go-LEGION-dispatch", Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-%d.issue.updated", i+1)}
	}
	return giveUps
}

func TestIntakeFailureRecordsDoNotQueueControllerNotices(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	now := time.Now().UTC()
	ctx := t.Context()
	giveUpAt(t, st, failingMessage("LEGION", 41), now)
	inTx(t, st, func(tx pgx.Tx) {
		records := NewStore()
		undecodable, recorded, err := records.RecordUndecodable(ctx, tx, failingMessage("LEGION", 42), 1, "decode failed", now)
		if err != nil || !recorded || !undecodable.GivenUp() {
			t.Fatalf("record undecodable = %+v, %t, %v", undecodable, recorded, err)
		}
		open, err := records.NoteFailure(ctx, tx, failingMessage("LEGION", 43), 1, "apply failed", now)
		must(t, err)
		swept, err := records.SweepPassedFailures(ctx, tx, "LEGION", []int64{open.ID}, now.Add(time.Second), now.Add(2*time.Second))
		if err != nil || len(swept) != 1 || swept[0].ID != open.ID {
			t.Fatalf("swept failures = %+v, %v, want the recorded failure %d", swept, err, open.ID)
		}
		var copies int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox
			where kind = 'controller_notice' and payload->>'kind' = 'intake-gave-up'`).Scan(&copies))
		if copies != 0 {
			t.Fatalf("%d intake give-up notices queued for the controller, want zero", copies)
		}
	})
}

func TestTheIntakeGaveUpNoticeIsOneOfTheControllerOnlyNoticeKinds(t *testing.T) {
	t.Parallel()
	if class, classed := ControllerNoticeClass(IntakeGaveUpNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake, so a notice of it reaches the controller", IntakeGaveUpNotice, class, classed)
	}
	if validNoticeKind(IntakeGaveUpNotice) {
		t.Fatalf("the %s kind is on the architect's own list, so an architect would be told a give-up meant for the controller", IntakeGaveUpNotice)
	}
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	giveUps := []NoticeGiveUp{{ID: 41, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-208.issue.updated"}}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}, at); err != nil {
		t.Fatalf("the notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice}, at); err == nil {
		t.Fatalf("a notice that counts and names no give-up is taken, and a controller reading it would learn nothing")
	}
	if _, err := NewOutboxRow("LEGION", Notice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}, at); err == nil {
		t.Fatalf("the notice is taken as an architect's notice, which is the one reader that cannot act on it")
	}
}
