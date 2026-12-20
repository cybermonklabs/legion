package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

type classification struct {
	head       head
	generation string
	history    listenerwire.RecoveryChain
	at         time.Time
	class      Class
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
			return classification{at: at, class: Classify(ClassInput{Failed: true})}, nil
		}
		ev, history, stale, failed := s.resolutionEvidence(ctx, conn, h, subject, true)
		if ctx.Err() != nil {
			return classification{}, ctx.Err()
		}
		if stale {
			continue
		}
		return classification{head: h, generation: ev.Generation, history: history, at: at, class: Classify(ClassInput{Failed: failed, Creation: h.creation, Evidence: ev})}, nil
	}
}

// resolve reads the evidence that classify reads, with no landing wait and no sync, for a reader
// that resolves without classifying.
func (s *Service) resolve(ctx context.Context, conn *bus.Client, h head, reg listenerwire.CatchupHeadRegistration, identity listenerwire.CatchupHeadIdentity) (contextstate.Resolution, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return contextstate.Resolution{}, err
	}
	ev, _, _, _ := s.resolutionEvidence(ctx, conn, h, subject, false)
	if ctx.Err() != nil {
		return contextstate.Resolution{}, ctx.Err()
	}
	return contextstate.ResolveRegistration(reg, identity, ev), nil
}

// resolutionEvidence reads h's evidence, then the head key and both streams' identities again,
// so a restore or write between the reads makes the evidence inconsistent. stale reports a value
// a later one replaced during the landing wait.
func (s *Service) resolutionEvidence(ctx context.Context, conn *bus.Client, h head, subject string, wait bool) (ev contextstate.Evidence, history listenerwire.RecoveryChain, stale, failed bool) {
	ev = contextstate.Evidence{Head: h.value, HeadRevision: h.revision}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return ev, history, false, true
	}
	ev.Generation = bucket.ID
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return ev, history, false, true
	}
	ev.History.Identity, ev.FirstSeq = notifications.ID, notifications.FirstSequence
	history, err = listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return ev, history, false, false
	}
	ev.History, ev.HistoryRead = resolutionHistory(history), true
	if wait {
		landed, err := s.awaitLanding(ctx, conn, h)
		if landed.stale {
			return ev, history, true, false
		}
		if err != nil && !errors.Is(err, errLandingWait) {
			return ev, history, false, true
		}
		ev.Landed = err == nil
	} else if ev.Landed, err = s.headLanded(ctx, conn, h, subject, bucket, notifications); err != nil {
		return ev, history, false, true
	}
	for from := max(1, ev.FirstSeq); ; {
		r, found, err := s.nextRecord(ctx, conn, subject, from)
		var corrupt corruptHeadRecord
		if errors.As(err, &corrupt) {
			ev.Records = append(ev.Records, listenerwire.CatchupResolutionRecord{Seq: corrupt.seq, Revision: corrupt.revision, Corrupt: true})
			from = corrupt.seq + 1
			continue
		}
		if err != nil {
			return ev, history, false, true
		}
		if !found {
			break
		}
		if !r.marker {
			ev.Records = append(ev.Records, listenerwire.CatchupResolutionRecord{Seq: r.seq, Revision: r.revision, Head: r.value})
		}
		from = r.seq + 1
	}
	if notifications, err = conn.StreamStatus(ctx, bus.Stream, ""); err != nil {
		return ev, history, false, true
	}
	ev.FirstSeqAgain, ev.Again.Notifications = notifications.FirstSequence, notifications.ID
	again, err := s.readHead(ctx, conn, h.sid, h.cid)
	if err != nil {
		return ev, history, false, true
	}
	ev.Again.HeadRevision = again.revision
	if bucket, err = conn.StreamStatus(ctx, contextRecordsStream, ""); err != nil {
		return ev, history, false, true
	}
	ev.Again.Generation, ev.RecordsRead = bucket.ID, true
	return ev, history, false, false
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
