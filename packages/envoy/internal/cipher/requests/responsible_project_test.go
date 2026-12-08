package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// wantListed fails t unless exactly the logins in want, of every login in all, list recordID.
func wantListed(t *testing.T, m *Machine, recordID string, all, want []string) {
	t.Helper()
	for _, login := range all {
		if _, got := listedRow(t, m, login, PendingStates{}, recordID); got != slices.Contains(want, login) {
			t.Errorf("%s's list holds record %s: %v; want %v", login, recordID, got, slices.Contains(want, login))
		}
	}
}

// TestOtherPeoplesRowsCostTheListOneBound: a reader with no request of their own reads a list of
// many people's requests, each naming its own operator as responsible and touching the public
// TEAM, while Dispatch takes 300 ms to answer each question (slowAccess), on a clocktest.Fake
// that is the machine's clock too, so each question moves the list's clocks 300 ms and no time of
// the wall clock passes. Before the fallback none of these rows was on the reader's list, and none
// asked Dispatch anything. Each now asks whether its own person may see it, but all of them share
// listFallbackBound: once it is spent, the rest are left off without a question, so the list costs
// the bound's worth of questions, not two per row. The reader's own question about TEAM is the
// same for every row and is asked once for the list (withAccessMemo), so after the first row each
// costs one question. It counts the questions Dispatch was asked about projects; the reader's one
// member-kind read, made before the clock starts (listApprovesSecrets), is answered at once and
// counted apart (kindApart). Every row the clock left off is off exactly the list it should be
// off, since its responsible person may see it, so the list writes one line counting them and no
// line for any one of them. Only the questions move the fake, so the list runs on a goroutine of
// its own (onItsOwn) and the test waits for its answer (testwait.Receive).
func TestOtherPeoplesRowsCostTheListOneBound(t *testing.T) {
	t.Parallel()
	const rows = 20
	const takes = 300 * time.Millisecond
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	for i := range rows {
		operator := fmt.Sprintf("op%02d@example.com", i)
		enr, key := newEnrollment(t, m.Store, "session", fmt.Sprintf("box-slow-%02d", i), new(operator), nil)
		if req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), ""); err != nil || req.State != "pending" {
			t.Fatalf("Create = %+v, %v; want it pending", req, err)
		}
	}
	answerFrom(t, m, dispatchRows(publicTeam))
	fake := clocktest.New(time.Now())
	m.Clock = fake
	var asked, kinds atomic.Int32
	m.Projects = kindApart{slowAccess: slowAccess{inner: m.Projects, takes: takes, asked: &asked, clock: fake}, inner: m.Projects, kinds: &kinds}
	capture := captureRecords(m)
	ctx := t.Context()
	got := testwait.Receive(t, "insider's list", onItsOwn(func() ([]PendingSummary, error) {
		return m.PendingForApprover(ctx, insider, PendingStates{})
	}))
	if got.err != nil || len(got.value) != 0 {
		t.Fatalf("PendingForApprover(%s) = %d rows, %v; want none: every row is another person's, who may see it", insider, len(got.value), got.err)
	}
	t.Logf("the list asked Dispatch %d questions for %d other people's rows", asked.Load(), rows)
	if n := kinds.Load(); n != 1 {
		t.Errorf("the list read %s's member kind %d times; want once", insider, n)
	}
	// Without the clock the list asks one question per row and the reader's once (21 here,
	// 6.3 s). With it, the 300 ms questions start at 0, 300, ..., 1800 ms of the fake, and the
	// seventh, the sixth row's, moves it past the 2 s clock: 7 questions, and no row after the
	// sixth asks one. The fake moves only as the questions move it, so the count is exact. The
	// test does not read listFallbackBound, so a clock taken away, or one as long as Dispatch's
	// 5 s wait, fails it.
	const asks = 7
	if asked.Load() != asks {
		t.Fatalf("the list asked Dispatch %d questions for %d other people's rows; want %d", asked.Load(), rows, asks)
	}
	// The first row is read whole in two questions and every later one in one, the reader's
	// answer kept for the list. Rows 7 to 20 start after the clock ended, and are left off before
	// their read. The sixth row's question is the move of the fake that ends the clock, and its
	// answer and the clock's end reach the row together, so that row is either read or cut: the
	// clock left off 14 or 15 rows.
	wantNoLine(t, capture, rowUnansweredMessage, fallbackUnreadMessage)
	cut := linesOf(capture, fallbackCutMessage)
	if len(cut) != 1 {
		t.Fatalf("the list wrote %d lines counting the rows its clock left off: %v; want one", len(cut), cut)
	}
	n, err := strconv.Atoi(cut[0]["rows"])
	if err != nil || n < rows-(asks-1) || n > rows-(asks-2) || cut[0]["reader"] != insider || cut[0]["level"] != "WARN" {
		t.Fatalf("the list's count line = %v; want WARN, reader %s and %d or %d rows", cut[0], insider, rows-(asks-1), rows-(asks-2))
	}
}

