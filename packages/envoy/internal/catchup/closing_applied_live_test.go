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
	"sync/atomic"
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

// appliedPass is a copy a replica applied, as its PassApplied hook told it.
type appliedPass struct {
	replica, identity string
	seq               uint64
}

// passesApplied records each copy the replicas of a test apply, by replica.
type passesApplied struct{ log recorder[appliedPass] }

// config is the configuration of the replica named name that tells passes what it applies, with
// the replica's lines in logs.
func (p *passesApplied) config(name string, logs *logLines) replicaConfig {
	return replicaConfig{
		hooks:  catchup.Hooks{PassApplied: func(identity string, seq uint64) { p.log.add(appliedPass{name, identity, seq}) }},
		logger: slog.New(slog.NewJSONHandler(logs, nil)),
	}
}

// await waits until the replica named name has applied the copy at seq under the identity identity
// of ENVOY_CONTROL.
func (p *passesApplied) await(t *testing.T, name, identity string, seq uint64) {
	t.Helper()
	waitFor(t, fmt.Sprintf("replica %s to apply the copy %d of %s", name, seq, identity), &p.log, func(log []appliedPass) (struct{}, bool) {
		return struct{}{}, slices.Contains(log, appliedPass{name, identity, seq})
	})
}

// parkFollower sets h to hold the replica's follower of the copies at its next read until the
// replica stops, for a test whose check reads every request one of the replica's connections
// sends; the function it returns waits until the follower is held there, so no read of the
// follower's crosses a proxy after it returns. The replica's requests still read and apply the
// copies themselves.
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
		testwait.Receive(t, "the replica's follower of the copies to wait at its next read", at)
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
		ctx, err := native.ContextID(rigSession, native.NewContextAuthority(native.ProjectScopePublic, false, projects, "", 0))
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

