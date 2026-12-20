package catchup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// acknowledgementAge is how much older than step 2's read an acknowledges may be. An equal binding
// of a missing head can come back only after the head was registered, retired after 72 hours with
// no presence, collected more than 72 hours later and its delete marker expired 72 hours after
// that, so this refuses every stale acknowledgement and still lets a slow host's report finish.
const acknowledgementAge = 72 * time.Hour

// ClassKind is what a context's classification lets a request do with it.
type ClassKind uint8

const (
	ClassUnavailable ClassKind = iota
	ClassUnknown
	ClassRetired
	ClassRegistered
)

// ClassInput is what one classification read: Failed marks a read that failed or was partial.
type ClassInput struct {
	Failed   bool
	Creation *listenerwire.CatchupContextCreation
	Evidence contextstate.Evidence
}

// Class is a classification and the row that decided it. Pair is the resolved pair of a registered
// context, or the retirement record's pair of a retired one.
type Class struct {
	Kind       ClassKind
	Row        int
	Resolution contextstate.Resolution
	Pair       listenerwire.CatchupHeadPair
	Change     string
	Watermark  listenerwire.CatchupHeadWatermark
}

// Confirms reports whether the reader must write the confirmation or witness record before it
// answers, copies or acts.
func (c Class) Confirms() bool {
	return c.Kind == ClassRegistered && (c.Resolution.WritesWitness() || c.Resolution.Fallback())
}

// Classify decides the eight rows of R7 in order. A lost head and a head with no value decide
// before the resolver, since neither may be confirmed.
func Classify(in ClassInput) Class {
	ev := in.Evidence
	unavailable := Class{Kind: ClassUnavailable, Row: 1}
	if in.Failed || !ev.HistoryRead || !ev.RecordsRead || !ev.Landed ||
		ev.Again.HeadRevision != ev.HeadRevision || ev.Again.Notifications != ev.History.Identity || ev.Again.Generation != ev.Generation {
		return unavailable
	}
	h := ev.Head
	if h != nil && h.Lost != "" {
		return Class{Kind: ClassUnknown, Row: 2}
	}
	if h == nil {
		return Class{Kind: ClassUnknown, Row: 3}
	}
	resolution := contextstate.ResolveRegistration(h.Registration, h.Registration.Identity, ev)
	switch resolution.Outcome {
	case listenerwire.CatchupResolutionUnavailable:
		unavailable.Resolution = resolution
		return unavailable
	case listenerwire.CatchupResolutionUnknown:
		return Class{Kind: ClassUnknown, Row: 4, Resolution: resolution}
	}
	if h.Status != listenerwire.CatchupStatusRetired {
		return Class{Kind: ClassRegistered, Row: 8, Resolution: resolution, Pair: *resolution.Pair, Change: h.Registration.ID, Watermark: h.Registration.Watermark}
	}
	if resolution.Fallback() {
		return Class{Kind: ClassUnknown, Row: 5, Resolution: resolution}
	}
	pair, retained, err := contextstate.ChangePair(ev)
	switch {
	case err != nil:
		unavailable.Resolution = resolution
		return unavailable
	case !retained:
		return Class{Kind: ClassUnknown, Row: 6, Resolution: resolution}
	}
	return Class{Kind: ClassRetired, Row: 7, Resolution: resolution, Pair: pair}
}

// classification is one classification's read: the head it classified, which a step 2 commit is
// conditional on, the bucket's generation and the selected history it read under, the landing of
// the head's value, the generation key's stored time (zero for none), the service's clock at the
// read and the class. failure is why a read failed, for the log.
type classification struct {
	head       head
	generation string
	history    listenerwire.RecoveryChain
	landed     landing
	seen       time.Time
	at         time.Time
	class      Class
	failure    error
}

// classify reads a context's classification evidence on conn. A failed read is a class, not an
// error, so its caller answers unavailable; only an ended ctx or an invalid id is an error.
func (s *Service) classify(ctx context.Context, conn *bus.Client, sid, cid string) (classification, error) {
	_, subject, err := headSubjects(sid, cid)
	if err != nil {
		return classification{}, err
	}
	for {
		at := s.now()
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			if ctx.Err() != nil {
				return classification{}, ctx.Err()
			}
			return classification{at: at, class: Classify(ClassInput{Failed: true}), failure: err}, nil
		}
		read := s.resolutionEvidence(ctx, conn, h, subject, true)
		if ctx.Err() != nil {
			return classification{}, ctx.Err()
		}
		if read.stale {
			continue
		}
		return classification{
			head: h, generation: read.ev.Generation, history: read.history, landed: read.landed, seen: read.seen, at: at,
			class:   Classify(ClassInput{Failed: read.failure != nil, Creation: h.creation, Evidence: read.ev}),
			failure: read.failure,
		}, nil
	}
}

