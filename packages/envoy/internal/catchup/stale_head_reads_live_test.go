//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// fannedSource is a message of ENVOY_NOTIFICATIONS that fan-out copies: its subject and sequence, and
// the session it is direct mail of, empty for a topic's message.
type fannedSource struct {
	subject string
	seq     uint64
	session string
}

// fannedCopy is a copy fanOut stored: its mailbox and its sequence there, its source, and the
// contexts of the mailbox's session that the source went to, which its stamp names.
type fannedCopy struct {
	mailbox copyMailbox
	seq     uint64
	source  fannedSource
	stamped []string
}

// fanOut stores the copies fan-out makes of sources for contexts, applying each context's heads in
// stream order: a copy goes to the mailbox of each context whose head at the source, the newest
// record of its head subject before the source, holds a registration that follows the source's
// topic, or is of the session the source is direct mail of.
func fanOut(t *testing.T, r *rig, contexts []copyMailbox, sources []fannedSource) []fannedCopy {
	t.Helper()
	heads := make([][]catchuptest.HeadRecord, len(contexts))
	for i, c := range contexts {
		heads[i] = r.writer.Records(c.session, c.context)
	}
	var copies []fannedCopy
	for _, source := range sources {
		digest := topicDigests(t, []string{source.subject})[0]
		stamps := map[string][]string{}
		var mailboxes []copyMailbox
		for i, c := range contexts {
			var head *listenerwire.CatchupContextHead
			for _, record := range heads[i] {
				if record.Seq < source.seq {
					head = record.Value
				}
			}
			if head == nil || head.Status != listenerwire.CatchupStatusRegistered {
				continue
			}
			if source.session == c.session || source.session == "" && slices.Contains(head.Follows, digest) {
				mailboxes = append(mailboxes, c)
				stamps[c.session] = append(stamps[c.session], c.context)
			}
		}
		for _, c := range mailboxes {
			seq := r.writer.SessionCopy(catchuptest.SessionCopy{
				SessionID: c.session, ContextID: c.context, OriginSubject: source.subject, SourceSeq: source.seq, SessionContexts: stamps[c.session],
			})
			copies = append(copies, fannedCopy{mailbox: c, seq: seq, source: source, stamped: stamps[c.session]})
		}
	}
	return copies
}

