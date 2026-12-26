//go:build natslive

package catchup_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASlowVisibilityWaitScanDoesNotHoldThePassFollower(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 1, false)
	v.waits(v.n)
	v.step(time.Minute)
	v.waits(v.n)
	held, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	var once sync.Once
	t.Cleanup(catchup.AnswerStoreReadsForTest(v.replicas[0].service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream && read.Subject == "" && read.Seq == v.seq {
			once.Do(func() { close(held); <-resume })
		}
		return leader()
	}))
	testwait.Receive(t, "the held visibility scan", held)
	seq := v.r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(waitW, native.ProjectVisibilityPublic, 10)}})
	testwait.WithinPolling(t, 3*time.Second, 10*time.Millisecond, "the follower to apply a new copy while the wait scan is held", func() bool {
		return catchup.AppliedForTest(v.replicas[0].service).Seq == seq
	})
	release()
	testwait.Until(t, "the newest view to clear the wait", func() (int64, bool) {
		value, present := waitGauge(t, v.replicas[0], "merged", "no_line")
		return value, !present
	})
}

func TestADecidedWaitOfARetiredContextNeedsNoContextReadOrStore(t *testing.T) {
	v := newVisibilityWaitCase(t, "merged", 1, false)
	v.waits(v.n)
	v.step(time.Minute)
	v.waits(v.n)
	v.r.writer.ContextRecord(listenerwire.CatchupContextRecord{SessionID: v.n.sid, ContextID: v.n.ctx, Kind: listenerwire.CatchupContextRetirement, Change: newChangeID()})
	before := len(v.replicas[0].pinnedSubjects(t))
	v.pass(false, line(waitW, native.ProjectVisibilityPublic, 10))
	testwait.WithinPolling(t, 3*time.Second, 10*time.Millisecond, "the decided retired context's wait to clear", func() bool {
		_, present := waitGauge(t, v.replicas[0], "merged", "no_line")
		return !present
	})
	head := catchuptest.HeadKey(t, v.n.sid, v.n.ctx)
	for _, subject := range v.replicas[0].pinnedSubjects(t)[before:] {
		if strings.Contains(subject, head) || strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("the wait scan read a context or wrote its bucket on %s", subject)
		}
	}
}

func TestAFramesAnswerKeepsACopyHiddenByAnOlderNewestItem(t *testing.T) {
	for _, path := range []string{"own", "merged", "replay"} {
		t.Run(path, func(t *testing.T) {
			v := newViewCase(t, replicaConfig{})
			first := v.own()
			operator := &bus.Client{Conn: v.r.operator}
			older, err := operator.MessageAt(testnats.Context(t), native.MailboxStream, first)
			if err != nil {
				t.Fatal(err)
			}
			hidden := v.own()
			filter := must(native.SessionMailboxSubject(rigSession, v.n))
			if path == "merged" {
				filter = native.SessionMailboxPrefix + rigSession + ".*"
			}
			restoreStore := catchup.AnswerStoreReadsForTest(v.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == native.MailboxStream && read.Subject == filter && read.Seq == 0 {
					return older, nil
				}
				return leader()
			})
			restoreReader := catchup.AnswerReaderReadsForTest(v.a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
				batch, pending, err := consumer()
				return slices.DeleteFunc(slices.Clone(batch), func(msg bus.SubjectMessage) bool { return msg.Sequence > first }), pending, err
			})
			read := func(cursor uint64) (listenerwire.CatchupFramesResult, []uint64) {
				id := newRequestID()
				if path == "replay" {
					answer := testwait.Receive(t, "the replay answer", requestAsync[listenerwire.CatchupReplayAnswer](t, v.r.operator, must(listenerwire.CatchupReplaySubject(replayOperator)), encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: v.n, AfterSeq: cursor})))
					if answer.err != nil || answer.answer.Result == nil {
						t.Fatalf("replay answered %+v (%v)", answer.answer, answer.err)
					}
					var seqs []uint64
					for _, d := range v.c.framesOf(id, -1) {
						seqs = append(seqs, d.frame.Sequence)
					}
					return *answer.answer.Result, seqs
				}
				v.r.idle(v.n)
				request := own(id, cursor)
				if path == "merged" {
					request = merged(id, v.identity, cursor)
				}
				v.c.send(request)
				answer, at := v.c.answerOf(id)
				result := resultOf(t, path, id, answer)
				var seqs []uint64
				for _, d := range v.c.framesOf(id, at) {
					seqs = append(seqs, d.frame.Sequence)
				}
				return result, seqs
			}
			result, got := read(0)
			restoreReader()
			restoreStore()
			if result.TailSeq != first || !slices.Equal(got, []uint64{first}) || result.BoundEnded {
				t.Errorf("the older newest item answered tail %d, frames %v, bound %t; want %d alone, leaving hidden copy %d", result.TailSeq, got, result.BoundEnded, first, hidden)
			}
			next, got := read(result.TailSeq)
			if !slices.Equal(got, []uint64{hidden}) || next.TailSeq != hidden {
				t.Errorf("the next read from %d answered tail %d and frames %v, want hidden copy %d", result.TailSeq, next.TailSeq, got, hidden)
			}
		})
	}
}

