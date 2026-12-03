package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/signals"
)

// Signal change log (S6 of dispatch://INFRA-5899, table signal_changes): written by
// ChangeSignalSettingTx and admit's writeSignalChanges via AppendSignalChangesTx, and read by
// SignalChangesTx and SignalChangesForPublishTx / PublishedSignalChangesTx.

// SignalChangeKind is what an entry records the change of.
type SignalChangeKind string

const (
	// SignalChangeValue is a series' value, or that the daemon cannot compute it.
	SignalChangeValue SignalChangeKind = "value"
	// SignalChangeLimit is a series' limit, which a person set or cleared.
	SignalChangeLimit SignalChangeKind = "limit"
	// SignalChangeHolds is whether a series holds admission, 1 or 0.
	SignalChangeHolds SignalChangeKind = "holds"
	// SignalChangeSwitch is the switch of admission by signals, 1 on or 0 off.
	SignalChangeSwitch SignalChangeKind = "switch"
)

// SignalChangesShown is how many of the newest entries `legion state` carries, and the fewest a
// published state does.
const SignalChangesShown = 50

// SignalChange is one entry of the record, with exactly S6's nine members on the wire, each null
// where S6 says: Signal and Part null for the switch, Part null for every signal but the provider,
// Value null for a cleared limit and for a value the daemon cannot compute, Absent the reason it
// cannot (null otherwise), and SetBy and Reason who changed a limit or the switch and why (null in
// every other entry). A hold and the switch are 1 or 0.
type SignalChange struct {
	ID     int64            `json:"id"`
	At     time.Time        `json:"at"`
	Signal *string          `json:"signal"`
	Part   *string          `json:"part"`
	What   SignalChangeKind `json:"what"`
	Value  *float64         `json:"value"`
	Absent *string          `json:"absent"`
	SetBy  *PauseActor      `json:"setBy"`
	Reason *string          `json:"reason"`
}

// SeriesValueChange is the value entry of series at at: value, or, where value is nil, that the
// daemon cannot compute it, and why.
func SeriesValueChange(series string, at time.Time, value *float64, absent string) SignalChange {
	entry := SignalChange{At: at, What: SignalChangeValue, Value: value}
	entry.Signal, entry.Part = seriesNames(series)
	if value == nil {
		entry.Absent = &absent
	}
	return entry
}

// SeriesHoldsChange is the holds entry of series at at: 1 where it holds admission, 0 where not.
func SeriesHoldsChange(series string, at time.Time, holds bool) SignalChange {
	flag := 0.0
	if holds {
		flag = 1
	}
	entry := SignalChange{At: at, What: SignalChangeHolds, Value: &flag}
	entry.Signal, entry.Part = seriesNames(series)
	return entry
}

