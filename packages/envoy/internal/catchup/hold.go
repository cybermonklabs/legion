package catchup

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	randv2 "math/rand/v2"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	contextHoldTTL                     = 30 * time.Second
	contextHoldRenewEvery              = 10 * time.Second
	contextHoldAttemptLimit            = 120 * time.Second
	contextHoldReadAgain               = 150 * time.Second
	contextHoldContextLimit            = 270 * time.Second
	ContextHoldSecondsSeries           = "envoy_catchup_context_hold_seconds"
	ContextHoldsSeries                 = "envoy_catchup_context_holds_total"
	ContextHoldOverdueSeries           = "envoy_catchup_context_hold_overdue_total"
	kindHoldRenewal          writeKind = "hold-renewal"
	kindHoldDelete           writeKind = "hold-delete"
)

type collectionRecordError struct{ error }

func (e *collectionRecordError) Unwrap() error { return e.error }

var errHeldHeadUnproved = errors.New("the held attempt's new head has not landed by reads")
var errHoldReplaced = errors.New("another pass holds the context")

func nonce64() string {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		panic(fmt.Sprintf("draw a context-record nonce: %v", err))
	}
	return hex.EncodeToString(nonce[:])
}

func (s *Service) contextHold(ctx context.Context, conn *bus.Client, sid, cid string) (listenerwire.CatchupContextHold, uint64, bool, error) {
	subject, err := native.ContextHoldKeySubject(sid, cid)
	if err != nil {
		return listenerwire.CatchupContextHold{}, 0, false, err
	}
	msg, read, err := s.readKey(ctx, conn, contextRecordsStream, subject, ReadMissKey)
	if err != nil {
		return listenerwire.CatchupContextHold{}, 0, false, err
	}
	if read != keyFound {
		return listenerwire.CatchupContextHold{}, msg.Sequence, false, nil
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](msg.Data)
	return value, msg.Sequence, err == nil, err
}

func (s *Service) refuseContextHold(ctx context.Context, conn *bus.Client, sid, cid string) error {
	_, _, held, err := s.contextHold(ctx, conn, sid, cid)
	if err != nil {
		return err
	}
	if held {
		return &unavailableError{reason: "context_held", retry: cmp.Or(s.hooks.holdRenewal, contextHoldRenewEvery)}
	}
	return nil
}

func (s *Service) checkContextHold(ctx context.Context, sid, cid string) error {
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	return s.refuseContextHold(ctx, conn, sid, cid)
}

func contextMaintenanceSubject(subject, ckey string) bool {
	return subject == keyPrefix()+ckey+".hold" || subject == keyPrefix()+ckey+".budget"
}

func (p *collectionPass) heldCollection(ctx context.Context, a *collection, conn *bus.Client) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(p.c.s.hooks.contextLimit, contextHoldContextLimit))
	defer cancel()
	s := p.c.s
	previous, revision, held, err := s.contextHold(ctx, conn, a.sid, a.cid)
	if err != nil {
		return err
	}
	if !held {
		acquired, err := p.takeContextHold(ctx, conn, a, revision)
		if err == nil && acquired != nil {
			return p.runHeldCollection(ctx, conn, a, acquired)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		previous, _, _, err = s.contextHold(ctx, conn, a.sid, a.cid)
		if err != nil {
			return err
		}
	}
	if s.hooks.contextSetAside != nil {
		s.hooks.contextSetAside(ctx, a.sid, a.cid)
	}
	again := time.NewTimer(cmp.Or(s.hooks.readAgain, contextHoldReadAgain))
	defer again.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-again.C:
	}
	conn, err = p.attempt()
	if err != nil {
		return err
	}
	current, revision, held, err := s.contextHold(ctx, conn, a.sid, a.cid)
	if err != nil {
		return err
	}
	if held {
		if previous.Attempt != "" && previous == current {
			s.contextHoldOverdue.Inc()
		}
		return errHoldReplaced
	}
	acquired, err := p.takeContextHold(ctx, conn, a, revision)
	if err != nil {
		return err
	}
	return p.runHeldCollection(ctx, conn, a, acquired)
}

type heldContextKey struct{}

type heldContext struct {
	subject  string
	body     []byte
	revision uint64
	began    time.Time
	writes   sync.Mutex
	lost     bool
}

func heldWrite(ctx context.Context) (func(), error) {
	held, ok := ctx.Value(heldContextKey{}).(*heldContext)
	if !ok {
		return func() {}, nil
	}
	held.writes.Lock()
	if err := ctx.Err(); err != nil {
		held.writes.Unlock()
		return nil, context.Cause(ctx)
	}
	return held.writes.Unlock, nil
}

func (s *Service) renewContextHold(ctx context.Context, conn *bus.Client, held *heldContext, end context.CancelCauseFunc) (err error) {
	// Protected writes cannot resume until a renewal lands or its refusal ends the attempt.
	held.writes.Lock()
	defer func() {
		if err != nil {
			end(err)
		}
		held.writes.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		s.hooks.bucketWrites(attempt, held.subject)
		err := s.hooks.conditional(attempt, kindHoldRenewal, held.subject, held.revision)
		if err == nil {
			var revision uint64
			revision, err = conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: held.subject, Data: held.body, Header: map[string][]string{messageTTLHeader: {cmp.Or(s.hooks.holdTTL, contextHoldTTL).String()}}}, "", held.revision)
			if err == nil {
				held.revision = revision
			}
		}
		cancel()
		if errors.Is(err, bus.ErrWrongLastSequence) {
			held.lost = true
		}
		if !errors.Is(err, bus.ErrBucketFull) && !errors.Is(err, bus.ErrUnacknowledged) {
			return err
		}
		wait := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			wait.Stop()
			return context.Cause(ctx)
		case <-wait.C:
		}
	}
}

