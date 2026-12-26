//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// staleTail answers a replica's reads of ENVOY_MAILBOXES' state, while stale, with the state the
// leader answered when keep was called, as a server whose copy of the stream stopped there does.
type staleTail struct {
	mu            sync.Mutex
	newest, older bus.StreamStatus
	stale         bool
}

// status is the replica's Hooks.StreamStatus.
func (s *staleTail) status(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
	if stream != native.MailboxStream {
		return status, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale {
		return s.older, nil
	}
	s.newest = status
	return status, nil
}

// keep keeps the state the leader answered last as the older one, and answers its last sequence.
func (s *staleTail) keep() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.older = s.newest
	return s.older.LastSequence
}

func (s *staleTail) answer(stale bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stale = stale
}

// The captured tail answered from an older state of the stream (case 29, row Q5), for an own-mailbox
// read and for a merged one: the read serves the copies up to that tail, passes over the copy stored
// past it, and its answer names that lower tail, so nothing the library counts as read is missing.
// The older tail is another session's copy, above every copy of the context the older state holds.
// Once the leader answers, the read from the first answer's cursor serves the copy past the older
// tail, and names the current one.
func TestAReadWhoseCapturedTailIsOlderNamesThatTailAndLosesNoCopy(t *testing.T) {
	stale := &staleTail{}
	v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: stale.status}})
	want := []uint64{v.own(), v.own()}
	v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_catchup_another", ContextID: newContext()})
	v.c.tail()
	older := stale.keep()
	if older <= want[1] {
		t.Fatalf("the kept stream tail %d is not above the session's newest copy %d", older, want[1])
	}
	past := v.own()
	for _, read := range []struct {
		what    string
		request func(id string, from uint64) listenerwire.CatchupCatchupRequest
		// next is the cursor the library reads from after result.
		next func(result listenerwire.CatchupFramesResult) uint64
	}{
		{"an own-mailbox read", own, func(result listenerwire.CatchupFramesResult) uint64 { return result.LastFrameSeq }},
		{"a merged read", func(id string, from uint64) listenerwire.CatchupCatchupRequest { return merged(id, v.identity, from) },
			func(result listenerwire.CatchupFramesResult) uint64 { return result.TailSeq }},
	} {
		send := func(what string, from, tail uint64, want ...uint64) listenerwire.CatchupFramesResult {
			t.Helper()
			id := newRequestID()
			v.r.idle(v.n)
			v.c.send(read.request(id, from))
			answer, at := v.c.answerOf(id)
			result := resultOf(t, what, id, answer)
			var served []uint64
			for _, d := range v.c.framesOf(id, at) {
				served = append(served, d.frame.Sequence)
			}
			if result.TailSeq != tail {
				t.Errorf("%s names the tail %d, want %d", what, result.TailSeq, tail)
			}
			if !slices.Equal(served, want) || result.BoundEnded || result.LastFrameSeq != want[len(want)-1] {
				t.Errorf("%s served %v, bound ended %v, last frame %d, want %v to its tail", what, served, result.BoundEnded, result.LastFrameSeq, want)
			}
			return result
		}
		stale.answer(true)
		result := send(read.what+" whose tail read answers an older state", 0, older, want...)
		stale.answer(false)
		send(read.what+" once the leader answers", read.next(result), past, past)
	}
}

type protocolTailCaptures struct {
	mu       sync.Mutex
	answers  []bus.StreamStatus
	captures int
}

func (s *protocolTailCaptures) status(_ context.Context, stream string, status bus.StreamStatus) (bus.StreamStatus, error) {
	if stream != native.MailboxStream {
		return status, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return status, nil
	}
	answer := s.answers[min(s.captures, len(s.answers)-1)]
	s.captures++
	return answer, nil
}

func (s *protocolTailCaptures) set(answers ...bus.StreamStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers, s.captures = answers, 0
}

func (s *protocolTailCaptures) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.captures
}

