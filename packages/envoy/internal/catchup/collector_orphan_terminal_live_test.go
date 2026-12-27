//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func init() {
	scaledCases["TestAnOrphanKeyWithOnlyAFenceHeaderGoesAtTheTerminalBoundWhileItsHeadMarkerStands"] = hourCase(210*time.Minute, 288*time.Minute)
	scaledCases["TestAnOrphanKeyGoesAtTheTerminalBoundBeforeItsUnchangedHeadMarkerExpires"] = hourCase(210*time.Minute, 288*time.Minute)
}

func TestAnOrphanKeyWithOnlyAFenceHeaderGoesAtTheTerminalBoundWhileItsHeadMarkerStands(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { orphanTerminalCase(t, scale, false) })
}

func TestAnOrphanKeyGoesAtTheTerminalBoundBeforeItsUnchangedHeadMarkerExpires(t *testing.T) {
	runScaledCase(t, func(t *testing.T, scale time.Duration) { orphanTerminalCase(t, scale, true) })
}

type orphanTerminalPass struct {
	scheduled, launched, began, ended time.Time
	requests                          atomic.Int64
	waits                             int64
	err                               error
	cleanup                           bool
	done                              chan struct{}
}

type orphanTerminalSkip struct {
	scheduled, observed, activeScheduled, activeLaunched time.Time
}

type orphanTerminalSchedule struct {
	passes  []*orphanTerminalPass
	skipped []orphanTerminalSkip
	late    []string
	done    chan struct{}
	cancel  context.CancelFunc
}

func startOrphanTerminalCollection(ctx context.Context, s *scaledCollection, a *replica, written time.Time) *orphanTerminalSchedule {
	ctx, cancel := context.WithCancel(ctx)
	run := &orphanTerminalSchedule{cancel: cancel, done: make(chan struct{})}
	collector := s.collector(a)
	go func() {
		defer close(run.done)
		next := written.Add(4 * s.c.hour)
		timer := time.NewTimer(time.Until(next))
		defer timer.Stop()
		var active *orphanTerminalPass
		var finished <-chan struct{}
		complete := func() {
			s.record(active.ended.Sub(active.began), active.requests.Load())
			active, finished = nil, nil
		}
		for {
			select {
			case <-ctx.Done():
				if active != nil {
					select {
					case <-active.done:
					default:
						active.cleanup = true
						<-active.done
					}
					complete()
				}
				return
			case <-finished:
				complete()
			case <-timer.C:
				scheduled, observed := next, time.Now()
				next = next.Add(s.c.hour)
				timer.Reset(time.Until(next))
				if late := observed.Sub(scheduled); late >= scheduleSlip {
					run.late = append(run.late, fmt.Sprintf("scheduled pass at %s observed %s late", scheduled.Format(time.RFC3339Nano), late))
				}
				if active != nil {
					select {
					case <-active.done:
						complete()
					default:
					}
				}
				if active != nil {
					run.skipped = append(run.skipped, orphanTerminalSkip{scheduled, observed, active.scheduled, active.launched})
					continue
				}
				pass := &orphanTerminalPass{scheduled: scheduled, launched: time.Now(), done: make(chan struct{})}
				run.passes = append(run.passes, pass)
				active, finished = pass, pass.done
				go func() {
					defer close(pass.done)
					before := collectorWaits(s.t, a)
					pass.began = time.Now()
					pass.err = collector.Pass(context.WithValue(ctx, scaledPassRequests{}, &pass.requests))
					pass.ended = time.Now()
					pass.waits = collectorWaits(s.t, a) - before
				}()
			}
		}
	}()
	return run
}

func (run *orphanTerminalSchedule) stop(t *testing.T) {
	t.Helper()
	run.cancel()
	testwait.Receive(t, "the terminal observer's collection scheduler and its unfinished pass", run.done)
}

