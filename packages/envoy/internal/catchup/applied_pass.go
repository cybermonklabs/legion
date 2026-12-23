package catchup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// PassStartsSeries counts each start of a replica's applied position in the pass records, by
	// cause: start, at the first pass record the replica applies, and identity, at the first it
	// reads under another identity of ENVOY_NOTIFICATIONS.
	PassStartsSeries  = "envoy_catchup_pass_starts_total"
	passCauseStart    = "start"
	passCauseIdentity = "identity"
	// passFollowEvery is how often the follower reads the pass records with no publication heard,
	// so a publication its wait misses, as across a reconnect, waits no longer.
	passFollowEvery = time.Second
)

// errPassIdentityChanged is a read of the pass records across which ENVOY_NOTIFICATIONS' identity
// changed, or across which another read moved the replica's position to another identity
// (applyPasses): the read may hold records of either identity, so it applies nothing, and the
// request that made it answers unavailable.
var errPassIdentityChanged = errors.New("the identity of " + bus.Stream + " changed across a read of its pass records")

// errVisibilityWait is wrapped by the error of a read whose decision of a copy needs a project's
// visibility while the replica's applied pass record decides nothing of it (passStale): the read
// ends before the copy and answers unavailable, rather than withhold mail that may be public.
var errVisibilityWait = errors.New("the applied pass record decides nothing of the project's visibility")

// passState is a replica's applied position in the pass records of ENVOY_NOTIFICATIONS: the
// identity they were read under, the sequence and the record it applied last, the floor, the
// restored_through of the restore that gave that identity, and for each project the highest
// visibility revision it applied. The zero value has applied none. apply changes no state it is
// given, so a view of a state stays as it was read.
type passState struct {
	identity string
	seq      uint64
	record   listenerwire.CatchupPassRecord
	floor    uint64
	highest  map[string]uint64
}

// applyResult is what an apply of a pass record did (passState.apply).
type applyResult int

const (
	// applyInOrder applied a record whose predecessor is the position.
	applyInOrder applyResult = iota
	// applyHeld applied nothing: the record's predecessor is not the position, so a record between
	// them is not applied yet.
	applyHeld
	// applyRestart started the position at the record: the first record a replica applies, or the
	// first it reads under another identity.
	applyRestart
	// applyBehind applied nothing: the record is at or below the position.
	applyBehind
)

func (r applyResult) String() string {
	return [...]string{"in order", "held", "restart", "behind"}[r]
}

// passVerdict is what a replica's applied pass record decides of a project (passView.visibility).
type passVerdict int

const (
	// passDecided: the record's line names the project's visibility, or the record names no line
	// for the project, which counts as not public.
	passDecided passVerdict = iota
	// passUnknown: no record is applied, or the project's line names no visibility or no revision
	// of it, so R1's rule and the own mailbox's rule decide.
	passUnknown
	// passStale: the record decides nothing of the project, since its line names a revision below
	// one the replica applied, or the record is at or below the floor; a read whose decision needs
	// the project's visibility waits.
	passStale
)

func (v passVerdict) String() string {
	return [...]string{"decided", "unknown", "stale"}[v]
}