func protocolTailStatus(t *testing.T, v *viewCase, through uint64) bus.StreamStatus {
	t.Helper()
	for next := v.r.writer.MailboxTail() + 1; next <= through; next++ {
		if seq := v.own(); seq != next {
			t.Fatalf("the fixture stored sequence %d, want %d", seq, next)
		}
	}
	status, err := (&bus.Client{Conn: v.r.operator}).StreamStatus(testnats.Context(t), native.MailboxStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.LastSequence != through {
		t.Fatalf("the fixture tail is %d, want %d", status.LastSequence, through)
	}
	return status
}

func protocolTailRequest(mode, id, identity string, start uint64) listenerwire.CatchupCatchupRequest {
	if mode == "merged" {
		return merged(id, identity, start)
	}
	return own(id, start)
}

func TestAFramesReadRecapturesATailBelowItsStart(t *testing.T) {
	for _, row := range []struct {
		name string
		mode string
		tail uint64
	}{
		{"own/at_start", "own", 42},
		{"own/above_start", "own", 43},
		{"merged/at_start", "merged", 42},
		{"merged/above_start", "merged", 43},
	} {
		t.Run(row.name, func(t *testing.T) {
			captures := &protocolTailCaptures{}
			v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: captures.status}})
			low := protocolTailStatus(t, v, 40)
			current := protocolTailStatus(t, v, row.tail)
			v.r.writer.Position(rigSession, v.n, native.NativePosition{
				MailboxStreamID: v.identity, MailboxSeq: 42, ReadSeq: 42, RegistrationSeq: v.cut,
				AccountedSeq: 42, AccountedAt: time.Now(),
			})
			captures.set(low, current)
			before := readerCreates(v.a.subjects(t))
			id := newRequestID()
			v.c.send(protocolTailRequest(row.mode, id, v.identity, 42))
			answer, at := v.c.answerOf(id)
			result := resultOf(t, "the read after its low capture heals", id, answer)
			frames := v.c.framesOf(id, at)
			if result.TailSeq != row.tail || result.LastFrameSeq != row.tail || result.MailboxStreamID != v.identity || result.BoundEnded || result.Gap != nil {
				t.Errorf("the healed read answered %+v, want tail and last frame %d under %s without a bound or gap", result, row.tail, v.identity)
			}
			if len(frames) != int(row.tail-42) {
				t.Fatalf("the healed read sent %d frames, want %d", len(frames), row.tail-42)
			}
			for _, delivery := range frames {
				if frame := delivery.frame; frame.Sequence != 43 || frame.LastSequence != 42 {
					t.Errorf("the healed read sent %+v, want only frame 43 chained from 42", frame)
				}
			}
			if got := captures.count(); got != 3 {
				t.Errorf("the healed read captured %d times, want the low capture, one immediate recapture and the final identity check", got)
			}
			if made := readerCreates(v.a.subjects(t)) - before; made != int(row.tail-42) {
				t.Errorf("the healed read created %d ordered readers, want %d after the valid capture", made, row.tail-42)
			}
		})
	}
}

