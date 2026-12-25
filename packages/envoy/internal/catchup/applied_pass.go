package catchup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// PassStartsSeries counts each start of a replica's applied position in the leading copies of
	// the pass records, by cause: start, at the first copy the replica applies, and identity, at the
	// first it reads under another identity of ENVOY_CONTROL.
	PassStartsSeries  = "envoy_catchup_pass_starts_total"
	passCauseStart    = "start"
	passCauseIdentity = "identity"
	// passFollowEvery is how often the follower reads the copies: it holds no subscription to the
	// pass subject, so a new copy waits at most this long for it.
	passFollowEvery = time.Second
)

// newPassStarts is PassStartsSeries registered in registry, each cause declared at 0.
func newPassStarts(registry *metrics.Registry) *metrics.Counter {
	starts := registry.NewCounter(PassStartsSeries, "Starts of the replica's applied position in the leading copies of the pass records in ENVOY_CONTROL, by cause: start, at the first copy the replica applies, and identity, at the first it reads under another identity of the stream.")
	for _, cause := range []string{passCauseStart, passCauseIdentity} {
		starts.Declare([2]string{"cause", cause})
	}
	return starts
}

// errPassIdentityChanged is a read of the copies across which ENVOY_CONTROL's identity changed, or
// across which another read moved the replica's position to another identity (applyPasses): the
// read may hold copies of either identity, so it applies nothing, and the request that made it
// answers unavailable.
var errPassIdentityChanged = errors.New("the identity of " + native.ControlStream + " changed across a read of its leading copies")

// errVisibilityWait is wrapped by the error of a read whose decision of a copy needs a project's
// visibility while the replica's applied copy decides nothing of it (passStale): the read ends
// before the copy and answers unavailable, rather than withhold mail that may be public.
var errVisibilityWait = errors.New("the applied copy of the pass record decides nothing of the project's visibility")

// passState is a replica's applied position in the leading copies of the pass records on
// ENVOY_CONTROL's pass subject, never in ENVOY_NOTIFICATIONS's pass records, since a replica that
// applied only pass k there could witness copy k+1, which it has not applied: the identity of
// ENVOY_CONTROL the copies were read under, the sequence and the copy it applied last, the floor,
// the restored_through of the restore that gave that identity, and for each project the highest
// visibility revision it applied. The zero value has applied none. apply changes no state it is
// given, so a view of a state stays as it was read.
type passState struct {
	identity string
	seq      uint64
	record   listenerwire.CatchupPassRecord
	floor    uint64
	highest  map[string]uint64
}

// applyResult is what an apply of a copy did (passState.apply).
type applyResult int

const (
	// applyInOrder applied a copy whose predecessor is the position.
	applyInOrder applyResult = iota
	// applyHeld applied nothing: the copy's predecessor is not the position, so a copy between them
	// is not applied yet.
	applyHeld
	// applyRestart started the position at the copy: the first copy a replica applies, or the first
	// it reads under another identity.
	applyRestart
	// applyBehind applied nothing: the copy is at or below the position.
	applyBehind
)

func (r applyResult) String() string {
	return [...]string{"in order", "held", "restart", "behind"}[r]
}

// passVerdict is what a replica's applied copy decides of a project (passView.visibility).
type passVerdict int

const (
	// passDecided: the copy's line names the project's visibility, or the copy names no line for
	// the project, which counts as not public.
	passDecided passVerdict = iota
	// passUnknown: no copy is applied, the copy decides nothing (passView.decides), as one at or
	// below the floor, or the project's line names no visibility or no revision of it, so R1's
	// rule and the own mailbox's rule decide.
	passUnknown
	// passStale: the copy decides nothing of the project, since its line names a revision below one
	// the replica applied; every read whose decision needs the project's visibility waits.
	passStale
)

func (v passVerdict) String() string {
	return [...]string{"decided", "unknown", "stale"}[v]
}

// apply is p after the copy rec, the message at seq of ENVOY_CONTROL's pass subject read under
// identity, with floor the restored_through of the restore that gave ENVOY_CONTROL that identity. A
// copy of an identity p does not hold starts the position again at it, as at a replica's start,
// whatever its sequence, since a restore reuses sequences, and keeps every highest revision, so a
// lagging line only waits. Under p's identity, a copy at or below the position is behind it, and one
// whose predecessor is the position is applied; any other is held. A copy applied above the floor
// raises each project's highest revision to its line's; one at or below the floor raises none.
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

