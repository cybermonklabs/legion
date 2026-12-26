//go:build natslive

package catchup_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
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

const (
	authHold     = 20 * time.Second
	authHoldTail = 5 * time.Second
)

type authHoldSend struct {
	replica string
	send    bus.ConditionalSend
}

type authHoldEnd struct {
	cause string
	at    time.Time
}

type authHoldDials struct {
	proxy string
	n     int
}

type authHoldReplica struct {
	*replica
	log        *confirmationLog
	ends       recorder[authHoldEnd]
	visibility *testnats.Withheld
}

type authHoldRun struct {
	t        *testing.T
	r        *rig
	replicas []*authHoldReplica
	sends    recorder[authHoldSend]
	c        *contextClient
	head     catchuptest.StoredHead
	identity string
	copy     uint64
	change   string
	letter   uint64
	digest   string
	follow   <-chan asked[changeReply]
	answer   <-chan asked[listenerwire.CatchupDeadLetterAnswer]
	held     []*testnats.Withheld
	tried    chan error
	began    time.Time
	released time.Time
}

func newAuthHoldRun(t *testing.T) *authHoldRun {
	t.Helper()
	h := &authHoldRun{t: t, r: newRig(t, rigConfig{}), change: newChangeID()}
	h.r.cluster.Callout().SetSendingLife(confirmationLife)
	h.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	h.copy, h.identity = h.r.writer.LastCopy(), h.r.writer.ControlIdentity()
	for member, name := range []string{"a", "b"} {
		p := &authHoldReplica{log: &confirmationLog{}}
		hooks := p.log.hooks(catchup.Hooks{
			ClientDialed: func(client *bus.Client) {
				client.RecordConditionalSendsForTest(func(send bus.ConditionalSend) { h.sends.add(authHoldSend{replica: name, send: send}) })
			},
			PinnedEnded: func(cause string) { p.ends.add(authHoldEnd{cause: cause, at: time.Now()}) },
		})
		p.replica = h.r.launch(name, member, replicaConfig{hooks: hooks, announce: func(q *replica) {
			p.visibility = q.pinned.Withhold(native.CatchupVisibilitySubject, "")
		}})
		h.replicas = append(h.replicas, p)
	}
	for _, p := range h.replicas {
		testwait.Until(t, "replica "+p.name+" to serve", func() (bool, bool) {
			serving := catchup.ServingForTest(p.service)
			return serving, serving
		})
	}
	for _, subject := range catchuptest.EndpointSubjects() {
		h.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
	h.c = h.r.contextOf(1, rigSession, 0)
	h.c.registered(alphaTopic)
	h.head = h.r.writer.Head(h.c.sid, h.c.ctx)
	h.r.writer.Landed(h.c.sid, h.c.ctx, h.head.Revision)
	h.letter, h.digest = h.r.letterCopy(h.c.ctx, "", "a message refused across the hold")
	return h
}

func heldAt(t *testing.T, what string, withholds []*testnats.Withheld) {
	t.Helper()
	testwait.Until(t, what+" to be held at a replica's proxy", func() (int, bool) {
		for i, w := range withholds {
			select {
			case <-w.Held():
				return i, true
			default:
			}
		}
		return -1, false
	})
}

func (h *authHoldRun) inFlight() {
	t := h.t
	t.Helper()
	head, letters := catchuptest.HeadKey(t, h.c.sid, h.c.ctx), h.c.deadLetterSubject()
	var commits, writes []*testnats.Withheld
	for _, p := range h.replicas {
		commits = append(commits, p.pinned.Withhold(head, ""))
		writes = append(writes, p.pinned.Withhold(letters, ""))
	}
	h.held = append(append(h.held, commits...), writes...)
	h.follow = askContextAsync[native.ContextCommitAnswer](h.c, listenerwire.CatchupVerbFollow, encode(t, h.followRequest()))
	h.answer = askAsync[listenerwire.CatchupDeadLetterAnswer](h.c, listenerwire.CatchupVerbDeadLetter, encode(t, h.c.refusal(h.letter)))
	heldAt(t, "the follow's commit, sent once its step 2 read the head,", commits)
	heldAt(t, "the dead-letter record's write", writes)
}

func (h *authHoldRun) followRequest() listenerwire.CatchupFollowRequest {
	return listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: h.change, Topics: []string{betaTopic}}
}

