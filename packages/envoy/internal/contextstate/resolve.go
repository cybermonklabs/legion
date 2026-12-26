// Package contextstate holds the decisions every reader of a context's records shares: the
// registration's resolved position, the change in force and a restored head's comparison. It
// reads no NATS itself, so catch-up, fan-out and storage's restore decide from the same code.
package contextstate

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Evidence is the generated wire shape, so the resolver and its shared vectors read one
// declaration.
type Evidence = listenerwire.CatchupResolutionEvidence

// Resolution is ResolveRegistration's result; Cause says why, for logs alone.
type Resolution struct {
	listenerwire.CatchupResolutionResult
	Cause string
}

// WritesWitness reports whether the reader writes the pair as the registration's witness before it
// acts on it.
func (r Resolution) WritesWitness() bool {
	return r.Outcome == listenerwire.CatchupResolutionPair && (r.Row == 3 || r.Row == 4)
}

// ResolveRegistration resolves reg from ev and ev's own records (RecordsOf), as a reader that read
// the head subject whole holds them.
func ResolveRegistration(reg listenerwire.CatchupHeadRegistration, identity listenerwire.CatchupHeadIdentity, ev Evidence) Resolution {
	return ResolveRegistrationFrom(reg, identity, ev, RecordsOf(ev))
}

// ResolveRegistrationFrom gives the registration reg, whose accepted identity is identity, one pair,
// unknown or unavailable from ev and the head subject's records, by row 0 and then the first of
// rows 1 to 6 that matches. It reads only the records the rows it reaches need: rows 1 and 2 none,
// row 3 up to the registration's own record or the first current record above its revision, and
// row 4 the stream's first-record time and then from B + 1 up to the first record that carries the
// registration. A read that fails, or a record read that does not decode, is an incomplete read;
// ev.Records, ev.RecordsRead and ev.FirstRecordTime play no part.
func ResolveRegistrationFrom(reg listenerwire.CatchupHeadRegistration, identity listenerwire.CatchupHeadIdentity, ev Evidence, records Records) Resolution {
	unavailable := func(cause string) Resolution { return outcome(listenerwire.CatchupResolutionUnavailable, 0, cause) }
	if !native.ValidStreamID(identity.Origin) || Revision(identity, ev.HeadRevision) == 0 ||
		!sameIdentity(reg.Identity, ev.HeadRevision, identity, ev.HeadRevision) {
		return unavailable("missing or inconsistent accepted identity")
	}
	if identity.Revision == nil && ev.Head != nil && (ev.Head.Change.Kind != listenerwire.CatchupChangeRegistration ||
		ev.Head.Change.ID != reg.ID || !sameIdentity(ev.Head.Change.Identity, ev.HeadRevision, identity, ev.HeadRevision)) {
		return unavailable("a null accepted revision under a later change")
	}
	if reg.Witness != nil && !sameIdentity(reg.Witness.Identity, ev.HeadRevision, identity, ev.HeadRevision) {
		return unavailable("a witness of another registration identity")
	}
	if !ev.HistoryRead {
		return unavailable("an incomplete evidence read")
	}
	chain, err := selectedHistory(ev.History)
	if err != nil {
		return unavailable(err.Error())
	}
	var birth, witness pairState
	if reg.ContextRetirementPair != nil {
		birth = mapPair(chain, ev.History, reg.Stream, reg.Seq)
	}
	if reg.Witness != nil {
		witness = mapPair(chain, ev.History, reg.Witness.Stream, reg.Witness.Seq)
	}
	if witness.included && birth.included && (reg.Witness.Seq != reg.Seq || reg.Witness.Stream != reg.Stream) {
		return unavailable("an included witness and an included birth pair that differ")
	}
	// A restore or a write between the reads can mix two histories, so no row decides from them.
	if ev.Again.HeadRevision != ev.HeadRevision || ev.Again.Notifications != ev.History.Identity || ev.Again.Generation != ev.Generation {
		return outcome(listenerwire.CatchupResolutionUnavailable, 6, "the evidence changed across its reads")
	}
	if witness.included {
		return pair(1, reg.Witness.Seq, reg.Witness.Stream)
	}
	if birth.included {
		return pair(2, reg.Seq, reg.Stream)
	}
	carries := func(r Record) bool {
		return r.Head != nil && sameIdentity(r.Head.Registration.Identity, r.Revision, identity, ev.HeadRevision)
	}
	own := func(r Record) bool {
		return r.Head != nil && firstRecordOf(r.Head.Registration.Identity, r.Revision, identity, ev.HeadRevision)
	}
	ownRevision := Revision(identity, ev.HeadRevision)
	end, ended, err := scan(records, max(1, ev.FirstSeq), func(r Record) bool { return own(r) || past(r, ownRevision) })
	if err != nil {
		return unavailable("an incomplete evidence read: " + err.Error())
	}
	if ended && own(end) {
		return storedPair(chain, 3, end.Seq)
	}
	excluded := witness
	if !excluded.excluded {
		excluded = birth
	}
	if reg.Witness != nil && excluded.excluded {
		b := excluded.mapped
		if ev.FirstSeq > b+1 {
			return outcome(listenerwire.CatchupResolutionUnknown, 5, "a record above the excluded pair left the stream")
		}
		first, err := records.FirstRecordTime()
		if err != nil {
			return unavailable("an incomplete evidence read: " + err.Error())
		}
		ev.FirstRecordTime = first
		if !firstRecordHeld(ev) {
			return outcome(listenerwire.CatchupResolutionUnavailable, 6, "no record at the stream's first sequence stored less than 72 hours less S before the clock")
		}
		above, found, err := scan(records, b+1, carries)
		if err != nil {
			return unavailable("an incomplete evidence read: " + err.Error())
		}
		if found {
			return storedPair(chain, 4, above.Seq)
		}
	}
	if reg.Witness == nil && reg.ContextRetirementPair != nil && !birth.included {
		return outcome(listenerwire.CatchupResolutionUnknown, 5, "a birth pair the history does not include, and no own record")
	}
	if reg.Witness != nil && !witness.reached && !birth.reached {
		return outcome(listenerwire.CatchupResolutionUnknown, 5, "a witness and a birth pair of another lineage")
	}
	if ReadsSourceFirst(reg, ev.Head) && ev.SourceFirstRevision > ownRevision {
		return outcome(listenerwire.CatchupResolutionUnknown, 5, "the source's first current record is above the registration's own revision")
	}
	return outcome(listenerwire.CatchupResolutionUnavailable, 6, "a record that may still land decides")
}