func (p *collectionPass) takeContextHold(ctx context.Context, conn *bus.Client, a *collection, revision uint64) (*heldContext, error) {
	s := p.c.s
	subject, err := native.ContextHoldKeySubject(a.sid, a.cid)
	if err != nil {
		return nil, err
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextHold{Replica: s.holdReplica, Attempt: nonce64()})
	if err != nil {
		return nil, err
	}
	put := func(ctx context.Context, expected uint64) (uint64, error) {
		s.hooks.bucketWrites(ctx, subject)
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, kindHoldFirst, subject, expected); err != nil {
			return 0, err
		}
		return conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: subject, Data: body, Header: map[string][]string{messageTTLHeader: {cmp.Or(s.hooks.holdTTL, contextHoldTTL).String()}}}, "", expected)
	}
	began := time.Now()
	if revision == 0 {
		revision, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindHoldFirst, put)
	} else {
		revision, err = put(ctx, revision)
	}
	if err != nil {
		return nil, err
	}
	return &heldContext{subject: subject, body: body, revision: revision, began: began}, nil
}

func (p *collectionPass) runHeldCollection(parent context.Context, conn *bus.Client, a *collection, held *heldContext) error {
	s := p.c.s
	ctx, cancel := context.WithTimeoutCause(parent, cmp.Or(s.hooks.attemptLimit, contextHoldAttemptLimit), context.DeadlineExceeded)
	ctx, end := context.WithCancelCause(ctx)
	ctx = context.WithValue(ctx, heldContextKey{}, held)
	defer cancel()
	defer end(nil)
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		ticker := time.NewTicker(cmp.Or(s.hooks.holdRenewal, contextHoldRenewEvery))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if err := s.renewContextHold(ctx, conn, held, end); err != nil {
				return
			}
		}
	}()
	var err error
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		err = p.collectOn(ctx, conn, a)
		var refused *collectionRecordError
		if err == nil || !(errors.As(err, &refused) || errors.Is(err, errHeldHeadUnproved) || errors.Is(err, bus.ErrBucketFull)) {
			break
		}
		wait := time.NewTimer(time.Duration(randv2.IntN(50000001)))
		select {
		case <-ctx.Done():
			wait.Stop()
		case <-wait.C:
		}
	}
	cause, down := context.Cause(ctx), !conn.Connected()
	end(nil)
	<-renewed
	outcome := s.heldOutcome(conn, held, err, cause, down)
	deleteCtx, stop := context.WithTimeout(context.WithoutCancel(parent), s.hooks.recordAttemptWait())
	defer stop()
	if deadline, ok := parent.Deadline(); ok {
		var cancel context.CancelFunc
		deleteCtx, cancel = context.WithDeadline(deleteCtx, deadline)
		defer cancel()
	}
	s.hooks.bucketWrites(deleteCtx, held.subject)
	if err := s.hooks.conditional(deleteCtx, kindHoldDelete, held.subject, held.revision); err == nil {
		_, _ = conn.PublishIfLastSubjectSequence(deleteCtx, contextRecordsStream, bus.SubjectWrite{Subject: held.subject, Header: map[string][]string{kvOperationHeader: {kvDeleted}, messageTTLHeader: {cmp.Or(s.hooks.holdTTL, contextHoldTTL).String()}}}, "", held.revision)
	}
	s.contextHolds.Inc([2]string{"outcome", outcome})
	s.contextHoldSeconds.Observe(time.Since(held.began).Seconds())
	if cause != nil && err != nil {
		return cause
	}
	return err
}

// heldOutcome is the outcome of a held attempt on conn whose work stopped with err: cause is the
// attempt's cause then, nil where the attempt had not ended, and down whether conn was down then.
// A planned end of the pinned connection is the replica's own replacement of it, so it counts as a
// stop does, whichever way it ended the attempt.
func (s *Service) heldOutcome(conn *bus.Client, held *heldContext, err, cause error, down bool) string {
	outcome := "failed"
	switch {
	case held.lost:
		return "hold_lost"
	case err == nil:
		return "landed"
	case cause == nil:
		if down || errors.Is(err, bus.ErrConnectionEnded) {
			outcome = "connection_ended"
		}
	case errors.Is(cause, bus.ErrConnectionEnded):
		outcome = "connection_ended"
	// T_a, the parent's deadline and the replica's stop end the attempt with the context package's
	// own errors themselves; a renewal error that wraps one is a failed renewal.
	case cause == context.DeadlineExceeded:
		outcome = "timed_out"
	case cause == context.Canceled:
		outcome = "cancelled"
	}
	if outcome != "connection_ended" {
		return outcome
	}
	s.mu.Lock()
	planned := s.pinnedPlanned == conn
	s.mu.Unlock()
	if planned {
		return "cancelled"
	}
	return outcome
}
