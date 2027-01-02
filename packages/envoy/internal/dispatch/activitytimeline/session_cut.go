package activitytimeline

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

type hostBatch struct {
	hostRef string
	batch   int32
}

type sessionFile struct {
	key  SessionKey
	file uint64
}

type loadCommit struct {
	block    int64
	loadedAt time.Time
}

type cutRows struct {
	loads         []LoadRow
	batches       []SessionBatchRow
	resets        []SessionResetRow
	invalidations []SessionInvalidationRow
	cuts          []IntervalCutRow
	epochs        []IntervalEpochRow
}

type sessionCut struct {
	at            time.Time
	rows          cutRows
	loads         map[hostBatch]loadCommit
	hostCommits   map[string][]loadCommit
	batches       map[SessionKey][]int32
	floors        map[sessionFile]int32
	resets        map[SessionKey][]SessionResetRow
	invalidations map[SessionKey][]SessionInvalidationRow
	epoch         *uint32
	cutLoads      *int64
	cutInval      *int64
}

// readSessionCut reads the store's commits of the sessions the keys name at the cut: the loads of
// their hostRefs, the batches that name them, their resets and invalidations, and the cuts and
// epochs of the classifier. Every row of another view counts at the cut only as the sessionCut
// says.
func readSessionCut(ctx context.Context, views Views, scope activity.Scope, keys []SessionKey, at time.Time) (sessionCut, error) {
	var rows cutRows
	var hostRefs []string
	for _, key := range keys {
		if !slices.Contains(hostRefs, key.HostRef) {
			hostRefs = append(hostRefs, key.HostRef)
		}
	}
	slices.Sort(hostRefs)
	var err error
	if rows.loads, err = views.Loads(ctx, scope, hostRefs); err != nil {
		return sessionCut{}, err
	}
	for start := 0; start < len(keys); start += MaxViewPairs {
		chunk := keys[start:min(start+MaxViewPairs, len(keys))]
		batches, err := views.SessionBatches(ctx, scope, chunk)
		if err != nil {
			return sessionCut{}, err
		}
		resets, err := views.SessionResets(ctx, scope, chunk)
		if err != nil {
			return sessionCut{}, err
		}
		invalidations, err := views.SessionInvalidations(ctx, scope, chunk)
		if err != nil {
			return sessionCut{}, err
		}
		rows.batches = append(rows.batches, batches...)
		rows.resets = append(rows.resets, resets...)
		rows.invalidations = append(rows.invalidations, invalidations...)
	}
	if rows.cuts, err = views.IntervalCuts(ctx); err != nil {
		return sessionCut{}, err
	}
	if rows.epochs, err = views.IntervalEpochs(ctx); err != nil {
		return sessionCut{}, err
	}
	return newSessionCut(at, rows), nil
}

func (c sessionCut) with(other sessionCut) sessionCut {
	rows := c.rows
	rows.loads = append(slices.Clip(rows.loads), other.rows.loads...)
	rows.batches = append(slices.Clip(rows.batches), other.rows.batches...)
	rows.resets = append(slices.Clip(rows.resets), other.rows.resets...)
	rows.invalidations = append(slices.Clip(rows.invalidations), other.rows.invalidations...)
	return newSessionCut(c.at, rows)
}

type rowAtCut struct {
	row   SessionRow
	kept  bool
	state string
}

// Row is the newest row of the session that the cut holds, and why the cut holds none, or holds
// one a later batch replaced: ReasonRowsLoading when no batch the cut holds wrote a row of it,
// ReasonNoSessionRow when one names it and wrote no row, and ReasonRowsReplaced when the store
// holds a later row than the batch that names it, or reset it in a later batch.
func (c sessionCut) Row(key SessionKey, rows []SessionRow) rowAtCut {
	var at rowAtCut
	newer := 0
	for _, row := range rows {
		if row.HostRef != key.HostRef || row.SessionID != key.SessionID {
			continue
		}
		if !c.Committed(row.HostRef, row.Batch) {
			newer++
			continue
		}
		if !at.kept || row.Batch > at.row.Batch {
			at.row, at.kept = row, true
		}
	}
	named, isNamed := c.Named(key)
	differ := !at.kept || !isNamed || at.row.Batch != named
	switch {
	case differ && isNamed && (newer > 0 || c.lateResets(key) > 0), differ && at.kept && newer > 0:
		at.state = ReasonRowsReplaced
	case !at.kept && isNamed:
		at.state = ReasonNoSessionRow
	case !at.kept:
		at.state = ReasonRowsLoading
	}
	return at
}