// passView is a replica's applied copy as a decision reads it (Service.applied): the identity of
// ENVOY_CONTROL it was read under, its sequence, 0 for none, the copy, the floor, the
// restored_through of the restore that gave that identity, and read, what the replica's newest read
// of the copies found, without which the copy decides nothing (passView.decides).
type passView struct {
	Identity string
	Seq      uint64
	Record   listenerwire.CatchupPassRecord
	Floor    uint64
	highest  map[string]uint64
	read     controlRead
}

type controlRead struct {
	identity string
	tip      uint64
}

func (p passState) view() passView {
	return passView{Identity: p.identity, Seq: p.seq, Record: p.record, Floor: p.floor, highest: p.highest}
}

// visibility is what v decides of project's visibility, with the cause of a verdict other than
// decided: the visibility its line names, decided; none, decided, for a project it names no line
// for; none, unknown, with no copy (control_empty), for any project when the copy is at or below
// the floor (identity), or for a line that names no visibility or no revision of it (no_line); and
// none, stale, for a line below the project's highest revision (stale). It takes no identity and no
// time of the copy's: decide joins them.
func (v passView) visibility(project string) (native.ProjectVisibility, passVerdict, waitCause) {
	switch {
	case v.Seq == 0:
		return native.ProjectVisibilityUnknown, passUnknown, causeControlEmpty
	case v.Seq <= v.Floor:
		return native.ProjectVisibilityUnknown, passUnknown, causeIdentity
	}
	line, ok := passLine(v.Record, project)
	switch {
	case !ok:
		return native.ProjectVisibilityUnknown, passDecided, ""
	case line.Visibility == native.ProjectVisibilityUnknown || line.VisibilityRevision == nil:
		return native.ProjectVisibilityUnknown, passUnknown, causeNoLine
	case *line.VisibilityRevision < v.highest[project]:
		return native.ProjectVisibilityUnknown, passStale, causeStale
	}
	return line.Visibility, passDecided, ""
}

// waitCause is why a copy decides nothing of a project, and so why a read whose decision needs it
// waits.
type waitCause string

// The causes of a wait, in R9's order, the first that holds being the one given.
const (
	// causeControlEmpty: ENVOY_CONTROL's pass subject holds no copy, or only a validation record
	// whose predecessor has aged out.
	causeControlEmpty waitCause = "control_empty"
	// causeIdentity: the copy names an earlier identity of either store, or lies at or below
	// ENVOY_CONTROL's restored_through.
	causeIdentity waitCause = "identity"
	// causeStale: the copy's covered stored time is too old, or its line names a revision below
	// the project's highest.
	causeStale waitCause = "stale"
	// causeNoLine: the copy's line for the project names no visibility.
	causeNoLine waitCause = "no_line"
)

// causeOrder is R9's order of the causes.
var causeOrder = [...]waitCause{causeControlEmpty, causeIdentity, causeStale, causeNoLine}

// firstCause is the first of causes in R9's order, "" where they hold none, for a decision that
// needs several inputs, each of which may give a cause.
func firstCause(causes ...waitCause) waitCause {
	for _, cause := range causeOrder {
		if slices.Contains(causes, cause) {
			return cause
		}
	}
	return ""
}

// decides reports whether v decides for a read whose own leader read of ENVOY_NOTIFICATIONS gives
// its identity notificationsIdentity, judged at at within freshness, and the cause where it does
// not. The copy decides only as the replica's newest read of the copies found ENVOY_CONTROL
// (v.read), so no older copy stands in for one that read found or for none: control_empty where
// v holds no copy or that read found none; identity where the copy was applied under, or names,
// an ENVOY_CONTROL identity other than the one that read found, names an ENVOY_NOTIFICATIONS
// identity other than notificationsIdentity, or lies at or below the floor; and stale where it
// lies below the copy that read found, which the replica holds until it reads each copy between
// them, or its covered stored time is more than freshness before at. A project's visibility and
// the set read through the index judge it at the stored time of ENVOY_NOTIFICATIONS's newest
// message, the zero time where the stream holds none, which no copy is fresh against; R3's GitHub
// condition judges it at the time of the read. When the copy landed never enters.
func (v passView) decides(notificationsIdentity string, at time.Time, freshness time.Duration) (bool, waitCause) {
	switch {
	case v.Seq == 0, v.read.tip == 0:
		return false, causeControlEmpty
	case v.Identity != v.read.identity, v.Record.ControlStreamID != v.read.identity, v.Record.NotificationsStreamID != notificationsIdentity, v.Seq <= v.Floor:
		return false, causeIdentity
	case v.Seq < v.read.tip, at.IsZero(), v.Record.CoveredAt.Before(at.Add(-freshness)):
		return false, causeStale
	}
	return true, ""
}

