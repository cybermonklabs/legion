package main

// repository_gap_mark_test.go holds the rows of a session's repository gap mark
// (session.SessionEntry.RepositoryGap), which every listener's relay carries on the session's next
// frame and clears once it has sent it (sessionRelays.owedRepositoryGap, repositoryGapSent), and
// which a registration keeps: a mark an earlier build's edge listener wrote stays the session's
// until a frame carries it. The relays' marks are every listener's, so no row needs a hold.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The gap mark a later relay notes outlives another relay's clear of an earlier mark: while the
// session moves, its old relay (A) noted a mark, the new relay (B) adopted the mark the entry
// carries (owedRepositoryGap) and published a frame carrying it, and before B clears that mark A
// notes a later one. A's later mark is an id of its own (noteRepositoryGap), so B's clear, which
// removes only the mark its frame carried (session.SessionRegistry.ClearRepositoryGap), leaves it
// on the entry for the next frame to send. Control: with noteRepositoryGap writing the mark it
// noted before again, B's clear removes the later mark and the row fails.
func TestAClearAfterAHandoverLeavesTheMarkOfALaterWithheldEvent(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigHolding(t, false)
	const sessionID = "ses_edge_gap_handed_over"
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
	ctx := t.Context()
	relayA := rig.relays
	relayB := &sessionRelays{sessions: rig.deps.sessions, logger: rig.harness.config.logger}
	first, err := relayA.noteRepositoryGap(ctx, sessionID)
	if err != nil {
		t.Fatalf("relay A's first mark: %v", err)
	}
	carried := relayB.owedRepositoryGap(sessionID)
	if carried != first {
		t.Fatalf("UNKNOWN: relay B owes the mark %q, not relay A's %q on the entry, so its frame carries no adopted mark", carried, first)
	}
	later, err := relayA.noteRepositoryGap(ctx, sessionID)
	if err != nil {
		t.Fatalf("relay A's later mark: %v", err)
	}
	relayB.repositoryGapSent(ctx, sessionID, carried)
	if stored := storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap; stored == "" || stored != later {
		t.Fatalf("after relay B cleared the mark its frame carried (%q) the entry carries %q, not relay A's later mark (%q): the later gap, which no frame has carried, is lost",
			carried, stored, later)
	}
	if owed := relayA.owedRepositoryGap(sessionID); owed != later {
		t.Fatalf("relay A owes %q after relay B's clear, want its later mark, %q", owed, later)
	}
}