func (h *authHoldRun) confirmationInFlight() {
	t := h.t
	t.Helper()
	a := h.replicas[0]
	catchup.AgeConfirmationReadsForTest(a.service, confirmationWait)
	ctx := testnats.Context(t)
	h.tried = make(chan error, 1)
	go func() { h.tried <- catchup.ConfirmationTryForTest(ctx, a.service) }()
	testwait.Receive(t, "replica a's store of the confirmation of copy "+native.FormatSequence(h.copy)+" to be held at its pinned proxy", a.visibility.Held())
}

func (h *authHoldRun) refusedBeforeTheHold() (free func()) {
	t := h.t
	t.Helper()
	older := h.copy
	var reads []*testnats.Withheld
	for _, p := range h.replicas {
		for _, proxy := range []*testnats.Proxy{p.proxy, p.pinned} {
			reads = append(reads, proxy.Withhold("$JS.API.STREAM.MSG.GET."+native.ControlStream, `"last_by_subj":"`+native.ControlPassSubject+`"`))
		}
	}
	h.held = append(h.held, reads...)
	h.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
	h.copy = h.r.writer.LastCopy()
	heldAt(t, "a replica's read of ENVOY_CONTROL's pass subject after the newer copy", reads)
	free = limitStream(t, h.r, native.ControlStream)
	a := h.replicas[0]
	a.visibility.Drop()
	catchup.AgeConfirmationReadsForTest(a.service, confirmationWait)
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), a.service); !errors.Is(err, bus.ErrStreamRefused) {
		t.Fatalf("replica a's store of the confirmation it prepared from copy %d answered %v, want the full stream's refusal", older, err)
	}
	if !slices.ContainsFunc(a.log.stores.all(), func(event confirmationStoreEvent) bool {
		return event.record.Confirmed == older && errors.Is(event.err, bus.ErrStreamRefused)
	}) {
		t.Fatalf("replica a recorded no refused store of the confirmation of copy %d: %+v", older, a.log.stores.all())
	}
	return free
}

func (h *authHoldRun) dials() []authHoldDials {
	var dials []authHoldDials
	for _, p := range h.replicas {
		dials = append(dials,
			authHoldDials{"replica " + p.name + "'s storage proxy", p.proxy.Relayed()},
			authHoldDials{"replica " + p.name + "'s answering proxy", p.answer.Relayed()},
			authHoldDials{"replica " + p.name + "'s pinned proxy", p.pinned.Relayed()})
	}
	return dials
}

