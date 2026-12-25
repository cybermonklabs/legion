//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync/atomic"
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

const (
	// unansweredReadBound is the read bound D of the reads below that lose one answer. A read asks
	// again 5 seconds after the lost request, inside it, and one that waited for the lost answer
	// ends at it.
	unansweredReadBound = catchup.ReadBoundSetting + "=15s"
	// readerKillRuns bounds the reads a run makes until the server puts one's consumer on a member
	// that is not the replica's own: each is put on one of three.
	readerKillRuns = 8
	// pulledCopies is more copies than one pull of a reader takes, so a read of them pulls twice.
	pulledCopies = 20
)

// loseFirst loses the first request on subject whose body holds contains, "" for any, that p's
// client sends from now on, as a leader that is gone does: nothing answers it.
func loseFirst(p *testnats.Proxy, subject, contains string) (lost *testnats.Withheld) {
	lost = p.Withhold(subject, contains)
	go func() {
		<-lost.Held()
		lost.Drop()
	}()
	return lost
}

// requireLost fails t unless the request of lost was sent, and so lost.
func requireLost(t *testing.T, lost *testnats.Withheld) {
	t.Helper()
	select {
	case <-lost.Held():
	default:
		t.Fatal("control: the read never sent the request the test loses")
	}
}

// requireEachOnce fails t unless one run of the read sent every copy of want, and every run sent its
// copies once and in order. A run's frames chain from 0, each naming the sequence of the frame before
// it. The durable may offer a request again, whose second run sends every copy again in a chain of its
// own, so the copies are counted in each run and the runs are not counted.
func requireEachOnce(t *testing.T, frames []delivery, want []uint64) {
	t.Helper()
	var runs [][]uint64
	for _, d := range frames {
		seq, after := d.frame.Sequence, d.frame.LastSequence
		if after == 0 {
			runs = append(runs, []uint64{seq})
			continue
		}
		run := slices.IndexFunc(runs, func(run []uint64) bool { return run[len(run)-1] == after })
		if run < 0 {
			t.Fatalf("the frame of %d names %d as the frame before it, the last of none of the runs %v, want each run to send its copies once, in order", seq, after, runs)
		}
		runs[run] = append(runs[run], seq)
	}
	if !slices.ContainsFunc(runs, func(run []uint64) bool {
		return !slices.ContainsFunc(want, func(seq uint64) bool { return !slices.Contains(run, seq) })
	}) {
		t.Errorf("the read's runs sent the copies %v, want one run to send each of %v", runs, want)
	}
}

// answersThroughALostRead runs path's read, which lose makes lose one request, and fails t unless it
// is answered in full within D.
func answersThroughALostRead(t *testing.T, path closingPath, lose func(c *closingSendCase) *testnats.Withheld) {
	t.Helper()
	c := newClosingSendCaseWith(t, path, catchup.Hooks{}, unansweredReadBound)
	lost := lose(c)
	result := path.start(c, c.n)
	requireLost(t, lost)
	if a := result.answer; a != nil && (a.Result == nil || a.Result.BoundEnded) {
		t.Fatalf("the read that lost one request was answered %s, want its result with no bound_ended", encoded(*a))
	}
	if a := result.inherited; a != nil && a.Result == nil {
		t.Fatalf("the inherited read that lost one request was refused %+v, want its result", a.Refusal)
	}
	requireEachOnce(t, result.frames, c.copies)
}

func TestAnOwnMailboxReadAsksForItsPositionAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[0], func(c *closingSendCase) *testnats.Withheld {
		return loseFirst(c.a.proxy, "$JS.API.STREAM.MSG.GET.KV_"+native.PositionsBucket, must(native.NativePositionKey(rigSession, c.n.ctx)))
	})
}

func TestAMergedReadAsksForItsContextsHeadAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[1], func(c *closingSendCase) *testnats.Withheld {
		return loseFirst(c.a.pinned, "$JS.API.STREAM.MSG.GET.KV_"+native.ContextRecordsBucket, must(native.ContextHeadKeySubject(rigSession, c.n.ctx)))
	})
}

func TestAnInheritedReadAsksForAPredecessorsCopyAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[2], func(c *closingSendCase) *testnats.Withheld {
		return loseFirst(c.a.proxy, "$JS.API.STREAM.MSG.GET."+native.MailboxStream, `"next_by_subj":"`+native.SessionMailboxPrefix+confirmationSender+".")
	})
}

// An operator's replay whose reader's create draws no answer asks for a reader under another name,
// and sends each copy once.
func TestAReplayAsksForItsReaderAgainWhereNoServerAnswers(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	a := r.start("a", 0, replicaConfig{env: []string{unansweredReadBound}})
	c := r.client(1, cid)
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	lost := loseFirst(a.proxy, "", `"name":"envoy-catchup-read-`)
	id := newRequestID()
	msg, err := operator.RequestWithContext(testnats.Context(t), must(listenerwire.CatchupReplaySubject(replayOperator)),
		encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: cid}))
	if err != nil {
		t.Fatalf("ask the replay as the operator: %v", err)
	}
	requireLost(t, lost)
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](msg.Data)
	if err != nil {
		t.Fatalf("the replay's answer %q does not decode: %v", msg.Data, err)
	}
	if answer.Result == nil || answer.Result.BoundEnded || answer.Result.LastFrameSeq != copies[1] {
		t.Fatalf("the replay whose first reader's create was lost answered %s, want its last frame %d and no bound_ended", msg.Data, copies[1])
	}
	requireEachOnce(t, c.framesOf(id, -1), copies)
}