// retainedAge is ENVOY_NOTIFICATIONS's MaxAge, after which a server removes a record by its own
// clock.
const retainedAge = 72 * time.Hour

// firstRecordHeld reports whether the record that a message get of the stream's first sequence
// found was stored less than retainedAge less S before the service's clock read after the scan.
// Only age removes a head subject's records, oldest first, so every record above it is then held
// on every server whose clock is within S of the service's for the whole scan.
func firstRecordHeld(ev Evidence) bool {
	if ev.FirstRecordTime == nil || ev.SkewMs >= uint64(retainedAge.Milliseconds()) {
		return false
	}
	return ev.Clock.Sub(*ev.FirstRecordTime) < retainedAge-time.Duration(ev.SkewMs)*time.Millisecond
}

// ReadsSourceFirst reports whether resolving reg under head can reach the fifth row's fourth way,
// the one row that reads the source's first current record (Evidence.SourceFirstRevision): a
// descriptor with neither a witness nor a birth pair, under a head that carries no lost.
func ReadsSourceFirst(reg listenerwire.CatchupHeadRegistration, head *listenerwire.CatchupContextHead) bool {
	return reg.Witness == nil && reg.ContextRetirementPair == nil && head != nil && head.Lost == ""
}

// ChangePair is the pair of the head's newest change's own record, under the identity that first
// stored it; retained is false once that record has left the stream. It reads the head subject up
// to that record or the first current record above its revision.
func ChangePair(ev Evidence, records Records) (p native.ContextRetirementPair, retained bool, err error) {
	if ev.Head == nil {
		return p, false, nil
	}
	chain, err := selectedHistory(ev.History)
	if err != nil {
		return p, false, err
	}
	change := ev.Head.Change.Identity
	own := func(r Record) bool {
		return r.Head != nil && firstRecordOf(r.Head.Change.Identity, r.Revision, change, ev.HeadRevision)
	}
	ownRevision := Revision(change, ev.HeadRevision)
	end, ended, err := scan(records, max(1, ev.FirstSeq), func(r Record) bool { return own(r) || past(r, ownRevision) })
	if err != nil || !ended || !own(end) {
		return p, false, err
	}
	return *storedPair(chain, 0, end.Seq).Pair, true, nil
}