// The probe must keep a failed question and the member-kind verdict while it fills
// past 151 newer unavailable rows in two batches to the 100 older visible rows.
// Each project question moves the fake 2.5 s; asking again passes the route's 4 s
// bound before the third batch can be read.
func TestPendingProbeKeepsVisibilityAcrossBatches(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	pod, key := everyonesPod(t, m, "pod-probe-batches", "")
	plain, err := m.Create(t.Context(), pod, signRequest(t, m, key, "rotate the shared key", "SHARED_KEY"), "")
	if err != nil || plain.RecordID == nil {
		t.Fatalf("Create(plain) = %+v, %v; want pending", plain, err)
	}
	want := storetest.ClonePendingRecords(t, m.Store, *plain.RecordID, 100)
	pod, key = everyonesPod(t, m, "pod-probe-unanswered", "")
	keyed, err := m.Create(t.Context(), pod, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
	if err != nil || keyed.RecordID == nil {
		t.Fatalf("Create(TEAM-7) = %+v, %v; want pending", keyed, err)
	}
	storetest.ClonePendingRecords(t, m.Store, *keyed.RecordID, 151)
	dispatch := answerFrom(t, m, dispatchRows(publicTeam))
	dispatch.SetProjectsDown(true)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	var asked, kinds atomic.Int32
	m.Projects = kindApart{
		slowAccess: slowAccess{inner: m.Projects, takes: 2500 * time.Millisecond, asked: &asked, clock: fake},
		inner:      m.Projects, kinds: &kinds,
	}
	captureRecords(m)
	ctx, cancel := fake.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	type page struct {
		rows  []PendingSummary
		after string
	}
	got := testwait.Receive(t, "the unmarked probe across three candidate batches", onItsOwn(func() (page, error) {
		rows, after, err := m.PendingProbeForApprover(ctx, insider, PendingStates{})
		return page{rows: rows, after: after}, err
	}))
	var ids []string
	for _, row := range got.value.rows {
		ids = append(ids, row.RecordID)
	}
	t.Logf("probe returned %d rows, continuation %q, error %v; project questions %d, member-kind reads %d", len(ids), got.value.after, got.err, asked.Load(), kinds.Load())
	if got.err != nil || got.value.after != "" || !slices.Equal(ids, want) {
		t.Errorf("PendingProbeForApprover = %v, %q, %v; want exactly %v without continuation", ids, got.value.after, got.err, want)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the probe asked %d project questions; want one failed question for all batches", n)
	}
	if n := kinds.Load(); n != 1 {
		t.Errorf("the probe read the member kind %d times; want once", n)
	}
}

// A fallback read's first question crosses its 2 s clock. All 251 candidates
// belong to another person: 101 in each full batch, then 49 in the final batch.
// One line must count every cut across all three batches. The question runs on
// the 3 s clock of the reader's own rows, so its answer can reach a waiting row
// together with the fallback clock's end. A row that takes the answer asks about
// its responsible person on the ended clock. Only live-context access questions
// are counted (dispatchQuestions): that cache miss fails at once and moves nothing.
func TestPendingProbeCountsFallbackCutsAcrossBatches(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want pending", req, err)
	}
	storetest.ClonePendingRecords(t, m.Store, *req.RecordID, 251)
	answerFrom(t, m, dispatchRows(publicTeam))
	fake := clocktest.New(time.Now())
	m.Clock = fake
	var asked, kinds atomic.Int32
	m.Projects = dispatchQuestions{kindApart{
		slowAccess: slowAccess{inner: m.Projects, takes: 2500 * time.Millisecond, asked: &asked, clock: fake},
		inner:      m.Projects, kinds: &kinds,
	}}
	capture := captureRecords(m)
	ctx := t.Context()
	got := testwait.Receive(t, "the unmarked probe's fallback rows", onItsOwn(func() ([]PendingSummary, error) {
		rows, after, err := m.PendingProbeForApprover(ctx, insider, PendingStates{})
		if after != "" {
			return rows, fmt.Errorf("unexpected continuation %q", after)
		}
		return rows, err
	}))
	if got.err != nil || len(got.value) != 0 {
		t.Fatalf("PendingProbeForApprover = %d rows, %v; want none of another person's rows", len(got.value), got.err)
	}
	cut := linesOf(capture, fallbackCutMessage)
	t.Logf("fallback cut lines: %v; project questions %d, member-kind reads %d", cut, asked.Load(), kinds.Load())
	if len(cut) != 1 || cut[0]["rows"] != "251" || cut[0]["reader"] != insider || cut[0]["level"] != "WARN" {
		t.Errorf("fallback cut lines = %v; want one WARN counting all 251 rows for %s", cut, insider)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the probe asked %d project questions; want only the first, before the fallback clock ended", n)
	}
	if n := kinds.Load(); n != 1 {
		t.Errorf("the probe read the member kind %d times; want once", n)
	}
	wantNoLine(t, capture, rowUnansweredMessage, fallbackUnreadMessage)
}

