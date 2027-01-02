package activitytimeline

import (
	"context"
	"slices"
	"time"
)

// workProof is the classifier's newest certified result of one session at the cut: its version
// and the instant through which that result can count the session's work, which is the newest
// load of its host that the result's own cut holds.
type workProof struct {
	version         uint64
	completeThrough time.Time
}

// workState is what the store's records of a set of sessions say at the cut: the newest load of
// each host committed before it, the loads of a host that had begun and had not committed, the
// batches that are committed, the files each session's newest committed reset floors, the
// classifier's certified result of each session, and the sessions whose records changed after
// the classifier measured them, which the store is measuring again.
type workState struct {
	hostThrough    map[string]time.Time
	hostHeld       map[string]time.Time
	committed      map[batchKey]bool
	floor          map[SessionKey]map[uint64]int32
	proofs         map[SessionKey]workProof
	measuringAgain map[SessionKey]bool
	loading        map[SessionKey]bool
	replaced       map[SessionKey]bool
}

type batchKey struct {
	hostRef string
	batch   int32
}

// readTimelineCut reads the state of the named sessions' records at the cut, as the prototype's
// recoverableWork candidates do: a result counts when its epoch is the classifier's newest, its
// own cuts are at most those of the newest classifier cut taken before this cut, a batch of the
// session committed before this cut under its load cut, no batch of the session under that load
// cut committed at or after this cut, every reset of the session other than a usage reset
// committed before this cut under that load cut, and no invalidation of it came at or after this
// cut or above its invalidation cut. The newest such version is the session's proof.
//
// It is the Timeline's own copy of the committed-set rule, to be replaced by the rule that the
// core package states for every reader, and by the session detail's readSessionCut for the rows
// that carry a batch.
func readTimelineCut(ctx context.Context, r *storeReader, sessions []SessionKey, cut time.Time) (workState, error) {
	state := workState{
		hostThrough: map[string]time.Time{}, hostHeld: map[string]time.Time{}, committed: map[batchKey]bool{},
		floor: map[SessionKey]map[uint64]int32{}, proofs: map[workProofKey]workProof{}, measuringAgain: map[SessionKey]bool{},
		loading: map[SessionKey]bool{}, replaced: map[SessionKey]bool{},
	}
	hostRefs := hostRefsOf(sessions)
	if len(sessions) == 0 {
		return state, nil
	}
	if err := r.check(ctx); err != nil {
		return state, err
	}
	loads, err := r.views.Loads(ctx, r.scope, hostRefs)
	if err != nil {
		return state, err
	}
	blocks := map[batchKey]int64{}
	loadedAt := map[batchKey]time.Time{}
	for _, load := range loads {
		key := batchKey{hostRef: load.HostRef, batch: load.Batch}
		blocks[key] = load.LoadBlock
		loadedAt[key] = load.LoadedAt
		if !load.LoadedAt.Before(cut) {
			continue
		}
		state.committed[key] = true
		if through, held := state.hostThrough[load.HostRef]; !held || load.LoadedAt.After(through) {
			state.hostThrough[load.HostRef] = load.LoadedAt
		}
	}
	if err := r.check(ctx); err != nil {
		return state, err
	}
	starts, err := r.views.LoadStarts(ctx, r.scope, hostRefs)
	if err != nil {
		return state, err
	}
	for _, start := range starts {
		key := batchKey{hostRef: start.HostRef, batch: start.Batch}
		if _, loaded := blocks[key]; loaded {
			continue
		}
		if since, held := state.hostHeld[start.HostRef]; !held || start.StartedAt.Before(since) {
			state.hostHeld[start.HostRef] = start.StartedAt
		}
	}
	batches, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]SessionBatchRow, error) {
		return r.views.SessionBatches(ctx, r.scope, keys)
	})
	if err != nil {
		return state, err
	}
	resets, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]SessionResetRow, error) {
		return r.views.SessionResets(ctx, r.scope, keys)
	})
	if err != nil {
		return state, err
	}
	invalidations, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]SessionInvalidationRow, error) {
		return r.views.SessionInvalidations(ctx, r.scope, keys)
	})
	if err != nil {
		return state, err
	}
	sets, err := byPairs(ctx, r, sessions, func(ctx context.Context, keys []SessionKey) ([]StateSetRow, error) {
		return r.views.StateSets(ctx, r.scope, keys)
	})
	if err != nil {
		return state, err
	}
	if err := r.check(ctx); err != nil {
		return state, err
	}
	cuts, err := r.views.IntervalCuts(ctx)
	if err != nil {
		return state, err
	}
	if err := r.check(ctx); err != nil {
		return state, err
	}
	epochs, err := r.views.IntervalEpochs(ctx)
	if err != nil {
		return state, err
	}
	state.read(sessions, cut, blocks, loadedAt, batches, resets, invalidations, sets, cuts, epochs)
	return state, nil
}