// decide is what v decides of project's visibility for a read whose own leader read of
// ENVOY_NOTIFICATIONS gives its identity notificationsIdentity and its newest message's stored time
// newest: what v's line decides (visibility) while v decides (decides) by freshness; a copy that
// decides nothing leaves the visibility unknown, unless its line names a revision below the
// project's highest, which keeps the read waiting (passStale). The cause is the first in R9's order
// of both.
func (v passView) decide(project, notificationsIdentity string, newest time.Time, freshness time.Duration) (native.ProjectVisibility, passVerdict, waitCause) {
	visibility, verdict, cause := v.visibility(project)
	decides, why := v.decides(notificationsIdentity, newest, freshness)
	if !decides && verdict != passStale {
		verdict = passUnknown
	}
	if verdict != passDecided {
		return native.ProjectVisibilityUnknown, verdict, firstCause(why, cause)
	}
	return visibility, passDecided, ""
}

// appliedPasses holds a replica's applied position, which its follower (followPasses) and its
// requests' own reads (learnPass) move, and its newest read of the copies. checked numbers the
// reads of the copies in the order of their first identity read (readPassCopies), and readChecked
// is the highest number of a read that closed under read's identity. A read of an earlier identity
// of ENVOY_CONTROL draws its number before its closing identity read, which comes before the restore
// that a later read's first identity read follows, so it draws a lower number than every read of the
// later identity and never takes such a read's place, also where that read found no copy. Under one
// identity the stream only grows, so read keeps the highest copy that any read of that identity
// found, whatever order the reads close in: no read that found an older copy lowers it. Its last
// copy can still age out, so empty is whether the read numbered readChecked found no copy: no copy
// then decides until a read of a higher number finds one, and no read of a lower number, whatever
// it found, changes empty.
type appliedPasses struct {
	mu                   sync.Mutex
	state                passState
	checked, readChecked uint64
	read                 controlRead
	empty                bool
}

func (p *appliedPasses) newestRead() controlRead {
	if p.empty {
		return controlRead{identity: p.read.identity}
	}
	return p.read
}

// applied is the replica's applied copy now, with what its newest read of the copies found.
func (s *Service) applied() passView {
	s.passes.mu.Lock()
	defer s.passes.mu.Unlock()
	view := s.passes.state.view()
	view.read = s.passes.newestRead()
	return view
}

// passStream is what a read of stream reads of it before and after the read, at its leader: its
// identity, its first sequence, below which a message has aged out, and the floor, the
// restored_through of the restore that gave it that identity, 0 for none.
type passStream struct {
	identity string
	first    uint64
	floor    uint64
}

func (s *Service) readPassStream(ctx context.Context, conn *bus.Client, stream string) (passStream, error) {
	status, err := conn.StreamStatus(ctx, stream, "")
	if err != nil {
		return passStream{}, fmt.Errorf("read the state of %s: %w", stream, err)
	}
	if !native.ValidStreamID(status.ID) {
		return passStream{}, fmt.Errorf("%s names no stream identity under its metadata key %s: %q", stream, consumernames.StreamIdentityMetadataKey, status.ID)
	}
	chain, err := listenerwire.DecodeRecoveryChain(stream, status.ID, status.Metadata)
	if err != nil {
		return passStream{}, fmt.Errorf("read the recovery records of %s: %w", stream, err)
	}
	read := passStream{identity: status.ID, first: status.FirstSequence}
	if restore, ok := chain.Restore(); ok {
		read.floor = restore.RestoredThrough
	}
	return read, nil
}