func TestAFramesReadWithAPersistentlyLowTailReleasesItsQueueReader(t *testing.T) {
	const bound = 10 * time.Second
	for _, mode := range []string{"own", "merged"} {
		t.Run(mode, func(t *testing.T) {
			id, probe := newRequestID(), newRequestID()
			captures := &protocolTailCaptures{}
			runs := newHeldRuns(func(request listenerwire.CatchupQueuedRequest) bool {
				return request.Request.RequestID != id && request.Request.RequestID != probe
			})
			defer runs.releaseAll()
			started, resumed := make(chan time.Time, 1), make(chan time.Time, 1)
			hold := runs.startedHook("a")
			v := newViewCase(t, replicaConfig{
				env: []string{catchup.ReadBoundSetting + "=" + bound.String()},
				hooks: catchup.Hooks{
					StreamStatus: captures.status,
					Started: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
						switch request.Request.RequestID {
						case id:
							started <- time.Now()
						case probe:
							resumed <- time.Now()
						}
						hold(ctx, request)
					},
				},
			})
			low := protocolTailStatus(t, v, 40)
			protocolTailStatus(t, v, 42)
			v.r.writer.Position(rigSession, v.n, native.NativePosition{
				MailboxStreamID: v.identity, MailboxSeq: 42, ReadSeq: 42, RegistrationSeq: v.cut,
				AccountedSeq: 42, AccountedAt: time.Now(),
			})
			v.r.fillers(readerLimit - 1)
			runs.waitUntil(t, "31 queue readers to remain held", func(holding, _ map[string]int, _ map[string][]string) bool {
				return holding["a"] == readerLimit-1
			})
			captures.set(low)
			before := readerCreates(v.a.subjects(t))
			v.c.send(protocolTailRequest(mode, id, v.identity, 42))
			answer, at := v.c.answerOf(id)
			refusedUnavailable(t, "the read whose capture remains 40 below start 42", id, answer)
			if answer.Result != nil || len(v.c.framesOf(id, at)) != 0 {
				t.Errorf("the unavailable read returned a result or frames: %+v", answer)
			}
			if got := captures.count(); got != 2 {
				t.Errorf("the unavailable read captured %d times, want exactly one immediate recapture", got)
			}
			if made := readerCreates(v.a.subjects(t)) - before; made != 0 {
				t.Errorf("the unavailable read created %d ordered readers, want none", made)
			}
			v.r.queue(rigSession, newContext(), own(probe, 0))
			took := testwait.Receive(t, "the next request to take the released queue reader", resumed).Sub(
				testwait.Receive(t, "the low-tail read to start", started))
			if took >= bound/2 {
				t.Errorf("the next request took the queue reader after %s, want before %s, well before D", took, bound/2)
			}
			resultOf(t, "the request using the released reader", probe, v.r.queuedAnswerOf(probe))
		})
	}
}

func TestAFramesReadResetsAReplacedStartBeforeComparingItsCapture(t *testing.T) {
	for _, mode := range []string{"own", "merged"} {
		t.Run(mode, func(t *testing.T) {
			captures := &protocolTailCaptures{}
			v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: captures.status}})
			protocolTailStatus(t, v, 42)
			v.r.writer.Position(rigSession, v.n, native.NativePosition{
				MailboxStreamID: v.identity, MailboxSeq: 42, ReadSeq: 42, RegistrationSeq: v.cut,
				AccountedSeq: 42, AccountedAt: time.Now().Add(-73 * time.Hour),
			})
			v.r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
				RecoveryID: "protocol-tail-reset", PreviousStreamID: v.identity,
				StreamID: "protocol-tail-restored", RestoredThrough: 40,
			})
			current, err := (&bus.Client{Conn: v.r.operator}).StreamStatus(testnats.Context(t), native.MailboxStream, "")
			if err != nil {
				t.Fatal(err)
			}
			current.LastSequence = 40
			captures.set(current)
			id := newRequestID()
			v.c.send(protocolTailRequest(mode, id, v.identity, 42))
			answer, at := v.c.answerOf(id)
			result := resultOf(t, "the read under a replaced mailbox identity", id, answer)
			frames := v.c.framesOf(id, at)
			if result.MailboxStreamID != "protocol-tail-restored" || result.TailSeq != 40 || result.LastFrameSeq != 40 || result.BoundEnded {
				t.Errorf("the reset read answered %+v, want tail and last frame 40 under the restored identity", result)
			}
			if result.Gap == nil || result.Gap.Kind != native.GapKindStreamReplaced || result.Gap.FirstSeq != 1 {
				t.Errorf("the reset read answered gap %+v, want stream_replaced at 1", result.Gap)
			}
			if len(frames) != 40 {
				t.Fatalf("the reset read sent %d frames, want sequences 1 through 40", len(frames))
			}
			for i, delivery := range frames {
				frame := delivery.frame
				if frame.Sequence != uint64(i+1) || frame.LastSequence != uint64(i) || frame.MailboxStreamID != "protocol-tail-restored" || frame.GapBefore != nil {
					t.Errorf("the reset read's frame %d is %+v, want sequence %d chained from %d under the restored identity without retention", i, frame, i+1, i)
				}
			}
			if got := captures.count(); got != 2 {
				t.Errorf("the reset read captured %d times, want no low-tail recapture after resetting start to zero", got)
			}
		})
	}
}

