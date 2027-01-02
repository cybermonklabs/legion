package record

import (
	"context"
	"fmt"
	"reflect"
	"strings"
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

// recordGiveUpIssue records the Legion issue whose event message is, so that its give-up keeps a
// record: the give-up of an event of an issue no one records keeps none.
func recordGiveUpIssue(t *testing.T, st *store.Store, message IntakeMessage) {
	t.Helper()
	key, ok := GiveUpIssue(message.Project, message.Subject)
	if !ok {
		return
	}
	var recorded *Issue
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		recorded, err = NewStore().Issue(context.Background(), tx, key)
		must(t, err)
	})
	if recorded == nil {
		seedGiveUpIssue(t, st, message.Project, key)
	}
}

func giveUpAt(t *testing.T, st *store.Store, message IntakeMessage, now time.Time) IntakeFailure {
	t.Helper()
	recordGiveUpIssue(t, st, message)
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

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
type intakeNotice struct {
	row    OutboxRow
	notice Notice
}

// intakeNotices are the message-refused notices that a give-up record names.
func intakeNotices(t *testing.T, st *store.Store) []intakeNotice {
	t.Helper()
	ctx := context.Background()
	var notices []intakeNotice
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
			where kind = 'notice' and payload->>'kind' = 'message-refused'
				and exists (select 1 from intake_failures told where told.notice_id = outbox.id)
			order by id`)
		must(t, err)
		defer rows.Close()
		for rows.Next() {
			row, err := scanOutbox(rows)
			must(t, err)
			payload, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the give-up notice %d: %v", row.ID, err)
			}
			notices = append(notices, intakeNotice{row: row, notice: payload.(Notice)})
		}
		must(t, rows.Err())
	})
	return notices
}

// toldIn are the ids of the give-up records that name notice, in id order.
func toldIn(t *testing.T, st *store.Store, notice int64) []int64 {
	t.Helper()
	var ids []int64
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select id from intake_failures where notice_id = $1 order by id`, notice)
		must(t, err)
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		must(t, err)
	})
	return ids
}