// copyWalk is what one read of the copies found and did (learnPass): the identity of ENVOY_CONTROL
// it read under, the newest copy it read, whose Seq is 0 where the pass subject holds none or its
// newest message resolves to none, each copy it applied, oldest first, and each message it passed
// over on its way to the copies it read, a validation record or a race write. stream, from and chain
// are what applyPasses takes: the stream as the read found it before the walk, with the read's
// place in the order of the replica's reads, the identity the replica's position held then, and
// the copies the read found, newest first.
type copyWalk struct {
	identity string
	newest   chainLink[listenerwire.CatchupPassRecord]
	applied  []uint64
	passed   []uint64
	stream   walkStream
	from     string
	chain    []chainLink[listenerwire.CatchupPassRecord]
	arrivals map[uint64]time.Time
}

type walkStream struct {
	passStream
	checked uint64
	began   time.Time
}

// learnPass reads the copies (readPassCopies) and applies what it read (applyPasses); a read that
// applyPasses drops applies nothing and answers errPassIdentityChanged.
func (s *Service) learnPass(ctx context.Context, conn *bus.Client) (copyWalk, error) {
	walk, err := s.readPassCopies(ctx, conn)
	if err != nil {
		return copyWalk{}, err
	}
	if walk.applied, err = s.applyPasses(ctx, conn, walk.stream, walk.from, walk.chain, walk.arrivals); err != nil {
		return copyWalk{}, err
	}
	return walk, nil
}

// readPassCopies reads the newest message of ENVOY_CONTROL's pass subject at the stream's leader on
// conn, as it resolves to a copy (readChained), between two reads of the stream's identity, with
// every copy between it and the replica's position as the read found it (passChain), and applies
// none of them, so a witness applies them only once its store is acknowledged; a read across which
// the identity changed answers errPassIdentityChanged.
func (s *Service) readPassCopies(ctx context.Context, conn *bus.Client) (copyWalk, error) {
	began := time.Now()
	before, err := s.readPassStream(ctx, conn, native.ControlStream)
	if err != nil {
		return copyWalk{}, err
	}
	s.passes.mu.Lock()
	s.passes.checked++
	checked := s.passes.checked
	s.passes.mu.Unlock()
	if hook := s.hooks.passReadFails; hook != nil {
		if err := hook(ctx); err != nil {
			return copyWalk{}, err
		}
	}
	walk := copyWalk{identity: before.identity, arrivals: map[uint64]time.Time{}}
	msg, err := conn.LastBySubject(ctx, native.ControlStream, native.ControlPassSubject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return copyWalk{}, fmt.Errorf("read the newest copy of %s: %w", native.ControlPassSubject, err)
	default:
		if walk.newest, err = readChained[listenerwire.CatchupPassRecord](ctx, s, conn, native.ControlStream, before.identity, native.ControlPassSubject, msg); err != nil {
			return copyWalk{}, err
		}
	}
	if walk.newest.Seq != 0 {
		walk.arrivals[walk.newest.Seq] = s.copyAnswered(ctx, walk.newest.Seq)
	}
	s.passes.mu.Lock()
	position := s.passes.state
	s.passes.mu.Unlock()
	chain, passed, err := s.passChain(ctx, conn, before, position, walk.newest, walk.arrivals)
	if err != nil {
		return copyWalk{}, err
	}
	after, err := s.readPassStream(ctx, conn, native.ControlStream)
	if err != nil {
		return copyWalk{}, err
	}
	if hook := s.hooks.passReadAnswered; hook != nil {
		for _, link := range chain {
			hook(before.identity, link.Seq, after.identity, walk.arrivals[link.Seq])
		}
	}
	if after.identity != before.identity {
		return copyWalk{}, errPassIdentityChanged
	}
	s.hooks.passReadChecked(ctx, before.identity)
	if walk.newest.Seq == 0 && s.confirmation != nil {
		s.passes.mu.Lock()
		if s.passes.state.identity == position.identity {
			s.confirmCopyRead(before.identity, walk.newest, after.identity, began, time.Now())
		}
		s.passes.mu.Unlock()
	}
	walk.stream, walk.from, walk.chain, walk.passed = walkStream{passStream: before, checked: checked, began: began}, position.identity, chain, passed
	return walk, nil
}