// TestPendingProbeLogsFallbackCutsOnlyAfterSuccess: a failed probe has cut 101 of the 151 newer
// fallback rows when its route clock ends before the next batch. It must neither log that partial
// count nor take the reader's warning slot. The same reader's next probe completes its lookahead
// without waiting for CacheTTL and logs all 151 cuts, even though its continuation makes the
// unmarked handler refuse the list rather than return its first page. Only live-context access
// questions are counted (dispatchQuestions). A late cancel of the list clock's question context
// may let its answer through. A cache miss on an ended context must fail at once without
// another question or move of the fake.
func TestPendingProbeLogsFallbackCutsOnlyAfterSuccess(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	pod, podKey := everyonesPod(t, m, "pod-probe-finalization", "")
	plain, err := m.Create(t.Context(), pod, signRequest(t, m, podKey, "rotate the shared key", "SHARED_KEY"), "")
	if err != nil || plain.RecordID == nil {
		t.Fatalf("Create(plain) = %+v, %v; want pending", plain, err)
	}
	want := storetest.ClonePendingRecords(t, m.Store, *plain.RecordID, 101)
	keyed, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
	if err != nil || keyed.RecordID == nil {
		t.Fatalf("Create(TEAM-7) = %+v, %v; want pending", keyed, err)
	}
	storetest.ClonePendingRecords(t, m.Store, *keyed.RecordID, 151)
	answerFrom(t, m, dispatchRows(publicTeam))
	projects := m.Projects
	fake := clocktest.New(time.Now())
	m.Clock = fake
	var asked, kinds atomic.Int32
	m.Projects = dispatchQuestions{kindApart{
		slowAccess: slowAccess{inner: projects, takes: 4500 * time.Millisecond, asked: &asked, clock: fake},
		inner:      projects, kinds: &kinds,
	}}
	capture := captureRecords(m)
	ctx, cancel := fake.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	type page struct {
		rows  []PendingSummary
		after string
	}
	failed := testwait.Receive(t, "the probe whose route ends before its unread batches", onItsOwn(func() (page, error) {
		rows, after, err := m.PendingProbeForApprover(ctx, insider, PendingStates{})
		return page{rows: rows, after: after}, err
	}))
	t.Logf("failed probe returned %d rows, continuation %q, error %v; fallback cut lines: %v", len(failed.value.rows), failed.value.after, failed.err, linesOf(capture, fallbackCutMessage))
	if !errors.Is(failed.err, context.DeadlineExceeded) || len(failed.value.rows) != 0 || failed.value.after != "" {
		t.Errorf("PendingProbeForApprover = %d rows, %q, %v; want no rows or continuation and DeadlineExceeded", len(failed.value.rows), failed.value.after, failed.err)
	}
	wantNoLine(t, capture, fallbackCutMessage, rowUnansweredMessage, fallbackUnreadMessage)
	if n := asked.Load(); n != 1 {
		t.Errorf("the failed probe asked %d project questions; want only the first", n)
	}
	if n := kinds.Load(); n != 1 {
		t.Errorf("the failed probe read the member kind %d times; want once", n)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("the failed probe left clocks armed: %v", armed)
	}

	ctx = t.Context()
	completed := testwait.Receive(t, "the same reader's next probe through successful lookahead", onItsOwn(func() (page, error) {
		rows, after, err := m.PendingProbeForApprover(ctx, insider, PendingStates{})
		return page{rows: rows, after: after}, err
	}))
	var ids []string
	for _, row := range completed.value.rows {
		ids = append(ids, row.RecordID)
	}
	if completed.err != nil || completed.value.after == "" || !slices.Equal(ids, want[:100]) {
		t.Errorf("PendingProbeForApprover = %v, %q, %v; want exactly %v with continuation", ids, completed.value.after, completed.err, want[:100])
	}
	cut := linesOf(capture, fallbackCutMessage)
	t.Logf("completed lookahead returned %d rows, continuation %q, error %v; fallback cut lines: %v", len(ids), completed.value.after, completed.err, cut)
	if len(cut) != 1 || cut[0]["rows"] != "151" || cut[0]["reader"] != insider || cut[0]["level"] != "WARN" {
		t.Errorf("fallback cut lines = %v; want one WARN counting all 151 rows for %s after the successful probe", cut, insider)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("the two probes asked %d project questions; want one each", n)
	}
	if n := kinds.Load(); n != 2 {
		t.Errorf("the two probes read the member kind %d times; want once each", n)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("the completed probe left clocks armed: %v", armed)
	}
	wantNoLine(t, capture, rowUnansweredMessage, fallbackUnreadMessage)
}

