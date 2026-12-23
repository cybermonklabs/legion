//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The projects of the closing cases: A, which N's public scope lists, P, which closes, and Q, which
// N's token does not list either.
const (
	closingListed = "PROJA"
	closingP      = "PROJP"
	closingQ      = "PROJQ"
)

// appliedPass is a pass record a replica applied, as its PassApplied hook told it.
type appliedPass struct {
	replica, identity string
	seq               uint64
}

// passesApplied records each pass record the replicas of a test apply, by replica.
type passesApplied struct{ log recorder[appliedPass] }

// config is the configuration of the replica named name that tells passes what it applies, with
// the replica's lines in logs.
func (p *passesApplied) config(name string, logs *logLines) replicaConfig {
	return replicaConfig{
		hooks:  catchup.Hooks{PassApplied: func(identity string, seq uint64) { p.log.add(appliedPass{name, identity, seq}) }},
		logger: slog.New(slog.NewJSONHandler(logs, nil)),
	}
}

// await waits until the replica named name has applied the pass record at seq under the identity
// identity of ENVOY_NOTIFICATIONS.
func (p *passesApplied) await(t *testing.T, name, identity string, seq uint64) {
	t.Helper()
	waitFor(t, fmt.Sprintf("replica %s to apply the pass record %d of %s", name, seq, identity), &p.log, func(log []appliedPass) (struct{}, bool) {
		return struct{}{}, slices.Contains(log, appliedPass{name, identity, seq})
	})
}

// parkFollower sets h to hold the replica's follower of the pass records at its next read until
// the replica stops, for a test whose check reads every request one of the replica's connections
// sends; the function it returns waits until the follower is held there, so no read of the
// follower's crosses a proxy after it returns. The replica's requests still read and apply the pass
// records themselves.
func parkFollower(t *testing.T, h *catchup.Hooks) (parked func()) {
	t.Helper()
	at := make(chan struct{}, 1)
	h.PassReading = func(ctx context.Context) {
		select {
		case at <- struct{}{}:
		default:
		}
		<-ctx.Done()
	}
	return func() {
		t.Helper()
		testwait.Receive(t, "the replica's follower of the pass records to wait at its next read", at)
	}
}

// closingCase is a rig with two public-scope contexts of its session, N, whose token lists A
// alone, and M, whose token lists A and P, and a sibling context X whose mailbox holds direct
// copies of the session, in this order, of A, of Q and of P, which N's and M's merged views read.
type closingCase struct {
	t        *testing.T
	r        *rig
	identity string
	n, m     *client
	// a, q and p are the mailbox sequences of X's copies of A, Q and P.
	a, q, p uint64
	passes  *passesApplied
}

func newClosingCase(t *testing.T) *closingCase {
	t.Helper()
	r := newRig(t, rigConfig{storeRoom: 8 << 20})
	cc := &closingCase{t: t, r: r, identity: r.writer.MailboxIdentity(), passes: &passesApplied{}}
	register := func(projects ...string) *client {
		ctx, err := native.ContextID(rigSession, native.ProjectScopePublic, false, projects)
		if err != nil {
			t.Fatalf("the context id of a context listing %v: %v", projects, err)
		}
		r.writer.ContextRecord(listenerwire.CatchupContextRecord{
			SessionID:       rigSession,
			ContextID:       ctx,
			Kind:            listenerwire.CatchupContextRegistration,
			Change:          newChangeID(),
			Scope:           native.ProjectScopePublic,
			Projects:        projects,
			Topics:          []string{},
			MailboxStreamID: cc.identity,
			TailSeq:         r.writer.MailboxTail(),
			TailAt:          time.Now(),
		})
		return r.client(1, ctx)
	}
	cc.n = register(closingListed)
	cc.m = register(closingListed, closingP)
	x := newContext()
	direct := func(project string) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: x, OriginSubject: contracts.AgentSubject(project, rigSession)})
	}
	cc.a, cc.q, cc.p = direct(closingListed), direct(closingQ), direct(closingP)
	return cc
}

// pass stores a pass record of lines, each a project read at a visibility and revision, and
// returns its sequence.
func (cc *closingCase) pass(lines ...listenerwire.CatchupPassProject) uint64 {
	cc.t.Helper()
	return cc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
}