// passChain is the copies from newest back to position, the replica's position as the read found
// it, newest first, read at ENVOY_CONTROL's leader on conn under the identity of read, and each
// message the walk passed over on its way to them: newest alone where position holds another
// identity or a sequence at or above it, else each copy its predecessor names, by message get, until
// one whose predecessor is the position. A validation record between two copies is no copy, so the
// copy it leads to (readChained) stands as its successor's predecessor, and the walk compares each
// predecessor with the last copy applied, never with the last message read. A copy follows the
// position, every copy between them having aged out, where the stream's first sequence lies above
// both the position and the sequence the copy names: its own predecessor, where that lies at or
// below the position or a get does not find it, or, where its predecessor resolves to no copy as
// Absent states, the message the last validation record on the way names (Gone). Any other
// predecessor that a get does not find, that lies below the position or that resolves to no copy,
// as a message that does not decode, ends the walk, and the apply holds the copy that names it
// until a later read finds it or proves it aged out.
func (s *Service) passChain(ctx context.Context, conn *bus.Client, read passStream, position passState, newest chainLink[listenerwire.CatchupPassRecord], arrivals map[uint64]time.Time) ([]chainLink[listenerwire.CatchupPassRecord], []uint64, error) {
	passed := newest.Passed
	if newest.Seq == 0 {
		return nil, passed, nil
	}
	chain := []chainLink[listenerwire.CatchupPassRecord]{newest}
	if position.identity != read.identity || newest.Seq <= position.seq {
		return chain, passed, nil
	}
	// Below the first sequence every message has aged out. Where the position and the sequence a
	// copy names, itself or through validation records, both lie there, the settled claims on the way
	// leave the stream holding nothing between the copy and the position.
	agedOut := func(seq uint64) bool { return seq < read.first && position.seq < read.first }
	for {
		last := &chain[len(chain)-1]
		predecessor := last.Record.PredecessorSeq
		if predecessor <= position.seq {
			if agedOut(predecessor) {
				last.Record.PredecessorSeq = position.seq
			}
			return chain, passed, nil
		}
		msg, err := conn.MessageAt(ctx, native.ControlStream, predecessor)
		if errors.Is(err, bus.ErrNoMessage) {
			if agedOut(predecessor) {
				last.Record.PredecessorSeq = position.seq
			}
			return chain, passed, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read the copy %d: %w", predecessor, err)
		}
		if msg.Subject != native.ControlPassSubject {
			return nil, nil, fmt.Errorf("the copy %d names as its predecessor the message %d on %s", last.Seq, predecessor, msg.Subject)
		}
		earlier, err := readChained[listenerwire.CatchupPassRecord](ctx, s, conn, native.ControlStream, read.identity, native.ControlPassSubject, msg)
		if err != nil {
			return nil, nil, err
		}
		if earlier.Seq != 0 {
			arrivals[earlier.Seq] = s.copyAnswered(ctx, earlier.Seq)
		}
		passed = append(passed, earlier.Passed...)
		if earlier.Absent && agedOut(earlier.Gone) {
			last.Record.PredecessorSeq = position.seq
			return chain, passed, nil
		}
		last.Record.PredecessorSeq = earlier.Seq
		if earlier.Seq <= position.seq {
			return chain, passed, nil
		}
		chain = append(chain, earlier)
	}
}