// kindApart is slowAccess with each member-kind read answered at once by inner and counted in
// kinds, apart from the questions about projects slowAccess counts.
type kindApart struct {
	slowAccess
	inner projectaccess.Access
	kinds *atomic.Int32
}

func (k kindApart) MemberKind(ctx context.Context, person string) (string, error) {
	k.kinds.Add(1)
	return k.inner.MemberKind(ctx, person)
}

// dispatchQuestions is kindApart with calls whose contexts have already ended failed at once,
// without counting a question or moving its clock. It models a client with no cached answer for
// such a call: Dispatch is not asked. A probe's exact question count then does not depend on
// whether a row takes an answer that came in as its clock ended, and so asks its next question
// on the ended clock.
type dispatchQuestions struct{ kindApart }

func (d dispatchQuestions) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if err := ctx.Err(); err != nil {
		return projectaccess.Answer{}, err
	}
	return d.kindApart.Access(ctx, project, person)
}

func (d dispatchQuestions) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.kindApart.States(ctx, projects)
}

// failForPerson answers every access question about one person with an error, as a Dispatch that
// cannot answer for that person does, and passes every other question on.
type failForPerson struct {
	inner  projectaccess.Access
	person string
}

func (f failForPerson) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if record.CanonicalLogin(person) == f.person {
		return projectaccess.Answer{}, errors.New("dispatch did not answer for this person")
	}
	return f.inner.Access(ctx, project, person)
}

func (f failForPerson) MemberKind(ctx context.Context, person string) (string, error) {
	return f.inner.MemberKind(ctx, person)
}

func (f failForPerson) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return f.inner.States(ctx, projects)
}

// strandedRow is the fixture operator's request naming TEAM-7, made while TEAM is public; TEAM is
// then private with insider alone on its list, so the operator, its responsible person, may no
// longer see it, and the fallback lists it for insider (listedInStead).
func strandedRow(t *testing.T) (*Machine, string) {
	t.Helper()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
	if err != nil || req.RecordID == nil || req.State != "pending" {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
	}
	answerFrom(t, m, dispatchRows(privateTeam(insider)))
	return m, *req.RecordID
}

// wantLine fails t unless capture holds exactly one line of message, at WARN and naming the
// record recordID, and answers its attributes.
func wantLine(t *testing.T, capture *logtest.Recorder, message, recordID string) map[string]string {
	t.Helper()
	lines := linesOf(capture, message)
	if len(lines) != 1 || lines[0]["record"] != recordID || lines[0]["level"] != "WARN" {
		t.Fatalf("the log holds %v of %q; want one line at WARN naming record %s", lines, message, recordID)
	}
	return lines[0]
}

