package activity

import (
	"context"
	"errors"
	"sort"
	"time"
)

// ErrNotConfigured means that the deployment sets no telemetry reader, so no figure the store
// alone gives can be read. A reader answers such a figure as null beside an Unknown with
// ReasonNotConfigured.
var ErrNotConfigured = errors.New("activity: the deployment sets no telemetry reader")

// ErrNoRecheck means that the Read carries no Recheck. Every store read of a request is made
// under the viewer's access of that moment, so a read without a Recheck is refused rather than
// made with the access of an earlier moment.
var ErrNoRecheck = errors.New("activity: the read carries no Recheck of the viewer's access")

// The store views the cut reads. Each is a row view of the activity set, which publishes rows of
// one source table with the visibility rule applied and no content in them. A read by issue names
// no view of the experiment set: those wait on the store's access proof, and a read by issue never
// waits with them.
const (
	// ViewLoads is the view of the batches that landed, with the block that holds each (V0a).
	ViewLoads = "events.activity_loads_public"
	// ViewLoadStarts is the view of the batches whose load began (V0b).
	ViewLoadStarts = "events.activity_load_starts_public"
	// ViewHostInvalidations is the view of the invalidations of a host that name no session (V0c).
	ViewHostInvalidations = "events.activity_host_invalidations_public"
	// ViewSessionBatches is the view of the batches that wrote each session (V1b).
	ViewSessionBatches = "events.activity_session_batches_public"
	// ViewSessionResets is the view of the resets of each session's files (V1c).
	ViewSessionResets = "events.activity_session_resets_public"
	// ViewSessionInvalidations is the view of the invalidations of each session (V1d).
	ViewSessionInvalidations = "events.activity_session_invalidations_public"
)

// CutViewNames are the store views Cut reads, in the order it reads them.
func CutViewNames() []string {
	return []string{ViewLoads, ViewLoadStarts, ViewHostInvalidations, ViewSessionBatches,
		ViewSessionResets, ViewSessionInvalidations}
}

// Pair names one session of one host, as the store's session views take them. HostRef is the
// host reference the views carry, never the host's name.
type Pair struct {
	HostRef   string
	SessionID string
}

// LoadRow is one row of the store's public load view: a batch of one host, when it landed, the
// block that holds it. The view answers every row of a batch, so the row of the greatest block is
// the one that stands.
type LoadRow struct {
	HostRef   string
	Batch     int32
	LoadedAt  time.Time
	LoadBlock int64
}

// LoadStartRow is one row of the store's public load-start view: a batch of one host whose load
// began. A batch that has a start and no load is still landing at the cut.
type LoadStartRow struct {
	HostRef   string
	Batch     int32
	StartedAt time.Time
}

// HostInvalidationRow is one row of the store's public host invalidation view: an invalidation of
// one host with no session of its own, and the block that holds it.
type HostInvalidationRow struct {
	HostRef    string
	At         time.Time
	InvalBlock int64
}

// SessionBatchRow is one row of the store's public session batch view: a batch of one host that
// wrote a session. A committed batch that names a session proves the session at the cut even
// where no transcript row of it is present.
type SessionBatchRow struct {
	HostRef   string
	Batch     int32
	SessionID string
}

// SessionResetRow is one row of the store's public session reset view: a reset of one file of a
// session in one batch. Scope is nil for a whole reset, and a reset whose scope is usage changes
// no transcript row.
type SessionResetRow struct {
	HostRef     string
	Batch       int32
	SessionID   string
	RawFileHash uint64
	Scope       *string
}

// SessionInvalidationRow is one row of the store's public session invalidation view: an
// invalidation of one session, when it was made, what made it and the block that holds it.
type SessionInvalidationRow struct {
	HostRef    string
	SessionID  string
	At         time.Time
	Source     string
	InvalBlock int64
}