// A read whose second pull's copies are lost on their way, which its consumer counts as delivered,
// goes on with another reader from just after the last copy it took: it sends each copy once, to its
// tail, and deletes both consumers.
func TestAReadWhosePullLosesItsCopiesSendsEachOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{unansweredReadBound}})
	cid := r.ownContext()
	var copies []uint64
	for range pulledCopies {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	var lost atomic.Uint64
	restore := catchup.AnswerReaderReadsForTest(a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		if read.Start <= copies[0] || !lost.CompareAndSwap(0, read.Start) {
			return consumer()
		}
		a.proxy.FreezeServerReplies()
		defer a.proxy.Restore()
		return consumer()
	})
	defer restore()
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	if lost.Load() == 0 {
		t.Fatal("control: the read never made the second pull whose copies the test loses")
	}
	result := resultOf(t, "the read whose second pull lost its copies", id, answer)
	if last := copies[len(copies)-1]; result.LastFrameSeq != last || result.BoundEnded {
		t.Errorf("the read whose pull from %d lost its copies answered %s, want its last frame %d and no bound_ended", lost.Load(), encoded(answer), last)
	}
	requireEachOnce(t, c.framesOf(id, end), copies)
	if left := r.readers(); len(left) != 0 {
		t.Errorf("after the answer %s holds the readers %v, want each deleted", native.MailboxStream, left)
	}
}

// The server that holds a reader's consumer is killed between two pulls of a read. The consumer has
// one copy, so it is gone, and the read goes on with another from just after the last copy it took:
// it reaches its tail, with each copy sent once.
func TestAReadWhoseReadersServerIsKilledReachesItsTail(t *testing.T) {
	r := newRig(t, rigConfig{memberProcesses: true})
	pulled, release := make(chan struct{}), make(chan struct{})
	answered := make(chan time.Time, 2*readerKillRuns)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		Answered: func(context.Context, listenerwire.CatchupQueuedRequest) { answered <- time.Now() },
	}})
	cid := r.ownContext()
	var copies []uint64
	for range pulledCopies {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	var killed atomic.Bool
	restore := catchup.AnswerReaderReadsForTest(a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		if read.Start > copies[0] && !killed.Load() {
			select {
			case pulled <- struct{}{}:
				select {
				case <-release:
				case <-t.Context().Done():
				}
			case <-t.Context().Done():
			}
		}
		return consumer()
	})
	defer restore()
	c := r.client(0, cid)
	for range readerKillRuns {
		id := newRequestID()
		c.send(own(id, 0))
		testwait.Receive(t, "the read's second pull", pulled)
		holder := r.readerHolder()
		if holder == 0 {
			release <- struct{}{}
			testwait.Receive(t, "the answer of a read whose consumer is on the replica's own member", answered)
			r.idle(cid)
			continue
		}
		killed.Store(true)
		kill := time.Now()
		r.cluster.KillMemberProcess(t, holder)
		close(release)
		at, ok := testwait.Within(answered, testwait.Bounded(t, leaderlessTakeoverWithin, testwait.Margin()))
		if !ok {
			t.Fatalf("the read had no answer %s after %s, which held its reader, was killed, want it at its tail within %s (the wait ends sooner where the test's own deadline is nearer)",
				time.Since(kill).Round(time.Millisecond), r.cluster.Name(holder), leaderlessTakeoverWithin)
		}
		t.Logf("the read is answered %s after %s, which held its reader, was killed", at.Sub(kill).Round(time.Millisecond), r.cluster.Name(holder))
		answer, end := c.answerOf(id)
		result := resultOf(t, "the read whose reader's server was killed", id, answer)
		if last := copies[len(copies)-1]; result.LastFrameSeq != last || result.BoundEnded {
			t.Errorf("the read whose reader's server was killed answered %s, want its last frame %d and no bound_ended", encoded(answer), last)
		}
		requireEachOnce(t, c.framesOf(id, end), copies)
		return
	}
	t.Fatalf("each of %d reads had its consumer on the replica's own member, want one on another", readerKillRuns)
}

// readerHolder is the member that holds the one reader ENVOY_MAILBOXES has.
func (r *rig) readerHolder() int {
	r.t.Helper()
	readers := r.readers()
	if len(readers) != 1 {
		r.t.Fatalf("%s holds the readers %v while one read runs, want one", native.MailboxStream, readers)
	}
	reader, err := r.js.Consumer(testnats.Context(r.t), native.MailboxStream, readers[0])
	if err != nil {
		r.t.Fatalf("read the reader %s: %v", readers[0], err)
	}
	leader := reader.CachedInfo().Cluster.Leader
	for member := range 3 {
		if r.cluster.Name(member) == leader {
			return member
		}
	}
	r.t.Fatalf("the reader %s is led by %q, no member of the cluster", readers[0], leader)
	return 0
}