// pass stores a pass of lines, each a project read at a visibility and revision, as fan-out stores
// it, its leading copy first, and returns the copy's sequence in ENVOY_CONTROL.
func (cc *closingCase) pass(lines ...listenerwire.CatchupPassProject) uint64 {
	cc.t.Helper()
	cc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
	return cc.r.writer.LastCopy()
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

// Case (a)'s lower revision, at what a replica hands to NATS. Once a copy names P at revision r as
// private, a later copy that names P public at a revision below r sends N nothing of P: N's merged
// read sends A's copy, ends before P's copy and answers unavailable, until a copy names P at r or
// later, after which it completes without P's copy; M, whose token lists P, gets every copy of P
// meanwhile. Three replicas run it in turn, one at a time: one running throughout; one whose
// process starts after the copy of r and before the lower one lands; and one paused, its
// connections cut, across both the copy of r and the lower one, which reopens its connections once
// the newest copy has moved past them, so it applies them in order (its follower walks the
// predecessor chain back to the copy it applied last).
func TestALowerRevisionPassRecordSendsNothingOfAClosedProject(t *testing.T) {
	cc := newClosingCase(t)
	logs := &logLines{}
	identity := cc.r.writer.ControlIdentity()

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
		if json.Unmarshal([]byte(line), &fields) == nil && fields["cause"] == cause && fields["msg"] == "catch-up starts its applied position in the leading copies again" {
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

// namesNotifications fails t unless replica p's applied copy is the copy at seq of ENVOY_CONTROL's
// identity control and names identity as ENVOY_NOTIFICATIONS's, which the stream no longer holds.
func (cc *closingCase) namesNotifications(t *testing.T, p *replica, control string, seq uint64, identity string) {
	t.Helper()
	requireApplied(t, p, control, seq)
	if named, now := catchup.AppliedForTest(p.service).Record.NotificationsStreamID, cc.r.writer.NotificationsIdentity(); named != identity || named == now {
		t.Fatalf("replica %s's applied copy names %s's identity %s, with the stream now under %s; want the earlier identity %s", p.name, bus.Stream, named, now, identity)
	}
}

// Case (h) at what a replica hands to NATS: a restore of ENVOY_NOTIFICATIONS from a snapshot taken
// before P closed, with its recovery record, in which the newest pass record names P public. The
// restore leaves ENVOY_CONTROL and its identity as they were, so the walk of the copies does not
// start again on it. Fan-out writes no repair copy after it, so until the first pass computed under
// the new identity is written, copy first, the newest copy names the old identity of
// ENVOY_NOTIFICATIONS and decides nothing: each project's visibility is unknown, so N's merged read
// withholds the copy of Q, public in that copy, and sends nothing of P.
//
// In the first run two replicas run across the restore. Before it, the newest copy names P private
// at r and Q public, so N's read sends A's and Q's copies. Across the restore each replica keeps
// its applied position under ENVOY_CONTROL's identity, counting and logging no start under cause
// identity. While the copy of the old identity is the newest, N's read sends A's copy alone. The
// replicas apply the copies after the restore in order: the first, computed under the new identity,
// names Q public and P public below r, and N's read sends A's and Q's copies and waits before P's
// copy, sending none of P; the next names P private at r again, and N's read completes with A's copy
// alone; then one turns Q private, and N's read completes with A's copy alone.
//
// In the second run a replica runs across the restore, counting no start under cause identity, and
// stops; replica C's process starts after the restore, from the newest copy, counted under cause
// start alone. That copy names P private at r and Q public under the old identity of
// ENVOY_NOTIFICATIONS and decides nothing, so C's read of N's view sends A's copy alone, nothing of
// P or Q; once a copy names P private at r, C sends N nothing of P.
func TestARestoreFromBeforeTheClosingDecidesNothing(t *testing.T) {
	t.Run("replicas running across the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		control := cc.r.writer.ControlIdentity()
		logsA, logsB := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		b := cc.r.start("b", 2, cc.passes.config("b", logsB))
		cc.pass(line(closingP, native.ProjectVisibilityPublic, 10), line(closingQ, native.ProjectVisibilityPublic, 10))
		archive := notificationsArchive(t, cc.r)
		for range 12 {
			cc.r.writer.Notification("notifications.team.closing.after.archive", []byte("stored after the archive"))
		}
		closed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPublic, 15))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, control, closed)
		}
		cc.completes("before the restore, N's read", cc.n, cc.a, cc.q)

		before := cc.r.writer.NotificationsIdentity()
		cc.restoreFromTheArchive(archive)
		for _, p := range []*replica{a, b} {
			cc.namesNotifications(t, p, control, closed, before)
		}
		cc.completes("with the copy of the old identity of ENVOY_NOTIFICATIONS the newest, N's read", cc.n, cc.a)

		lower := cc.pass(line(closingP, native.ProjectVisibilityPublic, 19), line(closingQ, native.ProjectVisibilityPublic, 15))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, control, lower)
		}
		cc.waits("with the first copy under the new identity naming Q public and P public below r, N's read", cc.n, cc.a, cc.q)

		again := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, control, again)
		}
		cc.completes("with P private at r again, N's read", cc.n, cc.a)

		qClosed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPrivate, 16))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, control, qClosed)
		}
		cc.completes("with Q private, N's read", cc.n, cc.a)
		startsCounted(t, a, logsA, "identity", 0)
		startsCounted(t, b, logsB, "identity", 0)
	})

	t.Run("a replica started after the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		control := cc.r.writer.ControlIdentity()
		logsA, logsC := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		cc.pass(line(closingP, native.ProjectVisibilityPublic, 10))
		archive := notificationsArchive(t, cc.r)
		closed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPublic, 15))
		cc.passes.await(t, "a", control, closed)

		before := cc.r.writer.NotificationsIdentity()
		cc.restoreFromTheArchive(archive)
		requireApplied(t, a, control, closed)
		startsCounted(t, a, logsA, "identity", 0)
		stopReplica(t, a)

		c := cc.r.start("c", 0, cc.passes.config("c", logsC))
		cc.passes.await(t, "c", control, closed)
		startsCounted(t, c, logsC, "start", 1)
		startsCounted(t, c, logsC, "identity", 0)
		cc.namesNotifications(t, c, control, closed, before)
		cc.completes("on C, with the copy of the old identity of ENVOY_NOTIFICATIONS the newest, N's read", cc.n, cc.a)

		cc.passes.await(t, "c", control, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))
		cc.completes("on C, with P private at r, N's read", cc.n, cc.a)
	})
}

// requireApplied fails t unless replica a's own read of ENVOY_CONTROL's pass subject leaves its
// applied copy at seq under identity.
func requireApplied(t *testing.T, a *replica, identity string, seq uint64) {
	t.Helper()
	if _, _, err := catchup.NewestPassForTest(testwait.Context(t), a.service); err != nil {
		t.Fatalf("replica %s's read of %s: %v", a.name, native.ControlPassSubject, err)
	}
	if got := catchup.AppliedForTest(a.service); got.Identity != identity || got.Seq != seq {
		t.Fatalf("replica %s's applied copy is %d of %s, want %d of %s", a.name, got.Seq, got.Identity, seq, identity)
	}
}