// CutViews is the part of Store that Cut reads: the loads, the load starts and the host
// invalidations of the hosts, and the batches, the resets and the invalidations of the pairs.
// Every read binds the Scope it is given, and answers nothing for an empty host or pair list.
type CutViews interface {
	Loads(ctx context.Context, scope Scope, hostRefs []string) ([]LoadRow, error)
	LoadStarts(ctx context.Context, scope Scope, hostRefs []string) ([]LoadStartRow, error)
	HostInvalidations(ctx context.Context, scope Scope, hostRefs []string) ([]HostInvalidationRow, error)
	SessionBatches(ctx context.Context, scope Scope, pairs []Pair) ([]SessionBatchRow, error)
	SessionResets(ctx context.Context, scope Scope, pairs []Pair) ([]SessionResetRow, error)
	SessionInvalidations(ctx context.Context, scope Scope, pairs []Pair) ([]SessionInvalidationRow, error)
}

// RowState is what the cut proves about the transcript row of one session: the reader's rows of
// that session, read against the committed batches, are exact, approximate, replaced, rowless or
// absent.
type RowState string

const (
	// RowExact is a session whose newest present row is of a committed batch, and either no row
	// outside the cut is present or that batch is the newest committed batch that names it. Its
	// values are the values at the cut.
	RowExact RowState = "exact"
	// RowApproximate is a session that has a committed row and a row of a batch the cut did not
	// commit, where the committed row is not of the newest batch that names it. A later batch may
	// have rewritten the row, so its values are approximate.
	RowApproximate RowState = "approximate"
	// RowReplaced is a session whose every present row is of a batch the cut did not commit, while
	// a committed batch names it. The session exists at the cut and has no values.
	RowReplaced RowState = "replaced"
	// RowRowless is a session that a committed batch names and that has no row at all: a reset, or
	// a batch that wrote only its messages or its calls. It has no values.
	RowRowless RowState = "rowless"
	// RowAbsent is a session that no committed batch names and that has no row of a committed
	// batch. The cut proves nothing about it, so a reader states it as unknown, never as missing.
	RowAbsent RowState = "absent"
)

// LoadCommit is one load row of the store: the block that holds it and when it landed. The cut
// keeps them so that a reader of kept work asks the cut how far a proof's block is covered
// instead of reading the load rows again.
type LoadCommit struct {
	Block    int64
	LoadedAt time.Time
}

// HostCut is what the cut says about one host reference: the newest load committed at the cut with
// its block, how many of its batches began to land before the cut and have not landed, and its own
// invalidations, which name no session, the newest block and how many are at or after the cut.
// Behind says that the host's coverage above the cut is incomplete, which is a fact of the host
// and not of any one session: a session states its own landing loads and invalidations itself.
type HostCut struct {
	HostRef             string
	NewestLoad          time.Time
	NewestLoadBlock     int64
	Committed           int
	Landing             int
	NewestInvalidation  int64
	FutureInvalidations int
}

// Behind says that the host has a load still landing or an invalidation at or after the cut, so a
// figure read of its sessions may change.
func (h HostCut) Behind() bool { return h.Landing > 0 || h.FutureInvalidations > 0 }

// SessionCut is what the cut says about one session: the newest committed batch that names it,
// how many batches wrote it and how many of those the cut does not prove, the newest block of its
// committed loads, whether one of its batches is still landing, the newest block of a reset that
// changes its rows with how many of those the cut does not prove, and the newest block of its
// invalidations with how many are at or after the cut. Named is nil for a session that no
// committed batch names.
type SessionCut struct {
	Pair
	Named               *int32
	Batches             int
	UnprovenBatches     int
	NewestLoadBlock     int64
	Landing             bool
	ResetFloor          int64
	UnprovenResets      int
	NewestInvalidation  int64
	FutureInvalidations int
	Commits             []LoadCommit
}

// Settled says that the cut proves the session and every write of it: a committed batch names it,
// no batch or reset of it is unproven, none of its batches is still landing, and no invalidation
// of it is at or after the cut. A figure read of a session that is not settled may change, and
// its reader states that instead of a number.
func (s SessionCut) Settled() bool {
	return s.Named != nil && s.UnprovenBatches == 0 && s.UnprovenResets == 0 && !s.Landing &&
		s.FutureInvalidations == 0
}