type workProofKey = SessionKey

// read states what the rows say of each session at the cut.
func (s *workState) read(sessions []SessionKey, cut time.Time, blocks map[batchKey]int64, loadedAt map[batchKey]time.Time,
	batches []SessionBatchRow, resets []SessionResetRow, invalidations []SessionInvalidationRow,
	sets []StateSetRow, cuts []IntervalCutRow, epochs []IntervalEpochRow) {
	epoch := uint32(0)
	for _, row := range epochs {
		epoch = max(epoch, row.Epoch)
	}
	var observed *IntervalCutRow
	for i, row := range cuts {
		if row.TakenAt.Before(cut) && (observed == nil || row.TakenAt.After(observed.TakenAt)) {
			observed = &cuts[i]
		}
	}
	sessionBatches := map[SessionKey][]int32{}
	for _, row := range batches {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		sessionBatches[key] = append(sessionBatches[key], row.Batch)
	}
	for _, key := range sessions {
		committed := false
		for _, batch := range sessionBatches[key] {
			if s.committed[batchKey{hostRef: key.HostRef, batch: batch}] {
				committed = true
				break
			}
		}
		if !committed {
			s.loading[key] = true
		}
	}
	type resetState struct {
		block       int64
		uncommitted bool
	}
	resetOf := map[SessionKey]*resetState{}
	for _, row := range resets {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		batch := batchKey{hostRef: row.HostRef, batch: row.Batch}
		if s.floor[key] == nil {
			s.floor[key] = map[uint64]int32{}
		}
		if row.Scope != nil && *row.Scope == "usage" {
			continue
		}
		if at, loaded := loadedAt[batch]; loaded && at.Before(cut) && row.Batch > s.floor[key][row.RawFileHash] {
			s.floor[key][row.RawFileHash] = row.Batch
		}
		r := resetOf[key]
		if r == nil {
			r = &resetState{}
			resetOf[key] = r
		}
		at, loaded := loadedAt[batch]
		if !loaded || !at.Before(cut) {
			r.uncommitted = true
			s.replaced[key] = true
			continue
		}
		r.block = max(r.block, blocks[batch])
	}
	type invalidationState struct {
		block  int64
		future bool
	}
	invalOf := map[SessionKey]*invalidationState{}
	for _, row := range invalidations {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		v := invalOf[key]
		if v == nil {
			v = &invalidationState{}
			invalOf[key] = v
		}
		if !row.At.Before(cut) {
			v.future = true
			continue
		}
		v.block = max(v.block, row.InvalBlock)
	}
	for _, set := range sets {
		key := SessionKey{HostRef: set.HostRef, SessionID: set.SessionID}
		if set.Outcome != "ok" || set.Epoch != epoch || observed == nil {
			continue
		}
		if set.CutLoads > observed.CutLoads || set.CutInval > observed.CutInval {
			continue
		}
		if r := resetOf[key]; r != nil && (r.uncommitted || set.CutLoads < r.block) {
			s.measuringAgain[key] = true
			continue
		}
		if v := invalOf[key]; v != nil && (v.future || set.CutInval < v.block) {
			continue
		}
		before, after := false, false
		for _, batch := range sessionBatches[key] {
			b := batchKey{hostRef: key.HostRef, batch: batch}
			block, loaded := blocks[b]
			if !loaded || block > set.CutLoads {
				continue
			}
			if loadedAt[b].Before(cut) {
				before = true
			} else {
				after = true
			}
		}
		if !before || after {
			continue
		}
		if held, proved := s.proofs[key]; proved && held.version >= set.Version {
			continue
		}
		s.proofs[key] = workProof{version: set.Version, completeThrough: frontierOf(key.HostRef, set.CutLoads, blocks, loadedAt)}
	}
}

// frontierOf is the newest load of the host that the classifier's own load cut holds: the
// instant through which its result can count a session's work.
func frontierOf(hostRef string, cutLoads int64, blocks map[batchKey]int64, loadedAt map[batchKey]time.Time) time.Time {
	var frontier time.Time
	for key, block := range blocks {
		if key.hostRef != hostRef || block > cutLoads {
			continue
		}
		if at := loadedAt[key]; at.After(frontier) {
			frontier = at
		}
	}
	return frontier
}

// committedCompactions keeps the compactions whose batch a load committed before the cut and
// whose file no newer committed batch of the session reset, as the session detail's cut does.
func committedCompactions(rows []SessionCompaction, state workState) []SessionCompaction {
	return slices.DeleteFunc(slices.Clone(rows), func(row SessionCompaction) bool {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		if !state.committed[batchKey{hostRef: row.HostRef, batch: row.Batch}] {
			return true
		}
		floor, held := state.floor[key][row.RawFileHash]
		return held && row.Batch < floor
	})
}