// line is a pass record's line for project, read with visibility at revision.
func line(project string, visibility native.ProjectVisibility, revision uint64) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded, Visibility: visibility, VisibilityRevision: &revision}
}

// read sends one merged-view read of c's context from the start of its view, as one attempt of a
// library, once the context's earlier request has left the queue, and returns its request id, its
// answer and the mailbox sequence of each frame it sent before the answer.
func (cc *closingCase) read(c *client) (string, listenerwire.CatchupCatchupAnswer, []uint64) {
	cc.t.Helper()
	cc.r.idle(c.ctx)
	requestID := newRequestID()
	c.send(merged(requestID, cc.identity, 0))
	answer, at := c.answerOf(requestID)
	var seqs []uint64
	for _, d := range c.framesOf(requestID, at) {
		seqs = append(seqs, d.frame.Sequence)
	}
	return requestID, answer, seqs
}

// waits fails the test unless one read of c's view sends the copies of want, in order, and no
// other, then ends before the next copy and answers unavailable with its retry.
func (cc *closingCase) waits(what string, c *client, want ...uint64) {
	cc.t.Helper()
	requestID, answer, seqs := cc.read(c)
	if !slices.Equal(seqs, want) {
		cc.t.Fatalf("%s sent the copies %v, want %v before it waits", what, seqs, want)
	}
	refusedUnavailable(cc.t, what, requestID, answer)
}

// completes fails the test unless one read of c's view sends the copies of want, in order, and no
// other, and answers its result.
func (cc *closingCase) completes(what string, c *client, want ...uint64) {
	cc.t.Helper()
	requestID, answer, seqs := cc.read(c)
	if !slices.Equal(seqs, want) {
		cc.t.Fatalf("%s sent the copies %v, want %v", what, seqs, want)
	}
	resultOf(cc.t, what, requestID, answer)
}

// Case (a)'s lower revision, at what a replica hands to NATS. Once a pass record names P at
// revision r as private, a later pass record that names P public at a revision below r sends N
// nothing of P: N's merged read sends A's copy, ends before P's copy and answers unavailable, until
// a pass record names P at r or later, after which it completes without P's copy; M, whose token
// lists P, gets every copy of P meanwhile. Three replicas run it in turn, one at a time: one running
// throughout; one whose process starts after the pass record of r and before the lower one lands;
// and one paused, its connections cut, across both the pass record of r and the lower one, which
// reopens its connections once the newest pass record has moved past them, so it applies them in
// order (its follower walks the predecessor chain back to the record it applied last).
func TestALowerRevisionPassRecordSendsNothingOfAClosedProject(t *testing.T) {
	cc := newClosingCase(t)
	logs := &logLines{}
	identity := cc.r.writer.NotificationsIdentity()

	a := cc.r.start("a", 0, cc.passes.config("a", logs))
	cc.passes.await(t, "a", identity, cc.pass(line(closingP, native.ProjectVisibilityPublic, 10)))
	cc.passes.await(t, "a", identity, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))
	cc.completes("with P private at r, N's read on the running replica", cc.n, cc.a)
	cc.passes.await(t, "a", identity, cc.pass(line(closingP, native.ProjectVisibilityPublic, 19)))
	cc.waits("with P public below r, N's read on the running replica", cc.n, cc.a)
	cc.completes("with P public below r, M's read on the running replica", cc.m, cc.a, cc.p)
	cc.passes.await(t, "a", identity, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))
	cc.completes("with P private at r again, N's read on the running replica", cc.n, cc.a)
	stopReplica(t, a)

	closing := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 30))
	b := cc.r.start("b", 0, cc.passes.config("b", logs))
	cc.passes.await(t, "b", identity, closing)
	cc.passes.await(t, "b", identity, cc.pass(line(closingP, native.ProjectVisibilityPublic, 29)))
	cc.waits("with P public below r, N's read on the replica started between", cc.n, cc.a)
	cc.completes("with P public below r, M's read on the replica started between", cc.m, cc.a, cc.p)
	cc.passes.await(t, "b", identity, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 31)))
	cc.completes("with P private above r, N's read on the replica started between", cc.n, cc.a)
	stopReplica(t, b)

	c := cc.r.start("c", 0, cc.passes.config("c", logs))
	cc.passes.await(t, "c", identity, cc.pass(line(closingP, native.ProjectVisibilityPublic, 40)))
	c.proxy.Cut()
	c.pinned.Cut()
	cc.pass(line(closingP, native.ProjectVisibilityPrivate, 50))
	lower := cc.pass(line(closingP, native.ProjectVisibilityPublic, 49))
	c.proxy.Restore()
	c.pinned.Restore()
	awaitServing(t, cc.r, c)
	cc.passes.await(t, "c", identity, lower)
	cc.waits("with P public below r, N's read on the replica paused across both records", cc.n, cc.a)
	cc.completes("with P public below r, M's read on the replica paused across both records", cc.m, cc.a, cc.p)
	cc.passes.await(t, "c", identity, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 50)))
	cc.completes("with P private at r again, N's read on the replica paused across both records", cc.n, cc.a)
}

