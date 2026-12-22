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

// giveUpAt gives up a failure and returns the full persisted record. The write itself returns
// the record without rereading the payload.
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

func TestRecordingAGiveUpDoesNotQueueAControllerNotice(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	token, err := claim.ProjectToken("LEGION")
	must(t, err)
	generation, err := st.MintController(ctx, token, []byte("capability"))
	must(t, err)
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller: %t, %v", ok, err)
	}
	given := giveUpAt(t, st, failingMessage("LEGION", 41), time.Now())
	if !given.GivenUp() {
		t.Fatal("the intake record is still an open failure")
	}
	inTx(t, st, func(tx pgx.Tx) {
		var count int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'`).Scan(&count))
		if count != 0 {
			t.Fatalf("recording the give-up queued %d controller notices, want none", count)
		}
	})
}

// The old batch remains readable by the outbox converter, but cannot be read as an issue notice.
func TestTheIntakeGaveUpNoticeIsOneOfTheControllerOnlyNoticeKinds(t *testing.T) {
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	giveUps := noticeGiveUps(1)
	want := ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}
	row, err := NewOutboxRow("LEGION", want, at)
	must(t, err)
	got, err := DecodeOutboxPayload(row)
	must(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy batch decoded as %#v, want %#v", got, want)
	}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice}, at); err == nil {
		t.Fatal("the outbox accepted a batch that names no give-up")
	}
	if _, err := NewOutboxRow("LEGION-1", Notice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}, at); err == nil {
		t.Fatal("the outbox accepted a legacy batch as an issue notice")
	}
}