func architectGiveUps(issue string, count int, failures ...IntakeFailure) Notice {
	named := make([]namedGiveUp, len(failures))
	for i, failure := range failures {
		named[i] = namedGiveUp{id: failure.ID, consumer: failure.Consumer, subject: storetext.Text(failure.Subject)}
=======
func noticeGiveUps(n int) []NoticeGiveUp {
	giveUps := make([]NoticeGiveUp, n)
	for i := range giveUps {
		giveUps[i] = NoticeGiveUp{ID: int64(i + 1), Consumer: "legion-go-LEGION-dispatch", Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-%d.issue.updated", i+1)}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	return giveUpsNotice(issue, count, named)
}

func TestIntakeFailureRecordsDoNotQueueControllerNotices(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	registerIntakeController(t, st, "LEGION")
	now := time.Now().UTC()
	ctx := t.Context()
	giveUpAt(t, st, failingMessage("LEGION", 41), now)
	inTx(t, st, func(tx pgx.Tx) {
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		must(t, tx.QueryRow(context.Background(), `select coalesce(notice_id, 0) from intake_failures where id = $1`, id).Scan(&notice))
	})
	return notice
}

func leaseNotice(t *testing.T, st *store.Store, id int64, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	records := NewStore()
	var token string
	inTx(t, st, func(tx pgx.Tx) {
		claimed, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
=======
		records := NewStore()
		undecodable, recorded, err := records.RecordUndecodable(ctx, tx, failingMessage("LEGION", 42), 1, "decode failed", now)
		if err != nil || !recorded || !undecodable.GivenUp() {
			t.Fatalf("record undecodable = %+v, %t, %v", undecodable, recorded, err)
		}
		open, err := records.NoteFailure(ctx, tx, failingMessage("LEGION", 43), 1, "apply failed", now)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		must(t, err)
		swept, err := records.SweepPassedFailures(ctx, tx, "LEGION", []int64{open.ID}, now.Add(time.Second), now.Add(2*time.Second))
		if err != nil || len(swept) != 1 || swept[0].ID != open.ID {
			t.Fatalf("swept failures = %+v, %v, want the recorded failure %d", swept, err, open.ID)
		}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		token = claimed.LeaseToken
	})
	return token
}

func TestAGiveUpBeforeTheNoticeIsLeasedJoinsIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
	refused, err := NewOutboxRow("LEGION-208", Notice{Kind: MessageRefusedNotice, Role: claim.RoleArchitect, Reason: "a message the issue's lane refused"}, now)
	must(t, err)
	var other int64
	inTx(t, st, func(tx pgx.Tx) {
		other, err = NewStore().EnqueueID(ctx, tx, refused)
		must(t, err)
	})

	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	second := giveUpAt(t, st, failingMessage("LEGION", 42), now.Add(10*time.Second))

	if first.NoticeID == other {
		t.Fatalf("the give-up joined the message-refused notice %d that tells of no give-up", other)
	}
	notices := intakeNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d give-up notices after two give-ups 10 seconds apart, want one: %#v", len(notices), notices)
	}
	got := notices[0]
	if got.row.Issue != "LEGION-208" {
		t.Errorf("the notice is queued on %q, want LEGION-208, the issue whose events were given up", got.row.Issue)
	}
	if want := now.Add(giveUpNoticeDelay); !got.row.NextAt.Equal(want) {
		t.Errorf("the notice is due at %s, want %s: the first give-up's time plus %s", got.row.NextAt.UTC(), want, giveUpNoticeDelay)
	}
	if want := architectGiveUps("LEGION-208", 2, first, second); !reflect.DeepEqual(got.notice, want) {
		t.Errorf("the notice reads %#v, want %#v", got.notice, want)
	}
	for _, failure := range []IntakeFailure{first, second} {
		if failure.NoticeID != got.row.ID || noticeIDOf(t, st, failure.ID) != got.row.ID {
			t.Errorf("the record %d keeps notice %d (answered %d), want %d", failure.ID, noticeIDOf(t, st, failure.ID), failure.NoticeID, got.row.ID)
		}
	}
}

func TestAGiveUpThatFindsTheNoticeLeasedOpensTheNext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")

	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	leasedAt := now.Add(giveUpNoticeDelay)
	leaseNotice(t, st, first.NoticeID, leasedAt)

	secondAt := leasedAt.Add(time.Second)
	second := giveUpAt(t, st, failingMessage("LEGION", 42), secondAt)
	if second.NoticeID == first.NoticeID {
		t.Fatalf("the give-up made while notice %d was leased joined it; want a notice of its own", first.NoticeID)
	}
	notices := intakeNotices(t, st)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d give-up notices, want the leased one and the next: %#v", len(notices), notices)
	}
	leased, next := notices[0], notices[1]
	if want := architectGiveUps("LEGION-208", 1, first); !reflect.DeepEqual(leased.notice, want) {
		t.Errorf("the leased notice reads %#v, want it as it was leased, %#v", leased.notice, want)
	}
	if next.row.ID != second.NoticeID || !next.row.NextAt.Equal(secondAt.Add(giveUpNoticeDelay)) {
		t.Errorf("the next notice is row %d due at %s, want row %d due at %s", next.row.ID, next.row.NextAt.UTC(), second.NoticeID, secondAt.Add(giveUpNoticeDelay))
	}
	if want := architectGiveUps("LEGION-208", 1, second); !reflect.DeepEqual(next.notice, want) {
		t.Errorf("the next notice reads %#v, want %#v", next.notice, want)
	}
}