func (run *orphanTerminalSchedule) report(t *testing.T, s *scaledCollection) {
	t.Helper()
	limit := passLimit(s.c.hour, s.c.shortest)
	for _, pass := range run.passes {
		took := pass.ended.Sub(pass.began)
		t.Logf("orphan terminal pass scheduled=%s launched=%s start=%s end=%s duration=%s requests=%d waits=%d error=%v cleanup=%t pass_limit=%s", pass.scheduled.Format(time.RFC3339Nano), pass.launched.Format(time.RFC3339Nano), pass.began.Format(time.RFC3339Nano), pass.ended.Format(time.RFC3339Nano), took, pass.requests.Load(), pass.waits, pass.err, pass.cleanup, limit)
		if pass.err != nil && !(pass.cleanup && errors.Is(pass.err, context.Canceled)) {
			t.Errorf("collection pass scheduled at %s returned %v", pass.scheduled.Format(time.RFC3339Nano), pass.err)
		}
		if took > limit {
			t.Errorf("collection pass scheduled at %s took %s, past the unchanged pass limit %s", pass.scheduled.Format(time.RFC3339Nano), took, limit)
		}
		if pass.waits > 2 {
			t.Errorf("collection pass scheduled at %s counted %d landing waits, want at most two", pass.scheduled.Format(time.RFC3339Nano), pass.waits)
		}
		if late := pass.began.Sub(pass.scheduled); late >= scheduleSlip {
			t.Errorf("collection pass scheduled at %s actually started %s late, want less than %s", pass.scheduled.Format(time.RFC3339Nano), late, scheduleSlip)
		}
	}
	for _, skip := range run.skipped {
		t.Logf("orphan terminal skipped_start scheduled=%s observed=%s active_scheduled=%s active_launched=%s", skip.scheduled.Format(time.RFC3339Nano), skip.observed.Format(time.RFC3339Nano), skip.activeScheduled.Format(time.RFC3339Nano), skip.activeLaunched.Format(time.RFC3339Nano))
	}
	for _, late := range run.late {
		t.Error(late)
	}
}

type orphanTerminalRead struct {
	began, ended time.Time
	msg          bus.SubjectMessage
	found        bool
	err          error
}

func readOrphanTerminal(ctx context.Context, client *bus.Client, subject string) orphanTerminalRead {
	read := orphanTerminalRead{began: time.Now()}
	read.msg, read.err = client.LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
	read.ended = time.Now()
	read.found = read.err == nil
	if errors.Is(read.err, bus.ErrNoMessage) {
		read.err = nil
	}
	return read
}

func (read orphanTerminalRead) log(t *testing.T, what, subject string) {
	t.Helper()
	t.Logf("orphan terminal read %s requested_subject=%s start=%s end=%s duration=%s found=%t error=%v subject=%s revision=%d stored=%s headers=%v bytes=%x", what, subject, read.began.Format(time.RFC3339Nano), read.ended.Format(time.RFC3339Nano), read.ended.Sub(read.began), read.found, read.err, read.msg.Subject, read.msg.Sequence, read.msg.Time.Format(time.RFC3339Nano), read.msg.Header, read.msg.Data)
}

func orphanTerminalSameMarker(read orphanTerminalRead, marker bus.SubjectMessage) bool {
	return read.err == nil && read.found && read.msg.Subject == marker.Subject && read.msg.Sequence == marker.Sequence && read.msg.Time.Equal(marker.Time) && bytes.Equal(read.msg.Data, marker.Data) && reflect.DeepEqual(read.msg.Header, marker.Header)
}

func orphanTerminalSameText(read orphanTerminalRead, written bus.SubjectMessage) bool {
	if read.err != nil || !read.found {
		return false
	}
	if _, marker := read.msg.Header["KV-Operation"]; marker {
		return false
	}
	topic, err := listenerwire.DecodeCatchupTopicText(read.msg.Data)
	return err == nil && topic == alphaTopic && read.msg.Subject == written.Subject && read.msg.Sequence == written.Sequence && read.msg.Time.Equal(written.Time) && bytes.Equal(read.msg.Data, written.Data) && reflect.DeepEqual(read.msg.Header, written.Header)
}