func outcome(o listenerwire.CatchupResolutionOutcome, row uint64, cause string) Resolution {
	return Resolution{CatchupResolutionResult: listenerwire.CatchupResolutionResult{Outcome: o, Row: row}, Cause: cause}
}

func pair(row, seq uint64, stream string) Resolution {
	return Resolution{CatchupResolutionResult: listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionPair, Row: row, Pair: &native.ContextRetirementPair{Seq: seq, Stream: stream}}}
}

// Revision is id's revision, its null read as physical, the revision of the record that holds it.
func Revision(id listenerwire.CatchupHeadIdentity, physical uint64) uint64 {
	if id.Revision != nil {
		return *id.Revision
	}
	return physical
}

func sameIdentity(a listenerwire.CatchupHeadIdentity, aPhysical uint64, b listenerwire.CatchupHeadIdentity, bPhysical uint64) bool {
	return a.Origin == b.Origin && Revision(a, aPhysical) == Revision(b, bPhysical)
}

// firstRecordOf reports whether a record whose source revision is physical and whose body holds
// held is the first physical record of the logical commit want: only that record holds a null
// revision, and the stream identity in its source header plays no part.
func firstRecordOf(held listenerwire.CatchupHeadIdentity, physical uint64, want listenerwire.CatchupHeadIdentity, wantPhysical uint64) bool {
	return held.Revision == nil && held.Origin == want.Origin && physical == Revision(want, wantPhysical)
}

func selectedHistory(history listenerwire.CatchupResolutionHistory) (listenerwire.RecoveryChain, error) {
	links := make([]listenerwire.RecoveryLink, len(history.Restores))
	for i, r := range history.Restores {
		links[i] = listenerwire.RecoveryLink{RecoveryID: r.RecoveryID, From: r.PreviousStreamID, To: r.StreamID, RestoredThrough: r.RestoredThrough}
	}
	if _, err := native.RegistrationStream(history.Identity); err != nil {
		return listenerwire.RecoveryChain{}, err
	}
	return listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", history.Identity, links...)
}

type pairState struct {
	reached, included, excluded bool
	mapped                      uint64
}

// MapPair maps the pair of seq under the identity whose registration_stream is digest through the
// selected history to chain's identity: a pair names its identity only by digest, so the identity
// is found among those the history records, and reached is false for one it records none of, or
// one the history does not connect to chain's identity.
func MapPair(chain listenerwire.RecoveryChain, history listenerwire.CatchupResolutionHistory, digest string, seq uint64) (mapped uint64, reached bool) {
	named := func(id string) bool {
		stream, err := native.RegistrationStream(id)
		return err == nil && stream == digest
	}
	if named(chain.Identity) {
		return chain.Map(chain.Identity, seq)
	}
	for _, restore := range history.Restores {
		if named(restore.PreviousStreamID) {
			return chain.Map(restore.PreviousStreamID, seq)
		}
		if named(restore.StreamID) {
			return chain.Map(restore.StreamID, seq)
		}
	}
	return 0, false
}

func mapPair(chain listenerwire.RecoveryChain, history listenerwire.CatchupResolutionHistory, digest string, seq uint64) pairState {
	mapped, reached := MapPair(chain, history, digest, seq)
	return pairState{reached: reached, included: reached && mapped == seq, excluded: reached && mapped < seq, mapped: mapped}
}

// storedPair is seq's pair under the identity that first stored it. selectedHistory checked every
// identity the walk can reach, so the digest cannot fail.
func storedPair(chain listenerwire.RecoveryChain, row, seq uint64) Resolution {
	stream, _ := native.RegistrationStream(chain.FirstStored(chain.Identity, seq))
	return pair(row, seq, stream)
}
