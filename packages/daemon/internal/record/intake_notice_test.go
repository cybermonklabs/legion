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

type intakeNotice struct {
	row    OutboxRow
	notice Notice
}

func intakeNotices(t *testing.T, st *store.Store) []intakeNotice {
	t.Helper()
	ctx := context.Background()
	var notices []intakeNotice
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
			where kind = 'notice' and payload->>'kind' = 'event-given-up' order by id`)
		must(t, err)
		defer rows.Close()
		for rows.Next() {
			row, err := scanOutbox(rows)
			must(t, err)
			payload, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the event-given-up notice %d: %v", row.ID, err)
			}
			notices = append(notices, intakeNotice{row: row, notice: payload.(Notice)})
		}
		must(t, rows.Err())
	})
	return notices
}

func architectGiveUps(issue string, count int, giveUps ...NoticeGiveUp) Notice {
	return Notice{Kind: EventGivenUpNotice, Role: claim.RoleArchitect, Reason: eventGivenUpReason(issue), Count: count, GiveUps: giveUps}
}

func noticeGiveUps(n int) []NoticeGiveUp {
	giveUps := make([]NoticeGiveUp, n)
	for i := range giveUps {
		giveUps[i] = NoticeGiveUp{ID: int64(i + 1), Consumer: "legion-go-LEGION-dispatch", Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-%d.issue.updated", i+1)}
	}
	return giveUps
}

func noticeIDOf(t *testing.T, st *store.Store, id int64) int64 {
	t.Helper()
	var notice int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(context.Background(), `select coalesce(notice_id, 0) from intake_failures where id = $1`, id).Scan(&notice))
	})
	return notice
}

func named(failure IntakeFailure) NoticeGiveUp {
	return NoticeGiveUp{ID: failure.ID, Consumer: failure.Consumer, Subject: storetext.Text(failure.Subject)}
}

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

func TestAGiveUpBeforeTheNoticeIsLeasedJoinsIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	st := migratedStore(t)
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")

	first := giveUpAt(t, st, failingMessage("LEGION", 41), now)
	second := giveUpAt(t, st, failingMessage("LEGION", 42), now.Add(10*time.Second))

	notices := intakeNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d event-given-up notices after two give-ups 10 seconds apart, want one: %#v", len(notices), notices)
	}
	got := notices[0]
	if got.row.Issue != "LEGION-208" {
		t.Errorf("the notice is queued on %q, want LEGION-208, the issue whose events were given up", got.row.Issue)
	}
	if want := now.Add(giveUpNoticeDelay); !got.row.NextAt.Equal(want) {
		t.Errorf("the notice is due at %s, want %s: the first give-up's time plus %s", got.row.NextAt.UTC(), want, giveUpNoticeDelay)
	}
	want := architectGiveUps("LEGION-208", 2, named(first), named(second))
	if !reflect.DeepEqual(got.notice, want) {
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
		t.Fatalf("the outbox holds %d event-given-up notices, want the leased one and the next: %#v", len(notices), notices)
	}
	leased, next := notices[0], notices[1]
	if want := architectGiveUps("LEGION-208", 1, named(first)); !reflect.DeepEqual(leased.notice, want) {
		t.Errorf("the leased notice reads %#v, want it as it was leased, %#v", leased.notice, want)
	}
	if next.row.ID != second.NoticeID || !next.row.NextAt.Equal(secondAt.Add(giveUpNoticeDelay)) {
		t.Errorf("the next notice is row %d due at %s, want row %d due at %s", next.row.ID, next.row.NextAt.UTC(), second.NoticeID, secondAt.Add(giveUpNoticeDelay))
	}
	if want := architectGiveUps("LEGION-208", 1, named(second)); !reflect.DeepEqual(next.notice, want) {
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
		t.Fatalf("the give-up after the second was counted in notice %d, want the second's notice %d, which no attempt has run", third.NoticeID, second.NoticeID)
	}

	notices := intakeNotices(t, st)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d event-given-up notices, want the retried one and the next: %#v", len(notices), notices)
	}
	retried, next := notices[0], notices[1]
	if want := architectGiveUps("LEGION-208", 1, named(first)); retried.row.ID != first.NoticeID ||
		!reflect.DeepEqual(retried.notice, want) {
		t.Errorf("the retried notice is row %d reading %#v, want row %d as its attempt read it, %#v", retried.row.ID, retried.notice, first.NoticeID, want)
	}
	if !next.row.NextAt.Equal(secondAt.Add(giveUpNoticeDelay)) {
		t.Errorf("the next notice is due at %s, want %s", next.row.NextAt.UTC(), secondAt.Add(giveUpNoticeDelay))
	}
	if want := architectGiveUps("LEGION-208", 2, named(second), named(third)); !reflect.DeepEqual(next.notice, want) {
		t.Errorf("the next notice reads %#v, want %#v", next.notice, want)
	}
	namedIn := map[int64][]int64{}
	counted := 0
	for _, n := range notices {
		counted += n.notice.Count
		for _, g := range n.notice.GiveUps {
			namedIn[g.ID] = append(namedIn[g.ID], n.row.ID)
		}
	}
	if counted != 3 {
		t.Errorf("the notices count %d give-ups, want the 3", counted)
	}
	for _, failure := range []IntakeFailure{first, second, third} {
		if kept := noticeIDOf(t, st, failure.ID); !reflect.DeepEqual(namedIn[failure.ID], []int64{kept}) {
			t.Errorf("give-up %d is named in notices %v and its record keeps notice %d, want it named in that one notice alone", failure.ID, namedIn[failure.ID], kept)
		}
	}
}

func TestANoticeNamesAtMostAHundredGiveUps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const burst = 150
	var names []NoticeGiveUp
	inTx(t, st, func(tx pgx.Tx) {
		for i := range burst {
			giveUp := NoticeGiveUp{ID: int64(i + 1), Consumer: intakeConsumers("LEGION")[i%3], Subject: fmt.Sprintf("notifications.dispatch.issue.LEGION-208.issue.updated.%d", i)}
			if _, err := records.countIntakeGiveUp(ctx, tx, "LEGION-208", giveUp, now.Add(time.Duration(i)*time.Millisecond)); err != nil {
				t.Fatalf("count give-up %d: %v", i+1, err)
			}
			if i < giveUpNoticeNames {
				names = append(names, giveUp)
			}
		}
	})
	notices := intakeNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d event-given-up notices after a burst, want one", len(notices))
	}
	got := notices[0].notice
	if got.Count != burst || len(got.GiveUps) != giveUpNoticeNames {
		t.Fatalf("the notice counts %d and names %d, want %d and %d", got.Count, len(got.GiveUps), burst, giveUpNoticeNames)
	}
	if !reflect.DeepEqual(got.GiveUps, names) {
		t.Errorf("the notice names %v, want the first %d give-ups in order", got.GiveUps, giveUpNoticeNames)
	}
}

func TestEachGiveUpIsCountedInExactlyOneNotice(t *testing.T) {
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
	given = append(given, gave, got.failure)
	if gave.NoticeID != got.failure.NoticeID {
		t.Errorf("two overlapping give-ups were counted in notices %d and %d, want one", gave.NoticeID, got.failure.NoticeID)
	}

	notices := intakeNotices(t, st)
	counted := 0
	namedIn := map[int64][]int64{}
	for _, n := range notices {
		counted += n.notice.Count
		for _, g := range n.notice.GiveUps {
			namedIn[g.ID] = append(namedIn[g.ID], n.row.ID)
		}
	}
	if counted != len(given) {
		t.Errorf("the notices count %d give-ups, want %d: %#v", counted, len(given), notices)
	}
	for _, failure := range given {
		kept := noticeIDOf(t, st, failure.ID)
		if !reflect.DeepEqual(namedIn[failure.ID], []int64{kept}) || kept == 0 {
			t.Errorf("give-up %d is named in notices %v and its record keeps notice %d, want it named in that one notice alone", failure.ID, namedIn[failure.ID], kept)
		}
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
		t.Fatalf("the outbox holds %d event-given-up notices after give-ups of two issues' events, want one for each: %#v", len(notices), notices)
	}
	for i, want := range []struct {
		issue string
		given IntakeFailure
	}{{"LEGION-208", first}, {"LEGION-209", second}} {
		got := notices[i]
		if got.row.Issue != want.issue || got.row.ID != want.given.NoticeID ||
			!reflect.DeepEqual(got.notice, architectGiveUps(want.issue, 1, named(want.given))) {
			t.Errorf("notice %d is row %d on %s reading %#v, want row %d on %s naming give-up %d", i, got.row.ID, got.row.Issue, got.notice,
				want.given.NoticeID, want.issue, want.given.ID)
		}
	}
}

func TestTheEventGivenUpNoticeIsTheArchitectsAlone(t *testing.T) {
	t.Parallel()
	if !validNoticeKind(EventGivenUpNotice) {
		t.Fatalf("the %s kind is not on the architect's list, so the notice the daemon writes would be refused", EventGivenUpNotice)
	}
	if class, classed := ControllerNoticeClass(EventGivenUpNotice); classed {
		t.Fatalf("the %s kind is classed %q for the controller, want no class: the issue's architect is told", EventGivenUpNotice, class)
	}
	at := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	giveUps := []NoticeGiveUp{{ID: 41, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-208.issue.updated"}}
	if _, err := NewOutboxRow("LEGION-208", architectGiveUps("LEGION-208", 1, giveUps...), at); err != nil {
		t.Fatalf("the notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: EventGivenUpNotice, Role: claim.RoleArchitect, Reason: "r"}, at); err == nil {
		t.Fatalf("a notice that counts and names no give-up is taken, and an architect reading it would learn nothing")
	}
	if _, err := NewOutboxRow("LEGION", ControllerNotice{Kind: "intake-gave-up", Count: 1, GiveUps: giveUps}, at); err == nil {
		t.Fatalf("the controller's intake-gave-up notice is still taken")
	}
}