func orphanTerminalTextGone(read orphanTerminalRead, subject, ttl string) bool {
	if read.err != nil {
		return false
	}
	if !read.found {
		return true
	}
	return read.msg.Subject == subject && reflect.DeepEqual(read.msg.Header["KV-Operation"], []string{"DEL"}) && reflect.DeepEqual(read.msg.Header["Nats-TTL"], []string{ttl}) && len(read.msg.Data) == 0
}

func waitOrphanTerminal(ctx context.Context, target time.Time) error {
	timer := time.NewTimer(time.Until(target))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func observeOrphanMarkerExpiry(t *testing.T, ctx context.Context, client *bus.Client, s *scaledCollection, marker, written bus.SubjectMessage, expires time.Time, retained bool) bool {
	t.Helper()
	var failures []string
	lastSeen := time.Time{}
	var absent orphanTerminalRead
	for {
		read := readOrphanTerminal(ctx, client, marker.Subject)
		read.log(t, "marker expiry", marker.Subject)
		if read.err != nil {
			failures = append(failures, fmt.Sprintf("read the original marker's expiry: %v", read.err))
			break
		}
		if !read.found {
			absent = read
			if read.ended.Before(expires) || !read.ended.Before(expires.Add(scheduleSlip)) {
				failures = append(failures, fmt.Sprintf("the original marker disappeared at %s, want its unchanged expiry %s within %s", read.ended.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), scheduleSlip))
			}
			if lastSeen.IsZero() || expires.Sub(lastSeen) >= scheduleSlip {
				failures = append(failures, "the last unchanged marker read was not within the lateness bound of its original expiry")
			}
			break
		}
		if !orphanTerminalSameMarker(read, marker) {
			failures = append(failures, "the original head marker was replaced or changed before its expiry")
			break
		}
		lastSeen = read.began
		if !read.ended.Before(expires.Add(scheduleSlip)) {
			failures = append(failures, "the original head marker did not expire within the observation lateness bound")
			break
		}
		if err := waitOrphanTerminal(ctx, read.ended.Add(min(s.c.requestTimeout, time.Until(expires.Add(scheduleSlip))))); err != nil {
			failures = append(failures, fmt.Sprintf("wait for the original marker's expiry: %v", err))
			break
		}
	}
	deleted := false
	var text orphanTerminalRead
	if absent.err == nil && !absent.ended.IsZero() {
		for {
			text = readOrphanTerminal(ctx, client, written.Subject)
			text.log(t, "text after marker expiry", written.Subject)
			if !text.ended.Before(expires.Add(2 * s.c.hour)) {
				failures = append(failures, "text deletion was not observed within two scheduled pass hours after marker expiry")
				break
			}
			if orphanTerminalTextGone(text, written.Subject, s.markerTTL()) {
				deleted = true
				if retained && (!text.found || text.msg.Time.Before(expires) || text.msg.Time.Before(lastSeen)) {
					failures = append(failures, "the retained original text has no deletion marker dated after the original head marker's expiry")
				}
				break
			}
			if text.err != nil || !orphanTerminalSameText(text, written) {
				failures = append(failures, fmt.Sprintf("the text read after marker expiry neither retains the exact original put nor proves deletion: %v", text.err))
				break
			}
			if err := waitOrphanTerminal(ctx, text.ended.Add(s.c.requestTimeout)); err != nil {
				failures = append(failures, fmt.Sprintf("wait for text deletion after marker expiry: %v", err))
				break
			}
		}
	}
	t.Logf("orphan terminal expiry original_revision=%d original_stored=%s original_ttl=%s expiry=%s last_same_marker_read=%s first_absent_read=%s later_text_gone=%t later_text_revision=%d later_text_stored=%s retained_at_terminal=%t expiry_observation_valid=%t", marker.Sequence, marker.Time.Format(time.RFC3339Nano), headerValueOf(marker.Header, "Nats-TTL"), expires.Format(time.RFC3339Nano), lastSeen.Format(time.RFC3339Nano), absent.ended.Format(time.RFC3339Nano), deleted, text.msg.Sequence, text.msg.Time.Format(time.RFC3339Nano), retained, deleted && len(failures) == 0)
	for _, failure := range failures {
		t.Error(failure)
	}
	return deleted && len(failures) == 0
}