// controlArchive is a snapshot of ENVOY_CONTROL as it holds its messages now.
func controlArchive(t *testing.T, r *rig) testnats.StreamSnapshot {
	t.Helper()
	archive, err := testnats.SnapshotStream(testnats.Context(t), r.operator, native.ControlStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", native.ControlStream, err)
	}
	return archive
}

// restoredControl is the identity restoreControlFrom gives ENVOY_CONTROL.
const restoredControl = "control-restored"

// restoreControlFrom restores ENVOY_CONTROL in place from archive while the replicas run, so the
// stream reuses each sequence above the archive's last, then stores the restore's recovery record,
// which names that last sequence as restored_through and gives the stream the identity
// restoredControl, and answers that identity.
func (cc *closingCase) restoreControlFrom(archive testnats.StreamSnapshot) string {
	cc.t.Helper()
	previous := cc.r.writer.ControlIdentity()
	restoreStreamFrom(cc.t, cc.r, native.ControlStream, archive)
	cc.r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-control-restore", PreviousStreamID: previous,
		StreamID: restoredControl, RestoredThrough: cc.r.streamInfo(native.ControlStream).State.LastSeq,
	})
	return cc.r.writer.ControlIdentity()
}

// Case (h)'s run on ENVOY_CONTROL, for the walk of the copies: an in-place restore of ENVOY_CONTROL
// from a snapshot taken before P closed, with its recovery record, which gives the stream a new
// identity and reuses its pass subject's sequences above restored_through. A copy at or below
// restored_through decides no visibility: each project's visibility is unknown, so N's merged read
// withholds the copies of projects its token does not list.
//
// In the first run two replicas run across the restore. Before it, the old identity's newest copy
// names P private at r and Q public, so N's read sends A's and Q's copies. At the restore each
// replica starts its applied position again under the new identity, from the newest copy, the
// restored one, logged and counted under cause identity; that copy, at or below restored_through,
// decides nothing, so N's read sends A's copy alone, none of Q or P. The next copy names its
// predecessor in the restored stream and decodes, and each replica's walk reaches and applies it: it
// names P public below r, at a sequence below the replicas' old position, and N's read waits before
// P's copy, sending none of P. The next names P private at r again: N's read completes with A's copy
// alone. Then one, still below the old position, turns Q private: N's read completes with A's copy
// alone.
//
// In the second run a replica runs across the restore, counted under cause identity, and stops;
// replica C's process starts after the restore and before any copy above restored_through, counted
// under cause start: C's read of N's view sends A's copy alone, none of P, and once a copy names P
// private at r, C sends N nothing of P.
//
// In the third run the copy that the restore keeps at or below restored_through names P public and,
// as its ENVOY_CONTROL identity, the one the restore gives: replica C, whose process starts after
// the restore, applies it under that identity, and still N's read on C sends A's copy alone, none of
// P.
func TestTheCopyWalkStartsAgainUnderARestoredControlStream(t *testing.T) {
	t.Run("replicas running across the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		before := cc.r.writer.ControlIdentity()
		logsA, logsB := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		b := cc.r.start("b", 2, cc.passes.config("b", logsB))
		restored := cc.pass(line(closingP, native.ProjectVisibilityPublic, 10), line(closingQ, native.ProjectVisibilityPublic, 10))
		archive := controlArchive(t, cc.r)
		for range 3 {
			cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPublic, 15))
		}
		closed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPublic, 15))
		for _, name := range []string{"a", "b"} {
			cc.passes.await(t, name, before, closed)
		}
		cc.completes("before the restore, N's read", cc.n, cc.a, cc.q)

		after := cc.restoreControlFrom(archive)
		for _, p := range []*replica{a, b} {
			requireApplied(t, p, after, restored)
		}
		startsCounted(t, a, logsA, "identity", 1)
		startsCounted(t, b, logsB, "identity", 1)
		cc.completes("after the restore, before any copy above restored_through, N's read", cc.n, cc.a)

		lower := cc.pass(line(closingP, native.ProjectVisibilityPublic, 19))
		if lower >= closed {
			t.Fatalf("the first copy after the restore landed at %d, want below the replicas' old position %d", lower, closed)
		}
		for _, p := range []*replica{a, b} {
			requireApplied(t, p, after, lower)
		}
		cc.waits("with the first copy above restored_through naming P public below r, N's read", cc.n, cc.a)

		again := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
		for _, p := range []*replica{a, b} {
			requireApplied(t, p, after, again)
		}
		cc.completes("with P private at r again, N's read", cc.n, cc.a)

		qClosed := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(closingQ, native.ProjectVisibilityPrivate, 16))
		if qClosed >= closed {
			t.Fatalf("the copy turning Q private landed at %d, want below the replicas' old position %d", qClosed, closed)
		}
		for _, p := range []*replica{a, b} {
			requireApplied(t, p, after, qClosed)
		}
		cc.completes("with Q private under the new identity, N's read", cc.n, cc.a)
	})

	t.Run("a replica started after the restore", func(t *testing.T) {
		cc := newClosingCase(t)
		before := cc.r.writer.ControlIdentity()
		logsA, logsC := &logLines{}, &logLines{}
		a := cc.r.start("a", 0, cc.passes.config("a", logsA))
		restored := cc.pass(line(closingP, native.ProjectVisibilityPublic, 10))
		archive := controlArchive(t, cc.r)
		cc.passes.await(t, "a", before, cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20)))

		after := cc.restoreControlFrom(archive)
		requireApplied(t, a, after, restored)
		startsCounted(t, a, logsA, "identity", 1)
		stopReplica(t, a)

		c := cc.r.start("c", 0, cc.passes.config("c", logsC))
		requireApplied(t, c, after, restored)
		startsCounted(t, c, logsC, "start", 1)
		startsCounted(t, c, logsC, "identity", 0)
		cc.completes("on C, before any copy above restored_through, N's read", cc.n, cc.a)

		next := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
		requireApplied(t, c, after, next)
		cc.completes("on C, with P private at r, N's read", cc.n, cc.a)
	})

	t.Run("a restored copy that names the restored identity", func(t *testing.T) {
		cc := newClosingCase(t)
		named := cc.r.writer.PassCopy(listenerwire.CatchupPassRecord{ControlStreamID: restoredControl, Projects: []listenerwire.CatchupPassProject{
			line(closingP, native.ProjectVisibilityPublic, 10),
		}})
		archive := controlArchive(t, cc.r)
		cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
		after := cc.restoreControlFrom(archive)
		c := cc.r.start("c", 0, cc.passes.config("c", &logLines{}))
		requireApplied(t, c, after, named)
		cc.completes("on C, under a restored copy that names the restored identity, N's read", cc.n, cc.a)
	})
}