func (h *authHoldRun) hold(during func()) {
	t := h.t
	t.Helper()
	if h.tried != nil {
		select {
		case err := <-h.tried:
			t.Fatalf("replica a's confirmation try ended with %v before the hold, so no store of it was in flight", err)
		default:
		}
	}
	select {
	case got := <-h.follow:
		t.Fatalf("the follow was answered %+v before the hold, so its commit was not in flight", got)
	case got := <-h.answer:
		t.Fatalf("the dead letter was answered %+v before the hold, so its write was not in flight", got)
	default:
	}
	h.r.cluster.WriteToken(t, testnats.CatchupToken(t, time.Now().Add(time.Hour)), time.Now())
	before := len(h.r.cluster.Callout().Requests())
	for member := range h.r.cluster.Servers {
		if err := h.r.cluster.ReloadCallout(t, member); err != nil {
			t.Fatalf("reload member %d to end the connections its callout admitted: %v", member, err)
		}
	}
	for _, p := range h.replicas {
		testwait.Until(t, "the hold to end replica "+p.name+"'s connections", func() (string, bool) {
			_, err := catchup.PinnedForTest(p.service)
			health := p.service.Health()
			return fmt.Sprintf("pinned %v, health %+v", err, health), err != nil && health.Status != listenerwire.HealthHealthy
		})
	}
	h.began = time.Now()
	if head := h.r.writer.Head(h.c.sid, h.c.ctx); head.Revision != h.head.Revision {
		t.Fatalf("the head moved to %d before the hold, past the revision %d the held commit expects", head.Revision, h.head.Revision)
	}
	if record, _, stands := newestConfirmation(t, h.r); stands {
		t.Fatalf("a confirmation record of copy %d stands when the hold begins: %+v", record.Confirmed, record)
	}
	if letters := lettersOf(h.c.deadLetters(), h.digest); len(letters) != 0 {
		t.Fatalf("the dead-letter subject holds %+v of the refused copy when the hold begins, want no record", letters)
	}
	for _, w := range h.held {
		w.Drop()
	}
	for _, p := range h.replicas {
		p.visibility.Drop()
	}
	during()
	testwait.Span(t, time.Until(h.began.Add(authHold-authHoldTail)), "the replicas' dials show only on the proxies, which count each connection as it comes, and the hold is a span of real time")
	tail := h.dials()
	testwait.Span(t, time.Until(h.began.Add(authHold)), "the replicas' dials show only on the proxies, which count each connection as it comes, and the hold is a span of real time")
	for i, now := range h.dials() {
		if now.n <= tail[i].n {
			t.Fatalf("%s relayed no connection in the hold's last %s (%d before, %d at its end): the replica stopped dialing at the authorization error", now.proxy, authHoldTail, tail[i].n, now.n)
		}
	}
	requests := h.r.cluster.Callout().Requests()[before:]
	h.r.cluster.RenewToken(t)
	h.released = time.Now()
	for _, request := range requests {
		if request.Admitted && strings.HasPrefix(request.Name, catchup.ServiceName) {
			t.Errorf("the callout admitted %s during the hold", request.Name)
		}
	}
	for _, kind := range []string{"-store", "-answer", "-pinned"} {
		if !slices.ContainsFunc(requests, func(request testnats.CatchupCalloutRequest) bool {
			return !request.Admitted && strings.HasPrefix(request.Name, catchup.ServiceName+kind)
		}) {
			t.Errorf("the callout refused no connect of %s during the hold", catchup.ServiceName+kind)
		}
	}
	for _, p := range h.replicas {
		if !slices.ContainsFunc(p.ends.all(), func(end authHoldEnd) bool {
			return end.cause == "authorization_refused" && !end.at.Before(h.began) && end.at.Before(h.released)
		}) {
			t.Errorf("replica %s's pinned dial met no authorization refusal during the hold: %+v", p.name, p.ends.all())
		}
	}
}

func (h *authHoldRun) servesAgain() {
	t := h.t
	t.Helper()
	for _, p := range h.replicas {
		awaitServing(t, h.r, p.replica)
		testwait.Until(t, "replica "+p.name+" to serve again after the release, with no restart", func() (bool, bool) {
			serving := catchup.ServingForTest(p.service)
			return serving, serving
		})
	}
}

func (h *authHoldRun) followAgain() changeReply {
	h.t.Helper()
	answer := askContext[native.ContextCommitAnswer](h.c, listenerwire.CatchupVerbFollow, encode(h.t, h.followRequest()))
	for range unavailableRetries {
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		answer = askContext[native.ContextCommitAnswer](h.c, listenerwire.CatchupVerbFollow, encode(h.t, h.followRequest()))
	}
	return answer
}

func (h *authHoldRun) commitsOfTheChange() int {
	t := h.t
	t.Helper()
	subject, commits := catchuptest.HeadKey(t, h.c.sid, h.c.ctx), 0
	for from := uint64(1); ; {
		msg, err := catchup.NextBySubject(testnats.Context(t), h.r.js, catchuptest.ContextRecordsStream, subject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			return commits
		}
		if err != nil {
			t.Fatalf("read the head subject from %d: %v", from, err)
		}
		if value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data); err == nil && value.Change.ID == h.change {
			commits++
		}
		from = msg.Sequence + 1
	}
}

func (h *authHoldRun) followCommitsOnce() {
	t := h.t
	t.Helper()
	if answer := h.followAgain(); answer.Result == nil {
		t.Errorf("the follow's retry after the release answered %+v, want its commit", answer)
	}
	if n := h.commitsOfTheChange(); n != 1 {
		t.Errorf("the head subject holds %d records of the follow's change after its retry, want its one commit", n)
	}
}

