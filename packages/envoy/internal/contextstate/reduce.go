package contextstate

import "github.com/sjawhar/envoy/listenerwire"

// Reducer applies a head subject's records in order. A record takes effect only when its change's
// identity differs from the change in force, so confirmations, witness records, collection
// records and physical replays repeat a change and take no effect of their own.
type Reducer struct {
	current listenerwire.CatchupResolutionRecord
}

// Apply reports whether record took effect.
func (r *Reducer) Apply(record listenerwire.CatchupResolutionRecord) bool {
	if record.Corrupt || record.Head == nil || record.Head.Lost != "" {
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