// Two reads of the copies at once across an identity change of ENVOY_CONTROL: read A, under
// identity I, passes both its identity checks and waits there, while read B, under the next
// identity J, applies J's newest copy and starts the position again under J. A then applies nothing
// and answers an error, so the position never goes back to I, and a later read under J applies J's
// copy no second time: the replica applies I's first copy and J's copy once each, and counts one
// start under cause start and one under cause identity.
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

	first := r.writer.ControlIdentity()
	applied := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, applied, applied)
	waiting := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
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

	r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-between-two-reads", PreviousStreamID: first, StreamID: "control-between-two-reads", RestoredThrough: r.streamInfo(native.ControlStream).State.LastSeq})
	next := r.writer.ControlIdentity()
	newer := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, newer, newer)

	close(release)
	if err := testwait.Receive(t, "read A's answer", readA); err == nil {
		t.Errorf("read A of %d under %s answered no error after read B started the position again under %s, want an error", waiting, first, next)
	}
	requireNewestPass(t, a, newer, newer)
	if got, want := passes.log.all(), []appliedPass{{"a", first, applied}, {"a", next, newer}}; !slices.Equal(got, want) {
		t.Errorf("the replica applied the copies %+v, want %+v: never %d of %s after %d of %s, and %d once", got, want, waiting, first, newer, next, newer)
	}
	startsCounted(t, a, logs, "start", 1)
	startsCounted(t, a, logs, "identity", 1)
}

// heldPassRead is a read of the copies that the PassReadAnswered hook holds after its closing
// identity read, at the first copy it answers with sequence at, until release closes.
type heldPassRead struct {
	mu      sync.Mutex
	at      uint64
	held    chan struct{}
	release chan struct{}
}

func newHeldPassRead() *heldPassRead {
	return &heldPassRead{held: make(chan struct{}), release: make(chan struct{})}
}

func (h *heldPassRead) answered(_ string, seq uint64, _ string, _ time.Time) {
	h.mu.Lock()
	hold := h.at != 0 && seq == h.at
	if hold {
		h.at = 0
	}
	h.mu.Unlock()
	if hold {
		close(h.held)
		<-h.release
	}
}