// applyPasses applies chain, newest first as passChain reads it, oldest first to the replica's
// position, under the identity and floor of read, stops at the first copy it holds, and answers the
// sequence of each copy it applied, oldest first. A read that would start the position again under
// its identity while the position no longer holds from, the identity it held when the read found
// it, applies nothing and answers errPassIdentityChanged: another read moved the position to another
// identity meanwhile, and this read, which began before that move, would take it back. Any other
// read raises the highest copy that the replica's reads found (controlRead) to chain's newest copy
// where it read the same identity. Where its number is above the number of the newest read the
// replica holds (appliedPasses), it becomes that newest read: under another identity with chain's
// newest copy in place of the highest, and with an empty chain as a read that found no copy.
// Each start of the position is logged and counted by its cause, each line of a lower revision than
// its project's highest is logged, and each copy applied is told to the passApplied hook.
func (s *Service) applyPasses(ctx context.Context, conn *bus.Client, read walkStream, from string, chain []chainLink[listenerwire.CatchupPassRecord], arrivals map[uint64]time.Time) ([]uint64, error) {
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
			if state.identity == read.identity {
				s.confirmCopyRead(read.identity, chain[i], read.identity, read.began, arrivals[chain[i].Seq])
			}
			continue
		}
		cause := ""
		if result == applyRestart {
			if state.identity != from {
				s.passes.mu.Unlock()
				return nil, errPassIdentityChanged
			}
			cause = passCauseIdentity
			if state.identity == "" {
				cause = passCauseStart
			}
		}
		steps = append(steps, step{cause: cause, state: next})
		state = next
		s.confirmCopyRead(read.identity, chain[i], read.identity, read.began, arrivals[chain[i].Seq])
	}
	newer := read.checked > s.passes.readChecked
	if newer && read.identity != s.passes.read.identity {
		s.passes.read = controlRead{identity: read.identity}
	}
	if len(chain) > 0 && read.identity == s.passes.read.identity {
		s.passes.read.tip = max(s.passes.read.tip, chain[0].Seq)
	}
	if newer {
		s.passes.readChecked, s.passes.empty = read.checked, len(chain) == 0
	}
	found := s.passes.newestRead()
	s.passes.state = state
	s.passes.mu.Unlock()
	var applied []uint64
	for _, done := range steps {
		view := done.state.view()
		view.read = found
		if done.cause != "" {
			s.passStarts.Inc([2]string{"cause", done.cause})
			s.logger.Warn("catch-up starts its applied position in the leading copies again", "cause", done.cause, "stream_id", view.Identity, "seq", view.Seq, "restored_through", view.Floor)
		}
		if view.Seq > view.Floor {
			for _, line := range view.Record.Projects {
				if _, verdict, _ := view.visibility(line.Project); verdict == passStale {
					s.logger.Warn("catch-up applied a copy whose line names a visibility revision below the project's highest, which decides nothing",
						"project", line.Project, "visibility_revision", *line.VisibilityRevision, "highest", view.highest[line.Project], "seq", view.Seq)
				}
			}
		}
		s.hooks.passAppliedTo(view.Identity, view.Seq)
		applied = append(applied, view.Seq)
	}
	return applied, nil
}

// followPasses applies the copies of ENVOY_CONTROL's pass subject as they come (learnPass), on the
// replica's reconnecting storage client, since it writes no context record and sends no message
// content: at its start and every passFollowEvery, until ctx ends. A single worker scans visibility
// waits after the follower's own successful reads, keeping only the newest pending view, so a slow
// scan cannot delay the next pass read. A failed read is logged and made again.
func (s *Service) followPasses(ctx context.Context) {
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	ticker := time.NewTicker(passFollowEvery)
	defer ticker.Stop()
	var workers sync.WaitGroup
	scans := make(chan visibilityWaitScan, 1)
	workers.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case scan := <-scans:
				s.forgetHeldWaits(ctx, store, scan)
			}
		}
	})
	defer workers.Wait()
	var held uint64
	for {
		s.hooks.passReads(ctx)
		if ctx.Err() != nil {
			return
		}
		walk, err := s.learnPass(ctx, store)
		if err == nil {
			cutoff := s.visibilityWaits.cutoff()
			view := s.applied()
			select {
			case <-scans:
			default:
			}
			scans <- visibilityWaitScan{view: view, cutoff: cutoff}
		}
		switch view := s.applied(); {
		case err != nil:
			if ctx.Err() == nil {
				s.logger.Warn("catch-up could not read the copies, and reads them again", "error", err)
			}
		case walk.newest.Seq > view.Seq && walk.newest.Seq != held:
			held = walk.newest.Seq
			s.logger.Warn("catch-up holds the newest copy until it reads each copy between it and its position", "seq", walk.newest.Seq, "predecessor_seq", walk.newest.Record.PredecessorSeq, "position", view.Seq, "stream_id", view.Identity)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// startFollowingPasses runs the replica's follower of the copies (followPasses) on a context that
// outlives Start's own, until the stop channel closes, as work Stop waits for.
func (s *Service) startFollowingPasses(ctx context.Context) {
	followCtx, stop := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	if !s.goTracked(func() {
		defer stop()
		s.followPasses(followCtx)
	}) {
		stop()
	}
}
