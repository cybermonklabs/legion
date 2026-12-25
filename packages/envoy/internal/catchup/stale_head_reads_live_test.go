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

// staleHeadChange is N's newest change in a run of staleHeadReads: change makes it and answers its
// cut, the sequence of its record, and own and merged are the subjects of the messages past that cut
// whose copies N's own-mailbox read and its merged view serve under the head from before it.
type staleHeadChange struct {
	change      func(n *contextClient) uint64
	own, merged []string
}

// staleHeadReads has a context N of the rig's session that follows two topics, a sibling X that
// follows them too, a gone predecessor P that follows the first, alphaTopic, which each run's change
// drops, and another session that follows none, each with one registered context. A message of each
// topic, direct mail of the session, of P and of the other session lie before the
// cut of N's newest change, and the same again after it, and fan-out copies them all in stream order
// (fanOut). A leader that lost its quorum before the change then answers N's head key and head
// subject on the replica's pinned connection (staleHead). Under that head N's own-mailbox read, its
// merged view and its inherited read each serve every copy that fan-out owed N, and past the cut
// they serve the subjects that run names, and P's direct mail in the inherited read, alone: no topic
// that the change dropped and no direct mail of the other session. N's tail check answers
// registered. It answers the rig, N, the cut and the function that lets the leader answer.
func staleHeadReads(t *testing.T, run staleHeadChange) (r *rig, n *contextClient, cut uint64, leaderAnswers func()) {
	t.Helper()
	const p, other = "ses_predecessor_one", "ses_catchup_another"
	r = newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), p)...)
	stale := &staleHead{}
	a := r.start("a", 0, replicaConfig{chain: chains, hooks: stale.hooks()})
	n = r.contextOf(1, rigSession, 0)
	x := r.contextOf(1, rigSession, 1)
	pctx, _ := r.registerContext(p, alphaTopic)
	octx, _ := r.registerContext(other)
	n.registered(alphaTopic, betaTopic)
	x.registered(alphaTopic, betaTopic)
	registeredTail(t, "N's tail check before its change", n.tailCheck())
	messages := func() []fannedSource {
		sent := []fannedSource{
			{subject: alphaTopic}, {subject: betaTopic}, {subject: directSubject(rigSession), session: rigSession},
			{subject: directSubject(p), session: p}, {subject: directSubject(other), session: other},
		}
		for i := range sent {
			sent[i].seq = r.writer.Notification(sent[i].subject, []byte("message"))
		}
		return sent
	}
	sources := messages()
	landedHead(t, r, n)
	older := headMessage(t, r, n)
	cut = run.change(n)
	sources = append(sources, messages()...)
	mine, inherited := copyMailbox{rigSession, n.ctx}, copyMailbox{p, pctx}
	copies := fanOut(t, r, []copyMailbox{mine, {rigSession, x.ctx}, inherited, {other, octx}}, sources)

	restore := answerPinnedReads(t, a, stale.read)
	reader := r.client(1, n.ctx)
	framed := func(what string, request listenerwire.CatchupCatchupRequest) []delivery {
		t.Helper()
		r.idle(n.ctx)
		reader.send(request)
		answer, at := reader.answerOf(request.RequestID)
		resultOf(t, what, request.RequestID, answer)
		return reader.framesOf(request.RequestID, at)
	}
	for _, read := range []struct {
		what   string
		frames func(what string) []delivery
		owed   func(fannedCopy) bool
		past   []string
	}{
		{"N's own-mailbox read", func(what string) []delivery { return framed(what, own(newRequestID(), 0)) },
			func(c fannedCopy) bool { return c.mailbox == mine }, run.own},
		{"N's merged view", func(what string) []delivery {
			return framed(what, merged(newRequestID(), r.writer.MailboxIdentity(), 0))
		}, func(c fannedCopy) bool {
			return c.mailbox.session == rigSession && (c.source.session == rigSession || slices.Contains(c.stamped, n.ctx))
		}, run.merged},
		{"N's inherited read", func(what string) []delivery {
			answer, frames := reader.inherit("", nil)
			if answer.Result == nil {
				t.Fatalf("%s was refused %+v", what, answer.Refusal)
			}
			return frames
		}, func(c fannedCopy) bool { return c.mailbox == inherited && c.source.session == p }, []string{directSubject(p)}},
	} {
		what := read.what + " under the head from before the change"
		stale.arm(t, n, 1, staleMessage(older), staleRecord(t, r, n, staleMessage(older)))
		var served, want []uint64
		var past []string
		for _, d := range read.frames(what) {
			served = append(served, d.frame.Sequence)
			if item := d.frame.Item.Copy; item == nil || item.SourceSeq == nil {
				t.Errorf("%s served %d, a %s with no source, want copies alone", what, d.frame.Sequence, d.frame.Item.Type)
			} else if *item.SourceSeq > cut && !slices.Contains(past, item.OriginSubject) {
				past = append(past, item.OriginSubject)
			}
		}
		if !slices.Equal(past, read.past) {
			t.Errorf("%s served copies of %q past the change's cut %d, want those of %q", what, past, cut, read.past)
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

func directSubject(sid string) string { return contracts.AgentSubject(catchuptest.CopyProject, sid) }

// After an unfollow whose record landed at its cut, the reads under the head from before it serve no
// copy of the unfollowed topic past that cut, which went to the sibling alone, and do serve the
// copies past it of the topic that N still follows and of the session's direct mail, which N is owed
// under either head (case 30).
func TestTheReadsUnderAHeadFromBeforeAnUnfollowServeNoCopyPastItsCut(t *testing.T) {
	owed := []string{betaTopic, directSubject(rigSession)}
	staleHeadReads(t, staleHeadChange{change: func(n *contextClient) uint64 { return n.unfollowed(alphaTopic) }, own: owed, merged: owed})
}

// After a retirement the same reads serve no copy of any topic past the retirement's cut, and none at
// all from N's own mailbox; the merged view still serves the session's direct mail past it, from the
// sibling's mailbox. The tail check, which answers registered under the older head, answers retired
// at that cut once the leader answers (case 30).
func TestTheReadsUnderAHeadFromBeforeARetirementServeNoCopyPastItsCut(t *testing.T) {
	r, n, cut, leaderAnswers := staleHeadReads(t, staleHeadChange{change: (*contextClient).retired, merged: []string{directSubject(rigSession)}})
	leaderAnswers()
	retiredTail(t, r, n, "N's tail check once the leader answers", cut)
}
