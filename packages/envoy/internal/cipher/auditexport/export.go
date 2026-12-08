package auditexport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	// ExportInterval is the pause between two of the exporter's rounds. Each round drains the
	// work available when it runs through bounded batches; the first runs at start.
	ExportInterval = 60 * time.Second
	// LagSampleInterval is the pause between two lag samples; the first is taken at start.
	LagSampleInterval = 30 * time.Second
)

// RowSource opens one selected audit row's projection under version, the row identity names:
// its generation, its audit id and its at, which discovery read. Each Window call on what it
// returns is one source operation: it selects that one immutable row by identity, fills as much of
// the caller's buffer as the row has left, and closes every cursor, transaction and connection it
// opened before it returns, so no database handle is open while the archive writes an object.
// It refuses a version it has no codec for. Without a RunSource, the exporter opens a row once for
// each batch that packs or fragments it; with one, once for each batch whose run the row left.
// It also opens a row once for each recheck of a stored object's row, under the version the batch
// or the stored object records.
type RowSource func(identity audit.ProjectionIdentity, version uint32) (Window, error)

// RunSource opens a run (store.AuditProjectionRun) under version over identities, a batch's
// candidates from one of them on, in export order: one source operation that serves a bounded
// run of them, each row's projection byte for byte its RowSource projection. It refuses a version
// it has no codec for. The exporter hands it only identities it does not change while the run is
// open, and closes every run before the batch's Publish.
type RunSource func(identities []audit.ProjectionIdentity, version uint32) (*store.AuditProjectionRun, error)

// ExporterConfig is what an Exporter runs on.
type ExporterConfig struct {
	// Pool is the work pool (store.Store.WorkPool): every database read and compare-and-set of
	// the export runs there, never on the request pool.
	Pool *pgxpool.Pool
	// Archive is the bucket the rows go to.
	Archive *Archive
	// Rows opens each selected row's source.
	Rows RowSource
	// Runs, if set, opens the runs a batch's rows are filled from; a row that left a run, and
	// each recheck of a stored row, still opens through Rows. Without it every row does.
	Runs RunSource
	// Log receives each drained generation's horizon, each round's failures and each archive-only
	// row range it preserved. It names keys, positions, times and codes, never row content.
	Log *slog.Logger
}

// Exporter archives every committed audit row of one database once, generation by generation.
//
// A round lists the generations, sealed ones first, and drains each through bounded batches.
// A batch starts from one short REPEATABLE READ discovery snapshot (store.DiscoverAuditExport):
// the generation's state, its full committed cursor and at most MaxIndexRows candidate
// identities after it, read in keyset subpages, the snapshot ended and its connection released
// before anything else. Each candidate's projection is added to one Batch until the batch is
// full: an ordinary row in one fill of the batch's reused stage, a row that only overflows a
// nonempty index kept staged for the next batch and not filled again, and a row above the inline
// bound cut from its staged prefix into its confirmed manifest. With a RunSource, the batch's rows
// come from runs, each one source operation for a bounded run of the candidates in order; a row
// above a run's bound leaves the run and is filled through the RowSource, and a row the run did
// not reach starts a new run. Every run is closed, its transaction ended and its connection
// released, before the batch is published and before a row's fill returns short of its end, so
// no source transaction is open during an upload. Without a RunSource each row's projection is a
// Window its RowSource opens, one source operation for each fill. The batch is published by
// conditional create, and the line it logs counts the discovery's keyset reads, the batch's
// caller fills and pure Window calls, its runs and the rows they served or that left them, and
// its per-row fills, each one selection of its row. A created index, or a stored index of the
// same bytes read back and verified, advances the generation's cursor from exactly the
// discovered one to its end by a short READ COMMITTED compare-and-set
// (store.AdvanceAuditExport); a loser of that compare-and-set rediscovers from the committed
// cursor. A stored index with other content (a winner from the same start) is verified
// completely and then checked against a fresh snapshot of the local rows its range claims
// (store.ReadAuditExportRange): every local row must appear in it with the same projection under
// the object's recorded projection version, recomputed here through the RowSource. An active
// generation's index may hold no other row; a sealed generation's may hold rows the database no
// longer does, which are preserved and reported, never claimed as local. Only then does the
// cursor advance to the winner's end.
//
// An unsupported projection version, a malformed or conflicting object, a local row an object
// leaves out, and an active generation whose cursor is ahead of its database's transactions or
// names no row of it stop that generation's progress, and only that generation's: the round goes
// on to the others, a release is never held back, and the lag sample counts the stopped
// generation's backlog from its last verified position; for a refused cursor, from the
// generation's start, since the history changed under every position verified before. A storage
// or database failure ends that generation's round too; the next round tries again. Nothing is
// kept on local disk; a row whose projection fails part way advances nothing.
//
// At a generation's drained cursor, a horizon line certifies the newest earlier discovery whose
// xmax is at or below the drained discovery's xmin. The exporter retains only the newest such
// snapshot and the distinct pending xmax values; equal xmax values keep their newest time.
// A sealed generation certifies its discovery's time directly, since every row is final.
//
// An Exporter runs one round at a time.
type Exporter struct {
	pool    *pgxpool.Pool
	archive *Archive
	rows    RowSource
	runs    RunSource
	log     *slog.Logger

	// round serializes rounds; it guards the fields below it, the reused batch and buffers.
	round      sync.Mutex
	batch      *Batch
	candidates []store.AuditExportCandidate
	witnesses  []Witness
	scratch    []byte
	// discoveries holds each active generation's snapshots that can still set a later horizon.
	discoveries map[audit.SourceGeneration][]discoverySnapshot
	// identities are the batch's candidates' identities, which its runs read; at is the index of
	// the candidate the batch's last run started at, and run its open run, nil once closed.
	identities []audit.ProjectionIdentity
	at         int
	run        *store.AuditProjectionRun
	// calls counts the caller fills, observable pure Window calls, runs and per-row fills of the
	// batch being built (windowCounts).
	calls windowCounts

	// mu guards what the lag sample reads beside a round, and the published lag.
	mu sync.Mutex
	// stopped holds, for each generation whose progress stopped, the position the lag sample
	// counts its backlog from: its last verified position, or its start after a history mismatch.
	stopped map[audit.SourceGeneration]audit.Cursor
	lag     lagState
}