func TestAGiveUpAfterAFailedAttemptOfTheNoticeOpensTheNext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")

	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	leasedAt := now.Add(giveUpNoticeDelay)
	token := leaseNotice(t, st, first.NoticeID, leasedAt)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, first.NoticeID, token, leasedAt.Add(time.Second), "the architect's topic timed out", nil))
	})

	secondAt := leasedAt.Add(time.Minute)
	second := giveUpAt(t, st, failingMessage("LEGION", 42), secondAt)
	if second.NoticeID == first.NoticeID {
		t.Fatalf("the give-up after a failed attempt of notice %d joined it; want a notice of its own", first.NoticeID)
	}
	third := giveUpAt(t, st, failingMessage("LEGION", 43), secondAt.Add(5*time.Second))
	if third.NoticeID != second.NoticeID {
		t.Fatalf("the give-up after the second was told in notice %d, want the second's notice %d, which no attempt has run", third.NoticeID, second.NoticeID)
	}

	notices := intakeNotices(t, st)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d give-up notices, want the retried one and the next: %#v", len(notices), notices)
	}
	retried, next := notices[0], notices[1]
	if want := architectGiveUps("LEGION-208", 1, first); retried.row.ID != first.NoticeID ||
		!reflect.DeepEqual(retried.notice, want) {
		t.Errorf("the retried notice is row %d reading %#v, want row %d as its attempt read it, %#v", retried.row.ID, retried.notice, first.NoticeID, want)
	}
	if !next.row.NextAt.Equal(secondAt.Add(giveUpNoticeDelay)) {
		t.Errorf("the next notice is due at %s, want %s", next.row.NextAt.UTC(), secondAt.Add(giveUpNoticeDelay))
	}
	if want := architectGiveUps("LEGION-208", 2, second, third); !reflect.DeepEqual(next.notice, want) {
		t.Errorf("the next notice reads %#v, want %#v", next.notice, want)
	}
	for notice, want := range map[int64][]int64{retried.row.ID: {first.ID}, next.row.ID: {second.ID, third.ID}} {
		if got := toldIn(t, st, notice); !reflect.DeepEqual(got, want) {
			t.Errorf("notice %d is named by the records %v, want %v", notice, got, want)
		}
	}
}

func TestAGiveUpNoticeNamesAtMostTwentyGiveUps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	const burst = giveUpNoticeNames + 7
	var given []IntakeFailure
	for i := range burst {
		message := failingMessage("LEGION", uint64(100+i))
		message.Consumer = intakeConsumers("LEGION")[i%3]
		given = append(given, giveUpAt(t, st, message, now.Add(time.Duration(i)*time.Millisecond)))
	}
	notices := intakeNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d give-up notices after a burst, want one", len(notices))
	}
	got := notices[0].notice
	if want := architectGiveUps("LEGION-208", burst, given[:giveUpNoticeNames]...); !reflect.DeepEqual(got, want) {
		t.Errorf("the notice reads\n%q\nwant the first %d give-ups named, in order:\n%q", got.Reason, giveUpNoticeNames, want.Reason)
	}
	if !strings.Contains(got.Reason, fmt.Sprintf("%d events of LEGION-208", burst)) || !strings.Contains(got.Reason, "; and 7 more.") ||
		strings.Contains(got.Reason, fmt.Sprintf("%d (consumer", given[giveUpNoticeNames].ID)) {
		t.Errorf("the notice reads %q, want it to count %d events, name %d and say 7 more", got.Reason, burst, giveUpNoticeNames)
	}
}

func TestEachGiveUpIsToldInExactlyOneNotice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")

	var given []IntakeFailure
	for i, consumer := range intakeConsumers("LEGION") {
		message := failingMessage("LEGION", uint64(100+i))
		message.Consumer = consumer
		given = append(given, giveUpAt(t, st, message, now.Add(time.Duration(i)*time.Second)))
	}
	leaseNotice(t, st, given[0].NoticeID, now.Add(giveUpNoticeDelay))

	later := now.Add(2 * giveUpNoticeDelay)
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
	testwait.Eventually(t, "the second give-up to wait on the issue's notice lock or to return", func() bool {
		select {
		case got = <-second:
			returned = true
			return true
		default:
		}
		var waiting int
		err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting)
		return err == nil && waiting > 0
	})
	must(t, first.Commit(ctx))
	if !returned {
		got = testwait.Receive(t, "the second give-up to return", second)
	}
	must(t, got.err)
	if gave.NoticeID != got.failure.NoticeID {
		t.Errorf("two overlapping give-ups were told in notices %d and %d, want one", gave.NoticeID, got.failure.NoticeID)
	}
	given = append(given, gave, got.failure)

	byID := map[int64]IntakeFailure{}
	for _, failure := range given {
		whole, found := failureOf(t, st, failure.ID)
		if !found || whole.NoticeID == 0 {
			t.Fatalf("give-up %d keeps no record naming its notice", failure.ID)
		}
		byID[failure.ID] = whole
	}
	told := 0
	for _, notice := range intakeNotices(t, st) {
		var named []IntakeFailure
		for _, id := range toldIn(t, st, notice.row.ID) {
			named = append(named, byID[id])
		}
		told += len(named)
		if want := architectGiveUps("LEGION-208", len(named), named...); !reflect.DeepEqual(notice.notice, want) {
			t.Errorf("notice %d reads %q, want the give-ups whose records name it, %q", notice.row.ID, notice.notice.Reason, want.Reason)
		}
	}
	if told != len(given) {
		t.Errorf("the notices tell %d give-ups, want %d", told, len(given))
	}
}