func (h *authHoldRun) followAnswersUnknown() {
	t := h.t
	t.Helper()
	if answer := h.followAgain(); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnknown {
		t.Errorf("the follow's retry after the release answered %+v, want the refusal %s", answer, native.ContextRefusalUnknown)
	}
	if n := h.commitsOfTheChange(); n != 0 {
		t.Errorf("the head subject holds %d records of the follow's change, want none", n)
	}
}

func (h *authHoldRun) keepsTheLossMark() {
	t := h.t
	t.Helper()
	head := h.r.writer.Head(h.c.sid, h.c.ctx)
	if head.Revision != h.head.Revision || head.Value == nil || head.Value.Lost != listenerwire.CatchupLostKept {
		t.Errorf("after the release the head is %+v, want the loss mark %q at revision %d, the one step 2 read", head, listenerwire.CatchupLostKept, h.head.Revision)
	}
}

func (h *authHoldRun) letterLandsOnce() {
	t := h.t
	t.Helper()
	answer := h.c.deadLetter(h.c.refusal(h.letter))
	for range unavailableRetries {
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
			break
		}
		answer = h.c.deadLetter(h.c.refusal(h.letter))
	}
	seq := stored(t, "the dead letter sent again after the release", answer.Result, answer.Refusal)
	if letters := lettersOf(h.c.deadLetters(), h.digest); len(letters) != 1 || letters[0].seq != seq {
		t.Errorf("the dead-letter subject holds %+v of the refused copy, want one record at the answered %d", letters, seq)
	}
}

func firstReadAfter(log *confirmationLog, identity string, seq uint64, after time.Time) (confirmationReadEvent, bool) {
	for _, read := range log.reads.all() {
		if read.seq == seq && read.before == identity && read.after == identity && !read.at.Before(after) {
			return read, true
		}
	}
	return confirmationReadEvent{}, false
}

func (h *authHoldRun) readsTheNewerCopyOnlyAfterTheRelease() {
	t := h.t
	t.Helper()
	for _, p := range h.replicas {
		for _, read := range p.log.reads.all() {
			if read.seq == h.copy && read.at.Before(h.released) {
				t.Errorf("replica %s read copy %d %s before the release", p.name, h.copy, h.released.Sub(read.at))
			}
		}
	}
}

func (h *authHoldRun) confirmsTheNewestCopy() {
	t := h.t
	t.Helper()
	testwait.Until(t, "a confirmation record stored after the release", func() (string, bool) {
		for _, p := range h.replicas {
			for _, event := range p.log.stores.all() {
				if event.err == nil && !event.published.Before(h.released) {
					return p.name, true
				}
			}
		}
		return "", false
	})
	for _, p := range h.replicas {
		for _, event := range p.log.stores.all() {
			if event.err != nil || event.published.Before(h.released) {
				continue
			}
			if event.record.StreamID != h.identity || event.record.Confirmed != h.copy {
				t.Errorf("replica %s stored after the release a confirmation of copy %d of %s, want copy %d of %s, the newest its read after the release found", p.name, event.record.Confirmed, event.record.StreamID, h.copy, h.identity)
				continue
			}
			read, ok := firstReadAfter(p.log, h.identity, h.copy, h.released)
			if !ok {
				t.Errorf("replica %s stored the confirmation of copy %d after the release with no read of that copy after the release", p.name, h.copy)
				continue
			}
			if waited := event.published.Sub(read.at); waited < confirmationWait {
				t.Errorf("replica %s stored the confirmation of copy %d %s after its first read of it after the release, less than L + M %s", p.name, h.copy, waited, confirmationWait)
			}
		}
	}
}

func (h *authHoldRun) writesRestOnReadsAfterTheRelease() {
	t := h.t
	t.Helper()
	sent := 0
	for _, s := range h.sends.all() {
		if s.send.Sent.Before(h.released) {
			continue
		}
		sent++
		if s.send.Rests == nil {
			t.Errorf("replica %s sent after the release a conditional write to %s of %s expecting %d on %s that rests on no read", s.replica, s.send.Subject, s.send.Stream, s.send.Expected, s.send.Expects)
		} else if s.send.Rests.At.Before(h.released) {
			t.Errorf("replica %s sent after the release a conditional write to %s of %s expecting %d on %s that rests on a read made %s before the release", s.replica, s.send.Subject, s.send.Stream, s.send.Expected, s.send.Expects, h.released.Sub(s.send.Rests.At))
		}
	}
	if sent == 0 {
		t.Error("the seam recorded no conditional write sent after the release")
	}
}