func TestAQuietFramesAnswersGapUsesTheCapturedStreamTail(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	for _, replaced := range []bool{false, true} {
		v.r.idle(v.n)
		tail := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_unrelated_gap", ContextID: newContext()})
		identity := v.identity
		kind := native.GapKindRetention
		if replaced {
			identity = "earlier-mailbox-identity"
			kind = native.GapKindStreamReplaced
		}
		id := newRequestID()
		v.c.send(merged(id, identity, 0))
		answer, at := v.c.answerOf(id)
		result := resultOf(t, "the quiet read", id, answer)
		if result.TailSeq != 0 || result.Gap == nil || result.Gap.Kind != kind || result.Gap.FirstSeq != tail+1 || len(v.c.framesOf(id, at)) != 0 {
			t.Errorf("the quiet read answered %+v, want mailbox tail 0 and %s gap at captured stream tail + 1 = %d", result, kind, tail+1)
		}
	}
}

func TestAReplayReportsNoExpiredPredecessorsGap(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	sender := catchup.SendingClientForTest(lr.a.service)
	replayFrames := func(t *testing.T, c *client, id string, count int) []delivery {
		t.Helper()
		waitFor(t, "the replay's frames on the context's live subject", c.log, func(log []delivery) (int, bool) {
			n := 0
			for _, d := range log {
				if d.isFrame() && d.msg.Header.Get(native.HeaderFrameRequest) == id {
					n++
				}
			}
			return n, n >= count
		})
		if sender == nil || catchup.SendingClientForTest(lr.a.service) != sender {
			t.Fatal("the replay's sending connection changed before its frame fence")
		}
		frame := c.framesOf(id, -1)[0]
		fence := newRequestID()
		headers := maps.Clone(frame.msg.Header)
		headers[native.HeaderFrameRequest] = []string{fence}
		// The same sender and live subject put the fence after every replay frame at the recorder,
		// unlike the operator's answer or a flush that reaches only the sender's server.
		if err := catchup.SendOnForTest(testnats.Context(t), lr.a.service, sender, bus.SubjectWrite{Subject: c.live, Header: headers, Data: frame.msg.Data}); err != nil {
			t.Fatalf("send the replay's frame fence: %v", err)
		}
		if err := sender.Flush(testnats.Context(t)); err != nil {
			t.Fatalf("flush the replay's frame fence: %v", err)
		}
		waitFor(t, "the fence after every replay frame", c.log, func(log []delivery) (bool, bool) {
			for _, d := range log {
				if d.isFrame() && d.msg.Header.Get(native.HeaderFrameRequest) == fence {
					return true, true
				}
			}
			return false, false
		})
		return c.framesOf(id, -1)
	}
	t.Run("first predecessor", func(t *testing.T) {
		lr := lr.on(t)
		lc := lr.scopedContext(rigSession)
		first := lc.copy(nil)
		last := lc.copy(&native.MailboxPredecessor{Seq: first, UnixMs: 0})
		lr.remove(first)
		before := mailboxMisses(t, lr.a.service)
		id := newRequestID()
		answer := testwait.Receive(t, "the replay of an expired predecessor", requestAsync[listenerwire.CatchupReplayAnswer](t, lr.r.operator, must(listenerwire.CatchupReplaySubject(replayOperator)), encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: lc.sid, ContextID: lc.n})))
		if answer.err != nil || answer.answer.Result == nil || answer.answer.Result.Gap != nil {
			t.Fatalf("replay answered %+v (%v)", answer.answer, answer.err)
		}
		frames := replayFrames(t, lc.c, id, 1)
		if len(frames) != 1 || frames[0].frame.Sequence != last || frames[0].frame.GapBefore != nil {
			t.Errorf("replay frames %+v, want copy %d without a gap", frames, last)
		}
		requireMisses(t, "the replay", lr.a.service, before, linkMisses{})
	})
	for _, marker := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "marker"}[marker], func(t *testing.T) {
			lr := lr.on(t)
			lc := lr.context(rigSession)
			first := lc.copy(nil)
			removed := lc.copy(lr.r.named(first))
			predecessor := native.MailboxPredecessor{Seq: removed, UnixMs: 0}
			var last uint64
			if marker {
				last = lc.rebuildMarkerNaming(predecessor)
			} else {
				last = lc.copy(&predecessor)
			}
			after := lc.copy(lr.r.named(last))
			lr.remove(removed)
			t.Cleanup(catchup.AnswerReaderReadsForTest(lr.a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
				batch, pending, err := consumer()
				if read.Stream != native.MailboxStream {
					return batch, pending, err
				}
				return slices.DeleteFunc(slices.Clone(batch), func(msg bus.SubjectMessage) bool { return msg.Sequence == first || msg.Sequence == last }), pending, err
			}))
			before := mailboxMisses(t, lr.a.service)
			id := newRequestID()
			answer := testwait.Receive(t, "the replay of an expired predecessor", requestAsync[listenerwire.CatchupReplayAnswer](t, lr.r.operator, must(listenerwire.CatchupReplaySubject(replayOperator)), encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: lc.sid, ContextID: lc.n})))
			if answer.err != nil || answer.answer.Result == nil || answer.answer.Result.Gap != nil {
				t.Fatalf("replay answered %+v (%v)", answer.answer, answer.err)
			}
			result := answer.answer.Result
			var got []uint64
			for _, d := range replayFrames(t, lc.c, id, 3) {
				got = append(got, d.frame.Sequence)
				if d.frame.GapBefore != nil || d.msg.Header.Get(listenerwire.CatchupReplayHeader) != replayOperator {
					t.Errorf("replay frame %d carried a gap or lacked its replay marker: %+v", d.frame.Sequence, d.frame)
				}
			}
			if !slices.Equal(got, []uint64{first, last, after}) || result.LastFrameSeq != after || result.TailSeq != after || result.BoundEnded {
				t.Errorf("replay frames %v and result %+v, want %v without truncation", got, result, []uint64{first, last, after})
			}
			requireMisses(t, "the replay", lr.a.service, before, linkMisses{healed: 1})
			before = mailboxMisses(t, lr.a.service)
			ordinary := lc.own(0)
			if result := ordinary.delivered(t, "the ordinary read", []uint64{first, last, after}); result.Gap != nil || result.BoundEnded {
				t.Errorf("the ordinary read answered %+v, want no answer gap and no truncation", result)
			}
			carried := last
			if marker {
				carried = after
			}
			if got := gapFrames(ordinary.frames); !slices.Equal(got, []uint64{carried}) {
				t.Errorf("the ordinary read told a retention gap on the frames %v, want %d alone", got, carried)
			}
			requireMisses(t, "the ordinary read", lr.a.service, before, linkMisses{healed: 1, told: 1})
		})
	}
}