func TestGiveUpsOfTwoIssuesEventsGoToEachIssuesOwnNotice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
	seedGiveUpIssue(t, st, "LEGION", "LEGION-209")

	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	message := failingMessage("LEGION", 42)
	message.Subject = "notifications.dispatch.issue.LEGION-209.issue.updated"
	second := giveUpAt(t, st, message, now.Add(time.Second))
	notices := intakeNotices(t, st)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d give-up notices after give-ups of two issues' events, want one for each: %#v", len(notices), notices)
	}
	for i, want := range []struct {
		issue string
		given IntakeFailure
	}{{"LEGION-208", first}, {"LEGION-209", second}} {
		got := notices[i]
		if got.row.Issue != want.issue || got.row.ID != want.given.NoticeID ||
			!reflect.DeepEqual(got.notice, architectGiveUps(want.issue, 1, want.given)) {
			t.Errorf("notice %d is row %d on %s reading %#v, want row %d on %s naming give-up %d", i, got.row.ID, got.row.Issue, got.notice,
				want.given.NoticeID, want.issue, want.given.ID)
		}
	}
=======
		var copies int
		must(t, tx.QueryRow(ctx, `select count(*) from outbox
			where kind = 'controller_notice' and payload->>'kind' = 'intake-gave-up'`).Scan(&copies))
		if copies != 0 {
			t.Fatalf("%d intake give-up notices queued for the controller, want zero", copies)
		}
	})
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
}

func TestTheGiveUpNoticeIsTheArchitectsAndNamesWhatAnOperatorRuns(t *testing.T) {
	t.Parallel()
	if class, classed := ControllerNoticeClass(MessageRefusedNotice); classed {
		t.Fatalf("the %s kind is classed %q for the controller, want no class: the issue's architect is told", MessageRefusedNotice, class)
	}
	notice := giveUpsNotice("LEGION-208", 3, []namedGiveUp{
		{id: 41, consumer: "legion-go-LEGION-dispatch", subject: "notifications.dispatch.issue.LEGION-208.issue.updated"},
		{id: 42, consumer: "legion-go-LEGION-dispatch", subject: "notifications.dispatch.issue.LEGION-208.issue.closed"},
	})
	want := "Legion could not process 3 events of LEGION-208 and gave up: it applies no given-up event unless an operator replays it, " +
		"so what Legion holds of LEGION-208 can be out of date. The give-ups, by record: " +
		"41 (consumer legion-go-LEGION-dispatch, subject notifications.dispatch.issue.LEGION-208.issue.updated); " +
		"42 (consumer legion-go-LEGION-dispatch, subject notifications.dispatch.issue.LEGION-208.issue.closed); and 1 more. " +
		"An operator applies one again with `legion intake replay --give-up <id>`, or closes it with " +
		"`legion intake discard --give-up <id> --reason <why>`."
	if notice.Kind != MessageRefusedNotice || notice.Role != claim.RoleArchitect || notice.Reason != want {
		t.Fatalf("the notice is %s for %s reading\n%q\nwant message-refused for the architect reading\n%q", notice.Kind, notice.Role, notice.Reason, want)
	}
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	if _, err := NewOutboxRow("LEGION-208", notice, at); err != nil {
		t.Fatalf("the notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: "intake-gave-up"}, at); err == nil {
		t.Fatalf("the controller's intake-gave-up notice is still taken")
	}
}