// Unknown is the claim beside a figure of a session the cut does not settle, and nil for one it
// settles. The reason is ReasonSourceBehind, and the detail says which of the four causes stands.
func (s SessionCut) Unknown() *Unknown {
	switch {
	case s.Named == nil:
		return NewUnknown(ReasonSourceBehind, "no batch that landed before the cut names the session")
	case s.Landing:
		return NewUnknown(ReasonSourceBehind, "a load of one of the session's own batches is still landing at the cut")
	case s.UnprovenBatches > 0:
		return NewUnknown(ReasonSourceBehind, "a batch that wrote the session did not land before the cut")
	case s.UnprovenResets > 0:
		return NewUnknown(ReasonSourceBehind, "a reset of the session did not land before the cut")
	case s.FutureInvalidations > 0:
		return NewUnknown(ReasonSourceBehind, "the session was invalidated at or after the cut")
	}
	return nil
}

// Committed is the committed set at one moment: the batches whose load landed before it, what the
// cut proves about each host and each session asked for, and the Scope of the last access check
// the cut made. Every reader of transcript rows reads it through Cut and writes no rule of its
// own.
type Committed struct {
	At       time.Time
	Scope    Scope
	HostRefs []string
	Pairs    []Pair
	loads    map[loadKey]LoadRow
	rows     map[loadKey][]LoadCommit
	commits  map[string][]LoadCommit
	landing  map[loadKey]bool
	hosts    map[string]HostCut
	sessions map[Pair]SessionCut
}

// Frontier is the newest committed load of the host reference at or below the block a kept proof
// was taken at, and the zero time when no committed load of it stands at or below that block. It
// is how far a figure that a proof at cutLoads answers is complete, so a reader of kept work
// reads no load row of its own.
func (c *Committed) Frontier(hostRef string, cutLoads int64) time.Time {
	newest := time.Time{}
	for _, commit := range c.commits[hostRef] {
		if commit.Block > cutLoads {
			continue
		}
		if commit.LoadedAt.After(newest) {
			newest = commit.LoadedAt
		}
	}
	return newest
}

// Recoverable says that a result a session kept at the block cutLoads still stands at the cut: a
// load at or below that block landed before the cut, and no load at or below it lands at or after
// it. A reader of kept work takes this instead of Settled, which refuses every write the cut does
// not prove, among them the ones the kept result was taken before.
func (c *Committed) Recoverable(pair Pair, cutLoads int64) bool {
	proved := false
	for _, commit := range c.Session(pair).Commits {
		if commit.Block > cutLoads {
			continue
		}
		if commit.LoadedAt.Before(c.At) {
			proved = true
			continue
		}
		return false
	}
	return proved
}

// Holds says that the batch of the host landed before the cut. A batch with no load, or with a
// load at or after the cut, is not in the committed set.
func (c *Committed) Holds(hostRef string, batch int32) bool {
	_, ok := c.loads[batchKey(hostRef, batch)]
	return ok
}

// LoadedAt is when the batch of the host landed, and false for a batch the cut does not hold.
func (c *Committed) LoadedAt(hostRef string, batch int32) (time.Time, bool) {
	row, ok := c.loads[batchKey(hostRef, batch)]
	return row.LoadedAt, ok
}

// Host is what the cut says about the host, and the zero HostCut for a host it read nothing of.
func (c *Committed) Host(hostRef string) HostCut {
	if cut, ok := c.hosts[hostRef]; ok {
		return cut
	}
	return HostCut{HostRef: hostRef}
}

// Session is what the cut says about the session, and the zero SessionCut for a pair it read
// nothing of.
func (c *Committed) Session(pair Pair) SessionCut {
	if cut, ok := c.sessions[pair]; ok {
		return cut
	}
	return SessionCut{Pair: pair}
}

// RowState reads the batches of the reader's own rows of one session against the cut: which of
// them the cut holds, and whether the newest it holds is the newest committed batch that names
// the session. Pass every batch that has a row, in any order.
func (c *Committed) RowState(pair Pair, batches []int32) RowState {
	kept, hasKept := int32(0), false
	newer := 0
	for _, batch := range batches {
		if !c.Holds(pair.HostRef, batch) {
			newer++
			continue
		}
		if !hasKept || batch > kept {
			kept, hasKept = batch, true
		}
	}
	named := c.Session(pair).Named
	switch {
	case hasKept && (newer == 0 || (named != nil && kept == *named)):
		return RowExact
	case hasKept:
		return RowApproximate
	case named == nil:
		return RowAbsent
	case newer > 0:
		return RowReplaced
	default:
		return RowRowless
	}
}