func TestASinceCursorNeverPassesAnItemHiddenByAnOlderTip(t *testing.T) {
	for _, unlisted := range []bool{false, true} {
		t.Run(map[bool]string{false: "found", true: "unlisted"}[unlisted], func(t *testing.T) {
			var listedLast atomic.Uint64
			rc := newReadCase(t, catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
				if subject == alphaTopic && listedLast.Load() != 0 {
					status.LastSequence = listedLast.Load()
					status.Subjects = map[string]uint64{}
				}
				return status, nil
			}})
			c := rc.reader(catchuptest.CopyProject)
			first := rc.r.writer.Notification(alphaTopic, []byte("older"))
			operator := &bus.Client{Conn: rc.r.operator}
			older, err := operator.MessageAt(testnats.Context(t), bus.Stream, first)
			if err != nil {
				t.Fatal(err)
			}
			rc.r.writer.Notification(alphaTopic, []byte("before since"))
			hidden := rc.r.writer.Notification(alphaTopic, []byte("hidden"))
			since := rc.storedAt(hidden)
			if unlisted {
				listedLast.Store(first)
			}
			restore := catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == bus.Stream && read.Subject == alphaTopic && read.Seq == 0 {
					if unlisted {
						return bus.SubjectMessage{}, bus.ErrNoMessage
					}
					return older, nil
				}
				return leader()
			})
			page := pageOf(t, "the since read under an older tip", c.storedRead(readSince(alphaTopic, since, 10)))
			restore()
			listedLast.Store(0)
			if got := seqsOf(page); !slices.Equal(got, []uint64{hidden}) || page.NextSeq != hidden {
				t.Errorf("since read returned %v with cursor %d, want only item %d at or after since %s", got, page.NextSeq, hidden, since)
			}
			if page.NextSeq >= hidden && !slices.Contains(seqsOf(page), hidden) {
				t.Errorf("since cursor %d passed hidden item %d in page %+v", page.NextSeq, hidden, page)
			}
			next := pageOf(t, "the next read", c.storedRead(readAfter(alphaTopic, page.StreamID, page.NextSeq, 10)))
			if !slices.Contains(seqsOf(page), hidden) && !slices.Contains(seqsOf(next), hidden) {
				t.Errorf("neither page returned hidden item %d: %+v, %+v", hidden, page, next)
			}
		})
	}
}

