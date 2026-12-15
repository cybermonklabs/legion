package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// observationCuts answers legion_observations' cut of each project, in two lists, a project's at
// the same place in each. Dispatch writes an observation after the daemon publishes it, from its
// state intake or from a whole read of the daemon's state, which it makes when a project owes one
// (legion's apply.go) and which is rare while the intake runs, and keeps no id of the message it
// came from. So a project's cut is its first good whole read after its oldest stored state message,
// plus cutMargin: that read wrote every field as the daemon held it, and each change after it is on
// the stored state lane. A good whole read is a legion_reads row with ok and kind 'read'; the
// intake writes an ok row of kind 'events' for every transaction it applies, which is no whole
// read. A project with no such read, or with no stored state message, is not in the lists, and its
// cut is the copy's start. A state message's project is its payload's, read for each lane's oldest
// message alone, so the scan reads the lane's subjects and publish times only.
func (h *history) observationCuts(ctx context.Context, db *dispatchDB) ([]string, []time.Time, error) {
	lanes, err := queryRows[struct{ Subject, Oldest string }](ctx, h.door,
		"SELECT subject, toString(toUnixTimestamp64Nano(min(published_at))) AS oldest FROM events.bus WHERE "+stateLane+" GROUP BY subject FORMAT JSONEachRow")
	if err != nil {
		return nil, nil, fmt.Errorf("read the oldest stored message of each state lane: %w", err)
	}
	if len(lanes) == 0 {
		return nil, nil, errors.New("events.bus holds no state message")
	}
	var oldest []string
	for _, lane := range lanes {
		oldest = append(oldest, "("+clickHouseString(lane.Subject)+", "+lane.Oldest+")")
	}
	named, err := queryRows[struct{ Subject, Project, Oldest string }](ctx, h.door,
		"SELECT subject, JSONExtractString(JSONExtractString(raw, 'payload'), 'project') AS project, toString(toUnixTimestamp64Nano(published_at)) AS oldest "+
			"FROM events.bus WHERE (subject, toUnixTimestamp64Nano(published_at)) IN ("+strings.Join(oldest, ", ")+") LIMIT 1 BY subject FORMAT JSONEachRow")
	if err != nil {
		return nil, nil, fmt.Errorf("read the project of each state lane's oldest message: %w", err)
	}
	first := map[string]time.Time{}
	for _, lane := range named {
		published, err := nanoseconds(lane.Oldest)
		if err != nil {
			return nil, nil, fmt.Errorf("read the oldest stored message of %s: %w", lane.Subject, err)
		}
		if lane.Project == "" {
			slog.Warn("the oldest stored state message of a lane names no project; that lane cuts nothing", "subject", lane.Subject)
			continue
		}
		if held, ok := first[lane.Project]; !ok || published.Before(held) {
			first[lane.Project] = published
		}
	}
	var projects []string
	var oldestTimes []time.Time
	for project, published := range first {
		projects, oldestTimes = append(projects, project), append(oldestTimes, published)
	}
	type read struct {
		Project string
		At      *time.Time
	}
	reads, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]read, error) { return pgx.CollectRows(rows, pgx.RowToStructByPos[read]) },
		`SELECT s.project, (SELECT min(r.read_at) FROM legion_reads r WHERE r.project = s.project AND r.kind = 'read' AND r.ok AND r.read_at > s.oldest)
		FROM unnest($1::text[], $2::timestamptz[]) AS s(project, oldest)`, projects, oldestTimes)
	if err != nil {
		return nil, nil, fmt.Errorf("read each project's first good whole read: %w", err)
	}
	var cutProjects []string
	var cuts []time.Time
	for _, read := range reads {
		if read.At == nil {
			slog.Info("history observation cut", "project", read.Project, "oldest_state_message", first[read.Project].Format(time.RFC3339Nano), "cut", "the copy's start: no good whole read after it")
			continue
		}
		cut := microsecondAfter(read.At.UTC().Add(cutMargin))
		cutProjects, cuts = append(cutProjects, read.Project), append(cuts, cut)
		slog.Info("history observation cut", "project", read.Project, "oldest_state_message", first[read.Project].Format(time.RFC3339Nano),
			"first_good_read", read.At.UTC().Format(time.RFC3339Nano), "cut", cut.Format(time.RFC3339Nano))
	}
	return cutProjects, cuts, nil
}