// A relay's write of the gap mark, and its clear of one, end at their deadline
// (repositoryGapWriteTimeout) while the session bucket does not answer them, whatever the relay
// run's own context allows, so a bucket that stops answering holds the session's frames no longer
// than that: the mark's write is then the error, and the clear's is logged. The mark and the clear
// each read the entry from the stream's leader (session.SessionRegistry.SetRepositoryGap and
// ClearRepositoryGap), then write it back. The test stalls these steps three ways:
//   - The entry's conditional write stalls (stalledSessionEntryKV), with the leader's read answering.
//   - A double stalls the leader read for this session until its context ends (stalledGapLeaderReadKV).
//   - A frozen server stalls the real leader read, with the bucket's own reads and writes answering.
//
// Both writes must arm a deadline on the relay's clock. The first two subtests advance that clock
// to end the writes. The frozen-server subtest leaves the clock alone and cancels the relay run.
// Controls: using the run context directly arms no deadline. A read that loses the write context
// stays live past the fake deadline in the double, or returns its own timeout instead of the run's
// cancellation on the frozen connection.
func TestARelaysGapMarkWritesEndWhileTheSessionBucketDoesNotAnswer(t *testing.T) {
	t.Parallel()
	// A read with no caller deadline can wait this long on its own. The relay must give
	// up sooner, even when the run it is writing for has no deadline.
	if repositoryGapWriteTimeout >= bus.RequestTimeout {
		t.Fatalf("repositoryGapWriteTimeout is %s, not under bus.RequestTimeout (%s): the relay's gap writes are bounded no tighter than a read with no deadline of its own", repositoryGapWriteTimeout, bus.RequestTimeout)
	}
	for _, stall := range []struct {
		name string
		// apply stalls the named step for sessionID and reports the leader read's context if stalled.
		apply func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context
	}{
		{"the entry's write", func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context {
			released := make(chan struct{})
			t.Cleanup(func() { close(released) })
			swapSessionBucket(t, rig.deps.consumers, rig.deps.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
				return stalledSessionEntryKV{stalledSessionGetKV{KeyValue: kv, key: sessionID, released: released}}
			})
			return nil
		}},
		{"the stream leader's read", func(t *testing.T, rig *edgeRig, sessionID string) <-chan context.Context {
			started := make(chan context.Context, 1)
			swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
				stalled := stalledGapLeaderReadKV{KeyValue: old.Legacy(), leader: old, key: sessionID, started: started}
				return bus.NewKeyValue(stalled, old.WatchHandle(), old.Streams())
			})
			return started
		}},
	} {
		t.Run(stall.name, func(t *testing.T) {
			fake := clocktest.New(time.Unix(0, 0))
			rig := newEdgeRigHolding(t, false, func(relay *sessionRelays) { relay.clock = fake })
			const sessionID = "ses_edge_gap_unanswered"
			requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
			// The clear reads the bucket only for an entry this listener's copy holds marked.
			if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, "an-earlier-mark"); err != nil {
				t.Fatalf("mark %s's entry: %v", sessionID, err)
			}
			readStarted := stall.apply(t, rig, sessionID)
			ends := func(what string, write func()) {
				t.Helper()
				due := fake.Now().Add(repositoryGapWriteTimeout)
				done := make(chan struct{})
				go func() {
					defer close(done)
					write()
				}()
				fake.AwaitArmedAt(t, what+"'s deadline", due)
				var readCtx context.Context
				if readStarted != nil {
					// Each write makes one stalled read and returns on its error.
					readCtx = testwait.Receive(t, what+"'s leader read to start", readStarted)
				}
				select {
				case <-done:
					t.Fatalf("%s returned before its deadline", what)
				default:
				}
				fake.Set(due.Add(time.Nanosecond))
				// Set ends deadline contexts inline. The read must see the relay's deadline,
				// regardless of when the goroutine that makes it runs again.
				if readCtx != nil && readCtx.Err() == nil {
					t.Fatalf("%s: the stream leader's read context was still live after the relay's deadline (%s)", what, repositoryGapWriteTimeout)
				}
				testwait.Receive(t, what+" to return after its deadline", done)
			}
			var markErr error
			ends("the relay's mark", func() { _, markErr = rig.relays.noteRepositoryGap(t.Context(), sessionID) })
			if !errors.Is(markErr, context.DeadlineExceeded) {
				t.Errorf("the relay's mark while %s does not answer ended with %v, want its deadline", stall.name, markErr)
			}
			ends("the relay's clear of the mark a frame carried", func() { rig.relays.repositoryGapSent(t.Context(), sessionID, "an-earlier-mark") })
		})
	}
	t.Run("the stream leader's read on a frozen connection", func(t *testing.T) {
		fake := clocktest.New(time.Unix(0, 0))
		rig := newEdgeRigHolding(t, false, func(relay *sessionRelays) { relay.clock = fake })
		const sessionID, earlierMark = "ses_edge_gap_frozen_leader", "an-earlier-mark"
		requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
		// The clear reads the bucket only for an entry this listener's copy holds marked.
		if err := rig.deps.sessions.SetRepositoryGap(t.Context(), sessionID, earlierMark); err != nil {
			t.Fatalf("mark %s's entry: %v", sessionID, err)
		}

		server, uri := testnats.Start(t)
		frozen, err := jetstream.New(testnats.Connect(t, uri))
		if err != nil {
			t.Fatalf("a jetstream context on the server that stops answering: %v", err)
		}
		t.Cleanup(server.Freeze(t))
		swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(old.Legacy(), old.WatchHandle(), frozen)
		})

		// The fake clock's timeout context reports no deadline, so NewestFromLeader adds
		// RequestTimeout beneath it. Canceling the run still reaches GetLastMsg through both
		// contexts. A detached read instead returns its own deadline error.
		cancelWrite := func(what string, write func(context.Context)) {
			t.Helper()
			runCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			due := fake.Now().Add(repositoryGapWriteTimeout)
			done := make(chan struct{})
			go func() {
				defer close(done)
				write(runCtx)
			}()
			fake.AwaitArmedAt(t, what+"'s deadline", due)
			cancel()
			testwait.Receive(t, what+" to return after the relay run is canceled", done)
		}

		var markErr error
		cancelWrite("the relay's mark", func(ctx context.Context) { _, markErr = rig.relays.noteRepositoryGap(ctx, sessionID) })
		if !errors.Is(markErr, context.Canceled) {
			t.Errorf("the relay's mark ended with %v, want context.Canceled", markErr)
		}

		cancelWrite("the relay's clear", func(ctx context.Context) { rig.relays.repositoryGapSent(ctx, sessionID, earlierMark) })
		const clearWarning = "edge listener could not clear the session's repository gap on its entry;"
		lines := edgeSessionLogLines(rig.harness.logs.String(), "WARN", clearWarning, sessionID)
		if len(lines) != 1 {
			t.Fatalf("the relay logged %d clear warnings for %s, want 1", len(lines), sessionID)
		}
		// The logger records the wrapped error as a string.
		loggedErr, _ := lines[0]["error"].(string)
		if !strings.HasSuffix(loggedErr, ": "+context.Canceled.Error()) {
			t.Errorf("the relay's clear logged error %q, want context.Canceled", loggedErr)
		}
	})
}