// Cut reads the committed set at read.Now: the loads, the load starts and the host invalidations
// of the hosts of the pairs, and the batches, the resets and the invalidations of the pairs
// themselves. A batch is committed when its load landed before read.Now, exactly, so a load at
// read.Now is outside the cut. The viewer's access is read again before each further read of the
// store and once after the last one, and a viewer who loses the project answers ErrOutOfReach.
// Without a store it answers ErrNotConfigured, and without a Recheck ErrNoRecheck.
func Cut(ctx context.Context, read Read, pairs []Pair) (*Committed, error) {
	if read.Recheck == nil {
		return nil, ErrNoRecheck
	}
	if read.Store == nil {
		return nil, ErrNotConfigured
	}
	asked := uniquePairs(pairs)
	hostRefs := hostRefsOf(asked)
	committed := &Committed{
		At:       read.Now,
		Scope:    read.Scope,
		HostRefs: hostRefs,
		Pairs:    asked,
		loads:    map[loadKey]LoadRow{},
		rows:     map[loadKey][]LoadCommit{},
		commits:  map[string][]LoadCommit{},
		landing:  map[loadKey]bool{},
		hosts:    map[string]HostCut{},
		sessions: map[Pair]SessionCut{},
	}
	if len(asked) == 0 {
		return committed, nil
	}
	scope := read.Scope
	next := func() error {
		rechecked, err := read.Recheck(ctx)
		if err != nil {
			return err
		}
		scope = rechecked
		committed.Scope = rechecked
		return nil
	}

	if err := next(); err != nil {
		return nil, err
	}
	loads, err := read.Store.Loads(ctx, scope, hostRefs)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}
	starts, err := read.Store.LoadStarts(ctx, scope, hostRefs)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}
	hostInvalidations, err := read.Store.HostInvalidations(ctx, scope, hostRefs)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}
	batches, err := read.Store.SessionBatches(ctx, scope, asked)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}
	resets, err := read.Store.SessionResets(ctx, scope, asked)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}
	invalidations, err := read.Store.SessionInvalidations(ctx, scope, asked)
	if err != nil {
		return nil, err
	}
	if err := next(); err != nil {
		return nil, err
	}

	committed.readLoads(loads)
	committed.readHosts(starts, hostInvalidations)
	committed.readSessions(asked, batches, resets, invalidations)
	return committed, nil
}

func (c *Committed) readLoads(loads []LoadRow) {
	newest := map[loadKey]LoadRow{}
	for _, row := range loads {
		key := batchKey(row.HostRef, row.Batch)
		c.rows[key] = append(c.rows[key], LoadCommit{Block: row.LoadBlock, LoadedAt: row.LoadedAt})
		if row.LoadedAt.Before(c.At) {
			c.commits[row.HostRef] = append(c.commits[row.HostRef],
				LoadCommit{Block: row.LoadBlock, LoadedAt: row.LoadedAt})
		}
		if stood, ok := newest[key]; ok && stood.LoadBlock >= row.LoadBlock {
			continue
		}
		newest[key] = row
	}
	for key, row := range newest {
		if !row.LoadedAt.Before(c.At) {
			continue
		}
		c.loads[key] = row
		cut := c.hosts[row.HostRef]
		cut.HostRef = row.HostRef
		cut.Committed++
		if row.LoadedAt.After(cut.NewestLoad) {
			cut.NewestLoad = row.LoadedAt
		}
		if row.LoadBlock > cut.NewestLoadBlock {
			cut.NewestLoadBlock = row.LoadBlock
		}
		c.hosts[row.HostRef] = cut
	}
}

func (c *Committed) readHosts(starts []LoadStartRow, invalidations []HostInvalidationRow) {
	for _, row := range starts {
		key := batchKey(row.HostRef, row.Batch)
		if _, ok := c.loads[key]; ok {
			continue
		}
		if c.landing[key] || !row.StartedAt.Before(c.At) {
			continue
		}
		c.landing[key] = true
		cut := c.hosts[row.HostRef]
		cut.HostRef = row.HostRef
		cut.Landing++
		c.hosts[row.HostRef] = cut
	}
	for _, row := range invalidations {
		cut := c.hosts[row.HostRef]
		cut.HostRef = row.HostRef
		if row.InvalBlock > cut.NewestInvalidation {
			cut.NewestInvalidation = row.InvalBlock
		}
		if !row.At.Before(c.At) {
			cut.FutureInvalidations++
		}
		c.hosts[row.HostRef] = cut
	}
}

