//go:build natslive

package catchup_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// blockUnreadable makes replica a's reads of stream, on its storage and pinned connections, answer
// "no message" where the leader answers the message at from or a later one, as a server does for a
// block of its store that it cannot open, from the first read that over reports true for, given
// which such read it is, counting from 1, while the stream's index still lists each message. The
// newest message of a filter opens, in a later block, unless newest. It returns what makes the block
// open again.
func blockUnreadable(t *testing.T, a *replica, stream string, from uint64, newest bool, over func(n int) bool) func() {
	t.Helper()
	var reads atomic.Int64
	answer := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err != nil || read.Stream != stream || msg.Sequence < from || read.Seq == 0 && !newest || !over(int(reads.Add(1))) {
			return msg, err
		}
		return bus.SubjectMessage{}, noMessage
	}
	restoreStore := catchup.AnswerStoreReadsForTest(a.service, answer)
	restorePinned := answerPinnedReads(t, a, answer)
	var opened atomic.Bool
	restore := func() {
		if opened.CompareAndSwap(false, true) {
			restorePinned()
			restoreStore()
		}
	}
	t.Cleanup(restore)
	return restore
}

// The newest record of a mailbox behind a block that the server cannot open: in a later block that
// opens, or in the block itself.
var unreadableEnds = []struct {
	name   string
	newest bool
}{{"the_newest_copy_opens", false}, {"no_later_copy_opens", true}}

// A predecessor's mailbox whose later copies the leader lists and answers as none, as it does for a
// block of its store that it cannot open, is never read to a false end. The inherited read of it
// answers unavailable with its retry interval and sends no frame, and a tail check of the successor,
// for which every copy lies in that block, answers unavailable and not that no predecessor holds
// mail. Each counts envoy_catchup_read_misses_total{reader="mailbox",outcome="persisting"} once.
// Once the block opens, the tail check says that a predecessor holds mail and the inherited read
// sends every copy.
func TestAPredecessorsMailboxWithAnUnreadableBlockAnswersUnavailable(t *testing.T) {
	sessions := []string{"ses_block_opens_successor", "ses_block_closed_successor"}
	chains := catchuptest.NewChains()
	base := newLinkRig(t, replicaConfig{chain: chains}, sessions...)
	for i, end := range unreadableEnds {
		t.Run(end.name, func(t *testing.T) {
			lr := base.on(t)
			successor := sessions[i]
			predecessor := strings.Replace(successor, "successor", "predecessor", 1)
			chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
			lc := lr.scopedContext(successor)
			copies := lr.linkChain(predecessor, newContext(), 4)

			open := blockUnreadable(t, lr.a, native.MailboxStream, copies[2], end.newest, passedEvery)
			before := mailboxMisses(t, lr.a.service)
			what := fmt.Sprintf("the inherited read of the copies %v, unreadable from %d on", copies, copies[2])
			answer, frames := lc.c.inherit("", nil)
			readRefused(t, what, answer.Refusal, unavailableRead())
			if len(frames) != 0 {
				t.Errorf("%s sent %d frames, want none", what, len(frames))
			}
			requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
			open()

			open = blockUnreadable(t, lr.a, native.MailboxStream, copies[0], end.newest, passedEvery)
			before = mailboxMisses(t, lr.a.service)
			what = fmt.Sprintf("the tail check of a successor of the copies %v, all unreadable", copies)
			readRefused(t, what, lc.c.tailProgress(nil).Refusal, unavailableRead())
			requireMisses(t, what, lr.a.service, before, linkMisses{persisting: 1})
			open()

			before = mailboxMisses(t, lr.a.service)
			requirePredecessorMail(t, lc.c.tailProgress(nil), true)
			answer, frames = lc.c.inherit("", nil)
			requireInherited(t, answer, frames, copies...)
			requireMisses(t, "the reads once the block opens", lr.a.service, before, linkMisses{})
		})
	}
}