// stalledSessionEntryKV is stalledSessionGetKV whose conditional write of key does not answer
// either until released is closed, as a bucket that stopped answering the entry's reads and
// writes; every other call is the bucket's own.
type stalledSessionEntryKV struct {
	stalledSessionGetKV
}

func (kv stalledSessionEntryKV) Update(key string, value []byte, last uint64) (uint64, error) {
	if key != kv.key {
		return kv.stalledSessionGetKV.Update(key, value, last)
	}
	<-kv.released
	return 0, errors.New("the session bucket's write of the entry never answered")
}

// stalledGapLeaderReadKV reports the context of a leader read for key. The read waits for
// that context to end, without the fallback request timeout the real handle uses.
type stalledGapLeaderReadKV struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	key     string
	started chan<- context.Context
}

func (kv stalledGapLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	kv.started <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

// A gap mark another relay of the session writes on the entry while this listener's relay run is
// live rides the first frame this run sends once this listener's copy of the entry shows the
// mark: the run reads the mark it owes from that copy before each frame (owedRepositoryGap), not
// only when it starts, and clears the mark once that frame is published. Here the mark is written
// through this listener's own registry, so its copy shows it at once and the next frame carries
// it. Control: with the run reading the entry's mark only when it starts, the next frame carries
// no gap mark and the entry keeps the mark for a later run, and the row fails.
func TestAMarkAnotherRelayWritesDuringARunReachesTheRunsNextFrame(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigHolding(t, false)
	const sessionID = "ses_edge_gap_live_run"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.>")), http.StatusOK, "the registration")
	first, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	requireFrames(t, standIn.receive(t, 1), first)
	other := &sessionRelays{sessions: rig.deps.sessions, logger: rig.harness.config.logger}
	mark, err := other.noteRepositoryGap(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("the other relay's mark: %v", err)
	}
	next, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(relayHeaderGap), frames[0].msg.Header.Get(relayHeaderGapReason); gap != "true" || reason != relayGapRepositoryWithheld {
		t.Fatalf("the live run's frame after the other relay's mark %q carries %s %q and %s %q, want true and %s; the entry holds %q for a later run",
			mark, relayHeaderGap, gap, relayHeaderGapReason, reason, relayGapRepositoryWithheld, storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap)
	}
	testwait.Eventually(t, "the mark the frame carried to be cleared from the session's entry", func() bool {
		return storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap == ""
	})
}

// A relay run carries a mark once: a mark its frame carried is not taken again from this
// listener's copy of the entry while the copy trails the clear, which would send the session the
// same gap notice twice. Here another listener's relay sent the mark and cleared it on the bucket
// while this listener's copy, whose watch is stopped, still holds it, so this run's own clear finds
// nothing to clear and the copy keeps the mark. The run's first frame after the mark carries it, a
// notice the copy cannot yet tell is the other relay's, and its next frame carries none. Control:
// with the run taking any mark the copy shows before each frame, the next frame carries the same
// mark again, and the row fails.
func TestARelayRunCarriesAMarkOnceWhileItsCopyTrailsTheClear(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigHolding(t, false)
	const sessionID, mark = "ses_edge_gap_carried_once", "the-other-listeners-mark"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.PRIV.>")), http.StatusOK, "the registration")
	first, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created")
	requireFrames(t, standIn.receive(t, 1), first)

	other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	if err := other.SetRepositoryGap(t.Context(), sessionID, mark); err != nil {
		t.Fatalf("the other listener's mark: %v", err)
	}
	testwait.Eventually(t, "this listener's copy of the entry to show the other listener's mark", func() bool {
		entry, _ := rig.deps.sessions.Lookup(sessionID)
		return entry.RepositoryGap == mark
	})
	rig.deps.sessions.StopWatch()
	if err := other.ClearRepositoryGap(t.Context(), sessionID, mark); err != nil {
		t.Fatalf("the other listener's clear: %v", err)
	}
	if stored := storedEdgeSessionEntry(t, rig, sessionID).RepositoryGap; stored != "" {
		t.Fatalf("UNKNOWN: the bucket's entry carries %q after the other listener's clear, want none", stored)
	}

	carried, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, carried)
	if gap := frames[0].msg.Header.Get(relayHeaderGap); gap != "true" {
		t.Fatalf("UNKNOWN: the frame after the other listener's mark carries %s %q, not the mark this listener's copy shows, so the row tests nothing", relayHeaderGap, gap)
	}
	if entry, _ := rig.deps.sessions.Lookup(sessionID); entry.RepositoryGap != mark {
		t.Fatalf("UNKNOWN: this listener's copy of the entry carries %q after the run's clear, not the mark %q it trails the clear of", entry.RepositoryGap, mark)
	}
	next, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-3.comment.created")
	frames = standIn.receive(t, 1)
	requireFrames(t, frames, next)
	if gap, reason := frames[0].msg.Header.Get(relayHeaderGap), frames[0].msg.Header.Get(relayHeaderGapReason); gap != "" || reason != "" {
		t.Fatalf("the run's frame after the one that carried mark %q carries %s %q and %s %q: the same gap notice is sent twice while this listener's copy trails the clear",
			mark, relayHeaderGap, gap, relayHeaderGapReason, reason)
	}
}