// binding is what c's challenge binds: the request subject's ckey, the bucket's generation, the
// head key's revision, the SHA-256 of the value's bytes as read, the history it read under, the
// reason, for retired the retirement record's pair, and the service's clock at the read.
func (c classification) binding() (native.ContextBinding, error) {
	ckey, err := native.ContextCkey(c.head.sid, c.head.cid)
	if err != nil {
		return native.ContextBinding{}, err
	}
	selected := resolutionHistory(c.history)
	restores := make([]native.ContextHistoryRestore, 0, len(selected.Restores))
	for _, restore := range selected.Restores {
		restores = append(restores, native.ContextHistoryRestore{StreamID: restore.StreamID, RestoredThrough: restore.RestoredThrough})
	}
	history, err := native.ContextHistory(selected.Identity, restores)
	if err != nil {
		return native.ContextBinding{}, err
	}
	state := sha256.Sum256(c.head.body)
	b := native.ContextBinding{
		Context: ckey, Generation: c.generation, Revision: c.head.revision, State: hex.EncodeToString(state[:]),
		History: history, Reason: native.ContextChallengeUnknown, At: c.at,
	}
	switch c.class.Kind {
	case ClassUnknown:
	case ClassRetired:
		b.Reason, b.Retirement = native.ContextChallengeRetired, &native.ContextRetirementPair{Seq: c.class.Pair.Seq, Stream: c.class.Pair.Stream}
	default:
		return native.ContextBinding{}, fmt.Errorf("a context classified by row %d binds no challenge", c.class.Row)
	}
	return b, nil
}

// challenge is the challenge answer of change for c's class.
func (c classification) challenge(change string) (native.ContextChallenge, error) {
	b, err := c.binding()
	if err != nil {
		return native.ContextChallenge{}, err
	}
	return native.ContextChallenge{Change: change, Challenge: b, GenerationSeen: c.seen}, nil
}

// accepts reports whether acknowledges lets step 2 replace the state c's challenge binds: a binding
// equal to c's in every field but at, its context the request subject's ckey among them, whose at is
// at most acknowledgementAge before c's read.
func (c classification) accepts(acknowledges *native.ContextBinding) (bool, error) {
	if acknowledges == nil || c.class.Kind != ClassUnknown && c.class.Kind != ClassRetired {
		return false, nil
	}
	b, err := c.binding()
	if err != nil {
		return false, err
	}
	a := *acknowledges
	sameRetirement := (a.Retirement == nil) == (b.Retirement == nil) && (a.Retirement == nil || *a.Retirement == *b.Retirement)
	return a.Context == b.Context && a.Generation == b.Generation && a.Revision == b.Revision && a.State == b.State &&
		a.History == b.History && a.Reason == b.Reason && sameRetirement && c.at.Sub(a.At) <= acknowledgementAge, nil
}

// resolve reads the evidence that classify reads, with no landing wait and no sync, for a reader
// that resolves without classifying.
func (s *Service) resolve(ctx context.Context, conn *bus.Client, h head, reg listenerwire.CatchupHeadRegistration, identity listenerwire.CatchupHeadIdentity) (contextstate.Resolution, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return contextstate.Resolution{}, err
	}
	read := s.resolutionEvidence(ctx, conn, h, subject, false)
	if ctx.Err() != nil {
		return contextstate.Resolution{}, ctx.Err()
	}
	return contextstate.ResolveRegistration(reg, identity, read.ev), nil
}

// evidenceRead is what resolutionEvidence read: the resolver's evidence, the selected history, the
// landing of the head's value where it waited for it, and the generation key's stored time where
// it classifies. stale is a value a later one replaced during the landing wait; failure is a read
// that failed.
type evidenceRead struct {
	ev      contextstate.Evidence
	history listenerwire.RecoveryChain
	landed  landing
	seen    time.Time
	stale   bool
	failure error
}