// A mailbox whose listed copies cannot be read is never reported as no debt. An unreadable newest
// item refuses the tail check; an unreadable forward scan leaves the age unrecorded and logs it.
func TestAnUnreadableBlockOfAMailboxIsCountedByTheOldestOwedAge(t *testing.T) {
	clock := &fixedClock{}
	lines := &predecessorLog{}
	v := newViewCase(t, replicaConfig{now: clock.now, logger: slog.New(lines)})
	r := v.r
	first := v.own()
	r.apart(first)
	v.own()
	requireCounted := func(t *testing.T, what string) {
		t.Helper()
		before, failed := mailboxMisses(t, v.a.service), lines.count(owedReadFailed)
		v.c.tail()
		testwait.Until(t, "the tail check's oldest-owed observation to end", func() (int64, bool) {
			n, _ := catchup.OwedObservationsRunning(v.a.service)
			return n, n == 0
		})
		requireMisses(t, what, v.a.service, before, linkMisses{persisting: 1})
		if n := lines.count(owedReadFailed) - failed; n != 1 {
			t.Errorf("%s logged %q %d times, want once", what, owedReadFailed, n)
		}
	}
	for _, end := range unreadableEnds {
		t.Run(end.name, func(t *testing.T) {
			at := r.storedAt(first).Add(time.Hour)
			clock.set(at)
			open := blockUnreadable(t, v.a, native.MailboxStream, first, end.newest, passedEvery)
			if end.newest {
				before := mailboxMisses(t, v.a.service)
				readRefused(t, "the unreadable newest item", v.c.tailProgress(nil).Refusal, unavailableRead())
				requireMisses(t, "the unreadable newest item", v.a.service, before, linkMisses{persisting: 1})
			} else {
				requireCounted(t, fmt.Sprintf("the oldest-owed read of a mailbox unreadable from its copy %d on", first))
			}
			open()
			v.c.tail()
			if got, want := owedAge(t, v.a.service), ageAt(at, r.storedAt(first)); got != want {
				t.Errorf("once the block opens the oldest-owed age is %d s, want %d s, that of %d", got, want, first)
			}
		})
	}
	t.Run("an_activated_context", func(t *testing.T) {
		r.writer.Position(rigSession, v.n, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: first, RegistrationSeq: v.cut, RegistrationStream: r.writer.RegistrationStream(), ReadSeq: first, Activated: true})
		blockUnreadable(t, v.a, native.MailboxStream, first, false, passedEvery)
		requireCounted(t, fmt.Sprintf("the oldest-owed read of an activated context's own mailbox after %d, unreadable from there on", first))
	})
}