// wholeReadStampsSQL finds the rows each good whole read wrote, and the stamp they carry.
//
// recordObservations (legion's store.go) stamps every row of one whole read with the greater of the
// read's read_at and the project's newest observation before the read plus 1 µs, and writes the
// rows and the read's legion_reads row in one transaction, so they share Postgres's xmin; Dispatch
// keeps no other link between them, and no write time on an observation. Every writer of
// legion_observations draws its ids under the observations' lock (legion's ObservationsLockKey),
// so a read's rows are one run of ids no other transaction's rows interleave. A read's rows are
// therefore the project's newest run, in id order, of rows with the read's xmin, and only the rows
// of that run, at or above its first id: a run starts where the row before it, in the project's id
// order, came from another transaction, so it lies above the project's newest observation before
// the read. xmin is a 32-bit transaction id that wraps, so another transaction can carry the same
// xmin: its run lies below, about four billion transactions earlier, and a row of it counts for no
// read. The stamp decides the mark: a read whose run's first row does not carry the stamp the rule
// gives, from the rows before that run, or that wrote no row, marks nothing. So a database restored
// from a dump, which writes every row again in the restore's own transactions, marks nothing but
// by a coincidence the stamp check still holds to the rule.
const wholeReadStampsSQL = `
WITH reads AS (
	SELECT r.project, r.read_at, r.xmin::text::bigint AS tx,
		lag(r.read_at) OVER (PARTITION BY r.project ORDER BY r.recorded_at, r.id) AS previous
	FROM legion_reads r
	WHERE r.kind = 'read' AND r.ok
), ordered AS (
	SELECT o.project, o.id, o.observed_at, o.xmin::text::bigint AS tx,
		max(o.observed_at) OVER (PARTITION BY o.project ORDER BY o.id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS before,
		lag(o.xmin::text::bigint) OVER (PARTITION BY o.project ORDER BY o.id) AS tx_before
	FROM legion_observations o
	WHERE o.project IN (SELECT project FROM reads)
), runs AS (
	SELECT DISTINCT ON (project, tx) project, tx, id, observed_at, before
	FROM ordered
	WHERE tx_before IS DISTINCT FROM tx
	ORDER BY project, tx, id DESC
)
SELECT r.project, run.tx, run.id, run.observed_at, r.read_at, r.previous
FROM reads r
JOIN runs run ON run.project = r.project AND run.tx = r.tx
WHERE run.observed_at = greatest(r.read_at, run.before + interval '1 microsecond')
ORDER BY r.project, run.id`

// wholeReads answers the rows of each good whole read as six lists, a read's at the same place in
// each: its project, its transaction, the first id of its run, the stamp its rows carry, its
// read_at, and the read_at of the project's good whole read before it, null when Dispatch holds
// none (legion_reads keeps a week). A copied observation of that project, transaction and run that
// carries the stamp is marked with the two times (historyTables): a whole read can record a change
// its stored message carried long before, when the intake was down, so a reader matches such a row
// against the state messages stored between the two reads.
func (h *history) wholeReads(ctx context.Context, db *dispatchDB) (map[string]any, error) {
	type read struct {
		Project  string
		Tx       int64
		FirstID  int64
		Stamp    time.Time
		ReadAt   time.Time
		Previous pgtype.Timestamptz
	}
	reads, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]read, error) { return pgx.CollectRows(rows, pgx.RowToStructByPos[read]) }, wholeReadStampsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the rows of each good whole read: %w", err)
	}
	projects, txs, firsts, stamps, times, previous := []string{}, []int64{}, []int64{}, []time.Time{}, []time.Time{}, []pgtype.Timestamptz{}
	for _, r := range reads {
		projects, txs, firsts = append(projects, r.Project), append(txs, r.Tx), append(firsts, r.FirstID)
		stamps, times, previous = append(stamps, r.Stamp), append(times, r.ReadAt), append(previous, r.Previous)
	}
	slog.Info("history whole reads", "with_rows_marked", len(reads))
	return map[string]any{wholeReadProjects: projects, wholeReadTxs: txs, wholeReadFirstIDs: firsts, wholeReadStamps: stamps,
		wholeReadTimes: times, wholeReadPrevious: previous}, nil
}
