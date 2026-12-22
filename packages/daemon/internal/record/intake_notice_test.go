package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// registerIntakeController records project's controller as the daemon does when
// `legion controller start` mints a capability and its session registers with it, under the
// project token (ControllerSession reads that row).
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

// intakeConsumers are a project's three durable consumers, named as intake names them.
func intakeConsumers(project string) []string {
	return []string{"legion-go-" + project + "-dispatch", "legion-go-" + project + "-github", "legion-go-" + project + "-wake"}
}

// failingMessage is a decoded message of project's Dispatch consumer at stream sequence seq, with
// a header, as the intake hands it to the record.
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

// giveUpAt fails message once at now and gives it up at the bound in the same transaction, as the
// intake does at the delivery that reaches the count and the hour: NoteFailure, then
// GiveUpIntakeMessage. It answers the record as the table holds it after, read whole, and fails
// the test unless the give-up answered that record without the message's bytes.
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

// intakeNotice is one intake-gave-up controller notice row and its payload.
type intakeNotice struct {
	row    OutboxRow
	notice ControllerNotice
}

// intakeNotices is every intake-gave-up controller notice row of the outbox, oldest first, each
// decoded by the outbox's own strict decode, so a row that would fail at its publish fails here.
func intakeNotices(t *testing.T, st *store.Store) []intakeNotice {
	t.Helper()
	ctx := context.Background()
	var notices []intakeNotice
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
			where kind = 'controller_notice' and payload->>'kind' = 'intake-gave-up' order by id`)
		must(t, err)
		defer rows.Close()
		for rows.Next() {
			row, err := scanOutbox(rows)
			must(t, err)
			payload, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the intake-gave-up notice %d: %v", row.ID, err)
			}
			notices = append(notices, intakeNotice{row: row, notice: payload.(ControllerNotice)})
		}
		must(t, rows.Err())
	})
	return notices
}

// noticeGiveUps is n give-ups as a notice names them, with ids 1 to n.
func noticeGiveUps(n int) []NoticeGiveUp {
	giveUps := make([]NoticeGiveUp, n)
	for i := range giveUps {
		giveUps[i] = NoticeGiveUp{ID: int64(i + 1), Consumer: "legion-go-LEGION-dispatch", Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-%d.issue.updated", i+1)}
	}
	return giveUps
}

// noticeIDOf is the notice id the record of give-up id keeps, 0 for none.
func noticeIDOf(t *testing.T, st *store.Store, id int64) int64 {
	t.Helper()
	var notice int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(context.Background(), `select coalesce(notice_id, 0) from intake_failures where id = $1`, id).Scan(&notice))
	})
	return notice
}

func namedGiveUp(failure IntakeFailure) NoticeGiveUp {
	return NoticeGiveUp{ID: failure.ID, Consumer: failure.Consumer, Subject: storetext.Text(failure.Subject),
		StreamSeq: failure.StreamSeq, LastError: failure.LastError}
}

// leaseNotice leases the notice row id as the outbox's lane does when it comes due at now, and
// answers the lease's token.
func leaseNotice(t *testing.T, st *store.Store, id int64, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	records := NewStore()
	var token string
	inTx(t, st, func(tx pgx.Tx) {
		claimed, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatalf("the lane's claim of the notice row %d at %s claimed nothing", id, now)
		}
		token = claimed.LeaseToken
	})
	return token
}

func TestNewGiveUpsLeaveLegacyControllerBatchesUnchanged(t *testing.T) {
	for _, state := range []string{"pending", "leased", "retrying"} {
		t.Run(state, func(t *testing.T) {
			st, records := migratedStore(t), NewStore()
			registerIntakeController(t, st, "LEGION")
			now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
			ctx := t.Context()
			legacy, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: noticeGiveUps(1)}, now)
			must(t, err)
			inTx(t, st, func(tx pgx.Tx) {
				legacy.ID, err = records.EnqueueID(ctx, tx, legacy)
				must(t, err)
			})
			if state != "pending" {
				token := leaseNotice(t, st, legacy.ID, now)
				if state == "retrying" {
					inTx(t, st, func(tx pgx.Tx) {
						must(t, records.RetryOutbox(ctx, tx, legacy.ID, token, now.Add(time.Second), "controller topic timed out", nil))
					})
				}
			}
			before := intakeNotices(t, st)
			first := giveUpAt(t, st, failingMessage("LEGION", 41), now.Add(time.Second))
			second := giveUpAt(t, st, failingMessage("LEGION", 42), now.Add(10*time.Second))
			if got := intakeNotices(t, st); len(before) != 1 || !reflect.DeepEqual(got, before) {
				t.Fatalf("want one unchanged %s legacy row: before %+v, after %+v", state, before, got)
			}
			assertIntakeFaultBatch(t, st, "LEGION", 2, []NoticeGiveUp{namedGiveUp(first), namedGiveUp(second)})
			for _, failure := range []IntakeFailure{first, second} {
				if failure.NoticeID != 0 {
					t.Fatalf("new give-up %d linked to a controller notice: %d", failure.ID, failure.NoticeID)
				}
			}
		})
	}
}

func TestAnIntakeFaultNamesAtMostAHundredGiveUps(t *testing.T) {
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st, records := migratedStore(t), NewStore()
	registerIntakeController(t, st, "LEGION")
	const burst, named = 150, 100
	want := make([]NoticeGiveUp, 0, named)
	inTx(t, st, func(tx pgx.Tx) {
		for i := range burst {
			msg := failingMessage("LEGION", uint64(i+1))
			msg.Consumer = intakeConsumers("LEGION")[i%3]
			given, fresh, err := records.RecordUndecodable(t.Context(), tx, msg, 1, "bad message", now)
			if err != nil || !fresh {
				t.Fatalf("record undecodable message %d = %t, %v", msg.StreamSeq, fresh, err)
			}
			if i < named {
				want = append(want, NoticeGiveUp{ID: given.ID, Consumer: msg.Consumer, Subject: msg.Subject,
					StreamSeq: msg.StreamSeq, LastError: "bad message"})
			}
		}
	})
	assertIntakeFaultBatch(t, st, "LEGION", burst, want)
	if notices := intakeNotices(t, st); len(notices) != 0 {
		t.Fatalf("undecodable messages queued controller notices: %+v", notices)
	}
}

func assertIntakeFaultBatch(t *testing.T, st *store.Store, project string, count int, names []NoticeGiveUp) {
	t.Helper()
	inTx(t, st, func(tx pgx.Tx) {
		faults, err := NewStore().OperatorFaults(t.Context(), tx, project, 0)
		must(t, err)
		if len(faults) != 1 || faults[0].Kind != string(IntakeGaveUpNotice) || faults[0].Issue != project ||
			faults[0].NoticeRow != nil || faults[0].Evidence.Count != count || !reflect.DeepEqual(faults[0].Evidence.GiveUps, names) {
			t.Fatalf("intake fault batches = %+v, want one project fault counting %d and naming %+v", faults, count, names)
		}
	})
}

func TestEachGiveUpIsCountedInExactlyOneIntakeFault(t *testing.T) {
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	registerIntakeController(t, st, "LEGION")

	var given []IntakeFailure
	for i, consumer := range intakeConsumers("LEGION") {
		message := failingMessage("LEGION", uint64(100+i))
		message.Consumer = consumer
		given = append(given, giveUpAt(t, st, message, now.Add(time.Duration(i)*time.Second)))
	}

	later := now.Add(2 * time.Minute)
	first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = first.Rollback(ctx) }()
	failed, err := records.NoteFailure(ctx, first, failingMessage("LEGION", 200), 21, "the handler failed", later)
	must(t, err)
	gave, ok, err := records.GiveUpIntakeMessage(ctx, first, "LEGION", failed.ID, GiveUpBound, failed.LastError, later)
	if err != nil || !ok {
		t.Fatalf("the first of two overlapping give-ups = %t, %v", ok, err)
	}
	type answer struct {
		failure IntakeFailure
		err     error
	}
	second := make(chan answer, 1)
	go func() {
		var got answer
		got.err = store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			failed, err := records.NoteFailure(ctx, tx, failingMessage("LEGION", 201), 21, "the handler failed", later)
			if err != nil {
				return err
			}
			got.failure, _, err = records.GiveUpIntakeMessage(ctx, tx, "LEGION", failed.ID, GiveUpBound, failed.LastError, later)
			return err
		})
		second <- got
	}()
	returned := false
	var got answer
	testwait.Eventually(t, "the second give-up to wait for the first fault write or to return", func() bool {
		select {
		case got = <-second:
			returned = true
			return true
		default:
		}
		var waiting int
		err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("transactionid")).Scan(&waiting)
		return err == nil && waiting > 0
	})
	must(t, first.Commit(ctx))
	if !returned {
		got = <-second
	}
	must(t, got.err)
	given = append(given, gave, got.failure)
	if notices := intakeNotices(t, st); len(notices) != 0 {
		t.Fatalf("new give-ups queued controller notices: %+v", notices)
	}
	var faults []OperatorFault
	inTx(t, st, func(tx pgx.Tx) {
		faults, err = records.OperatorFaults(ctx, tx, "LEGION", 0)
		must(t, err)
	})
	if len(faults) != 2 {
		t.Fatalf("faults = %+v; want a batch for each of the two minutes", faults)
	}
	for i, batch := range [][]IntakeFailure{given[3:], given[:3]} {
		fault := faults[i]
		members := make([]NoticeGiveUp, 0, len(batch))
		for _, failure := range batch {
			members = append(members, namedGiveUp(failure))
			if failure.NoticeID != 0 || noticeIDOf(t, st, failure.ID) != 0 {
				t.Errorf("new give-up %d kept a controller notice ID", failure.ID)
			}
		}
		if fault.Evidence.Count != len(batch) || !reflect.DeepEqual(fault.Evidence.GiveUps, members) {
			t.Fatalf("batch %d = %+v, want %d give-ups named %+v", i, fault, len(batch), members)
		}
	}
}

func TestAGiveUpStillJoinsItsFaultAfterAControllerRegisters(t *testing.T) {
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	assertIntakeFaultBatch(t, st, "LEGION", 1, []NoticeGiveUp{namedGiveUp(first)})
	registerIntakeController(t, st, "LEGION")
	second := giveUpAt(t, st, failingMessage("LEGION", 42), now.Add(time.Second))
	assertIntakeFaultBatch(t, st, "LEGION", 2, []NoticeGiveUp{namedGiveUp(first), namedGiveUp(second)})
	if got := intakeNotices(t, st); len(got) != 0 {
		t.Fatalf("give-ups queued controller notices: %+v", got)
	}
	for _, failure := range []IntakeFailure{first, second} {
		if failure.NoticeID != 0 || noticeIDOf(t, st, failure.ID) != 0 {
			t.Fatalf("give-up %d linked to a controller notice", failure.ID)
		}
	}
}

// The intake-gave-up notice is a controller notice and no architect's: the give-up is the
// daemon's own, of no issue an architect runs. The validation takes it in a ControllerNotice with
// its count and the give-ups it names, and refuses it in a Notice, and refuses it naming none.
func TestTheIntakeGaveUpNoticeIsOneOfTheControllerOnlyNoticeKinds(t *testing.T) {
	if class, classed := ControllerNoticeClass(IntakeGaveUpNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake, so a notice of it reaches the controller", IntakeGaveUpNotice, class, classed)
	}
	if validNoticeKind(IntakeGaveUpNotice) {
		t.Fatalf("the %s kind is on the architect's own list, so an architect would be told a give-up meant for the controller", IntakeGaveUpNotice)
	}
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	giveUps := []NoticeGiveUp{{ID: 41, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-208.issue.updated"}}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}, at); err != nil {
		t.Fatalf("a historical intake-gave-up notice is refused: %v", err)
	}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice}, at); err == nil {
		t.Fatalf("a notice that counts and names no give-up is taken, and a controller reading it would learn nothing")
	}
	if _, err := NewOutboxRow("LEGION", Notice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: giveUps}, at); err == nil {
		t.Fatalf("the notice is taken as an architect's notice, which is the one reader that cannot act on it")
	}
}
