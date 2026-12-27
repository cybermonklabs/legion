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
	// askedAgainWithin bounds how long after its lost request a read is answered: past the 5 seconds
	// at which it asks again, and short of the 10 at which a build that waits twice as long would.
	askedAgainWithin = 8 * time.Second
	// pulledCopies is more copies than one pull of a reader takes, so a read of them pulls twice.
	pulledCopies = 20
)

// loseFirst loses the first request on subject whose body holds contains, "" for any, that p's
// client sends from now on, as a leader that is gone does: nothing answers it. lost takes the time it
// was sent.
func loseFirst(t *testing.T, p *testnats.Proxy, subject, contains string) (lost <-chan time.Time) {
	t.Helper()
	if p == nil {
		t.Fatal("the replica is direct: no proxy can lose its request")
	}
	held, at := p.Withhold(subject, contains), make(chan time.Time, 1)
	go func() {
		<-held.Held()
		at <- time.Now()
		held.Drop()
	}()
	return at
}

// requireAskedAgain fails t unless the request of lost was sent, and so lost, and its read, answered
// at answered, was answered within askedAgainWithin of it.
func requireAskedAgain(t *testing.T, lost <-chan time.Time, answered time.Time) {
	t.Helper()
	select {
	case at := <-lost:
		if waited := answered.Sub(at); waited > askedAgainWithin {
			t.Errorf("the read was answered %s after its lost request, want within %s, since it asks again after 5s", waited.Round(time.Millisecond), askedAgainWithin)
		}
	default:
		t.Fatal("control: the read never sent the request the test loses")
	}
}

// readStarts holds the request id of each run of a read that a replica started (Hooks.Started).
type readStarts struct{ ids recorder[string] }

func (s *readStarts) started(_ context.Context, request listenerwire.CatchupQueuedRequest) {
	if request.Inherited != nil {
		s.ids.add(request.Inherited.Request)
		return
	}
	s.ids.add(request.Request.RequestID)
}

// of is how many runs of the read id started.
func (s *readStarts) of(id string) int {
	n := 0
	for _, started := range s.ids.all() {
		if started == id {
			n++
		}
	}
	return n
}

// requireEachOnce fails t unless one run of the read sent every copy of want, every run sent its
// copies once and in order, and the frames hold no more runs than starts, the runs the replica
// started. A run's frames chain from 0, each naming the sequence of the frame before it. The durable
// may offer a request again, whose second run, a start of its own, sends every copy again in a chain
// of its own; a second chain that no start accounts for is one run that sent its copies twice.
func requireEachOnce(t *testing.T, frames []delivery, want []uint64, starts int) {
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
	if len(runs) > starts {
		t.Errorf("the read's frames chain from 0 %d times over %d starts, want at most one chain for each start: %v", len(runs), starts, runs)
	}
	if !slices.ContainsFunc(runs, func(run []uint64) bool {
		return !slices.ContainsFunc(want, func(seq uint64) bool { return !slices.Contains(run, seq) })
	}) {
		t.Errorf("the read's runs sent the copies %v, want one run to send each of %v", runs, want)
	}
}

// answersThroughALostRead runs path's read, which lose makes lose one request, and fails t unless it
// is answered within askedAgainWithin of that request, and in full within D.
func answersThroughALostRead(t *testing.T, path closingPath, lose func(c *closingSendCase) <-chan time.Time) {
	t.Helper()
	starts := &readStarts{}
	c := newClosingSendCaseWith(t, path, catchup.Hooks{Started: starts.started}, unansweredReadBound)
	lost := lose(c)
	result := path.start(c, c.n)
	requireAskedAgain(t, lost, time.Now())
	var id string
	if a := result.answer; a != nil {
		id = a.RequestID
		if a.Result == nil || a.Result.BoundEnded {
			t.Fatalf("the read that lost one request was answered %s, want its result with no bound_ended", encoded(*a))
		}
	}
	if a := result.inherited; a != nil {
		id = a.RequestID
		if a.Result == nil {
			t.Fatalf("the inherited read that lost one request was refused %+v, want its result", a.Refusal)
		}
	}
	requireEachOnce(t, result.frames, c.copies, starts.of(id))
}

func TestAnOwnMailboxReadAsksForItsPositionAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[0], func(c *closingSendCase) <-chan time.Time {
		return loseFirst(c.t, c.a.proxy, "$JS.API.STREAM.MSG.GET.KV_"+native.PositionsBucket, must(native.NativePositionKey(rigSession, c.n.ctx)))
	})
}