// A newest copy that leaves its mailbox by age between the read of the mailbox's end and the read
// of the copy is no miss: the inherited read answers its result with no frame, the tail check that
// no predecessor holds mail, and the oldest-owed age reads 0, with no miss counted and no failed read
// logged.
func TestANewestCopyThatAgesOutDuringAReadIsNoMiss(t *testing.T) {
	const successor, predecessor = "ses_aged_out_successor", "ses_aged_out_predecessor"
	chains := catchuptest.NewChains()
	lines := &predecessorLog{}
	base := newLinkRig(t, replicaConfig{chain: chains, logger: slog.New(lines)}, successor)
	chains.Set(successor, chainRows(successor, catchup.PredecessorGone, time.Now().Add(time.Hour), predecessor)...)
	lc := base.scopedContext(successor)
	operator := &bus.Client{Conn: base.r.operator}
	// agesOut removes the copy at seq as the replica first reads the next message from a sequence at
	// or below it, before the leader answers.
	agesOut := func(t *testing.T, lr *linkRig, seq uint64) *atomic.Bool {
		t.Helper()
		var removed atomic.Bool
		answer := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == native.MailboxStream && read.Seq != 0 && read.Seq <= seq && removed.CompareAndSwap(false, true) {
				lr.remove(seq)
			}
			return leader()
		}
		t.Cleanup(catchup.AnswerStoreReadsForTest(lr.a.service, answer))
		answerPinnedReads(t, lr.a, answer)
		return &removed
	}
	requireRemoved := func(t *testing.T, seq uint64, removed *atomic.Bool) {
		t.Helper()
		if !removed.Load() {
			t.Fatalf("no read of the copy at %d came after the read of its mailbox's end", seq)
		}
		if msg, err := operator.MessageAt(testwait.Context(t), native.MailboxStream, seq); err == nil {
			t.Fatalf("the copy at %d still holds %s", seq, msg.Subject)
		}
	}
	for _, row := range []struct {
		name string
		read func(t *testing.T)
	}{
		{"inherited_read", func(t *testing.T) {
			answer, frames := lc.c.inherit("", nil)
			requireInherited(t, answer, frames)
		}},
		{"tail_check", func(t *testing.T) { requirePredecessorMail(t, lc.c.tailProgress(nil), false) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			lr := base.on(t)
			seq := lr.linkCopy(predecessor, newContext(), nil)
			removed := agesOut(t, lr, seq)
			before := mailboxMisses(t, lr.a.service)
			row.read(t)
			requireRemoved(t, seq, removed)
			requireMisses(t, "the "+row.name, lr.a.service, before, linkMisses{})
		})
	}
	t.Run("oldest_owed_age", func(t *testing.T) {
		lr := base.on(t)
		owed := lr.scopedContext(rigSession)
		seq := owed.copy(nil)
		removed := agesOut(t, lr, seq)
		before := mailboxMisses(t, lr.a.service)
		owed.c.tail()
		if age := owedAge(t, lr.a.service); age != 0 {
			t.Errorf("the oldest-owed age is %d s once the only copy, %d, aged out, want 0", age, seq)
		}
		requireRemoved(t, seq, removed)
		requireMisses(t, "the oldest-owed read", lr.a.service, before, linkMisses{})
		if n := lines.count(owedReadFailed); n != 0 {
			t.Errorf("the oldest-owed read whose only copy, %d, aged out logged %q %d times, want none: it answers normally", seq, owedReadFailed, n)
		}
	})
}

// The two scans of a tail check read the newest record of their mailboxes first and no record past
// it: over a predecessor's mailbox of two copies that the successor does not inherit, and over the
// session's own of one marker, each sends one read of the newest and one for each record, and over a
// mailbox that holds none, the read of the newest alone.
func TestATailChecksScansReadTheirEndFirstAndNothingPastIt(t *testing.T) {
	const holding, empty = "ses_end_first_holding", "ses_end_first_empty"
	chains := catchuptest.NewChains()
	lr := newLinkRig(t, replicaConfig{chain: chains})
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), holding, empty)...)
	lc := lr.scopedContext(rigSession)
	n := newContext()
	copyOf := func(predecessor *native.MailboxPredecessor) uint64 {
		return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: holding, ContextID: n, OriginSubject: contracts.AgentSubject("OTHER", holding), Predecessor: predecessor})
	}
	first := copyOf(nil)
	second := copyOf(lr.r.named(first))
	marker := lr.r.writer.Marker(rigSession, lc.n, native.MarkerRebuildComplete, "", "")
	lr.r.writer.Notification(alphaTopic, []byte(`{"n":0}`))

	var gets recorder[bus.StreamRead]
	answerPinnedReads(t, lr.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream {
			gets.add(read)
		}
		return leader()
	})
	requirePredecessorMail(t, lc.c.tailProgress(nil), false)
	if age := owedAge(t, lr.a.service); age != 0 {
		t.Errorf("the oldest-owed age of a mailbox of one marker is %d s, want 0", age)
	}
	for _, row := range []struct {
		session string
		want    []uint64
	}{
		{holding, []uint64{0, 1, first + 1}},
		{empty, []uint64{0}},
		{rigSession, []uint64{0, 0, 1}},
	} {
		filter := native.SessionMailboxPrefix + row.session + ".*"
		var got []uint64
		for _, read := range gets.all() {
			if read.Subject == filter {
				got = append(got, read.Seq)
			}
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("the tail check read %s from %v, want %v, 0 being the newest record; it holds the copies %d and %d of %s and the marker %d of %s", filter, got, row.want, first, second, holding, marker, rigSession)
		}
	}
}

// storedReadMisses is what a stored read's misses count on service: reader page healed and
// persisting, and the unreadable subjects of ENVOY_NOTIFICATIONS.
type storedReadMisses struct{ healed, persisting, unreadable int64 }