// holdAt holds the next read whose answers carry the copy at seq, and answers that read's error.
func (h *heldPassRead) holdAt(t *testing.T, a *replica, seq uint64) <-chan error {
	t.Helper()
	h.mu.Lock()
	h.at = seq
	h.mu.Unlock()
	read := make(chan error, 1)
	go func() {
		_, _, err := catchup.NewestPassForTest(testwait.Context(t), a.service)
		read <- err
	}()
	testwait.Receive(t, "the read of the copies to wait after its closing identity read", h.held)
	return read
}

// A read of the copies that found an older copy and closes after a read that found a newer one,
// under the same identity of ENVOY_CONTROL, lowers nothing: read F, held after its closing identity
// read with the applied copy A as the newest it found, closes after read R found C, which the
// replica holds since a get misses the copy B between them. The replica's newest read keeps C, so A,
// below it, decides nothing.
func TestAnOlderReadOfTheCopiesKeepsTheNewerCopyAnotherReadFound(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := newHeldPassRead()
	config := (&passesApplied{}).config("a", &logLines{})
	parked := parkFollower(t, &config.hooks)
	config.hooks.PassReadAnswered = held.answered
	a := r.start("a", 0, config)
	parked()
	identity := r.writer.ControlIdentity()
	applied := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, applied, applied)
	readF := held.holdAt(t, a, applied)

	between := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	newer := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read == (bus.StreamRead{Stream: native.ControlStream, Seq: between}) {
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	requireNewestPass(t, a, newer, newer)
	restore()
	close(held.release)
	if err := testwait.Receive(t, "read F's answer", readF); err != nil {
		t.Fatalf("read F of %d: %v", applied, err)
	}
	got := catchup.AppliedForTest(a.service)
	if id, tip := got.NewestRead(); got.Seq != applied || id != identity || tip != newer {
		t.Errorf("after read F closed, the replica applies %d and its newest read found %d of %s, want %d applied below the newest read's %d of %s", got.Seq, tip, id, applied, newer, identity)
	}
}

// A read of the copies under identity I that closes after a restore gave ENVOY_CONTROL identity J
// with no copy, and after a read under J found none, takes nothing back: read F, held after its
// closing identity read under I, closes after read R found no copy under J, so the replica's newest
// read stays J's, which found none, and I's copy decides nothing.
func TestAReadOfAnEarlierIdentityClosingAfterAnEmptyRestoreTakesNothingBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := newHeldPassRead()
	config := (&passesApplied{}).config("a", &logLines{})
	parked := parkFollower(t, &config.hooks)
	config.hooks.PassReadAnswered = held.answered
	a := r.start("a", 0, config)
	parked()
	archive := controlArchive(t, r)
	first := r.writer.ControlIdentity()
	applied := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, applied, applied)
	readF := held.holdAt(t, a, applied)

	restoreStreamFrom(t, r, native.ControlStream, archive)
	r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-empty-restore", PreviousStreamID: first, StreamID: "control-restored-empty", RestoredThrough: r.streamInfo(native.ControlStream).State.LastSeq})
	next := r.writer.ControlIdentity()
	requireNewestPass(t, a, 0, 0)
	close(held.release)
	testwait.Receive(t, "read F's answer", readF)
	if id, tip := catchup.AppliedForTest(a.service).NewestRead(); id != next || tip != 0 {
		t.Errorf("after read F of %s closed, the replica's newest read found %d of %s, want none of %s", first, tip, id, next)
	}
}

// heldCheck holds, through the PassChecked hook, one read of the copies after its closing identity
// read, whatever it found.
type heldCheck struct{ next atomic.Pointer[heldRead] }

type heldRead struct{ held, release chan struct{} }

func (h *heldCheck) checked(ctx context.Context, _ string) {
	read := h.next.Swap(nil)
	if read == nil {
		return
	}
	close(read.held)
	select {
	case <-read.release:
	case <-ctx.Done():
	}
}

// read begins a read of the copies on a and waits until it is held; the function it returns lets the
// read close, and fails t unless it found the copy at seq, 0 for none.
func (h *heldCheck) read(t *testing.T, a *replica, seq uint64) (closes func()) {
	t.Helper()
	read := &heldRead{held: make(chan struct{}), release: make(chan struct{})}
	h.next.Store(read)
	type answer struct {
		seq uint64
		err error
	}
	answers, ctx := make(chan answer, 1), testwait.Context(t)
	go func() {
		_, found, err := catchup.NewestPassForTest(ctx, a.service)
		answers <- answer{found, err}
	}()
	testwait.Receive(t, "the read of the copies to wait after its closing identity read", read.held)
	return func() {
		t.Helper()
		close(read.release)
		if got := testwait.Receive(t, "the held read's answer", answers); got.err != nil || got.seq != seq {
			t.Fatalf("the held read found the copy %d (%v), want %d", got.seq, got.err, seq)
		}
	}
}

