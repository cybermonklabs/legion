package contextstate

import "github.com/sjawhar/envoy/listenerwire"

// OwnRecord reports whether head, held at revision physical, is the record its newest change was
// first written as: no collection record, and a change revision that is null. Every rewrite of a
// head names the revision of the commit it repeats, so a confirmation, a witness record, a loss mark,
// a collection record and a replay are never the commit's own record, though the reducer can take
// one as the change in force. A named revision equal to physical decides nothing: a restore of the
// bucket reuses revisions, so it can write a loss mark at the very revision the mark names. A lost
// member does not decide it either: a commit keeps the lost member it finds, as a retirement over a
// lost head does.
func OwnRecord(head *listenerwire.CatchupContextHead, physical uint64) bool {
	return head != nil && head.Collect == nil && head.Change.Identity.Revision == nil
}

// Reducer applies a head subject's records in order. A record takes effect when its change's
// identity differs from the change in force, so a confirmation, a witness record or a replay that a
// restore left without its change's own record takes effect at its own position, and every later
// repeat of that identity takes none. A loss mark and a collection record carry no application of
// their own, and an undecoded record or one with no head value shows none. A record that carries
// lost is a loss mark unless it is its change's own record (OwnRecord): a commit keeps the lost
// member it finds, as a retirement over a lost head does, and takes effect.
type Reducer struct {
	current listenerwire.CatchupResolutionRecord
}

// Apply reports whether record took effect.
func (r *Reducer) Apply(record listenerwire.CatchupResolutionRecord) bool {
	if record.Corrupt || record.Head == nil || record.Head.Collect != nil || record.Head.Lost != "" && !OwnRecord(record.Head, record.Revision) {
		return false
	}
	if r.current.Head != nil && sameIdentity(record.Head.Change.Identity, record.Revision, r.current.Head.Change.Identity, r.current.Revision) {
		return false
	}
	r.current = record
	return true
}

// InForce is the record in force, false before any record took effect.
func (r *Reducer) InForce() (listenerwire.CatchupResolutionRecord, bool) {
	return r.current, r.current.Head != nil
}

// InForceAt is the record in force at seq among records, in sequence order.
func InForceAt(records []listenerwire.CatchupResolutionRecord, seq uint64) (listenerwire.CatchupResolutionRecord, bool) {
	var reducer Reducer
	for _, record := range records {
		if record.Seq > seq {
			break
		}
		reducer.Apply(record)
	}
	return reducer.InForce()
}