func restoreBelowHead(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	uncut := *r
	uncut.replicas = &replicaSet{}
	writerHold(t, &uncut, c, listenerwire.CatchupLostKept)
}

// Case (41)'s first run, a writer hold as INFRA-7057's R11 describes it, made by the auth callout:
// with a follow's commit, a dead letter's write and a confirmation record's store each held in
// flight at a replica's pinned proxy, the test ends every connection of both replicas and the
// callout refuses each of their connects with an authorization error for 20 seconds, while the
// proxies relay and the test stores a newer copy of the pass record. Each replica dials through the
// last seconds of the hold and serves again after the release with no restart; the follow's retry
// commits it once and the dead letter sent again lands once; every confirmation record stored after
// the release names the newer copy, at least L + M after the replica's first read of it after the
// release; and each conditional write sent after the release rests, by the bus's seam, on a read
// made after the release.
func TestAnAuthCalloutHoldKeepsBothReplicasDialingAndEachWriteAfterItRestsOnAReadAfterIt(t *testing.T) {
	h := newAuthHoldRun(t)
	h.inFlight()
	h.confirmationInFlight()
	h.hold(func() {
		h.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 21)}})
		h.copy = h.r.writer.LastCopy()
	})
	h.servesAgain()
	h.followCommitsOnce()
	h.letterLandsOnce()
	h.confirmsTheNewestCopy()
	h.writesRestOnReadsAfterTheRelease()
}

// Case (41)'s second run: with a follow's commit and a dead letter's write held in flight, the test
// holds each replica's reads of ENVOY_CONTROL's pass subject at its proxies, stores a newer copy of
// the pass record and holds ENVOY_CONTROL full, so the store of the confirmation record replica a
// prepared from the older copy is refused before the hold and no record stands when the hold
// begins. Through the 20-second callout hold and after the release, the replicas read the newer copy
// only after the release, and every confirmation record stored after it names that copy, at least
// L + M after the read; the follow's retry commits once, the dead letter lands once, and each
// conditional write sent after the release rests on a read made after it.
func TestAConfirmationRefusedBeforeAnAuthCalloutHoldNamesOnlyTheCopyReadAfterTheRelease(t *testing.T) {
	h := newAuthHoldRun(t)
	h.inFlight()
	free := h.refusedBeforeTheHold()
	h.hold(func() {})
	free()
	h.servesAgain()
	h.followCommitsOnce()
	h.letterLandsOnce()
	h.readsTheNewerCopyOnlyAfterTheRelease()
	h.confirmsTheNewestCopy()
	h.writesRestOnReadsAfterTheRelease()
}

// Case (41)'s third run: the follow's commit is held at the proxy once its step 2 has read the head,
// and during the 20-second callout hold the test restores envoy_context_records from the messages
// below that head, as a snapshot taken before the head was written holds them, and writes the
// restore's records, the head's loss mark among them, at the revision step 2 read. After the release
// the head keeps its loss mark, the follow's retry finds no record of its change and answers
// unknown, the dead letter lands once, a confirmation record stored after the release names the copy
// the replica read after it, at least L + M after that read, and each conditional write sent after
// the release rests on a read made after it.
func TestARestoreDuringAnAuthCalloutHoldKeepsTheLossMarkTheHeldCommitWouldClear(t *testing.T) {
	h := newAuthHoldRun(t)
	h.inFlight()
	h.confirmationInFlight()
	h.hold(func() { restoreBelowHead(t, h.r, h.c) })
	h.servesAgain()
	h.followAnswersUnknown()
	h.letterLandsOnce()
	h.confirmsTheNewestCopy()
	h.writesRestOnReadsAfterTheRelease()
	h.keepsTheLossMark()
}