// requireNewestRead fails t unless a's applied copy is the copy at applied and its newest read of the
// copies found the copy at tip, 0 for none.
func requireNewestRead(t *testing.T, a *replica, when string, applied, tip uint64) {
	t.Helper()
	got := catchup.AppliedForTest(a.service)
	if _, found := got.NewestRead(); got.Seq != applied || found != tip {
		t.Fatalf("%s, the replica applies the copy %d and its newest read found the copy %d, want %d applied and %d found", when, got.Seq, found, applied, tip)
	}
}

// A read of the copies that found none, since the last had aged out, is ordered with the others by
// its own number. Such a read that closes after a later read that found a new copy changes nothing,
// so the new copy decides. A later such read leaves the applied copy deciding nothing, also once an
// older read that found that copy closes after it, until a read after it finds a copy.
func TestAReadThatFoundNoCopyIsOrderedByItsNumber(t *testing.T) {
	r := newRig(t, rigConfig{})
	check := &heldCheck{}
	config := (&passesApplied{}).config("a", &logLines{})
	parked := parkFollower(t, &config.hooks)
	config.hooks.PassChecked = check.checked
	a := r.start("a", 0, config)
	parked()
	public := chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic)
	first := leadingCopy(r, public)
	requireNewestPass(t, a, first, first)

	ageOutControl(t, r, first)
	closes := check.read(t, a, 0)
	second := leadingCopy(r, public)
	requireNewestPass(t, a, second, second)
	closes()
	requireNewestRead(t, a, "after an older read that found no copy closed", second, second)

	closes = check.read(t, a, second)
	ageOutControl(t, r, second)
	requireNewestPass(t, a, 0, 0)
	requireNewestRead(t, a, "after a read that found no copy", second, 0)
	closes()
	requireNewestRead(t, a, "after an older read that found the aged-out copy closed", second, 0)

	third := leadingCopy(r, public)
	requireNewestPass(t, a, third, third)
	requireNewestRead(t, a, "after a later read that found a new copy", third, third)
}

// A read of the copies that found none takes back no newer copy that an earlier read found: the
// replica holds C, since a get misses the copy between it and the applied copy A, then a read is
// answered "no message" and the read after it, by a leader that is behind, A. The newest read keeps
// C, so A, below it, decides nothing.
func TestAReadThatFoundNoCopyKeepsTheNewerCopyAnEarlierReadFound(t *testing.T) {
	r := newRig(t, rigConfig{})
	config := (&passesApplied{}).config("a", &logLines{})
	parked := parkFollower(t, &config.hooks)
	a := r.start("a", 0, config)
	parked()
	applied := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
	requireNewestPass(t, a, applied, applied)
	between := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	newer := leadingCopy(r, chainPass(listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	behind, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, applied)
	if err != nil {
		t.Fatal(err)
	}
	var newest atomic.Pointer[func() (bus.SubjectMessage, error)]
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		switch read {
		case bus.StreamRead{Stream: native.ControlStream, Seq: between}:
			return bus.SubjectMessage{}, noMessage
		case bus.StreamRead{Stream: native.ControlStream, Subject: native.ControlPassSubject}:
			if answer := newest.Load(); answer != nil {
				return (*answer)()
			}
		}
		return leader()
	}))
	requireNewestPass(t, a, newer, newer)
	none := func() (bus.SubjectMessage, error) { return bus.SubjectMessage{}, noMessage }
	newest.Store(&none)
	requireNewestPass(t, a, 0, 0)
	requireNewestRead(t, a, "after a read answered no message", applied, 0)
	stale := func() (bus.SubjectMessage, error) { return behind, nil }
	newest.Store(&stale)
	requireNewestPass(t, a, applied, applied)
	requireNewestRead(t, a, "after a read answered by a leader that is behind", applied, newer)
}

// followerReads counts the reads that the replica's follower of the copies begins
// (catchup.Hooks.PassReading).
type followerReads struct{ log recorder[struct{}] }

func (f *followerReads) reading(context.Context) { f.log.add(struct{}{}) }