func orphanTerminalCase(t *testing.T, scale time.Duration, observeExpiry bool) {
	r, s := newScaledCollectionRig(t, scale)
	a := s.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	r.writer.Landed(c.sid, c.ctx, collectedCreation(t, r, c.ctx))
	p := s.attempt(a, c.ctx)
	if err := p.Collect(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	landedHead(t, r, c)
	head, _ := native.ContextHeadKeySubject(c.sid, c.ctx)
	hold := a.pinned.Withhold(head, "KV-Operation: DEL\r\n")
	defer hold.Release()
	held := s.holds(a, bus.TimedStore, head)
	ctx, cancel := context.WithCancel(held.step(testnats.Context(t)))
	done := make(chan error, 1)
	go func() { done <- p.DeleteHeads(ctx) }()
	awaitHeld(t, "the head delete after its live-key reads", hold, done)
	cancel()
	if err := testwait.Receive(t, "the head-delete attempt whose send is held", done); err == nil {
		t.Fatal("the held head delete was acknowledged before it reached the server")
	}
	collectionPart(c, listenerwire.CatchupVerbRegister, native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: []byte(alphaTopic)}}})
	key := collectionTopic(t, c.ctx, alphaTopic)
	written := collectionPresent(t, r, key)
	if headerValueOf(written.Header, contextHeadHeader) != "" || headerValueOf(written.Header, "Nats-Expected-Last-Subject-Sequence-Subject") != head {
		t.Fatalf("the part request's text carries the wrong head headers: %v", written.Header)
	}
	if topic, err := listenerwire.DecodeCatchupTopicText(written.Data); err != nil || topic != alphaTopic {
		t.Fatalf("the original topic put decodes as %q (%v), want %q", topic, err, alphaTopic)
	}
	s.at(written.Time, 3)
	hold.Release()
	testwait.Until(t, "the head delete sent before both writes to land", func() (bool, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h.Marker, h.Marker
	})
	marker := s.headMarked(c.ctx)
	ttl, err := time.ParseDuration(headerValueOf(marker.Header, "Nats-TTL"))
	if err != nil || ttl != s.c.of(288*time.Minute) || len(marker.Data) != 0 {
		t.Fatalf("the original head marker has bytes %x and TTL %q (%v), want the unchanged empty marker of %s", marker.Data, headerValueOf(marker.Header, "Nats-TTL"), err, s.c.of(288*time.Minute))
	}
	expires := marker.Time.Add(ttl)
	bound := written.Time.Add(s.c.of(288*time.Minute + 2*time.Hour))
	target := bound.Add(time.Millisecond)
	t.Logf("orphan terminal originals session=%s context=%s text_subject=%s text_revision=%d text_stored=%s text_headers=%v text_bytes=%x marker_subject=%s marker_revision=%d marker_stored=%s marker_ttl=%s marker_expiry=%s delete_age=%s bound=%s target=%s observation_lateness_limit=%s request_timeout=%s pass_limit=%s landing_wait=%s T_a=%s S=%s", c.sid, c.ctx, written.Subject, written.Sequence, written.Time.Format(time.RFC3339Nano), written.Header, written.Data, marker.Subject, marker.Sequence, marker.Time.Format(time.RFC3339Nano), ttl, expires.Format(time.RFC3339Nano), s.c.of(288*time.Minute), bound.Format(time.RFC3339Nano), target.Format(time.RFC3339Nano), scheduleSlip, s.c.requestTimeout, passLimit(s.c.hour, s.c.shortest), s.c.landingWait, s.c.attemptLimit, s.c.skew)
	observerCtx := testnats.Context(t)
	client := bus.ClientOn(r.operator, bus.WithRequestTimeout(s.c.requestTimeout, s.requestEnded))
	run := startOrphanTerminalCollection(observerCtx, s, a, written.Time)
	defer run.stop(t)
	waitErr := waitOrphanTerminal(observerCtx, target)
	before := readOrphanTerminal(observerCtx, client, marker.Subject)
	text := readOrphanTerminal(observerCtx, client, written.Subject)
	after := readOrphanTerminal(observerCtx, client, marker.Subject)
	before.log(t, "marker before terminal text", marker.Subject)
	text.log(t, "terminal text", written.Subject)
	after.log(t, "marker after terminal text", marker.Subject)
	window := waitErr == nil && !before.began.Before(target) && after.ended.Sub(target) < scheduleSlip && after.ended.Before(expires)
	sameMarker := orphanTerminalSameMarker(before, marker) && orphanTerminalSameMarker(after, marker)
	retained := orphanTerminalSameText(text, written)
	gone := orphanTerminalTextGone(text, written.Subject, s.markerTTL())
	s.mu.Lock()
	timedOut := len(s.timedOut)
	s.mu.Unlock()
	terminalRetention := window && sameMarker && retained && timedOut == 0
	t.Logf("orphan terminal outcome window=%t same_original_marker_before_and_after=%t exact_original_text_retained=%t text_gone=%t unplanted_timeouts=%d terminal_retention_observed=%t wait_error=%v lateness=%s text_age=%s", window, sameMarker, retained, gone, timedOut, terminalRetention, waitErr, after.ended.Sub(target), text.began.Sub(written.Time))
	expiryValid := true
	if observeExpiry {
		expiryValid = observeOrphanMarkerExpiry(t, observerCtx, client, s, marker, written, expires, terminalRetention)
	}
	run.stop(t)
	slip := s.judge.offSchedule()
	s.mu.Lock()
	timedOut = len(s.timedOut)
	s.mu.Unlock()
	qualifying := terminalRetention && expiryValid && timedOut == 0
	t.Logf("orphan terminal trace qualifying_retention_trace=%t expiry_required=%t expiry_observation_valid=%t unplanted_timeouts=%d schedule=%s", qualifying, observeExpiry, expiryValid, timedOut, s.judge.verdict())
	run.report(t, s)
	if !window {
		t.Errorf("terminal observation missed its window: wait %v, start %s, end %s, target %s, lateness limit %s, original marker expiry %s", waitErr, before.began.Format(time.RFC3339Nano), after.ended.Format(time.RFC3339Nano), target.Format(time.RFC3339Nano), scheduleSlip, expires.Format(time.RFC3339Nano))
	}
	if !sameMarker {
		t.Error("terminal text read was not bracketed by the same original head marker")
	}
	if before.err != nil || text.err != nil || after.err != nil {
		t.Errorf("terminal storage reads failed: marker before %v, text %v, marker after %v", before.err, text.err, after.err)
	}
	if !gone {
		t.Errorf("text remains beyond its write plus the delete age and two case hours: exact_original=%t same_original_marker=%t qualifying_retention_trace=%t", retained, sameMarker, qualifying)
	}
	if slip != "" {
		t.Errorf("terminal case timing: %s", slip)
	}
	s.mu.Lock()
	if len(s.timedOut) > 0 {
		t.Errorf("terminal case has unrelated request timeouts: %v", s.timedOut)
	}
	s.mu.Unlock()
}
