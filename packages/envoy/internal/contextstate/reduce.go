package contextstate

import "github.com/sjawhar/envoy/listenerwire"

// OwnRecord reports whether head, held at revision physical, is the record at which its newest
// change took effect: no loss mark and no collection record, and a change identity whose revision
// is null or names physical itself. Every rewrite of a head names the revision of the commit it
// repeats, so a confirmation, a witness record, a collection record and a replay take no effect of
// their own, the first one a subject still holds of an earlier commit included.
func OwnRecord(head *listenerwire.CatchupContextHead, physical uint64) bool {
	return head != nil && head.Lost == "" && head.Collect == nil && Revision(head.Change.Identity, physical) == physical
}

// Reducer applies a head subject's records in order. A record takes effect only when it is its
// change's own record (OwnRecord) and its change's identity differs from the change in force, so a
// physical replay of an own record takes no effect either.
type Reducer struct {
	current listenerwire.CatchupResolutionRecord
}

// Apply reports whether record took effect.
func (r *Reducer) Apply(record listenerwire.CatchupResolutionRecord) bool {
	if record.Corrupt || !OwnRecord(record.Head, record.Revision) {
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