// awaitRead waits until the follower has made a whole read that began after awaitRead was called:
// until it begins the second read after that, which it begins only once the one before has ended.
func (f *followerReads) awaitRead(t *testing.T) {
	t.Helper()
	from := len(f.log.all())
	waitFor(t, "the replica's follower of the copies to make a whole read", &f.log, func(log []struct{}) (struct{}, bool) {
		return struct{}{}, len(log) >= from+2
	})
}

// A replica applies a pass's leading copy in ENVOY_CONTROL before ENVOY_NOTIFICATIONS holds the
// pass record: with pass k stored, copy and pass record, naming P public at a revision below r, the
// writer stores copy k+1 alone, naming P private at r, as fan-out stores it while its pass record
// waits. Once its follower has read the subject since, the replica has applied copy k+1 under
// ENVOY_CONTROL's identity, and its applied copy decides P private at r.
func TestAReplicaAppliesTheLeadingCopyBeforeItsPass(t *testing.T) {
	r := newRig(t, rigConfig{})
	passes, reads := &passesApplied{}, &followerReads{}
	config := passes.config("a", &logLines{})
	config.hooks.PassReading = reads.reading
	a := r.start("a", 0, config)
	identity := r.writer.ControlIdentity()

	pass := r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
	copied := r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
	if newest, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject); err != nil || newest.Sequence != pass {
		t.Fatalf("the newest pass record of %s is at %d (%v), want pass k at %d", bus.Stream, newest.Sequence, err, pass)
	}
	reads.awaitRead(t)

	if log := passes.log.all(); !slices.Contains(log, appliedPass{"a", identity, copied}) {
		t.Errorf("the replica applied %+v, want the copy %d of %s among them", log, copied, identity)
	}
	got := catchup.AppliedForTest(a.service)
	visibility, verdict := got.Visibility(closingP)
	at := slices.IndexFunc(got.Record.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == closingP })
	if got.Identity != identity || got.Seq != copied || visibility != native.ProjectVisibilityPrivate || verdict != catchup.PassDecided ||
		at < 0 || got.Record.Projects[at].VisibilityRevision == nil || *got.Record.Projects[at].VisibilityRevision != 20 {
		t.Errorf("the replica's applied copy is %d of %s, deciding %s %q (%s), want the copy %d of %s deciding it private at revision 20", got.Seq, got.Identity, closingP, visibility, verdict, copied, identity)
	}
}

// readOfStream is one stream message get of a replica's client, with the subject of the message its
// leader answered, empty for none.
type readOfStream struct {
	read  bus.StreamRead
	found string
}

// Every stream message get a replica makes, on each client it dials, over a run that applies three
// copies and serves a stored GitHub read of a project whose newest line succeeded, and a tail
// check, names no subject of ENVOY_NOTIFICATIONS's pass records and finds no message of it: the
// replica reads the pass state from ENVOY_CONTROL's leading copies alone.
func TestNoCatchupReadNamesTheNotificationsPassSubject(t *testing.T) {
	reads := &recorder[readOfStream]{}
	ic := newIndexCaseWith(t, catchup.Hooks{ClientDialed: func(client *bus.Client) {
		client.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			reads.add(readOfStream{read: read, found: msg.Subject})
			return msg, err
		})
	}}, false)
	index := ic.index(listing(t, "acme", "site_io", ic.set(catchuptest.CopyProject)))
	identity := ic.r.writer.ControlIdentity()
	var copies []appliedPass
	for range 3 {
		ic.r.writer.PassRecord(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, Projects: []listenerwire.CatchupPassProject{publicCopy}})
		copies = append(copies, appliedPass{"a", identity, ic.r.writer.LastCopy()})
		if _, _, err := catchup.NewestPassForTest(testwait.Context(t), ic.a.service); err != nil {
			t.Fatalf("the replica's read of the copies: %v", err)
		}
	}
	c := ic.reader(catchuptest.CopyProject)
	ic.served("the stored read under the third copy", ic.read(c))
	c.tail()

	if got := ic.passes.log.all(); !slices.Equal(got, copies) {
		t.Errorf("the replica applied %+v, want the three copies %+v", got, copies)
	}
	var named []readOfStream
	control := 0
	for _, read := range reads.all() {
		if read.read.Subject == native.AuthorityPassSubject || read.found == native.AuthorityPassSubject {
			named = append(named, read)
		}
		if read.read.Stream == native.ControlStream && read.read.Subject == native.ControlPassSubject {
			control++
		}
	}
	if len(named) > 0 {
		t.Errorf("the replica made %d reads naming or finding %s, the first %+v; want none", len(named), native.AuthorityPassSubject, named[0])
	}
	if control == 0 {
		t.Errorf("the replica made no read of %s in %s, want the walk's reads of the copies", native.ControlPassSubject, native.ControlStream)
	}
}