func TestAReplayAboveItsCaptureIsRetryable(t *testing.T) {
	for _, row := range []struct {
		name string
		tail uint64
	}{
		{"stale_40_true_50", 50},
		{"genuinely_above_end", 40},
	} {
		t.Run(row.name, func(t *testing.T) {
			captures := &protocolTailCaptures{}
			v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{StreamStatus: captures.status}})
			low := protocolTailStatus(t, v, 40)
			protocolTailStatus(t, v, row.tail)
			v.r.writer.Position(rigSession, v.n, native.NativePosition{
				MailboxStreamID: v.identity, MailboxSeq: 39, ReadSeq: 39, RegistrationSeq: v.cut,
				AccountedSeq: 39, AccountedAt: time.Now(),
			})
			position := v.r.positionOf(rigSession, v.n)
			subject, err := listenerwire.CatchupReplaySubject(replayOperator)
			if err != nil {
				t.Fatal(err)
			}
			operator := v.r.cluster.Connect(t, 2, v.r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
			replay := func(id string) listenerwire.CatchupReplayAnswer {
				t.Helper()
				msg, err := operator.RequestWithContext(testnats.Context(t), subject, encode(t, listenerwire.CatchupReplayRequest{
					RequestID: id, SessionID: rigSession, ContextID: v.n, AfterSeq: 45,
				}))
				if err != nil {
					t.Fatal(err)
				}
				answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](msg.Data)
				if err != nil {
					t.Fatalf("the replay answer %q does not decode: %v", msg.Data, err)
				}
				return answer
			}
			before := readerCreates(v.a.subjects(t))
			reads := v.a.count(t, "$JS.API.STREAM.MSG.GET.KV_"+native.PositionsBucket)
			captures.set(low)
			id := newRequestID()
			answer := replay(id)
			if answer.RequestID != id || answer.Result != nil || answer.Refusal == nil ||
				answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil ||
				*answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Fatalf("replay from 45 above capture 40 answered %+v, want unavailable with its existing retry interval", answer)
			}
			if frames := v.c.framesOf(id, -1); len(frames) != 0 {
				t.Errorf("the unavailable replay sent %d frames, want none", len(frames))
			}
			if made := readerCreates(v.a.subjects(t)) - before; made != 0 {
				t.Errorf("the unavailable replay created %d ordered readers, want none", made)
			}
			if got := captures.count(); got != 1 {
				t.Errorf("the unavailable replay captured %d times, want refusal at its first capture", got)
			}
			if row.tail == 50 {
				captures.set()
				id = newRequestID()
				answer = replay(id)
				if answer.RequestID != id || answer.Refusal != nil || answer.Result == nil {
					t.Fatalf("replay after the capture reaches 50 answered %+v, want a normal result", answer)
				}
				result := answer.Result
				if result.TailSeq != 50 || result.LastFrameSeq != 50 || result.MailboxStreamID != v.identity || result.BoundEnded || result.Gap != nil {
					t.Errorf("the replay at the current capture answered %+v, want tail and last frame 50 without a bound or gap", result)
				}
				waitFor(t, "the five replay frames after sequence 45", v.c.log, func(_ []delivery) (int, bool) {
					n := len(v.c.framesOf(id, -1))
					return n, n >= 5
				})
				frames := v.c.framesOf(id, -1)
				if len(frames) != 5 {
					t.Fatalf("the healed replay sent %d frames, want five", len(frames))
				}
				for i, delivery := range frames {
					frame := delivery.frame
					if frame.Sequence != uint64(46+i) || frame.LastSequence != uint64(45+i) ||
						delivery.msg.Header.Get(listenerwire.CatchupReplayHeader) != replayOperator {
						t.Errorf("replay frame %d is %+v, want sequence %d chained from %d with the replay marker", i, frame, 46+i, 45+i)
					}
				}
			}
			if got := v.a.count(t, "$JS.API.STREAM.MSG.GET.KV_"+native.PositionsBucket); got != reads {
				t.Errorf("replay read the position %d times, want no position reads", got-reads)
			}
			if after := v.r.positionOf(rigSession, v.n); after != position {
				t.Errorf("replay changed the position from %+v to %+v", position, after)
			}
		})
	}
}