// apply is p after the pass record rec, the message at seq of the pass subject read under identity,
// with floor the restored_through of the restore that gave ENVOY_NOTIFICATIONS that identity. A
// record of an identity p does not hold starts the position again at it, as at a replica's start,
// whatever its sequence, since a restore reuses sequences, and keeps every highest revision, so a
// lagging line only waits. Under p's identity, a record at or below the position is behind it, and
// one whose predecessor is the position is applied; any other is held. A record applied above the
// floor raises each project's highest revision to its line's; one at or below the floor raises none.
func (p passState) apply(identity string, seq uint64, rec listenerwire.CatchupPassRecord, floor uint64) (passState, applyResult) {
	result := applyInOrder
	switch {
	case identity != p.identity:
		result = applyRestart
	case seq <= p.seq:
		return p, applyBehind
	case rec.PredecessorSeq != p.seq:
		return p, applyHeld
	}
	next := passState{identity: identity, seq: seq, record: rec, floor: floor, highest: p.highest}
	if seq <= floor {
		return next, result
	}
	raised := false
	for _, line := range rec.Projects {
		if line.Visibility == native.ProjectVisibilityUnknown || line.VisibilityRevision == nil || *line.VisibilityRevision <= next.highest[line.Project] {
			continue
		}
		if !raised {
			next.highest, raised = maps.Clone(p.highest), true
			if next.highest == nil {
				next.highest = map[string]uint64{}
			}
		}
		next.highest[line.Project] = *line.VisibilityRevision
	}
	return next, result
}

// passView is a replica's applied pass record as a decision reads it (Service.applied): the
// identity of ENVOY_NOTIFICATIONS it was read under, its sequence, 0 for none, the record, and the
// floor, the restored_through of the restore that gave that identity.
type passView struct {
	Identity string
	Seq      uint64
	Record   listenerwire.CatchupPassRecord
	Floor    uint64
	highest  map[string]uint64
}

func (p passState) view() passView {
	return passView{Identity: p.identity, Seq: p.seq, Record: p.record, Floor: p.floor, highest: p.highest}
}

// visibility is what v decides of project's visibility: the visibility its line names, decided;
// none, decided, for a project it names no line for; none, unknown, with no record, or for a line
// that names no visibility or no revision of it; and none, stale, for a line below the project's
// highest revision, or for any project when the record is at or below the floor.
func (v passView) visibility(project string) (native.ProjectVisibility, passVerdict) {
	switch {
	case v.Seq == 0:
		return native.ProjectVisibilityUnknown, passUnknown
	case v.Seq <= v.Floor:
		return native.ProjectVisibilityUnknown, passStale
	}
	line, ok := passLine(v.Record, project)
	switch {
	case !ok:
		return native.ProjectVisibilityUnknown, passDecided
	case line.Visibility == native.ProjectVisibilityUnknown || line.VisibilityRevision == nil:
		return native.ProjectVisibilityUnknown, passUnknown
	case *line.VisibilityRevision < v.highest[project]:
		return native.ProjectVisibilityUnknown, passStale
	}
	return line.Visibility, passDecided
}

// appliedPasses holds a replica's applied position, which its follower (followPasses) and its
// requests' own reads (learnPass) move.
type appliedPasses struct {
	mu    sync.Mutex
	state passState
}

// applied is the replica's applied pass record now.
func (s *Service) applied() passView {
	s.passes.mu.Lock()
	defer s.passes.mu.Unlock()
	return s.passes.state.view()
}

// passStream is what a read of the pass records reads of ENVOY_NOTIFICATIONS before and after it,
// at its leader: its identity, its first sequence, below which a message has aged out, and the
// floor, the restored_through of the restore that gave it that identity, 0 for none.
type passStream struct {
	identity string
	first    uint64
	floor    uint64
}