func pageMisses(t *testing.T, service *catchup.Service) storedReadMisses {
	t.Helper()
	unreadable, served := unreadableSeries(t, service, bus.Stream)
	if !served {
		t.Fatalf("the metrics serve no envoy_unreadable_subject_total of %s", bus.Stream)
	}
	return storedReadMisses{
		healed:     readMisses(t, service, catchup.ReadMissPage, catchup.ReadMissHealed),
		persisting: readMisses(t, service, catchup.ReadMissPage, catchup.ReadMissPersisting),
		unreadable: unreadable,
	}
}

// A stored page of a producer's subject that meets "no message" at a cursor while the leader lists
// a later message of the subject is read once more there. Where that read finds the message, the
// page answers every item in sequence order, in its two passes. Where it is short again, the read
// answers unavailable with its retry interval and no page, and
// envoy_catchup_read_misses_total{reader="page",outcome="persisting"} and
// envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="catchup"} rise by 1, the last
// from the 0 it is served at from the start. Every message get goes to the stream's leader, none to
// a copy of it.
func TestAStoredReadShortAtACursorWhileItsSubjectIsListedAboveReadsOnceMore(t *testing.T) {
	passes := &recorder[pagePassed]{}
	rc := newReadCase(t, catchup.Hooks{PagePassed: recordPagePasses(passes)})
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range 5 {
		stored = append(stored, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	rc.r.writer.Notification(betaTopic, []byte(`{"other":1}`))
	first, last := stored[0], stored[len(stored)-1]
	before := pageMisses(t, rc.a.service)
	if before.unreadable != 0 {
		t.Fatalf("the unreadable subjects of %s read %d before a read, want the series at 0", bus.Stream, before.unreadable)
	}

	open := blockUnreadable(t, rc.a, bus.Stream, stored[2], false, passedOnce)
	page := pageOf(t, "the read short once", c.storedRead(readAfter(alphaTopic, rc.identity, first-1, 10)))
	open()
	if got := seqsOf(page); !slices.Equal(got, stored) || page.NextSeq != last {
		t.Errorf("the read that met no message at %d once read %v with the cursor %d, want every item %v and the cursor %d", stored[2], got, page.NextSeq, stored, last)
	}
	if got, want := passesOf(passes, alphaTopic), []pagePassed{{alphaTopic, first, 1, false}, {alphaTopic, first, 2, false}}; !slices.Equal(got, want) {
		t.Errorf("the read that met no message at %d once took the passes %+v, want %+v", stored[2], got, want)
	}
	if now := pageMisses(t, rc.a.service); now != before {
		t.Errorf("the read that met no message at %d once left the misses %+v, want %+v", stored[2], now, before)
	}

	for _, end := range unreadableEnds {
		before = pageMisses(t, rc.a.service)
		open = blockUnreadable(t, rc.a, bus.Stream, stored[2], end.newest, passedEvery)
		answer := c.storedRead(readAfter(alphaTopic, rc.identity, first-1, 10))
		open()
		what := "the read short twice where " + strings.ReplaceAll(end.name, "_", " ")
		if answer.Result != nil {
			t.Errorf("%s was answered the page %v, want none", what, seqsOf(*answer.Result))
		}
		readRefused(t, what, answer.Refusal, unavailableRead())
		if now, want := pageMisses(t, rc.a.service), (storedReadMisses{before.healed, before.persisting + 1, before.unreadable + 1}); now != want {
			t.Errorf("%s left the misses %+v, want %+v", what, now, want)
		}
	}
	for _, subject := range rc.a.subjects(t) {
		if strings.HasPrefix(subject, "$JS.API.DIRECT.GET."+bus.Stream) {
			t.Errorf("the replica sent the direct get %s, which any copy of the stream may answer", subject)
		}
	}
}

// An empty first pass is read again only where the leader lists its subject above the cursor: a
// read whose first message get answers no message while the subject's last message stands above the
// cursor answers that message, and one with nothing of its subject above the cursor answers an empty
// page at its cursor, in one pass of one message get beside the read of the subject's end.
func TestAnEmptyStoredReadIsReadAgainOnlyWhereItsSubjectIsListedAboveItsCursor(t *testing.T) {
	passes := &recorder[pagePassed]{}
	rc := newReadCase(t, catchup.Hooks{PagePassed: recordPagePasses(passes)})
	c := rc.reader(catchuptest.CopyProject)
	below := rc.r.writer.Notification(alphaTopic, []byte(`{"n":0}`))
	above := rc.r.writer.Notification(alphaTopic, []byte(`{"n":1}`))
	rc.r.writer.Notification(betaTopic, []byte(`{"other":1}`))

	open := blockUnreadable(t, rc.a, bus.Stream, above, false, passedOnce)
	page := pageOf(t, "the read whose first message get found none", c.storedRead(readAfter(alphaTopic, rc.identity, below, 10)))
	open()
	if got := seqsOf(page); !slices.Equal(got, []uint64{above}) || page.NextSeq != above {
		t.Errorf("the read after %d whose first message get found none read %v with the cursor %d, want %d", below, got, page.NextSeq, above)
	}

	from := len(passesOf(passes, alphaTopic))
	var gets recorder[bus.StreamRead]
	restore := catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == alphaTopic {
			gets.add(read)
		}
		return leader()
	})
	page = pageOf(t, "the read with nothing above its cursor", c.storedRead(readAfter(alphaTopic, rc.identity, above, 10)))
	restore()
	if len(page.Messages) != 0 || page.NextSeq != above {
		t.Errorf("the read after %d, the subject's last, read %v with the cursor %d, want nothing and its cursor", above, seqsOf(page), page.NextSeq)
	}
	if got, want := passesOf(passes, alphaTopic)[from:], []pagePassed{{alphaTopic, above + 1, 1, false}}; !slices.Equal(got, want) {
		t.Errorf("the read after %d took the passes %+v, want %+v", above, got, want)
	}
	if got, want := gets.all(), []bus.StreamRead{{Stream: bus.Stream, Subject: alphaTopic, Seq: above + 1}, {Stream: bus.Stream, Subject: alphaTopic}}; !slices.Equal(got, want) {
		t.Errorf("the read after %d sent the message gets %+v, want %+v", above, got, want)
	}
}