// wantNoLine fails t when capture holds any line of the messages.
func wantNoLine(t *testing.T, capture *logtest.Recorder, messages ...string) {
	t.Helper()
	for _, message := range messages {
		if lines := linesOf(capture, message); len(lines) != 0 {
			t.Errorf("the log holds %v of %q; want none", lines, message)
		}
	}
}

// wantUnreadLine fails t unless capture holds exactly one line of the fallback's failed read
// (logFallbackUnread), naming the record recordID and its responsible person, the fixture's
// operator, and no other line about a row the list left off.
func wantUnreadLine(t *testing.T, capture *logtest.Recorder, recordID string) {
	t.Helper()
	if line := wantLine(t, capture, fallbackUnreadMessage, recordID); line["responsible"] != fixtureOperator || line["list"] != "pending" || line["error"] == "" {
		t.Fatalf("the list's line for %s = %v; want it to name the pending list, its responsible person %s and the error", recordID, line, fixtureOperator)
	}
	wantNoLine(t, capture, rowUnansweredMessage, fallbackCutMessage)
}

// TestTheFallbackFailsClosed: listedInStead lists a row whose responsible person may not see it
// only for a reader whose own read answered that they may, and whose read of that person
// answered that they may not. A read that fails leaves the row off, whichever read it is, and
// writes one line for the row, naming the record and its responsible person
// (logFallbackUnread), so a request a failed read leaves on nobody's list says so:
//   - control: the stranded row is on insider's list and off outsider's, and nothing is logged;
//   - outsider's own read fails: the row stays off outsider's list, though the responsible
//     person's read would answer;
//   - the responsible person's read fails: the row stays off insider's list;
//   - an outage of Dispatch's project route: the stranded row is off insider's list;
//   - the same outage, read on the responsible person's own list: the row is off it, and the line
//     is the one the reader's own rows write (logRowUnanswered), not the fallback's.
//
// Dispatch still answers each reader's member kind in both outages; a list whose reader's kind
// cannot be read holds none of their secret requests (TestAnApproverWhoseMemberKindCannotBeReadIsNoApprover).
func TestTheFallbackFailsClosed(t *testing.T) {
	t.Parallel()
	t.Run("control", func(t *testing.T) {
		m, stranded := strandedRow(t)
		capture := captureRecords(m)
		wantListed(t, m, stranded, []string{insider, outsider}, []string{insider})
		wantNoLine(t, capture, rowUnansweredMessage, fallbackUnreadMessage, fallbackCutMessage)
	})
	t.Run("the reader's own read fails", func(t *testing.T) {
		m, stranded := strandedRow(t)
		m.Projects = failForPerson{inner: m.Projects, person: outsider}
		capture := captureRecords(m)
		wantListed(t, m, stranded, []string{outsider}, nil)
		wantUnreadLine(t, capture, stranded)
	})
	t.Run("the responsible person's read fails", func(t *testing.T) {
		m, stranded := strandedRow(t)
		m.Projects = failForPerson{inner: m.Projects, person: fixtureOperator}
		capture := captureRecords(m)
		wantListed(t, m, stranded, []string{insider}, nil)
		wantUnreadLine(t, capture, stranded)
	})
	t.Run("an outage", func(t *testing.T) {
		m, stranded := strandedRow(t)
		dispatch := answerFrom(t, m, dispatchRows(privateTeam(insider)))
		dispatch.SetProjectsDown(true)
		capture := captureRecords(m)
		wantListed(t, m, stranded, []string{insider}, nil)
		wantUnreadLine(t, capture, stranded)
	})
	t.Run("an outage, on the responsible person's own list", func(t *testing.T) {
		m, stranded := strandedRow(t)
		dispatch := answerFrom(t, m, dispatchRows(privateTeam(insider)))
		dispatch.SetProjectsDown(true)
		capture := captureRecords(m)
		wantListed(t, m, stranded, []string{fixtureOperator}, nil)
		if line := wantLine(t, capture, rowUnansweredMessage, stranded); line["list"] != "pending" || line["error"] == "" {
			t.Fatalf("the operator's list's line for %s = %v; want it to name the pending list and the error", stranded, line)
		}
		wantNoLine(t, capture, fallbackUnreadMessage, fallbackCutMessage)
	})
}