func TestASinceReadKeepsItsLowerBoundAfterWaiting(t *testing.T) {
	for _, daemon := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored", true: "daemon"}[daemon], func(t *testing.T) {
			var lr *linkRig
			var subject, cid string
			stored := make(chan uint64, 1)
			lr = newLinkRig(t, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{ReadWaits: func(_ context.Context, readSubject string) {
				if readSubject != subject {
					return
				}
				if daemon {
					stored <- lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
				} else {
					stored <- lr.r.writer.Notification(subject, []byte(`{"before_since":true}`))
				}
			}}})
			lc := lr.scopedContext(rigSession)
			cid = lc.n
			subject = alphaTopic
			stream := bus.Stream
			if daemon {
				subject = lc.mailbox
				stream = native.MailboxStream
			}
			since := time.Now().Add(time.Hour)
			var page native.StoredReadPage
			if daemon {
				result := resultOfDaemonRead(t, "the daemon read after waiting", lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{
					RequestID: newRequestID(), SessionID: rigSession, ContextID: cid, Since: since, Max: 1, WaitMs: native.StoredReadMaxWaitMs,
				}))
				page = result.Page
				if result.HeldBack != 0 {
					t.Errorf("pre-since row counted as held back: %d", result.HeldBack)
				}
			} else {
				page = pageOf(t, "the stored read after waiting", lc.c.storedRead(waiting(readSince(subject, since, 1), native.StoredReadMaxWaitMs)))
			}
			seq := testwait.Receive(t, "the row stored during the wait", stored)
			msg, err := (&bus.Client{Conn: lr.r.operator}).MessageAt(testnats.Context(t), stream, seq)
			if err != nil || !msg.Time.Before(since) {
				t.Fatalf("row %d was stored at %s (%v), want before since %s", seq, msg.Time, err, since)
			}
			if len(page.Messages) != 0 || !page.BoundEnded || page.Gap != nil {
				t.Errorf("the final read returned %+v, want no pre-since row, no gap and bound_ended", page)
			}
		})
	}
}

func TestASinceCursorRefusesAnUnlistedIndexOfAnotherIdentity(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if subject == alphaTopic {
			status.ID = "different-notifications-identity"
			status.Subjects = map[string]uint64{}
		}
		return status, nil
	}})
	c := rc.reader(catchuptest.CopyProject)
	t.Cleanup(catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == alphaTopic && read.Seq == 0 {
			return bus.SubjectMessage{}, bus.ErrNoMessage
		}
		return leader()
	}))
	answer := c.storedRead(readSince(alphaTopic, time.Now(), 10))
	readRefused(t, "the unlisted index of another identity", answer.Refusal, unavailableRead())
}

func TestADaemonReadAdmittedBeforeAStopIsAnsweredWithinTheDrainLimit(t *testing.T) {
	r := newRig(t, rigConfig{daemonTokens: []string{infraToken}})
	ready := make(chan time.Time, 1)
	var once sync.Once
	a := r.start("a", 0, replicaConfig{configure: shortRequestTimes, hooks: catchup.Hooks{PagePassed: func(ctx context.Context, _ string, _ uint64, _ int, _ bool) {
		once.Do(func() { ready <- time.Now(); <-ctx.Done() })
	}}})
	r.cover(a)
	conn := r.cluster.Connect(t, 2, r.cluster.Daemon(t, infraToken))
	zero := uint64(0)
	read := requestAsync[listenerwire.CatchupDaemonReadAnswer](t, conn, must(native.DaemonReadSubject(infraToken)), encode(t, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: newContext(), StreamID: r.writer.MailboxIdentity(), AfterSeq: &zero, Max: 1, WaitMs: native.StoredReadMaxWaitMs}))
	started := testwait.Receive(t, "the admitted daemon's held page", ready)
	ctx, cancel := context.WithTimeout(context.Background(), shortDrainLimit)
	defer cancel()
	err := a.service.Stop(ctx)
	answer, answered := testwait.Within(read, time.Second)
	if err != nil || !answered {
		t.Fatalf("daemon drain returned %v, answered %t after %s; want an answer within drain %s", err, answered, time.Since(started), shortDrainLimit)
	}
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	readRefused(t, "the stopped daemon read", answer.answer.Refusal, unavailableRead())
}