func TestEachRunningReplicaSendsAnOwnMailboxCopyAboveTheRestoredControlFloor(t *testing.T) {
	names := []string{"a", "b"}
	for target, name := range names {
		t.Run("replica "+name, func(t *testing.T) {
			cc := newClosingCase(t)
			mail := func(project string) uint64 {
				return cc.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cc.n.ctx, OriginSubject: contracts.AgentSubject(project, rigSession), Data: []byte(project + " body")})
			}
			w, p := mail(waitW), mail(closingP)
			before := cc.r.writer.ControlIdentity()
			logs := []*logLines{{}, {}}
			answering := []*recorder[string]{{}, {}}
			framed := []*recorder[uint64]{{}, {}}
			var replicas []*replica
			for i, running := range names {
				config := cc.passes.config(running, logs[i])
				config.hooks.Answering = func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
					answering[i].add(request.ContextID)
				}
				config.hooks.Framed = func(_ context.Context, _ listenerwire.CatchupQueuedRequest, seq uint64) { framed[i].add(seq) }
				replicas = append(replicas, cc.r.start(running, 0, config))
			}
			restored := cc.pass(line(closingP, native.ProjectVisibilityPublic, 10))
			archive := controlArchive(t, cc.r)
			for range 3 {
				cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
			}
			old := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20))
			for _, running := range names {
				cc.passes.await(t, running, before, old)
			}

			after := cc.restoreControlFrom(archive)
			for _, running := range replicas {
				requireApplied(t, running, after, restored)
			}

			cc.r.writer.Notification(alphaTopic, []byte("newest before the first pass after the restore"))
			next := cc.pass(line(closingP, native.ProjectVisibilityPrivate, 20), line(waitW, native.ProjectVisibilityPublic, 21))
			if next >= old {
				t.Fatalf("the first copy after the restore landed at %d, want below the replicas' old position %d", next, old)
			}
			for _, running := range replicas {
				requireApplied(t, running, after, next)
			}
			(&visibilityWaitCase{t: t, r: cc.r, replicas: replicas}).only(target)

			requestID := newRequestID()
			cc.n.send(own(requestID, 0))
			answer, at := cc.n.answerOf(requestID)
			frames := cc.n.framesOf(requestID, at)
			var sent []uint64
			for _, d := range frames {
				sent = append(sent, d.frame.Sequence)
			}
			other := 1 - target
			if !slices.Equal(answering[target].all(), []string{cc.n.ctx}) || !slices.Equal(framed[target].all(), sent) || len(answering[other].all()) != 0 || len(framed[other].all()) != 0 {
				t.Fatalf("N's read of the frames %v was answered by replica %s for %v with the frames %v, and by replica %s for %v with the frames %v; want replica %s alone",
					sent, name, answering[target].all(), framed[target].all(), names[other], answering[other].all(), framed[other].all(), name)
			}
			if answer.Result == nil {
				type wait struct{ Msg, Ctx, Project, Cause, Read string }
				var waits []wait
				for text := range strings.Lines(logs[target].String()) {
					var logged wait
					if json.Unmarshal([]byte(text), &logged) == nil && logged.Msg == "catch-up waits before an undecided copy" {
						waits = append(waits, logged)
					}
				}
				applied := catchup.AppliedForTest(replicas[target].service)
				stream, tip := applied.NewestRead()
				age := cc.r.streamInfo(bus.Stream).State.LastTime.Sub(applied.Record.CoveredAt)
				t.Fatalf("replica %s refused N's own-mailbox read of W's copy %d: answer %s, %d frames, waits %+v, applied copy %d of %s, newest read %d of %s, old position %d, covered %s before the newest notification",
					name, w, encoded(answer), len(frames), waits, applied.Seq, applied.Identity, tip, stream, old, age)
			}
			if !slices.Equal(sent, []uint64{w, p}) || frames[0].frame.Item.Type != native.ItemTypeCopy {
				t.Fatalf("replica %s sent %d frames %+v, want W's copy %d, then P's copy %d withheld", name, len(frames), frames, w, p)
			}
			requireWithheld(t, frames[1:], p)
		})
	}
}