func TestAMergedReadAsksForItsContextsHeadAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[1], func(c *closingSendCase) <-chan time.Time {
		return loseFirst(c.t, c.a.pinned, "$JS.API.STREAM.MSG.GET.KV_"+native.ContextRecordsBucket, must(native.ContextHeadKeySubject(rigSession, c.n.ctx)))
	})
}

func TestAnInheritedReadAsksForAPredecessorsCopyAgainWhereNoLeaderAnswers(t *testing.T) {
	answersThroughALostRead(t, closingPaths[2], func(c *closingSendCase) <-chan time.Time {
		return loseFirst(c.t, c.a.proxy, "$JS.API.STREAM.MSG.GET."+native.MailboxStream, `"next_by_subj":"`+native.SessionMailboxPrefix+confirmationSender+".")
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
	lost := loseFirst(t, a.proxy, "", `"name":"envoy-catchup-read-`)
	id := newRequestID()
	msg, err := operator.RequestWithContext(testnats.Context(t), must(listenerwire.CatchupReplaySubject(replayOperator)),
		encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: cid}))
	if err != nil {
		t.Fatalf("ask the replay as the operator: %v", err)
	}
	requireAskedAgain(t, lost, time.Now())
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](msg.Data)
	if err != nil {
		t.Fatalf("the replay's answer %q does not decode: %v", msg.Data, err)
	}
	if answer.Result == nil || answer.Result.BoundEnded || answer.Result.LastFrameSeq != copies[1] {
		t.Fatalf("the replay whose first reader's create was lost answered %s, want its last frame %d and no bound_ended", msg.Data, copies[1])
	}
	requireEachOnce(t, c.framesOf(id, -1), copies, 1)
}

// A read whose second pull's copies are lost on their way, which its consumer counts as delivered,
// goes on with another reader from just after the last copy it took, under the same chain and window.
// Over copies that each name the one before it, an own-mailbox read, which sends each pull's copies as
// it takes them, and a merged read, which holds them all to its end, each send every copy once, to
// their tail, tell no gap, and delete both consumers.
func TestAReadWhosePullLosesItsCopiesSendsEachOnce(t *testing.T) {
	const mergedSession = "ses_lost_pull_merged"
	starts := &readStarts{}
	base := newLinkRig(t, replicaConfig{hooks: catchup.Hooks{Started: starts.started}, env: []string{unansweredReadBound}}, mergedSession)
	identity := base.r.writer.MailboxIdentity()
	for _, row := range []struct {
		name, sid string
		request   func(id string) listenerwire.CatchupCatchupRequest
	}{
		{"own_mailbox", rigSession, func(id string) listenerwire.CatchupCatchupRequest { return own(id, 0) }},
		{"merged_view", mergedSession, func(id string) listenerwire.CatchupCatchupRequest { return merged(id, identity, 0) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			lr := base.on(t)
			lc := lr.scopedContext(row.sid)
			copies := lr.linkChain(lc.sid, lc.n, pulledCopies)
			var lost atomic.Uint64
			restore := catchup.AnswerReaderReadsForTest(lr.a.service, func(read bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
				if read.Start <= copies[0] || !lost.CompareAndSwap(0, read.Start) {
					return consumer()
				}
				lr.a.proxy.FreezeServerReplies()
				defer lr.a.proxy.Restore()
				return consumer()
			})
			defer restore()
			id := newRequestID()
			lc.c.send(row.request(id))
			answer, end := lc.c.answerOf(id)
			if lost.Load() == 0 {
				t.Fatal("control: the read never made the second pull whose copies the test loses")
			}
			result := resultOf(t, "the read whose second pull lost its copies", id, answer)
			if last := copies[len(copies)-1]; result.LastFrameSeq != last || result.BoundEnded || result.Gap != nil {
				t.Errorf("the read whose pull from %d lost its copies answered %s, want its last frame %d, no bound_ended and no gap", lost.Load(), encoded(answer), last)
			}
			requireEachOnce(t, lc.c.framesOf(id, end), copies, starts.of(id))
			if left := lr.r.readers(); len(left) != 0 {
				t.Errorf("after the answer %s holds the readers %v, want each deleted", native.MailboxStream, left)
			}
		})
	}
}

// The server that holds a reader's consumer is killed between two pulls of a read. The consumer has
// one copy, so it is gone, and the read goes on with another from just after the last copy it took:
// it reaches its tail, with each copy sent once.
func TestAReadWhoseReadersServerIsKilledReachesItsTail(t *testing.T) {
	r := newRig(t, rigConfig{memberProcesses: true})
	pulled, release := make(chan struct{}), make(chan struct{})
	answered := make(chan time.Time, 2*readerKillRuns)
	starts := &readStarts{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		Started:  starts.started,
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
		requireEachOnce(t, c.framesOf(id, end), copies, starts.of(id))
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