// lagState is the last lag sample: absent until one succeeded, then its value and when it was
// read, and whether a sample has failed since.
type lagState struct {
	known   bool
	value   float64
	read    time.Time
	failing bool
}

// discoverySnapshot is the earlier discovery time whose transactions a later xmin can cover.
type discoverySnapshot struct {
	at   time.Time
	xmax uint64
}

// NewExporter returns an exporter of the database Pool reaches into Archive.
func NewExporter(cfg ExporterConfig) (*Exporter, error) {
	if cfg.Pool == nil || cfg.Archive == nil || cfg.Rows == nil {
		return nil, errors.New("audit exporter: a pool, an archive and a row source are required")
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Exporter{
		pool: cfg.Pool, archive: cfg.Archive, rows: cfg.Rows, runs: cfg.Runs, log: log,
		stopped: map[audit.SourceGeneration]audit.Cursor{}, discoveries: map[audit.SourceGeneration][]discoverySnapshot{},
	}, nil
}

// Run drains once at once, then once every ExportInterval, and samples the lag at once and every
// LagSampleInterval on a goroutine of its own, until ctx ends. A round's failure is logged; the
// next round runs as usual.
func (e *Exporter) Run(ctx context.Context) {
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		e.sampleEvery(ctx)
	}()
	defer func() { <-sampled }()
	ticker := time.NewTicker(ExportInterval)
	defer ticker.Stop()
	for {
		if err := e.Drain(ctx); err != nil && ctx.Err() == nil {
			e.log.Warn("audit export: a round left work unexported", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (e *Exporter) sampleEvery(ctx context.Context) {
	ticker := time.NewTicker(LagSampleInterval)
	defer ticker.Stop()
	for {
		sample, cancel := context.WithTimeout(ctx, LagSampleInterval)
		if err := e.SampleLag(sample); err != nil && ctx.Err() == nil {
			e.log.Warn("audit export: the lag sample failed", "error", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Drain is one round: every generation, sealed ones first, drained through bounded batches until
// a discovery finds less than a full batch of work. It answers every generation's failure, joined;
// a generation's failure stops no other.
func (e *Exporter) Drain(ctx context.Context) error {
	e.round.Lock()
	defer e.round.Unlock()
	generations, err := store.ListAuditExportGenerations(ctx, e.pool)
	if err != nil {
		return err
	}
	var errs []error
	for _, generation := range generations {
		if err := e.drainGeneration(ctx, generation); err != nil {
			errs = append(errs, fmt.Errorf("audit generation %s: %w", generation, err))
		}
	}
	return errors.Join(errs...)
}

// drainGeneration exports generation's available rows, one batch per discovery.
func (e *Exporter) drainGeneration(ctx context.Context, generation audit.SourceGeneration) error {
	for {
		found, err := store.DiscoverAuditExport(ctx, e.pool, generation, MaxIndexRows, e.candidates)
		e.candidates = found.Candidates[:0]
		if historyMismatch(err) {
			return e.stop(generation, audit.GenerationStart(generation), err)
		}
		if err != nil {
			return err
		}
		completeThrough := e.completeThrough(found)
		if len(found.Candidates) == 0 {
			e.confirm(found.Cursor)
			e.logHorizon(found, found.Cursor, completeThrough)
			return nil
		}
		cursor, more, err := e.exportBatch(ctx, found)
		if err != nil {
			if historyMismatch(err) {
				return e.stop(generation, audit.GenerationStart(generation), err)
			}
			if validationFailure(err) {
				return e.stop(generation, found.Cursor, err)
			}
			return err
		}
		if !more {
			e.logHorizon(found, cursor, completeThrough)
			return nil
		}
	}
}

// completeThrough observes found after checking the earlier snapshots, so a discovery never
// certifies itself. Only the newest eligible snapshot can answer again; older ones are dropped,
// and equal xmax observations replace each other. Pending distinct xmax values stay until xmin
// reaches them, even while a long-running transaction holds it back.
func (e *Exporter) completeThrough(found store.AuditExportDiscovery) time.Time {
	generation := found.Generation
	if found.Sealed {
		delete(e.discoveries, generation)
		return found.DiscoveredAt
	}
	history := e.discoveries[generation]
	var complete time.Time
	keep := 0
	for i, snapshot := range history {
		if snapshot.xmax > found.Xmin {
			break
		}
		complete, keep = snapshot.at, i
	}
	if keep > 0 {
		remaining := copy(history, history[keep:])
		history = history[:remaining]
	}
	snapshot := discoverySnapshot{at: found.DiscoveredAt, xmax: found.Xmax}
	if last := len(history) - 1; last >= 0 && history[last].xmax == snapshot.xmax {
		history[last] = snapshot
	} else {
		history = append(history, snapshot)
	}
	e.discoveries[generation] = history
	return complete
}

// logHorizon writes exactly HorizonLine's evidence attributes, only for a confirmed drain whose
// discovery has a completeness time.
func (e *Exporter) logHorizon(found store.AuditExportDiscovery, cursor audit.Cursor, completeThrough time.Time) {
	if completeThrough.IsZero() {
		return
	}
	e.log.Info(audit.HorizonMessage, "generation", found.Generation.String(),
		"created_at", found.CreatedAt.UTC().Format(time.RFC3339Nano), "cursor", cursor.Position(),
		"sealed", found.Sealed, "complete_through", completeThrough.UTC().Format(time.RFC3339Nano))
}

// exportBatch builds, publishes and confirms one batch from found's candidates, and answers its
// confirmed cursor and whether the generation may hold more work than that batch took: it was
// full, it was another exporter's, or the compare-and-set lost. A failure or CAS loss confirms no
// cursor.
func (e *Exporter) exportBatch(ctx context.Context, found store.AuditExportDiscovery) (audit.Cursor, bool, error) {
	start := found.Cursor
	if e.batch == nil {
		batch, err := e.archive.NewBatch(audit.ProjectionVersion1, start)
		if err != nil {
			return audit.Cursor{}, false, err
		}
		e.batch = batch
	} else if err := e.batch.Reset(start); err != nil {
		return audit.Cursor{}, false, err
	}
	e.calls = windowCounts{observed: true}
	if e.runs != nil {
		e.identities, e.at = e.identities[:0], 0
		for _, candidate := range found.Candidates {
			e.identities = append(e.identities, identityOf(candidate))
		}
		// A batch that fails leaves no run open; one that goes on closes its run before Publish.
		defer func() { _ = e.endRun(ctx) }()
	}
	full := len(found.Candidates) == MaxIndexRows
	for _, candidate := range found.Candidates {
		added, err := e.batch.Add(ctx, Row{Cursor: candidate.Cursor, Open: e.opener(candidate)})
		if err != nil {
			return audit.Cursor{}, false, err
		}
		if !added {
			full = true
			break
		}
	}
	if err := e.endRun(ctx); err != nil {
		return audit.Cursor{}, false, err
	}
	e.witnesses = e.witnesses[:0]
	summary, err := e.batch.Publish(ctx, func(w Witness) error {
		e.witnesses = append(e.witnesses, w)
		return nil
	})
	if err != nil {
		return audit.Cursor{}, false, err
	}
	if summary.Adopted {
		if err := e.checkCoverage(ctx, summary); err != nil {
			return audit.Cursor{}, false, err
		}
	}
	won, err := store.AdvanceAuditExport(ctx, e.pool, start, summary.End, summary.Key, summary.Generation)
	if err != nil {
		return audit.Cursor{}, false, err
	}
	if !won {
		// Another exporter moved the cursor first: the next discovery reads where it stands.
		return audit.Cursor{}, true, nil
	}
	e.confirm(summary.End)
	e.log.Info("audit export batch confirmed", "generation", start.Generation.String(), "index", summary.Key,
		"start", start.Position(), "end", summary.End.Position(), "rows", summary.Rows, "fragmented", summary.Fragmented,
		"adopted", summary.Adopted, "discovery_reads", found.Reads, "source_fills", e.calls.fills,
		"window_calls", e.calls.windows, "window_calls_observed", e.calls.observed, "runs", e.calls.runs,
		"run_rows", e.calls.runRows, "run_rows_left", e.calls.runLeft, "per_row_selections", e.calls.perRow)
	return summary.End, full || summary.Adopted, nil
}

// opener is a batch row's Open: the candidate's projection under the version the batch passes,
// from the batch's runs when the exporter has a RunSource (servedWindow).
func (e *Exporter) opener(candidate store.AuditExportCandidate) func(uint32) (Window, error) {
	return func(version uint32) (Window, error) {
		if e.runs != nil {
			return &servedWindow{e: e, candidate: candidate, version: version}, nil
		}
		return e.open(candidate, version)
	}
}

// fromRun hands out candidate's row from the batch's open run, or, once that run serves it not
// and is closed, from a new run over the batch's candidates from candidate on.
func (e *Exporter) fromRun(ctx context.Context, candidate store.AuditExportCandidate, version uint32) (*store.AuditProjectionRunRow, error) {
	identity := identityOf(candidate)
	if e.run != nil {
		row, err := e.run.Row(identity)
		if !errors.Is(err, store.ErrAuditProjectionRunEnded) {
			return row, err
		}
		if err := e.endRun(ctx); err != nil {
			return nil, err
		}
	}
	for e.at < len(e.identities) && (e.identities[e.at].AuditID != identity.AuditID || e.identities[e.at].SourceGeneration != identity.SourceGeneration) {
		e.at++
	}
	if e.at == len(e.identities) {
		return nil, fmt.Errorf("audit row %s is not a candidate of the batch after the last one its runs read", candidate.Cursor.Position())
	}
	run, err := e.runs(e.identities[e.at:], version)
	if err != nil {
		return nil, err
	}
	e.run = run
	e.calls.runs++
	return run.Row(identity)
}

// endRun closes the batch's open run, if any: its transaction ends and its connection goes back.
func (e *Exporter) endRun(ctx context.Context) error {
	run := e.run
	if run == nil {
		return nil
	}
	e.run = nil
	return run.Close(ctx)
}

// open opens candidate's projection under version through the row source, counting each fill.
func (e *Exporter) open(candidate store.AuditExportCandidate, version uint32) (Window, error) {
	window, err := e.rows(identityOf(candidate), version)
	if err != nil {
		return nil, err
	}
	return countedWindow{inner: window, counts: &e.calls}, nil
}

// windowCounts counts a batch's caller fills and their pure Window calls, and how its rows were
// served: the runs it opened, the rows they served and the rows that left them, and the per-row
// fills (RowSource), each one source operation and one selection of its row. observed is true
// only when every contributing source exposes its cumulative PureWindowCalls count.
type windowCounts struct {
	fills, windows                 int
	observed                       bool
	runs, runRows, runLeft, perRow int
}

// window makes one Window call of inner into dst and counts the pure Window calls it makes, when
// exposed.
func (c *windowCounts) window(ctx context.Context, inner Window, dst []byte) (int, bool, error) {
	stats, observed := inner.(interface{ PureWindowCalls() int })
	before := 0
	if observed {
		before = stats.PureWindowCalls()
	}
	n, done, err := inner.Window(ctx, dst)
	if observed {
		c.windows += stats.PureWindowCalls() - before
	} else {
		c.observed = false
	}
	return n, done, err
}

// countedWindow is a per-row source's Window: it counts each fill, one source operation and one
// selection of its row, and the pure Window calls it makes, when exposed.
type countedWindow struct {
	inner  Window
	counts *windowCounts
}

func (w countedWindow) Window(ctx context.Context, dst []byte) (int, bool, error) {
	w.counts.fills++
	w.counts.perRow++
	return w.counts.window(ctx, w.inner, dst)
}

// servedWindow is a batch row's Window with a RunSource. Its first call takes the row from the
// batch's run (fromRun); a row that left its run, above the run bound, is filled from then on
// through the RowSource, in that same call, since the run kept no output of it. A run's error is
// the fill's error, never a reason to fill the row another way. Each call is one caller fill.
type servedWindow struct {
	e         *Exporter
	candidate store.AuditExportCandidate
	version   uint32
	row       *store.AuditProjectionRunRow
	perRow    Window
}

func (w *servedWindow) Window(ctx context.Context, dst []byte) (int, bool, error) {
	e := w.e
	e.calls.fills++
	if w.row == nil && w.perRow == nil {
		row, err := e.fromRun(ctx, w.candidate, w.version)
		if err != nil {
			return 0, false, err
		}
		w.row = row
	}
	if w.row != nil {
		n, done, err := e.calls.window(ctx, w.row, dst)
		if !errors.Is(err, store.ErrAuditProjectionRunLeft) {
			if done && err == nil {
				e.calls.runRows++
			}
			return n, done, err
		}
		e.calls.runLeft++
		window, err := e.rows(identityOf(w.candidate), w.version)
		if err != nil {
			return 0, false, err
		}
		w.row, w.perRow = nil, window
	}
	e.calls.perRow++
	return e.calls.window(ctx, w.perRow, dst)
}

// identityOf is the identity a candidate's projection states and its source selects it by.
func identityOf(candidate store.AuditExportCandidate) audit.ProjectionIdentity {
	return audit.ProjectionIdentity{SourceGeneration: candidate.Cursor.Generation, AuditID: candidate.Cursor.AuditID, At: candidate.At}
}

// checkCoverage checks an adopted index, whose rows Publish verified into e.witnesses, against
// the local rows of its range read in a fresh snapshot, newer than the winner's: each must appear
// in it, at the same at and with the same projection, its length and SHA-256 recomputed under the
// index's recorded projection version. An active generation's index may hold no other row; a
// sealed generation's rows the database does not hold are preserved and reported.
func (e *Exporter) checkCoverage(ctx context.Context, summary IndexSummary) error {
	local, err := store.ReadAuditExportRange(ctx, e.pool, summary.Start.Generation, summary.Start, summary.End, summary.Rows+1, e.candidates)
	e.candidates = local.Candidates[:0]
	if err != nil {
		return err
	}
	sealed := local.Sealed
	if len(local.Candidates) > summary.Rows {
		return incomplete(summary.Key, coverageMissing, nil)
	}
	archiveOnly := 0
	next := 0
	for _, row := range local.Candidates {
		for next < len(e.witnesses) && e.witnesses[next].Cursor().Compare(row.Cursor) < 0 {
			if !sealed {
				return foreign(summary.Key, coverageAbsent)
			}
			archiveOnly++
			next++
		}
		if next == len(e.witnesses) || e.witnesses[next].Cursor() != row.Cursor {
			return incomplete(summary.Key, coverageMissing, nil)
		}
		witness := e.witnesses[next]
		next++
		if !witness.At.Equal(row.At) {
			return corrupt(summary.Key, coverageConflict)
		}
		size, sum, err := e.digest(ctx, summary.ProjectionVersion, row)
		if err != nil {
			return err
		}
		if size != witness.Bytes || sum != witness.SHA256 {
			return corrupt(summary.Key, coverageConflict)
		}
	}
	if remaining := len(e.witnesses) - next; remaining > 0 {
		if !sealed {
			return foreign(summary.Key, coverageAbsent)
		}
		archiveOnly += remaining
	}
	if archiveOnly > 0 {
		e.log.Warn("audit export: a sealed generation's archive holds rows this database does not; they are kept in the archive and not claimed as local",
			"generation", summary.Start.Generation.String(), "index", summary.Key, "archive_only_rows", archiveOnly,
			"local_rows", len(local.Candidates), "start", summary.Start.Position(), "end", summary.End.Position())
	}
	return nil
}

// digest is the length and SHA-256 of row's projection under version, streamed through one
// reused audit.ProjectionFragmentBytes buffer: one source operation for each 4 MiB of the row.
func (e *Exporter) digest(ctx context.Context, version uint32, row store.AuditExportCandidate) (int64, [32]byte, error) {
	var sum [32]byte
	window, err := e.open(row, version)
	if err != nil {
		return 0, sum, err
	}
	if e.scratch == nil {
		e.scratch = make([]byte, audit.ProjectionFragmentBytes)
	}
	hash := sha256.New()
	var size int64
	for {
		n, done, err := window.Window(ctx, e.scratch)
		if err != nil {
			return 0, sum, err
		}
		if !validFill(n, len(e.scratch), done) {
			return 0, sum, fmt.Errorf("audit row %s: projection window made no valid progress", row.Cursor.Position())
		}
		hash.Write(e.scratch[:n])
		size += int64(n)
		if done {
			break
		}
	}
	hash.Sum(sum[:0])
	return size, sum, nil
}

// The ways an adopted index can fail to cover the local rows of its range: a local row it leaves
// out (incomplete), a row an active generation's database does not hold (foreign), and a row whose
// projection differs (corrupt).
const (
	coverageMissing  = "coverage missing"
	coverageAbsent   = "coverage absent"
	coverageConflict = "coverage conflict"
)

// validationFailure reports whether err is a verdict on stored archive content, which only a
// change of that content could undo, rather than a failed storage or database call: an archive
// object found incomplete, corrupt, foreign or of a projection version this binary has no codec
// for.
func validationFailure(err error) bool {
	return errors.Is(err, ErrIncomplete) || errors.Is(err, ErrCorrupt) || errors.Is(err, ErrForeign) || errors.Is(err, ErrUnsupportedVersion)
}

// historyMismatch reports whether err says an active generation's committed cursor does not fit
// this database's history: a cursor ahead of its transactions, or one that names no local row.
// Neither the cursor nor any position verified before the history changed is then trusted, so
// the generation's stop counts its backlog from the generation's start.
func historyMismatch(err error) bool {
	return errors.Is(err, store.ErrAuditExportCursorAhead) || errors.Is(err, store.ErrAuditExportAnchorMissing)
}

// stop records that generation's progress failed validation, its backlog counted from from, and
// answers err.
func (e *Exporter) stop(generation audit.SourceGeneration, from audit.Cursor, err error) error {
	if historyMismatch(err) {
		delete(e.discoveries, generation)
	}
	e.mu.Lock()
	e.stopped[generation] = from
	e.mu.Unlock()
	e.log.Warn("audit export: a generation's progress stopped", "generation", generation.String(), "verified", from.Position(), "error", err)
	return err
}

// confirm clears the stop of c's generation, whose progress is verified through c.
func (e *Exporter) confirm(c audit.Cursor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.stopped, c.Generation)
}

// SampleLag takes one lag sample (store.SampleAuditExportLag), each stopped generation counted
// from the position its stop recorded, and publishes it. A failed sample publishes nothing new:
// the gauge then reads the last successful value plus the time since it.
func (e *Exporter) SampleLag(ctx context.Context) error {
	e.mu.Lock()
	from := maps.Clone(e.stopped)
	e.mu.Unlock()
	lag, err := store.SampleAuditExportLag(ctx, e.pool, from)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.lag.failing = true
		return err
	}
	e.lag = lagState{known: true, value: lag, read: time.Now()}
	return nil
}

// Lag is cipher_audit_export_lag_seconds: absent until a sample succeeded, then the last
// successful sample, or, once a later sample failed, that value plus the seconds since it was
// read, which never falls without a successful sample.
func (e *Exporter) Lag() (float64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.lag.known {
		return 0, false
	}
	if e.lag.failing {
		return e.lag.value + time.Since(e.lag.read).Seconds(), true
	}
	return e.lag.value, true
}