// resolutionEvidence reads h's evidence, then the head key and both streams' identities again,
// so a restore or write between the reads makes the evidence inconsistent. A classification (wait)
// waits for the value's landing and reads the generation key of the generation those reads name
// before the reads again; a resolve proves landing by reads alone.
func (s *Service) resolutionEvidence(ctx context.Context, conn *bus.Client, h head, subject string, wait bool) (read evidenceRead) {
	read.ev = contextstate.Evidence{Head: h.value, HeadRevision: h.revision}
	failed := func(err error) evidenceRead {
		read.failure = err
		return read
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return failed(err)
	}
	read.ev.Generation = bucket.ID
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return failed(err)
	}
	read.ev.History.Identity, read.ev.FirstSeq = notifications.ID, notifications.FirstSequence
	if read.history, err = listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata); err != nil {
		return read
	}
	read.ev.History, read.ev.HistoryRead = resolutionHistory(read.history), true
	if wait {
		read.landed, err = s.awaitLanding(ctx, conn, h)
		if read.landed.stale {
			read.stale = true
			return read
		}
		if err != nil && !errors.Is(err, errLandingWait) {
			return failed(err)
		}
		read.ev.Landed = err == nil
	} else if read.ev.Landed, err = s.headLanded(ctx, conn, h, subject, bucket, notifications); err != nil {
		return failed(err)
	}
	for from := max(1, read.ev.FirstSeq); ; {
		r, found, err := s.nextRecord(ctx, conn, subject, from)
		var corrupt corruptHeadRecord
		if errors.As(err, &corrupt) {
			read.ev.Records = append(read.ev.Records, listenerwire.CatchupResolutionRecord{Seq: corrupt.seq, Revision: corrupt.revision, Corrupt: true})
			from = corrupt.seq + 1
			continue
		}
		if err != nil {
			return failed(err)
		}
		if !found {
			break
		}
		if !r.marker {
			read.ev.Records = append(read.ev.Records, listenerwire.CatchupResolutionRecord{Seq: r.seq, Revision: r.revision, Head: r.value})
		}
		from = r.seq + 1
	}
	if wait {
		if read.seen, err = s.generationSeen(ctx, conn, read.ev.Generation); err != nil {
			return failed(err)
		}
	}
	if notifications, err = conn.StreamStatus(ctx, bus.Stream, ""); err != nil {
		return failed(err)
	}
	read.ev.FirstSeqAgain, read.ev.Again.Notifications = notifications.FirstSequence, notifications.ID
	again, err := s.readHead(ctx, conn, h.sid, h.cid)
	if err != nil {
		return failed(err)
	}
	read.ev.Again.HeadRevision = again.revision
	if bucket, err = conn.StreamStatus(ctx, contextRecordsStream, ""); err != nil {
		return failed(err)
	}
	read.ev.Again.Generation, read.ev.RecordsRead = bucket.ID, true
	return read
}

// generationSeen is the stored time of generation's key (listenerwire.CatchupGenerationKey), the
// server's timestamp of its message, or the zero time while the key does not exist. The read waits
// at most recordAttemptWait, so a read that draws no answer fails within the operation's bound and
// the request answers unavailable.
func (s *Service) generationSeen(ctx context.Context, conn *bus.Client, generation string) (time.Time, error) {
	key, err := listenerwire.CatchupGenerationKey(generation)
	if err != nil {
		return time.Time{}, err
	}
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	defer cancel()
	msg, held, err := s.keyValue(attempt, conn, contextRecordsStream, keyPrefix()+key)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the generation key %s: %w", key, err)
	}
	if !held {
		return time.Time{}, nil
	}
	return msg.Time, nil
}

// headLanded is awaitLanding's proof by reads alone: the head subject's record of h, a restored
// value, or a last sourced revision at or above h's.
func (s *Service) headLanded(ctx context.Context, conn *bus.Client, h head, subject string, bucket, notifications bus.StreamStatus) (bool, error) {
	if h.revision == 0 || h.marker {
		return true, nil
	}
	epoch, err := headEpochOf(bucket, notifications)
	if err != nil {
		return false, err
	}
	last, held, err := s.lastRecord(ctx, conn, subject)
	if err != nil {
		return false, err
	}
	if held && epoch.current(last) && !last.marker && last.revision == h.revision || epoch.restoredValue(h, last, held) {
		return true, nil
	}
	newest, err := conn.LastBySubject(ctx, bus.Stream, native.ContextPrefix+">")
	if errors.Is(err, bus.ErrNoMessage) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	through, hash, sourced := sourceOrigin(newest.Header)
	return sourced && epoch.current(headRecord{epoch: hash}) && through >= h.revision, nil
}

// resolutionHistory is chain in the walk's order, newest restore first; records the walk does not
// reach follow, since they still name identities a pair may hold.
func resolutionHistory(chain listenerwire.RecoveryChain) listenerwire.CatchupResolutionHistory {
	history := listenerwire.CatchupResolutionHistory{Identity: chain.Identity}
	record := func(link listenerwire.RecoveryLink) {
		history.Restores = append(history.Restores, listenerwire.CatchupRecoveryRecord{RecoveryID: link.RecoveryID, PreviousStreamID: link.From, StreamID: link.To, RestoredThrough: link.RestoredThrough})
	}
	walked := map[string]bool{}
	for id := chain.Identity; !walked[id]; {
		link, ok := chain.LinkTo(id)
		if !ok {
			break
		}
		walked[id] = true
		record(link)
		id = link.From
	}
	for _, link := range chain.Links() {
		if !walked[link.To] {
			record(link)
		}
	}
	return history
}