func newSessionCut(at time.Time, rows cutRows) sessionCut {
	c := sessionCut{
		at:            at,
		rows:          rows,
		loads:         map[hostBatch]loadCommit{},
		hostCommits:   map[string][]loadCommit{},
		batches:       map[SessionKey][]int32{},
		floors:        map[sessionFile]int32{},
		resets:        map[SessionKey][]SessionResetRow{},
		invalidations: map[SessionKey][]SessionInvalidationRow{},
	}
	for _, load := range rows.loads {
		key := hostBatch{load.HostRef, load.Batch}
		if current, seen := c.loads[key]; !seen || load.LoadedAt.Before(current.loadedAt) {
			c.loads[key] = loadCommit{block: load.LoadBlock, loadedAt: load.LoadedAt}
		}
	}
	for key, load := range c.loads {
		if load.loadedAt.Before(at) {
			c.hostCommits[key.hostRef] = append(c.hostCommits[key.hostRef], load)
		}
	}
	for _, row := range rows.batches {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		if !slices.Contains(c.batches[key], row.Batch) {
			c.batches[key] = append(c.batches[key], row.Batch)
		}
	}
	for _, row := range rows.resets {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		c.resets[key] = append(c.resets[key], row)
		if row.Scope == nil && c.Committed(row.HostRef, row.Batch) {
			file := sessionFile{key, row.RawFileHash}
			c.floors[file] = max(c.floors[file], row.Batch)
		}
	}
	for _, row := range rows.invalidations {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		c.invalidations[key] = append(c.invalidations[key], row)
	}
	for _, row := range rows.epochs {
		if c.epoch == nil || row.Epoch > *c.epoch {
			c.epoch = new(row.Epoch)
		}
	}
	var taken time.Time
	for _, row := range rows.cuts {
		if row.TakenAt.Before(at) && (c.cutLoads == nil || row.TakenAt.After(taken)) {
			taken, c.cutLoads, c.cutInval = row.TakenAt, new(row.CutLoads), new(row.CutInval)
		}
	}
	return c
}

// Committed reports whether a load of the host's batch ended before the cut.
func (c sessionCut) Committed(host string, batch int32) bool {
	load, loaded := c.loads[hostBatch{host, batch}]
	return loaded && load.loadedAt.Before(c.at)
}

// Floor is the newest batch before the cut that reset the session's file, or 0.
func (c sessionCut) Floor(key SessionKey, rawFile uint64) int32 {
	return c.floors[sessionFile{key, rawFile}]
}

// Named is the newest batch before the cut that names the session.
func (c sessionCut) Named(key SessionKey) (int32, bool) {
	var named int32
	found := false
	for _, batch := range c.batches[key] {
		if c.Committed(key.HostRef, batch) && (!found || batch > named) {
			named, found = batch, true
		}
	}
	return named, found
}

// Changed reports whether the store reset the session in a batch the cut does not hold, or
// invalidated it at or after the cut.
func (c sessionCut) Changed(key SessionKey) bool {
	return c.lateResets(key) > 0 || slices.ContainsFunc(c.invalidations[key], func(row SessionInvalidationRow) bool {
		return !row.At.Before(c.at)
	})
}

func (c sessionCut) lateResets(key SessionKey) int {
	n := 0
	for _, row := range c.resets[key] {
		if (row.Scope == nil || *row.Scope != "usage") && !c.Committed(row.HostRef, row.Batch) {
			n++
		}
	}
	return n
}

// Set is the newest set of the classifier that the cut holds for the session, and the instant
// through which the loads it was taken at hold the session: the set of the active epoch taken at a
// cut of the classifier before this cut, after every committed batch of the session it covers and
// every reset and invalidation of it, with no load it covers ending at or after the cut.
func (c sessionCut) Set(key SessionKey, sets []StateSetRow) (StateSetRow, time.Time, bool) {
	if c.epoch == nil || c.cutLoads == nil || len(c.hostCommits[key.HostRef]) == 0 {
		return StateSetRow{}, time.Time{}, false
	}
	var commits []loadCommit
	for _, batch := range c.batches[key] {
		if load, loaded := c.loads[hostBatch{key.HostRef, batch}]; loaded {
			commits = append(commits, load)
		}
	}
	var resetBlock *int64
	for _, row := range c.resets[key] {
		if row.Scope != nil && *row.Scope == "usage" {
			continue
		}
		load, loaded := c.loads[hostBatch{row.HostRef, row.Batch}]
		if !loaded || !load.loadedAt.Before(c.at) {
			return StateSetRow{}, time.Time{}, false
		}
		if resetBlock == nil || load.block > *resetBlock {
			resetBlock = new(load.block)
		}
	}
	var invalBlock *int64
	for _, row := range c.invalidations[key] {
		if !row.At.Before(c.at) {
			return StateSetRow{}, time.Time{}, false
		}
		if invalBlock == nil || row.InvalBlock > *invalBlock {
			invalBlock = new(row.InvalBlock)
		}
	}
	var chosen StateSetRow
	found := false
	for _, set := range sets {
		if set.HostRef != key.HostRef || set.SessionID != key.SessionID || set.Outcome != CountedOutcome || set.Epoch != *c.epoch ||
			set.CutLoads > *c.cutLoads || set.CutInval > *c.cutInval ||
			(resetBlock != nil && set.CutLoads < *resetBlock) || (invalBlock != nil && set.CutInval < *invalBlock) {
			continue
		}
		before, after := false, false
		for _, load := range commits {
			if load.block <= set.CutLoads {
				before = before || load.loadedAt.Before(c.at)
				after = after || !load.loadedAt.Before(c.at)
			}
		}
		if before && !after && (!found || set.Version > chosen.Version) {
			chosen, found = set, true
		}
	}
	if !found {
		return StateSetRow{}, time.Time{}, false
	}
	var frontier time.Time
	for _, load := range c.hostCommits[key.HostRef] {
		if load.block <= chosen.CutLoads && load.loadedAt.After(frontier) {
			frontier = load.loadedAt
		}
	}
	return chosen, frontier, true
}