// A registration keeps the gap mark another listener set on the session's entry after this
// listener last read it: the other listener marked the entry (session.SessionRegistry.SetRepositoryGap)
// while this listener's copy of the session bucket still held the entry without the mark, and this
// listener's next registration of the session, built over that copy, leaves the mark on the
// stored entry for the next listener's frame to carry. Here this listener's copy is held behind
// the bucket by stopping its watch, so the registration is made over an entry the bucket no longer
// holds. Control: with the entry written unconditionally, the mark is lost and the row fails.
func TestARegistrationKeepsAGapMarkAnotherListenerSetSinceItsRead(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigHolding(t, false)
	const sessionID = "ses_edge_gap_raced"
	token := rig.personToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration")

	rig.deps.sessions.StopWatch()
	other, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	if err := other.SetRepositoryGap(t.Context(), sessionID, "the-other-listeners-mark"); err != nil {
		t.Fatalf("mark %s's entry from the other listener: %v", sessionID, err)
	}
	marked, markedRevision := storedEdgeSessionRecord(t, rig, sessionID)
	if marked.RepositoryGap == "" {
		t.Fatalf("UNKNOWN: the other listener's mark of %s is not on the stored entry", sessionID)
	}
	if cached, err := rig.deps.sessions.Get(sessionID); err != nil || cached.RepositoryGap != "" {
		t.Fatalf("UNKNOWN: this listener's copy of %s's entry reads %+v (%v), not the entry without the mark, so the registration below is not made over a stale read", sessionID, cached, err)
	}
	// The registry stamps a registration on the harness's session clock at the millisecond, and
	// that clock stands still until moved: one millisecond on, the second registration is stamped
	// strictly after the first, as a heartbeat seconds later is.
	rig.harness.sessionClock.Advance(time.Millisecond)

	requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration after the other listener's mark")
	stored, revision := storedEdgeSessionRecord(t, rig, sessionID)
	if revision <= markedRevision {
		t.Fatalf("UNKNOWN: %s's stored entry %+v was not written by the second registration (revision %d, other listener's mark revision %d)", sessionID, stored, revision, markedRevision)
	}
	if stored.RepositoryGap != "the-other-listeners-mark" {
		t.Fatalf("after this listener's registration %s's stored entry is %+v: the gap mark the other listener set since this listener's read is lost", sessionID, stored)
	}
}