// wikiProject is a public project that only the reader's own row of
// TestTheReadersOwnRowsAreNotCutByTheClock names, so the row's question about it is its own.
const wikiProject = "WIKI"

// heldOwnQuestion is a projectaccess.Access whose access questions about project are held: each
// says so on arrived (without blocking, so give it room for one) and waits until release is
// closed, and is then answered by inner at once. Every other access question waits until proceed
// is closed and is then slow's, which moves slow's fake. A member-kind or state question is
// inner's, at once, and moves no clock. A question whose context ends while it waits, or had ended
// when it came, is answered that context's error, as the client answers one it does not hold.
type heldOwnQuestion struct {
	inner   projectaccess.Access
	slow    slowAccess
	project string
	arrived chan struct{}
	proceed chan struct{}
	release chan struct{}
}

func (h heldOwnQuestion) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if err := ctx.Err(); err != nil {
		return projectaccess.Answer{}, err
	}
	if project != h.project {
		select {
		case <-h.proceed:
		case <-ctx.Done():
			return projectaccess.Answer{}, ctx.Err()
		}
		return h.slow.Access(ctx, project, person)
	}
	select {
	case h.arrived <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
		return h.inner.Access(ctx, project, person)
	case <-ctx.Done():
		return projectaccess.Answer{}, ctx.Err()
	}
}

func (h heldOwnQuestion) MemberKind(ctx context.Context, person string) (string, error) {
	return h.inner.MemberKind(ctx, person)
}

func (h heldOwnQuestion) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return h.inner.States(ctx, projects)
}

// TestTheReadersOwnRowsAreNotCutByTheClock: a pending list starts its clock for the rows that
// name another person (listFallbackBound, 2 s) and its clock for the reader's own rows
// (listOwnRowsBound, 3 s) together, and reads the reader's own rows on the second alone, so an own
// row whose question is still open when the first clock ends is waited for and listed. insider's
// own row names WIKI, a public project no other row names (heldOwnQuestion holds that question);
// twenty other people's rows name TEAM, and each of their questions moves a clocktest.Fake that is
// the machine's clock too 300 ms (slowAccess), so the seventh moves it past the first clock's end
// and no time of the wall clock passes. The list runs on a goroutine of its own (onItsOwn), and
// the test, not the scheduler, fixes the order: Dispatch takes no other row's question until
// WIKI's has reached it and both clocks are armed, and answers WIKI only once every other row's
// read has ended, some of them cut by the first clock, with the fake past that clock's end and
// short of the second's. So the own row's read is open when the first clock ends, and must end
// inside the second, listed; a read of the row on the first clock ends with it, and the row is
// left off.
func TestTheReadersOwnRowsAreNotCutByTheClock(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	served := dispatchRows(publicTeam)
	served[wikiProject] = publicTeam
	answerFrom(t, m, served)
	mine, mineKey := newEnrollment(t, m.Store, "session", "box-own-row", new(insider), nil)
	own, err := m.Create(t.Context(), mine, signRequest(t, m, mineKey, wikiProject+"-3: rotate the wiki key", "SHARED_KEY"), "")
	if err != nil || own.RecordID == nil {
		t.Fatalf("Create(own) = %+v, %v; want it pending", own, err)
	}
	var others []string
	for i := range 20 {
		enr, key := newEnrollment(t, m.Store, "session", fmt.Sprintf("box-other-%02d", i), new(fmt.Sprintf("op%02d@example.com", i)), nil)
		req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("Create = %+v, %v; want it pending", req, err)
		}
		others = append(others, *req.RecordID)
	}
	answerFrom(t, m, served)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	held := heldOwnQuestion{
		inner:   m.Projects,
		slow:    slowAccess{inner: m.Projects, takes: 300 * time.Millisecond, clock: fake},
		project: wikiProject,
		arrived: make(chan struct{}, 1),
		proceed: make(chan struct{}),
		release: make(chan struct{}),
	}
	m.Projects = held
	// The rows' seam (testRowRead): the own row's read comes on ownRead with the fake's moment as
	// it ended, and every other row's on otherReads, counted in cut where the read failed.
	type ownRowRead struct {
		at     time.Time
		listed bool
		err    error
	}
	ownRead := make(chan ownRowRead, 1)
	otherReads := &testwait.Stream[rowEvent]{}
	var cut atomic.Int32
	m.testRowRead = func(_, row string, listed bool, err error) {
		if row == *own.RecordID {
			ownRead <- ownRowRead{at: fake.Now(), listed: listed, err: err}
			return
		}
		if err != nil {
			cut.Add(1)
		}
		otherReads.Add(rowEvent{row: row, read: true, listed: listed, err: err})
	}

	start := fake.Now()
	fallbackEnd, ownEnd := start.Add(listFallbackBound), start.Add(listOwnRowsBound)
	ctx := t.Context()
	answered := onItsOwn(func() ([]PendingSummary, error) { return m.PendingForApprover(ctx, insider, PendingStates{}) })
	testwait.Receive(t, "the own row's question about WIKI to reach Dispatch", held.arrived)
	fake.AwaitArmedAt(t, "the list's clock for the rows that name another person", fallbackEnd)
	fake.AwaitArmedAt(t, "the list's clock for its reader's own rows", ownEnd)
	close(held.proceed)
	awaitReads(t, otherReads, others...)
	if cut.Load() == 0 {
		t.Fatal("the list read every other person's row whole: its clock for them never ran out, so the test is blind")
	}
	if now := fake.Now(); !now.After(fallbackEnd) || !now.Before(ownEnd) {
		t.Fatalf("every other person's row was read %s into the list; want it past the %s clock for those rows and short of the %s one for the reader's own", now.Sub(start), listFallbackBound, listOwnRowsBound)
	}
	select {
	case read := <-ownRead:
		t.Fatalf("the own row's read ended %s into the list, listed %v, %v, while Dispatch still held its question; want it to wait for that question", read.at.Sub(start), read.listed, read.err)
	default:
	}
	close(held.release)
	read := testwait.Receive(t, "the own row's read to end once Dispatch has answered its question", ownRead)
	if read.err != nil || !read.listed {
		t.Fatalf("the own row's read ended %s into the list, listed %v, %v; want it listed once Dispatch answered its question, inside the %s clock for the reader's own rows", read.at.Sub(start), read.listed, read.err, listOwnRowsBound)
	}
	if !read.at.After(fallbackEnd) || !read.at.Before(ownEnd) {
		t.Fatalf("the own row's read ended %s into the list; want it after the %s clock for the other rows ended and before the %s one for the reader's own", read.at.Sub(start), listFallbackBound, listOwnRowsBound)
	}
	got := testwait.Receive(t, "insider's list", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	var ids []string
	for _, p := range got.value {
		ids = append(ids, p.RecordID)
	}
	if !slices.Equal(ids, []string{*own.RecordID}) {
		t.Fatalf("insider's list = %v; want exactly its own row %s, whose question was answered after the clock for the other rows ran out (others %v)", ids, *own.RecordID, others)
	}
}

