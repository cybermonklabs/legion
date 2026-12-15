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

// The rows of a good whole read, and the stamp they carry.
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
//
// Finding a run needs the project's newest observation before it and the transaction of the row
// before it, which depend on every earlier row, so the copy walks the observations in pages of
// wholeReadPageRows ids, each one statement bounded by its page alone: it carries, from page to
// page, each project's newest observation so far and the transaction of its last row, and answers
// the run starts of the reads' transactions and each project's last row of the page.

// wholeReadsSQL is the good whole reads, with the read_at of each one's project's good whole read
// before it, null when Dispatch holds none (legion_reads keeps a week).
const wholeReadsSQL = `
SELECT r.project, r.xmin::text::bigint, r.read_at,
	lag(r.read_at) OVER (PARTITION BY r.project ORDER BY r.recorded_at, r.id)
FROM legion_reads r
WHERE r.kind = 'read' AND r.ok
ORDER BY r.project, r.recorded_at, r.id`

// wholeReadPageSQL reads the observations after the id @after, at most @rows of them. @projects,
// @befores and @last_txs carry each project's newest observation and its last row's transaction
// from the pages before; @read_projects and @read_txs are the reads' projects and transactions.
// It answers each row that starts a run of a read's transaction, marked by starts, and each
// project's last row of the page, marked by last, each with the project's newest observation
// before the row.
const wholeReadPageSQL = `
WITH page AS (
	SELECT o.project, o.id, o.observed_at, o.xmin::text::bigint AS tx
	FROM legion_observations o
	WHERE o.id > @after
	ORDER BY o.id
	LIMIT @rows
), walked AS (
	SELECT p.project, p.id, p.observed_at, p.tx,
		greatest(s.before, max(p.observed_at) OVER (PARTITION BY p.project ORDER BY p.id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING)) AS before,
		coalesce(lag(p.tx) OVER (PARTITION BY p.project ORDER BY p.id), s.last_tx) AS tx_before,
		row_number() OVER (PARTITION BY p.project ORDER BY p.id DESC) = 1 AS last
	FROM page p
	LEFT JOIN unnest(@projects::text[], @befores::timestamptz[], @last_txs::bigint[]) AS s(project, before, last_tx) ON s.project = p.project
), marked AS (
	SELECT w.*, w.tx_before IS DISTINCT FROM w.tx
		AND (w.project, w.tx) IN (SELECT r.project, r.tx FROM unnest(@read_projects::text[], @read_txs::bigint[]) AS r(project, tx)) AS starts
	FROM walked w
)
SELECT m.project, m.id, m.observed_at, m.tx, m.before, m.starts, m.last
FROM marked m
WHERE m.starts OR m.last
ORDER BY m.id`

// wholeReadPageRows is how many observations one page of wholeReadPageSQL walks.
const wholeReadPageRows = 100000

// The names a page binds the whole reads' marks by (historyTable.args), a read's at the same place
// in each: its project, its transaction, the first id of its rows, the stamp its rows carry, its
// time and the time of the project's good whole read before it.
const (
	wholeReadProjects = "whole_read_projects"
	wholeReadTxs      = "whole_read_txs"
	wholeReadFirstIDs = "whole_read_first_ids"
	wholeReadStamps   = "whole_read_stamps"
	wholeReadTimes    = "whole_read_times"
	wholeReadPrevious = "whole_read_previous"
)