func (s *Service) readPassStream(ctx context.Context, conn *bus.Client) (passStream, error) {
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return passStream{}, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	if !native.ValidStreamID(status.ID) {
		return passStream{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", bus.Stream, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		return passStream{}, fmt.Errorf("read the recovery records of %s: %w", bus.Stream, err)
	}
	read := passStream{identity: status.ID, first: status.FirstSequence}
	if restore, ok := chain.Restore(); ok {
		read.floor = restore.RestoredThrough
	}
	return read, nil
}

// learnPass reads the newest pass record at the leader of ENVOY_NOTIFICATIONS on conn, as it
// resolves to a pass record (readChained), between two reads of the stream's identity, and applies
// it (applyPasses) with every record between it and the replica's position as the read found it
// (passChain); a read across which the identity changed, or that applyPasses drops, applies nothing
// and answers errPassIdentityChanged. It answers the newest pass record it read, whose Seq is 0
// where the subject holds none or its newest message resolves to none.
func (s *Service) learnPass(ctx context.Context, conn *bus.Client) (chainLink[listenerwire.CatchupPassRecord], error) {
	before, err := s.readPassStream(ctx, conn)
	if err != nil {
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	}
	var newest chainLink[listenerwire.CatchupPassRecord]
	msg, err := conn.LastBySubject(ctx, bus.Stream, native.AuthorityPassSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return chainLink[listenerwire.CatchupPassRecord]{}, fmt.Errorf("read the newest pass record: %w", err)
	default:
		if newest, err = readChained[listenerwire.CatchupPassRecord](ctx, s, conn, native.AuthorityPassSubject, msg); err != nil {
			return chainLink[listenerwire.CatchupPassRecord]{}, err
		}
	}
	s.passes.mu.Lock()
	position := s.passes.state
	s.passes.mu.Unlock()
	chain, err := s.passChain(ctx, conn, before, position, newest)
	if err != nil {
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	}
	after, err := s.readPassStream(ctx, conn)
	if err != nil {
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	}
	if after.identity != before.identity {
		return chainLink[listenerwire.CatchupPassRecord]{}, errPassIdentityChanged
	}
	s.hooks.passReadChecked(ctx, before.identity)
	if err := s.applyPasses(before, position.identity, chain); err != nil {
		return chainLink[listenerwire.CatchupPassRecord]{}, err
	}
	return newest, nil
}

// passChain is the pass records from newest back to position, the replica's position as the read
// found it, newest first, read at the leader on conn under the identity of read: newest alone where
// position holds another identity or a sequence at or above it, else each record its predecessor
// names, by message get, until one whose predecessor is the position. A validation record or a race
// write between two pass records is no pass, so the record it leads to (readChained) stands as its
// successor's predecessor. A predecessor below the stream's first sequence has aged out, and every
// record between it and the position with it, so its successor follows the position. A predecessor
// that a get does not find while the stream may still hold it, or one below the position, ends the
// walk, and the apply holds the record that names it until a later read finds it or proves it aged
// out.
func (s *Service) passChain(ctx context.Context, conn *bus.Client, read passStream, position passState, newest chainLink[listenerwire.CatchupPassRecord]) ([]chainLink[listenerwire.CatchupPassRecord], error) {
	if newest.Seq == 0 {
		return nil, nil
	}
	chain := []chainLink[listenerwire.CatchupPassRecord]{newest}
	if position.identity != read.identity || newest.Seq <= position.seq {
		return chain, nil
	}
	for {
		last := &chain[len(chain)-1]
		predecessor := last.Record.PredecessorSeq
		if predecessor <= position.seq {
			return chain, nil
		}
		msg, err := conn.MessageAt(ctx, bus.Stream, predecessor)
		if errors.Is(err, bus.ErrNoMessage) {
			if predecessor < read.first {
				last.Record.PredecessorSeq = position.seq
			}
			return chain, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the pass record %d: %w", predecessor, err)
		}
		if msg.Subject != native.AuthorityPassSubject {
			return nil, fmt.Errorf("the pass record %d names as its predecessor the message %d on %s", last.Seq, predecessor, msg.Subject)
		}
		earlier, err := readChained[listenerwire.CatchupPassRecord](ctx, s, conn, native.AuthorityPassSubject, msg)
		if err != nil {
			return nil, err
		}
		last.Record.PredecessorSeq = earlier.Seq
		if earlier.Seq <= position.seq {
			return chain, nil
		}
		chain = append(chain, earlier)
	}
}

// applyPasses applies chain, newest first as passChain reads it, oldest first to the replica's
// position, under the identity and floor of read, and stops at the first record it holds. A read
// that would start the position again under its identity while the position no longer holds from,
// the identity it held when the read found it, applies nothing and answers errPassIdentityChanged:
// another read moved the position to another identity meanwhile, and this read, which began before
// that move, would take it back. Each start of the position is logged and counted by its cause, each
// line of a lower revision than its project's highest is logged, and each record applied is told to
// the passApplied hook.
func (s *Service) applyPasses(read passStream, from string, chain []chainLink[listenerwire.CatchupPassRecord]) error {
	type step struct {
		cause string
		state passState
	}
	var steps []step
	s.passes.mu.Lock()
	state := s.passes.state
	for i := len(chain) - 1; i >= 0; i-- {
		next, result := state.apply(read.identity, chain[i].Seq, chain[i].Record, read.floor)
		if result == applyHeld {
			break
		}
		if result == applyBehind {
			continue
		}
		cause := ""
		if result == applyRestart {
			if state.identity != from {
				s.passes.mu.Unlock()
				return errPassIdentityChanged
			}
			cause = passCauseIdentity
			if state.identity == "" {
				cause = passCauseStart
			}
		}
		steps = append(steps, step{cause: cause, state: next})
		state = next
	}
	s.passes.state = state
	s.passes.mu.Unlock()
	for _, applied := range steps {
		view := applied.state.view()
		if applied.cause != "" {
			s.passStarts.Inc([2]string{"cause", applied.cause})
			s.logger.Warn("catch-up starts its applied position in the pass records again", "cause", applied.cause, "stream_id", view.Identity, "seq", view.Seq, "restored_through", view.Floor)
		}
		if view.Seq > view.Floor {
			for _, line := range view.Record.Projects {
				if _, verdict := view.visibility(line.Project); verdict == passStale {
					s.logger.Warn("catch-up applied a pass record whose line names a visibility revision below the project's highest, which decides nothing",
						"project", line.Project, "visibility_revision", *line.VisibilityRevision, "highest", view.highest[line.Project], "seq", view.Seq)
				}
			}
		}
		s.hooks.passAppliedTo(view.Identity, view.Seq)
	}
	return nil
}

// followPasses applies the pass records of ENVOY_NOTIFICATIONS as they come (learnPass), on the
// replica's reconnecting storage client, since it writes no context record and sends no message
// content: at its start, at each publication on the pass subject that its wait hears, and every
// passFollowEvery, until ctx ends. A read that fails is logged and made again, and a newest record
// that the position holds is logged once.
func (s *Service) followPasses(ctx context.Context) {
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	var wait publicationWait
	defer wait.end()
	ticker := time.NewTicker(passFollowEvery)
	defer ticker.Stop()
	var held uint64
	for {
		s.hooks.passReads(ctx)
		if ctx.Err() != nil {
			return
		}
		if !wait.armed() {
			if err := wait.arm(ctx, store, native.AuthorityPassSubject); err != nil && ctx.Err() == nil {
				s.logger.Warn("catch-up could not wait for the next pass record, and reads them every second", "error", err)
			}
		}
		newest, err := s.learnPass(ctx, store)
		switch view := s.applied(); {
		case err != nil:
			if ctx.Err() == nil {
				s.logger.Warn("catch-up could not read the pass records, and reads them again", "error", err)
			}
		case newest.Seq > view.Seq && newest.Seq != held:
			held = newest.Seq
			s.logger.Warn("catch-up holds the newest pass record until it reads each record between it and its position", "seq", newest.Seq, "predecessor_seq", newest.Record.PredecessorSeq, "position", view.Seq, "stream_id", view.Identity)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wait.published:
			wait.end()
		}
	}
}

// startFollowingPasses runs the replica's follower of the pass records (followPasses) on a context
// that outlives Start's own, until the stop channel closes, as work Stop waits for.
func (s *Service) startFollowingPasses(ctx context.Context) {
	followCtx, stop := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	if !s.goTracked(func() {
		defer stop()
		s.followPasses(followCtx)
	}) {
		stop()
	}
}