// TestTheReadersMaySeeIsReadFirst: a row the reader may not see costs no question about its
// responsible person. The operator's TEAM-7 request; TEAM then private with the operator alone on
// its list. outsider's list asks about outsider and never about the operator. Control: the
// operator's own list holds the row and asks about the operator.
func TestTheReadersMaySeeIsReadFirst(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
	if err != nil || req.RecordID == nil || req.State != "pending" {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
	}
	answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator)))
	asked := &askLog{inner: m.Projects}
	m.Projects = asked
	wantListed(t, m, *req.RecordID, []string{outsider}, nil)
	about := asked.askedAbout()
	if slices.Contains(about, fixtureOperator) || !slices.Contains(about, outsider) {
		t.Fatalf("outsider's list asked Dispatch about %v; want outsider, and never %s, the responsible person, for a row outsider may not see", about, fixtureOperator)
	}
	wantListed(t, m, *req.RecordID, []string{fixtureOperator}, []string{fixtureOperator})
	if !slices.Contains(asked.askedAbout()[len(about):], fixtureOperator) {
		t.Fatalf("control: the operator's list asked nothing about the operator: %v", asked.askedAbout()[len(about):])
	}
}

// TestARequestWhoseResponsiblePersonMayNotSeeItWaitsForThoseWhoMay: a request for a shared secret
// is listed for the person responsible for the agent that made it (responsiblePerson), and a
// private project's request for nobody outside the project (maySeeRecord). Where the responsible
// person is outside the project, the request is listed for everyone who may see it instead
// (listedInStead), so it waits where somebody sees it:
//   - an outsider's own session asks with a reason naming a PRIV issue: the two people on PRIV's
//     list, the insider and the fixture's operator, list it, and the outsider does not;
//   - the operator's request names a TEAM issue while TEAM is public, and is the operator's alone;
//     TEAM then turns private with the insider alone on its list, and the insider lists it from
//     then on, the operator no more;
//   - control: the operator's request names a PRIV issue, and the operator is on PRIV's list, so it
//     stays the operator's alone.
func TestARequestWhoseResponsiblePersonMayNotSeeItWaitsForThoseWhoMay(t *testing.T) {
	t.Parallel()
	people := []string{outsider, insider, fixtureOperator}
	t.Run("an outsider's request naming a private project's issue", func(t *testing.T) {
		m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		out, outKey := newEnrollment(t, m.Store, "session", "box-r-outsider", new(outsider), nil)
		req, err := m.Create(t.Context(), out, signRequest(t, m, outKey, "PRIV-12: rotate the deploy key", "SHARED_KEY"), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
		}
		wantListed(t, m, *req.RecordID, people, []string{insider, fixtureOperator})
	})
	t.Run("a project that turns private under its responsible person", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "TEAM-7: rotate the deploy key", "SHARED_KEY"), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
		}
		wantListed(t, m, *req.RecordID, people, []string{fixtureOperator})
		answerFrom(t, m, dispatchRows(privateTeam(insider)))
		wantListed(t, m, *req.RecordID, people, []string{insider})
	})
	t.Run("a responsible person on the private project (control)", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "PRIV-12: rotate the deploy key", "SHARED_KEY"), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
		}
		wantListed(t, m, *req.RecordID, people, []string{fixtureOperator})
	})
}