// A daemon's read of a session mailbox that meets "no message" at a cursor while the leader lists a
// later copy, twice, answers unavailable with its retry interval, and
// envoy_unreadable_subject_total{stream="ENVOY_MAILBOXES",writer="catchup"} rises from 0 to 1 beside
// reader mailbox's persisting miss; one that meets it once answers every copy.
func TestADaemonReadShortAtACursorReadsOnceMoreAndCountsMailboxes(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	ctx := newContext()
	copies := lr.linkChain(rigSession, ctx, 4)
	unreadable := func() int64 {
		n, served := unreadableSeries(t, lr.a.service, native.MailboxStream)
		if !served {
			t.Fatalf("the metrics serve no envoy_unreadable_subject_total of %s", native.MailboxStream)
		}
		return n
	}
	before := mailboxMisses(t, lr.a.service)
	open := blockUnreadable(t, lr.a, native.MailboxStream, copies[2], false, passedOnce)
	daemonPage(t, "the daemon's read short once", lr.daemonSession(rigSession, ctx), copies)
	open()
	requireMisses(t, "the daemon's read short once", lr.a.service, before, linkMisses{})
	if n := unreadable(); n != 0 {
		t.Errorf("the daemon's read short once counted %d unreadable subjects of %s, want 0", n, native.MailboxStream)
	}

	open = blockUnreadable(t, lr.a, native.MailboxStream, copies[2], false, passedEvery)
	daemonRefused(t, "the daemon's read short twice", lr.daemonSession(rigSession, ctx))
	open()
	requireMisses(t, "the daemon's read short twice", lr.a.service, before, linkMisses{persisting: 1})
	if n := unreadable(); n != 1 {
		t.Errorf("the daemon's read short twice counted %d unreadable subjects of %s, want 1", n, native.MailboxStream)
	}
}