// startsCounted fails t unless replica a counted cause's starts of its applied position as want,
// and logged as many starts of that cause in logs.
func startsCounted(t *testing.T, a *replica, logs *logLines, cause string, want int64) {
	t.Helper()
	if got := counter(t, a.service, catchup.PassStartsSeries+`{cause="`+cause+`"}`); got != want {
		t.Errorf("replica %s counted %d starts of its applied position by cause %s, want %d", a.name, got, cause, want)
	}
	if got := logs.passStarts(cause); got != want {
		t.Errorf("replica %s logged %d starts of its applied position by cause %s, want %d", a.name, got, cause, want)
	}
}

// passStarts counts the lines that log a start of the applied position by cause.
func (l *logLines) passStarts(cause string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var n int64
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["cause"] == cause && fields["msg"] == "catch-up starts its applied position in the pass records again" {
			n++
		}
	}
	return n
}

// restoreFromTheArchive restores ENVOY_NOTIFICATIONS from archive while replicas run, its head
// source from the first of N's and M's head revisions, so both heads land again under the new
// epoch, and answers the stream's new identity.
func (cc *closingCase) restoreFromTheArchive(archive testnats.StreamSnapshot) string {
	cc.t.Helper()
	restoreNotificationsFrom(cc.t, cc.r, archive, min(cc.r.writer.Head(rigSession, cc.n.ctx).Revision, cc.r.writer.Head(rigSession, cc.m.ctx).Revision))
	return cc.r.writer.NotificationsIdentity()
}

// Case (h) at what a replica hands to NATS: a restore of ENVOY_NOTIFICATIONS from a snapshot taken
// before P closed, with its recovery record, in which the newest pass record names P public; the
// restore gives the stream a new identity and reuses its sequences above restored_through.
//
// In the first run two replicas run across the restore. Before it, the old identity's last pass
// record names P private at r and Q public, so N's read sends A's and Q's copies. At the restore
// each replica starts its applied position again under the new identity, from the newest pass
// record, the restored one, logged and counted under cause identity; that record, at or below
// restored_through, decides nothing, so N's first read after the restore, whose own read of the
// pass records applies the restored one, waits before Q's copy, sending none of Q or P. The
// first pass record above restored_through names P public below r, at a sequence below the
// replicas' old position: N's read waits before P's copy, sending none of P. The next names P
// private at r again: N's read completes with A's copy alone. Then one, still below the old
// position, turns Q private: N's read completes with A's copy alone.
//
// In the second run a replica runs across the restore, counted under cause identity, and stops;
// replica C's process starts after the restore and before any pass record above restored_through,
// counted under cause start: C's reads of P's copies wait, sending none of P, until a pass record
// names P private at r, after which C sends N nothing of P.
func TestARestoreFromBeforeTheClosingDecidesNothing(t *testing.T) {
	t.Run("replicas running across the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		before := cc.r.writer.NotificationsIdentity()
		logsA, logsB := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		b := cc.r.start("b", 2, cc.passes.config("b", logsB))
		restored := cc.pass(line(closingP, native.ProjectVisibilityPublic, 10), line(closingQ, native.ProjectVisibilityPublic, 10))
		archive := notificationsArchive(t, cc.r)
		for range 12 {
			cc.r.writer.Notification("notifications.team.closing.after.archive", []byte("stored after the archive"))
		}
		closed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPublic, 15))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, before, closed)
		}
		cc.completes("before the restore, N's read", cc.n, cc.a, cc.q)

		after := cc.restoreFromTheArchive(archive)
		cc.waits("after the restore, before any pass record above restored_through, N's read", cc.n, cc.a)
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, after, restored)
		}
		startsCounted(t, a, logsA, "identity", 1)
		startsCounted(t, b, logsB, "identity", 1)

		lower := cc.pass(line(closingP, native.ProjectVisibilityPublic, 19))
		if lower >= closed {
			t.Fatalf("the first pass record after the restore landed at %d, want below the replicas' old position %d", lower, closed)
		}
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, after, lower)
		}
		cc.waits("with the first pass record above restored_through naming P public below r, N's read", cc.n, cc.a)

		again := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, after, again)
		}
		cc.completes("with P private at r again, N's read", cc.n, cc.a)

		qClosed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPrivate, 16))
		if qClosed >= closed {
			t.Fatalf("the pass record turning Q private landed at %d, want below the replicas' old position %d", qClosed, closed)
		}
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, after, qClosed)
		}
		cc.completes("with Q private under the new identity, N's read", cc.n, cc.a)
	})

	t.Run("a replica started after the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		before := cc.r.writer.NotificationsIdentity()
		logsA, logsC := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		restored := cc.pass(line(closingP, native.ProjectVisibilityPublic, 10))
		archive := notificationsArchive(t, cc.r)
		cc.passes.await(t, "a", before, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))

		after := cc.restoreFromTheArchive(archive)
		cc.passes.await(t, "a", after, restored)
		startsCounted(t, a, logsA, "identity", 1)
		stopReplica(t, a)

		c := cc.r.start("c", 0, cc.passes.config("c", logsC))
		cc.passes.await(t, "c", after, restored)
		startsCounted(t, c, logsC, "start", 1)
		startsCounted(t, c, logsC, "identity", 0)
		cc.waits("on C, before any pass record above restored_through, N's read", cc.n, cc.a)

		cc.passes.await(t, "c", after, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))
		cc.completes("on C, with P private at r, N's read", cc.n, cc.a)
	})
}