// staleHeadReads has a context N of the rig's session, a sibling X that follows the same topic, and
// a gone predecessor P whose one context retired before N's newest change; change makes that change of
// N and answers its cut, the sequence of its record. The topic's messages, direct mail of the
// session and direct mail of P lie before the cut, and a message of the topic and one of P's direct
// mail after it, and fan-out copies them all in stream order (fanOut). A leader that lost its quorum
// before the change then answers N's head key and head subject on the replica's pinned connection
// (staleHead). Under that head N's own-mailbox read, its merged view and its inherited read each
// serve the mail that fan-out owed N at the head and no copy of a source past the cut, and N's tail
// check answers registered. It answers the rig, N, the cut and the function that lets the leader
// answer.
func staleHeadReads(t *testing.T, change func(n *contextClient) uint64) (r *rig, n *contextClient, cut uint64, leaderAnswers func()) {
	t.Helper()
	const p = "ses_predecessor_one"
	r = newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), p)...)
	stale := &staleHead{}
	a := r.start("a", 0, replicaConfig{chain: chains, hooks: stale.hooks()})
	n = r.contextOf(1, rigSession, 0)
	x := r.contextOf(1, rigSession, 1)
	pctx, registered := r.registerContext(p)
	n.registered(alphaTopic)
	x.registered(alphaTopic)
	registeredTail(t, "N's tail check before its change", n.tailCheck())
	topic := func() fannedSource {
		return fannedSource{subject: alphaTopic, seq: r.writer.Notification(alphaTopic, []byte("topic"))}
	}
	direct := func(sid string) fannedSource {
		subject := contracts.AgentSubject(catchuptest.CopyProject, sid)
		return fannedSource{subject: subject, seq: r.writer.Notification(subject, []byte("direct")), session: sid}
	}
	sources := []fannedSource{topic(), direct(rigSession), direct(p)}
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{SessionID: p, ContextID: pctx, Kind: listenerwire.CatchupContextRetirement, RegistrationSeq: &registered})
	landedHead(t, r, n)
	older := headMessage(t, r, n)
	cut = change(n)
	sources = append(sources, topic(), direct(p))
	mine, sibling, inherited := copyMailbox{rigSession, n.ctx}, copyMailbox{rigSession, x.ctx}, copyMailbox{p, pctx}
	copies := fanOut(t, r, []copyMailbox{mine, sibling, inherited}, sources)

	restore := answerPinnedReads(t, a, stale.read)
	c := r.client(1, n.ctx)
	framed := func(what string, request listenerwire.CatchupCatchupRequest) []delivery {
		t.Helper()
		r.idle(n.ctx)
		c.send(request)
		answer, at := c.answerOf(request.RequestID)
		resultOf(t, what, request.RequestID, answer)
		return c.framesOf(request.RequestID, at)
	}
	for _, read := range []struct {
		what   string
		frames func(what string) []delivery
		owed   func(fannedCopy) bool
	}{
		{"N's own-mailbox read", func(what string) []delivery { return framed(what, own(newRequestID(), 0)) },
			func(c fannedCopy) bool { return c.mailbox == mine }},
		{"N's merged view", func(what string) []delivery {
			return framed(what, merged(newRequestID(), r.writer.MailboxIdentity(), 0))
		}, func(c fannedCopy) bool {
			return c.mailbox.session == rigSession && (c.source.session == rigSession || slices.Contains(c.stamped, n.ctx))
		}},
		{"N's inherited read", func(what string) []delivery {
			answer, frames := c.inherit("", nil)
			if answer.Result == nil {
				t.Fatalf("%s was refused %+v", what, answer.Refusal)
			}
			return frames
		}, func(c fannedCopy) bool { return c.mailbox == inherited }},
	} {
		what := read.what + " under the head from before the change"
		stale.arm(t, n, 1, staleMessage(older), staleRecord(t, r, n, staleMessage(older)))
		var served, want []uint64
		for _, d := range read.frames(what) {
			served = append(served, d.frame.Sequence)
			if item := d.frame.Item.Copy; item == nil || item.SourceSeq == nil {
				t.Errorf("%s served %d, a %s with no source, want copies alone", what, d.frame.Sequence, d.frame.Item.Type)
			} else if *item.SourceSeq > cut {
				t.Errorf("%s served the copy %d of the source %d, want none past the change's cut %d", what, d.frame.Sequence, *item.SourceSeq, cut)
			}
		}
		for _, stored := range copies {
			if read.owed(stored) {
				want = append(want, stored.seq)
			}
		}
		if len(want) == 0 || !slices.Equal(served, want) {
			t.Errorf("%s served the copies %v, want those fan-out owed N at that head %v", what, served, want)
		}
		stale.decidedUnfenced(t, what)
	}
	stale.arm(t, n, 1, staleMessage(older), staleRecord(t, r, n, staleMessage(older)))
	registeredTail(t, "N's tail check under the head from before the change", n.tailCheck())
	stale.decidedUnfenced(t, "N's tail check under the head from before the change")
	return r, n, cut, func() {
		stale.arm(t, n, 1, nil, nil)
		restore()
	}
}

// decidedUnfenced fails t unless a reader classified the context since the seam was armed, and each
// class it decided is a registration in force under the run's head, with no fence: no read of what
// decided on the leader's head.
func (s *staleHead) decidedUnfenced(t *testing.T, what string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := s.runRevision()
	if s.fenced || len(s.classes) == 0 {
		t.Fatalf("%s classified the context %d times and fenced %v, want it decided under the head at %d with no fence", what, len(s.classes), s.fenced, revision)
	}
	for _, d := range s.classes {
		if d.revision != revision || d.class.Row != rowRegistered {
			t.Fatalf("%s decided row %d of the head at %d, want row %d of the run's head at %d", what, d.class.Row, d.revision, rowRegistered, revision)
		}
	}
}

// After an unfollow whose record landed at its cut, every read under the head from before it serves
// only copies of sources at or below that cut (case 30): the message of the topic past the cut went
// to the sibling alone, stamped for it alone.
func TestTheReadsUnderAHeadFromBeforeAnUnfollowServeNoCopyPastItsCut(t *testing.T) {
	staleHeadReads(t, func(n *contextClient) uint64 { return n.unfollowed(alphaTopic) })
}

// After a retirement the same reads serve the same mail and no copy past the retirement's cut, and
// the tail check, which answers registered under the older head, answers retired at that cut once
// the leader answers (case 30).
func TestTheReadsUnderAHeadFromBeforeARetirementServeNoCopyPastItsCut(t *testing.T) {
	r, n, cut, leaderAnswers := staleHeadReads(t, (*contextClient).retired)
	leaderAnswers()
	retiredTail(t, r, n, "N's tail check once the leader answers", cut)
}