// walkWholeReads answers the rows of each good whole read as six lists, a read's at the same place
// in each: its project, its transaction, the first id of its run, the stamp its rows carry, its
// read_at, and the read_at of the project's good whole read before it, null when Dispatch holds
// none. A copied observation of that project, transaction and run that carries the stamp is marked
// with the two times (historyTables): a whole read can record a change its stored message carried
// long before, when the intake was down, so a reader matches such a row against the state messages
// stored between the two reads. A read whose run is not found, or whose run's first row does not
// carry the stamp, marks nothing, and so does a read that wrote no row; the read after it still
// names it as its previous read.
// It walks the observations pageRows ids a statement; the copy walks wholeReadPageRows.
func walkWholeReads(ctx context.Context, db *dispatchDB, pageRows int) (map[string]any, error) {
	type read struct {
		Project  string
		Tx       int64
		ReadAt   time.Time
		Previous pgtype.Timestamptz
	}
	reads, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]read, error) { return pgx.CollectRows(rows, pgx.RowToStructByPos[read]) }, wholeReadsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the good whole reads: %w", err)
	}
	type key struct {
		project string
		tx      int64
	}
	type run struct {
		first      int64
		observedAt time.Time
		before     pgtype.Timestamptz
	}
	type state struct {
		before pgtype.Timestamptz
		lastTx int64
	}
	type row struct {
		Project    string
		ID         int64
		ObservedAt time.Time
		Tx         int64
		Before     pgtype.Timestamptz
		Starts     bool
		Last       bool
	}
	var readProjects []string
	var readTxs []int64
	for _, r := range reads {
		readProjects, readTxs = append(readProjects, r.Project), append(readTxs, r.Tx)
	}
	// newest is each read transaction's newest run start; carried is each project's newest
	// observation and last row's transaction after the pages walked so far.
	newest := map[key]run{}
	carried := map[string]state{}
	var after int64
	pages, slowest := 0, time.Duration(0)
	for len(reads) > 0 {
		projects, befores, lastTxs := []string{}, []pgtype.Timestamptz{}, []int64{}
		for project, s := range carried {
			projects, befores, lastTxs = append(projects, project), append(befores, s.before), append(lastTxs, s.lastTx)
		}
		began := time.Now()
		rows, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]row, error) { return pgx.CollectRows(rows, pgx.RowToStructByPos[row]) },
			wholeReadPageSQL, pgx.StrictNamedArgs{"after": after, "rows": pageRows, "projects": projects, "befores": befores,
				"last_txs": lastTxs, "read_projects": readProjects, "read_txs": readTxs})
		if err != nil {
			return nil, fmt.Errorf("walk the observations after id %d for the whole reads' rows: %w", after, err)
		}
		slowest = max(slowest, time.Since(began))
		if len(rows) == 0 {
			break
		}
		pages++
		for _, r := range rows {
			if r.Starts {
				newest[key{r.Project, r.Tx}] = run{first: r.ID, observedAt: r.ObservedAt, before: r.Before}
			}
			if r.Last {
				held := r.Before
				if !held.Valid || r.ObservedAt.After(held.Time) {
					held = pgtype.Timestamptz{Time: r.ObservedAt, Valid: true, InfinityModifier: pgtype.Finite}
				}
				carried[r.Project] = state{before: held, lastTx: r.Tx}
				after = max(after, r.ID)
			}
		}
	}
	projects, txs, firsts, stamps, times, previous := []string{}, []int64{}, []int64{}, []time.Time{}, []time.Time{}, []pgtype.Timestamptz{}
	for _, r := range reads {
		found, ok := newest[key{r.Project, r.Tx}]
		if !ok {
			continue
		}
		stamp := r.ReadAt
		if found.before.Valid && found.before.Time.Add(time.Microsecond).After(stamp) {
			stamp = found.before.Time.Add(time.Microsecond)
		}
		if !found.observedAt.Equal(stamp) {
			continue
		}
		projects, txs, firsts = append(projects, r.Project), append(txs, r.Tx), append(firsts, found.first)
		stamps, times, previous = append(stamps, found.observedAt), append(times, r.ReadAt), append(previous, r.Previous)
	}
	slog.Info("history whole reads", "good_reads", len(reads), "with_rows_marked", len(projects), "pages", pages,
		"slowest_page", slowest.Round(time.Millisecond).String())
	return map[string]any{wholeReadProjects: projects, wholeReadTxs: txs, wholeReadFirstIDs: firsts, wholeReadStamps: stamps,
		wholeReadTimes: times, wholeReadPrevious: previous}, nil
}