// Two reads of the pass records at once across an identity change of ENVOY_NOTIFICATIONS: read A,
// under identity I, passes both its identity checks and waits there, while read B, under the next
// identity J, applies J's newest pass record and starts the position again under J. A then applies
// nothing and answers an error, so the position never goes back to I, and a later read under J
// applies J's record no second time: the replica applies I's first record and J's record once each,
// and counts one start under cause start and one under cause identity.
func TestAReadThatWaitsAcrossAnotherReadsIdentityChangeAppliesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	passes, logs := &passesApplied{}, &logLines{}
	config := passes.config("a", logs)
	parked := parkFollower(t, &config.hooks)
	var mu sync.Mutex
	var holdUnder string
	held, release := make(chan struct{}), make(chan struct{})
	config.hooks.PassChecked = func(ctx context.Context, identity string) {
		mu.Lock()
		hold := holdUnder != "" && identity == holdUnder
		if hold {
			holdUnder = ""
		}
		mu.Unlock()
		if !hold {
			return
		}
		close(held)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	a := r.start("a", 0, config)
	parked()

	first := r.writer.NotificationsIdentity()
	applied := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, applied, applied)
	waiting := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	mu.Lock()
	holdUnder = first
	mu.Unlock()
	ctx := testwait.Context(t)
	readA := make(chan error, 1)
	go func() {
		_, _, err := catchup.NewestPassForTest(ctx, a.service)
		readA <- err
	}()
	testwait.Receive(t, "read A to wait after its identity checks under "+first, held)

	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-between-two-reads", PreviousStreamID: first, StreamID: "notifications-between-two-reads", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
	next := r.writer.NotificationsIdentity()
	newer := r.writer.PassRecord(chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, newer, newer)

	close(release)
	if err := testwait.Receive(t, "read A's answer", readA); err == nil {
		t.Errorf("read A of %d under %s answered no error after read B started the position again under %s, want an error", waiting, first, next)
	}
	requireNewestPass(t, a, newer, newer)
	if got, want := passes.log.all(), []appliedPass{{"a", first, applied}, {"a", next, newer}}; !slices.Equal(got, want) {
		t.Errorf("the replica applied the pass records %+v, want %+v: never %d of %s after %d of %s, and %d once", got, want, waiting, first, newer, next, newer)
	}
	startsCounted(t, a, logs, "start", 1)
	startsCounted(t, a, logs, "identity", 1)
}