// AppendSignalChangesTx writes entries as project's next entries, in their order, giving each the
// next id of the project in the same transaction (signal_change_ids), so the ids are contiguous
// and a transaction rolled back gives its ids back with its entries. The ids it gave are set on
// entries.
func AppendSignalChangesTx(ctx context.Context, tx pgx.Tx, project string, entries []SignalChange) error {
	if len(entries) == 0 {
		return nil
	}
	var last int64
	if err := tx.QueryRow(ctx, `insert into signal_change_ids (project, last) values ($1, $2)
		on conflict (project) do update set last = signal_change_ids.last + excluded.last returning last`, project, len(entries)).Scan(&last); err != nil {
		return fmt.Errorf("give out the ids of %d entries of the record of changes of %s: %w", len(entries), project, err)
	}
	batch := &pgx.Batch{}
	for i := range entries {
		entry := &entries[i]
		entry.ID = last - int64(len(entries)-1-i)
		var kind, session *string
		if entry.SetBy != nil {
			by, of := string(entry.SetBy.Kind), entry.SetBy.Session
			kind, session = &by, &of
		}
		batch.Queue(`insert into signal_changes (project, id, at, signal, part, what, value, absent, by_kind, by_session, reason)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			project, entry.ID, entry.At, entry.Signal, entry.Part, string(entry.What), entry.Value, entry.Absent, kind, session, entry.Reason)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("write %d entries of the record of changes of %s: %w", len(entries), project, err)
	}
	return nil
}

// SeriesEntries is the newest entry of one series of each kind a pass compares with: its value
// entry and its holds entry, each nil where the record holds none.
type SeriesEntries struct {
	Value *SignalChange
	Holds *SignalChange
}

// NewestSeriesEntriesTx is, by series name of signals.Names(), the newest value entry and holds
// entry of each series of project, read through tx: what the last committed pass wrote of each,
// which the next pass and the state compare with. It reads one row of the index of each series
// and kind (newestSeriesEntries), however long the project's record is.
func NewestSeriesEntriesTx(ctx context.Context, tx pgx.Tx, project string) (map[string]SeriesEntries, error) {
	rows, err := tx.Query(ctx, newestSeriesEntries, project)
	if err != nil {
		return nil, fmt.Errorf("read the newest entries of each series of %s: %w", project, err)
	}
	entries, err := pgx.CollectRows(rows, scanSignalChange)
	if err != nil {
		return nil, fmt.Errorf("read the newest entries of each series of %s: %w", project, err)
	}
	newest := make(map[string]SeriesEntries, len(entries))
	for i := range entries {
		entry := &entries[i]
		part := ""
		if entry.Part != nil {
			part = *entry.Part
		}
		series, named := SignalSeries(*entry.Signal, part)
		if !named {
			return nil, fmt.Errorf("entry %d of %s names signal %q and part %q, which is no series", entry.ID, project, *entry.Signal, part)
		}
		of := newest[series]
		if entry.What == SignalChangeValue {
			of.Value = entry
		} else {
			of.Holds = entry
		}
		newest[series] = of
	}
	return newest, nil
}

// newestSeriesEntries is the statement NewestSeriesEntriesTx reads: for each kind it compares and
// each series, the newest entry of that series and kind of the project $1, each a probe of
// signal_changes_newest (project, what, signal, part, id) that stops at its first row, rather
// than a read of every entry the project ever wrote.
var newestSeriesEntries = func() string {
	var probes []string
	for _, what := range []SignalChangeKind{SignalChangeValue, SignalChangeHolds} {
		for _, series := range signals.Names() {
			signal, part := SignalPart(series)
			ofPart := "part is null"
			if part != "" {
				ofPart = "part = '" + part + "'"
			}
			probes = append(probes, fmt.Sprintf(`(select %s from signal_changes where project = $1 and what = '%s' and signal = '%s' and %s order by id desc limit 1)`,
				signalChangeColumns, what, signal, ofPart))
		}
	}
	return strings.Join(probes, " union all ")
}()

// SignalChangesTx is project's newest n entries, newest first, read through tx: the state's
// `admission.signalChanges` with n SignalChangesShown, never nil.
func SignalChangesTx(ctx context.Context, tx pgx.Tx, project string, n int) ([]SignalChange, error) {
	return readSignalChanges(ctx, tx, project, `select `+signalChangeColumns+` from signal_changes where project = $1 order by id desc limit $2`, project, n)
}

// SignalChangesForPublishTx is the entries a state the daemon publishes carries (S6), newest first:
// every entry of project above published, the id of the newest entry the state published before
// carried (0 for none), and never fewer than the newest SignalChangesShown. The ids of a project
// are contiguous, so the newest SignalChangesShown are those above the newest id less that many,
// and one statement reads both in one snapshot.
func SignalChangesForPublishTx(ctx context.Context, tx pgx.Tx, project string, published int64) ([]SignalChange, error) {
	return readSignalChanges(ctx, tx, project, `select `+signalChangeColumns+` from signal_changes where project = $1
		and id > least($2, coalesce((select last from signal_change_ids where project = $1), 0) - $3) order by id desc`,
		project, published, SignalChangesShown)
}

// PublishedSignalChangesTx is the entries the admission block project's daemon queues now carries
// (S6, record.AdmissionBlock.SignalChanges), read through tx: every entry above the newest entry
// the block stored before carried (state_admission_blocks, migration 20261126163320), the newest
// its last admission event published, since the state lane publishes the blocks in the order they
// were stored, and never fewer than the newest SignalChangesShown (SignalChangesForPublishTx). A
// project with no stored block, or whose stored block carries no entry, has published none. Both
// reads are of tx's one snapshot.
func PublishedSignalChangesTx(ctx context.Context, tx pgx.Tx, project string) ([]SignalChange, error) {
	var published int64
	err := tx.QueryRow(ctx, `select coalesce((block->'signalChanges'->0->>'id')::bigint, 0)
		from state_admission_blocks where project = $1`, project).Scan(&published)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the newest entry of admission by signals %s's stored admission block carries: %w", project, err)
	}
	return SignalChangesForPublishTx(ctx, tx, project, published)
}

// signalChangeColumns is an entry as scanSignalChange reads it.
const signalChangeColumns = `id, at, signal, part, what, value, absent, by_kind, by_session, reason`

func scanSignalChange(row pgx.CollectableRow) (SignalChange, error) {
	var entry SignalChange
	var what string
	var kind, session *string
	if err := row.Scan(&entry.ID, &entry.At, &entry.Signal, &entry.Part, &what, &entry.Value, &entry.Absent, &kind, &session, &entry.Reason); err != nil {
		return SignalChange{}, err
	}
	entry.At, entry.What = entry.At.UTC(), SignalChangeKind(what)
	if kind != nil {
		entry.SetBy = &PauseActor{Kind: PauseActorKind(*kind), Session: *session}
	}
	return entry, nil
}

// readSignalChanges is the entries query reads, never nil.
func readSignalChanges(ctx context.Context, tx pgx.Tx, project, query string, args ...any) ([]SignalChange, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the record of changes of %s: %w", project, err)
	}
	entries, err := pgx.CollectRows(rows, scanSignalChange)
	if err != nil {
		return nil, fmt.Errorf("read the record of changes of %s: %w", project, err)
	}
	if entries == nil {
		entries = []SignalChange{}
	}
	return entries, nil
}

// SignalsReading is the state's `admission.signals` (S2), built by admit's LiveSignals.State:
// switch state and setter (as in SignalSettingsView), live readings of the five series
// (SignalSeriesReading) computed from kept inputs (only Since reads the change log), and
// ProviderReading for the past hour.
type SignalsReading struct {
	On       bool                  `json:"on"`
	Switch   *SignalSet            `json:"switch"`
	Series   []SignalSeriesReading `json:"series"`
	Provider ProviderReading       `json:"provider"`
}

// SignalSeriesReading is one series of SignalsReading: signal and part (SignalPart), live value
// or Absent reason, limit and setter (as in SignalLimitView), whether it currently holds
// admission, and Since from the newest holds entry matching its current hold (null if undated).
type SignalSeriesReading struct {
	Signal   string     `json:"signal"`
	Part     *string    `json:"part"`
	Value    *float64   `json:"value"`
	Absent   *string    `json:"absent"`
	Limit    *float64   `json:"limit"`
	LimitSet *SignalSet `json:"limitSet"`
	Holds    bool       `json:"holds"`
	Since    *time.Time `json:"since"`
}

// ProviderReading is the provider's record of the hour before the minute under way at the state's
// moment, of which the headroom reads the minute before, so a reader compares the daemon's own
// input with another record of the provider: each whole minute of that hour
// (claim.ModelRequestsSpan), oldest first (ProviderMinuteReading). It names no request and no
// session.
type ProviderReading struct {
	Minutes []ProviderMinuteReading `json:"minutes"`
}

// ProviderMinuteReading is one whole minute of ProviderReading (from record.Store.ProviderMinutes):
// its start, whether all requests were reported (Held), counted tokens, and active token limit (0 for none).
type ProviderMinuteReading struct {
	At                  time.Time `json:"at"`
	Held                bool      `json:"held"`
	UncachedInputTokens int64     `json:"uncachedInputTokens"`
	TokenLimit          int64     `json:"tokenLimit"`
}