// TestTheJudgesRefusalReadsNothingOfDispatch: the model judge's refusal of a request it holds is
// final whatever project the request belongs to, and asks Dispatch nothing, since a refusal grants
// nothing (applyDecisionAttempt). A request whose reason names a private project's issue is
// refused (the run's policy and withheld checks refuse before its project check), and so is one
// whose reason names a public project's issue while Dispatch does not answer. Control: the judge's
// grant of the private project's request is refused, record.ErrNotApprover, since a grant asks
// Dispatch again.
func TestTheJudgesRefusalReadsNothingOfDispatch(t *testing.T) {
	t.Parallel()
	rules := bound(rule("SHARED_KEY", "example"))
	const why = "the model judge refused this request: SHARED_KEY is withheld from this session. This request will not be granted. Tell whoever gave you this work."
	held := func(t *testing.T, reason string) (*Machine, Request) {
		t.Helper()
		m, enr, key, _ := newProjectFixture(t, rules, publicTeam)
		policytest.JudgeTags(t, fixtureStore(m), m.Policy, "SHARED_KEY", 900, "")
		m.Judge = func(PendingRequest) {}
		req := pendingJudgeable(t, m, enr, key, reason, 600, "SHARED_KEY")
		if _, ok := judgeHold(t, m, req.ID); !ok {
			t.Fatalf("request %s is not held for the judge", req.ID)
		}
		return m, req
	}
	for _, c := range []struct {
		name, reason string
		down         bool
	}{
		{"a private project's issue", "PRIV-12: rotate the deploy key", false},
		{"a public project's issue while Dispatch is down", "TEAM-7: rotate the deploy key", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, req := held(t, c.reason)
			dispatch := answerFrom(t, m, dispatchRows(publicTeam))
			dispatch.SetDown(c.down)
			dec, err := m.DenyJudged(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, why)
			if err != nil || dec.State != "denied" {
				t.Fatalf("DenyJudged = %+v, %v; want the request denied", dec, err)
			}
			if calls := dispatch.Calls(); calls != 0 {
				t.Errorf("the judge's refusal asked Dispatch %d times; want none", calls)
			}
		})
	}
	t.Run("the judge's grant of a private project's request (control)", func(t *testing.T) {
		m, req := held(t, "PRIV-12: rotate the deploy key")
		answerFrom(t, m, dispatchRows(publicTeam))
		dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"})
		if !errors.Is(err, record.ErrNotApprover) {
			t.Fatalf("ApplyJudgeDecision = %+v, %v; want record.ErrNotApprover", dec, err)
		}
	})
}