func (c *Committed) readSessions(asked []Pair, batches []SessionBatchRow, resets []SessionResetRow,
	invalidations []SessionInvalidationRow) {
	for _, pair := range asked {
		c.sessions[pair] = SessionCut{Pair: pair}
	}
	seen := map[Pair]map[int32]bool{}
	for _, row := range batches {
		pair := Pair{HostRef: row.HostRef, SessionID: row.SessionID}
		if seen[pair] == nil {
			seen[pair] = map[int32]bool{}
		}
		if seen[pair][row.Batch] {
			continue
		}
		seen[pair][row.Batch] = true
		cut := c.sessionCut(pair)
		cut.Batches++
		cut.Commits = append(cut.Commits, c.rows[batchKey(row.HostRef, row.Batch)]...)
		load, committed := c.loads[batchKey(row.HostRef, row.Batch)]
		if !committed {
			cut.UnprovenBatches++
			if c.landing[batchKey(row.HostRef, row.Batch)] {
				cut.Landing = true
			}
			c.sessions[pair] = cut
			continue
		}
		if cut.Named == nil || row.Batch > *cut.Named {
			batch := row.Batch
			cut.Named = &batch
		}
		if load.LoadBlock > cut.NewestLoadBlock {
			cut.NewestLoadBlock = load.LoadBlock
		}
		c.sessions[pair] = cut
	}

	resetBatches := map[loadKey]map[string]bool{}
	for _, row := range resets {
		if row.Scope != nil && *row.Scope == ResetScopeUsage {
			continue
		}
		key := batchKey(row.HostRef, row.Batch)
		if resetBatches[key] == nil {
			resetBatches[key] = map[string]bool{}
		}
		if resetBatches[key][row.SessionID] {
			continue
		}
		resetBatches[key][row.SessionID] = true
		pair := Pair{HostRef: row.HostRef, SessionID: row.SessionID}
		cut := c.sessionCut(pair)
		load, committed := c.loads[key]
		if !committed {
			cut.UnprovenResets++
			c.sessions[pair] = cut
			continue
		}
		if load.LoadBlock > cut.ResetFloor {
			cut.ResetFloor = load.LoadBlock
		}
		c.sessions[pair] = cut
	}
	for _, row := range invalidations {
		pair := Pair{HostRef: row.HostRef, SessionID: row.SessionID}
		cut := c.sessionCut(pair)
		if row.InvalBlock > cut.NewestInvalidation {
			cut.NewestInvalidation = row.InvalBlock
		}
		if !row.At.Before(c.At) {
			cut.FutureInvalidations++
		}
		c.sessions[pair] = cut
	}
}

func (c *Committed) sessionCut(pair Pair) SessionCut {
	if cut, ok := c.sessions[pair]; ok {
		return cut
	}
	return SessionCut{Pair: pair}
}

// ResetScopeUsage is the scope of a reset that rewrites the usage of a session alone, which
// changes no transcript row and so moves no reset floor.
const ResetScopeUsage = "usage"

type loadKey struct {
	HostRef string
	Batch   int32
}

func batchKey(hostRef string, batch int32) loadKey {
	return loadKey{HostRef: hostRef, Batch: batch}
}

func uniquePairs(pairs []Pair) []Pair {
	seen := map[Pair]bool{}
	unique := make([]Pair, 0, len(pairs))
	for _, pair := range pairs {
		if seen[pair] {
			continue
		}
		seen[pair] = true
		unique = append(unique, pair)
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].HostRef != unique[j].HostRef {
			return unique[i].HostRef < unique[j].HostRef
		}
		return unique[i].SessionID < unique[j].SessionID
	})
	return unique
}

func hostRefsOf(pairs []Pair) []string {
	seen := map[string]bool{}
	refs := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		if seen[pair.HostRef] {
			continue
		}
		seen[pair.HostRef] = true
		refs = append(refs, pair.HostRef)
	}
	sort.Strings(refs)
	return refs
}
