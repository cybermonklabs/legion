// Command search-copy-measure times the statements of a keyword search page, split into the owner's steps and the
// caller's, on a copy of the Dispatch database. It reads the copy's address from DISPATCH_COPY_DATABASE_URL, runs
// no migration and starts no server. It prints numbers only: times, counts, sizes and the names of the indexes
// and tables in a plan. With -rls it also creates the request role, the row policies of the tables the caller's
// statements read and the functions those policies call, all in one transaction that it always rolls back, and
// then checks from a second connection that none of it is left.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type config struct {
	runs             int
	limit            int
	rls              bool
	statementTimeout time.Duration
	lockTimeout      time.Duration
	idleTimeout      time.Duration
	runTimeout       time.Duration
}

var searches = []string{"error", "build failed", "search", "release notes", "database migration timeout", "weekly meeting"}

var touchedTables = []string{
	"artifact_versions", "artifacts", "ask_block_texts", "asks", "comment_block_texts", "comments", "document_block_history",
	"events", "file_text", "graph_nodes", "graph_tuples", "issues", "messages", "projects",
}

func main() {
	var c config
	flag.IntVar(&c.runs, "runs", 6, "times each search runs for each reader; the first is reported apart")
	flag.IntVar(&c.limit, "limit", 20, "hits on a page")
	flag.BoolVar(&c.rls, "rls", false, "also measure under real row security, in one transaction that is always rolled back")
	flag.DurationVar(&c.statementTimeout, "statement-timeout", time.Minute, "limit of each statement")
	flag.DurationVar(&c.lockTimeout, "lock-timeout", 5*time.Second, "limit of each wait for a lock")
	flag.DurationVar(&c.idleTimeout, "idle-timeout", time.Minute, "the server ends a transaction left idle this long")
	flag.DurationVar(&c.runTimeout, "run-timeout", 45*time.Minute, "limit of the whole run")
	flag.Parse()
	os.Exit(run(c, os.Stdout))
}

type safeError struct{ text string }

func (e safeError) Error() string { return e.text }

func stepError(step string, err error) error {
	var safe safeError
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &safe):
		return safeError{step + ": " + safe.text}
	case errors.As(err, &pgErr):
		return safeError{step + ": SQLSTATE " + pgErr.Code}
	case errors.Is(err, context.DeadlineExceeded):
		return safeError{step + ": time limit"}
	case errors.Is(err, context.Canceled):
		return safeError{step + ": stopped"}
	case errors.Is(err, errNoWords), errors.Is(err, errKeysShape):
		return safeError{step + ": " + err.Error()}
	default:
		return safeError{step + ": failed (detail withheld)"}
	}
}

type report struct {
	out     *json.Encoder
	results []outcome
}

func (r *report) emit(value any) {
	_ = r.out.Encode(value)
}

func (r *report) note(kind string, fields map[string]any) {
	fields["kind"] = kind
	r.emit(fields)
}

func (r *report) failure(err error) {
	r.note("error", map[string]any{"error": stepError("run", err).Error()})
}

func run(c config, w io.Writer) int {
	out := &report{out: json.NewEncoder(w)}
	address := os.Getenv("DISPATCH_COPY_DATABASE_URL")
	if address == "" {
		out.note("error", map[string]any{"error": "DISPATCH_COPY_DATABASE_URL is empty"})
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, c.runTimeout)
	defer cancel()
	var before catalogState
	if c.rls {
		state, err := readCatalogState(ctx, address, c)
		if err != nil {
			out.failure(stepError("catalog before", err))
			return 1
		}
		before = state
		out.note("catalog_before", map[string]any{"state": before.String()})
	}
	conn, err := connect(ctx, address, c)
	if err != nil {
		out.failure(stepError("connect", err))
		return 1
	}
	exit := measureAll(ctx, conn, c, out)
	closeConn(ctx, conn)
	if c.rls {
		checkCtx, cancelCheck := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancelCheck()
		after, err := waitCatalogState(checkCtx, address, c)
		if err != nil {
			out.failure(stepError("catalog after", err))
			return 3
		}
		out.note("catalog_after", map[string]any{"state": after.String()})
		if after != before {
			out.note("error", map[string]any{"error": "the catalog differs from before the run: see catalog_before and catalog_after"})
			return 3
		}
		out.note("row_security_gone", map[string]any{"tables": rowSecurityTables(), "same_as_before": true})
	}
	out.summary()
	return exit
}

func measureAll(ctx context.Context, conn *pgx.Conn, c config, out *report) int {
	readers, err := chooseReaders(ctx, conn, out)
	if err != nil {
		out.failure(stepError("readers", err))
		return 1
	}
	scan := usableScanSettings(ctx, conn, out)
	exit := 0
	if err := measureMode(ctx, conn, nil, c, "owner", readers, scan, out); err != nil {
		out.failure(err)
		exit = 1
	}
	if c.rls && ctx.Err() == nil {
		if err := measureRowSecurity(ctx, conn, c, readers, scan, out); err != nil {
			out.failure(err)
			exit = 1
		}
	}
	return exit
}

func connect(ctx context.Context, address string, c config) (*pgx.Conn, error) {
	settings, err := pgx.ParseConfig(address)
	if err != nil {
		return nil, safeError{"DISPATCH_COPY_DATABASE_URL does not parse"}
	}
	settings.RuntimeParams["application_name"] = applicationName
	conn, err := pgx.ConnectConfig(ctx, settings)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `select set_config('statement_timeout', $1, false), set_config('lock_timeout', $2, false),
  set_config('idle_in_transaction_session_timeout', $3, false)`,
		strconv.FormatInt(c.statementTimeout.Milliseconds(), 10), strconv.FormatInt(c.lockTimeout.Milliseconds(), 10),
		strconv.FormatInt(c.idleTimeout.Milliseconds(), 10)); err != nil {
		closeConn(ctx, conn)
		return nil, err
	}
	return conn, nil
}

func closeConn(ctx context.Context, conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = conn.Close(closing)
}

func chooseReaders(ctx context.Context, conn *pgx.Conn, out *report) ([]reader, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer rollback(ctx, tx)
	rows, err := tx.Query(ctx, projectKeysSQL)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var private bool
	if err := tx.QueryRow(ctx, anyPrivateSQL).Scan(&private); err != nil {
		return nil, err
	}
	var items int64
	if err := tx.QueryRow(ctx, searchItemCountSQL).Scan(&items); err != nil {
		return nil, err
	}
	type size struct {
		key   string
		items int64
	}
	var sizes []size
	rows, err = tx.Query(ctx, projectSizesSQL)
	if err != nil {
		return nil, err
	}
	var key string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&key, &count}, func() error {
		sizes = append(sizes, size{key, count})
		return nil
	}); err != nil {
		return nil, err
	}
	largest, small := size{key: "copy-measure-none"}, size{key: "copy-measure-none"}
	if len(sizes) > 0 {
		largest, small = sizes[0], sizes[len(sizes)-1]
		for at := len(sizes) - 1; at >= 0; at-- {
			if sizes[at].items >= 100 {
				small = sizes[at]
				break
			}
		}
	}
	out.note("sizes", map[string]any{"projects": len(keys), "search_items": items, "projects_with_items": len(sizes),
		"largest_project_items": largest.items, "small_project_items": small.items, "any_private_project": private})
	return []reader{
		{name: "full", sees: keys, open: true, all: true, private: private},
		{name: "largest", sees: []string{largest.key}, private: private},
		{name: "small", sees: []string{small.key}, private: private},
	}, nil
}

func usableScanSettings(ctx context.Context, conn *pgx.Conn, out *report) []string {
	var usable []string
	skipped := 0
	for _, setting := range readScanSettings {
		tx, err := conn.Begin(ctx)
		if err != nil {
			skipped++
			continue
		}
		if _, err := tx.Exec(ctx, setting); err != nil {
			skipped++
		} else {
			usable = append(usable, setting)
		}
		rollback(ctx, tx)
	}
	out.note("read_settings", map[string]any{"used": len(usable), "skipped": skipped})
	return usable
}

func rollback(ctx context.Context, tx pgx.Tx) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = tx.Rollback(closing)
}

func measureMode(ctx context.Context, conn *pgx.Conn, outer pgx.Tx, c config, mode string, readers []reader, scan []string, out *report) error {
	for _, r := range readers {
		for number, words := range searches {
			for attempt := 1; attempt <= c.runs; attempt++ {
				if err := ctx.Err(); err != nil {
					return stepError(mode, err)
				}
				var tx pgx.Tx
				var err error
				if outer != nil {
					tx, err = outer.Begin(ctx)
				} else {
					tx, err = conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				}
				if err != nil {
					return stepError(mode+": begin", err)
				}
				s := searchRun{mode: mode, rls: outer != nil, reader: r, search: number + 1, words: words, run: attempt, limit: c.limit, scan: scan, c: c}
				result := s.measure(ctx, tx)
				if attempt == 1 && number == 0 && result.Error == "" {
					out.emit(s.screenPlan(ctx, tx))
				}
				rollback(ctx, tx)
				out.emit(result)
				out.results = append(out.results, result)
			}
		}
	}
	return nil
}

func measureRowSecurity(ctx context.Context, conn *pgx.Conn, c config, readers []reader, scan []string, out *report) (err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return stepError("row security: begin", err)
	}
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if rollbackErr := tx.Rollback(closing); rollbackErr != nil {
			out.note("error", map[string]any{"error": stepError("row security: rollback", rollbackErr).Error(), "then": "the connection is closed, which ends the transaction"})
			return
		}
		out.note("row_security_rolled_back", map[string]any{"done": true})
	}()
	counts, err := installRowSecurity(ctx, tx, c, touchedTables)
	out.note("row_security_setup", map[string]any{"made": counts.made, "present_already": counts.present, "statements": len(rowSecurityStatements)})
	if err != nil {
		return err
	}
	return measureMode(ctx, conn, tx, c, "rls", readers, scan, out)
}

func waitCatalogState(ctx context.Context, address string, c config) (catalogState, error) {
	var state catalogState
	var err error
	for range 20 {
		state, err = readCatalogState(ctx, address, c)
		if err == nil && state.others == 0 {
			return state, nil
		}
		select {
		case <-ctx.Done():
			return state, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return state, err
}

type planNode struct {
	NodeType string     `json:"Node Type"`
	Relation string     `json:"Relation Name"`
	Index    string     `json:"Index Name"`
	Plans    []planNode `json:"Plans"`
}

func (s searchRun) screenPlan(ctx context.Context, tx pgx.Tx) map[string]any {
	note := map[string]any{"kind": "screen_plan", "mode": s.mode, "reader": s.reader.name}
	if err := s.asCaller(ctx, tx); err != nil {
		note["error"] = stepError("screen plan", err).Error()
		return note
	}
	plan, form, err := explainScreen(ctx, tx)
	if err != nil {
		note["error"] = stepError("screen plan", err).Error()
		return note
	}
	var document []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &document); err != nil || len(document) == 0 {
		note["error"] = "screen plan: unreadable"
		return note
	}
	reads := map[string][]string{}
	var seq []string
	var walk func(node planNode)
	walk = func(node planNode) {
		if node.Relation != "" {
			if slices.Contains(securedTables, node.Relation) {
				read := node.NodeType
				if node.Index != "" {
					read += " using " + node.Index
				}
				reads[node.Relation] = append(reads[node.Relation], read)
			} else if node.NodeType == "Seq Scan" {
				seq = append(seq, node.Relation)
			}
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(document[0].Plan)
	byIndex := true
	for _, table := range securedTables {
		if len(reads[table]) == 0 {
			byIndex = false
		}
		for _, read := range reads[table] {
			if read == "Seq Scan" || read == "Bitmap Heap Scan" {
				byIndex = false
			}
		}
	}
	sort.Strings(seq)
	note["form"], note["reads"], note["every_table_read_by_index"], note["other_seq_scans"] = form, reads, byIndex, slices.Compact(seq)
	return note
}

func explainScreen(ctx context.Context, tx pgx.Tx) ([]byte, string, error) {
	var plan []byte
	if _, err := tx.Exec(ctx, "savepoint screen_plan"); err != nil {
		return nil, "", err
	}
	results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+screenSQL).ReadAll()
	if err == nil && len(results) == 1 && len(results[0].Rows) == 1 && len(results[0].Rows[0]) == 1 {
		plan = results[0].Rows[0][0]
		_, err = tx.Exec(ctx, "release savepoint screen_plan")
		return plan, "generic", err
	}
	if _, err := tx.Exec(ctx, "rollback to savepoint screen_plan"); err != nil {
		return nil, "", err
	}
	kinds := []string{"issue", "document", "comment", "ask", "message"}
	ids := []string{"copy-measure-0", "00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000000"}
	err = tx.QueryRow(ctx, "explain (format json) "+screenSQL, kinds, ids).Scan(&plan)
	return plan, "custom", err
}

type stepSummary struct {
	Kind        string  `json:"kind"`
	Mode        string  `json:"mode"`
	Reader      string  `json:"reader"`
	Search      int     `json:"search"`
	Step        string  `json:"step"`
	FirstMs     float64 `json:"first_ms"`
	MedianMs    float64 `json:"median_ms"`
	MaxMs       float64 `json:"max_ms"`
	WarmRuns    int     `json:"warm_runs"`
	Failed      int     `json:"failed_runs"`
	Hits        int     `json:"hits"`
	Total       int64   `json:"total"`
	TotalCapped bool    `json:"total_capped"`
	Picked      int     `json:"picked"`
	Dropped     int     `json:"dropped"`
	PickRounds  int     `json:"pick_rounds"`
	CountRounds int     `json:"count_rounds"`
	Varies      bool    `json:"counts_vary,omitempty"`
}

var summarySteps = []string{"engine", "pick", "screen", "rank", "page", "count_keys", "count_screen", "total"}

func (r *report) summary() {
	type key struct {
		mode, reader string
		search       int
	}
	groups := map[key][]outcome{}
	var order []key
	for _, result := range r.results {
		k := key{result.Mode, result.Reader, result.Search}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], result)
	}
	for _, k := range order {
		results := groups[k]
		var good []outcome
		failed := 0
		for _, result := range results {
			if result.Error != "" {
				failed++
				continue
			}
			good = append(good, result)
		}
		for _, step := range summarySteps {
			line := stepSummary{Kind: "step", Mode: k.mode, Reader: k.reader, Search: k.search, Step: step, Failed: failed}
			var warm []float64
			for _, result := range good {
				if result.First {
					line.FirstMs = result.Ms[step]
					continue
				}
				warm = append(warm, result.Ms[step])
			}
			if len(good) > 0 {
				last := good[len(good)-1]
				line.Hits, line.Total, line.TotalCapped, line.Picked, line.Dropped = last.Hits, last.Total, last.TotalCapped, last.Picked, last.Dropped
				line.PickRounds, line.CountRounds = last.PickRounds, last.CountRounds
				for _, result := range good {
					if result.Hits != last.Hits || result.Total != last.Total || result.Picked != last.Picked || result.Dropped != last.Dropped {
						line.Varies = true
					}
				}
			}
			sort.Float64s(warm)
			line.WarmRuns = len(warm)
			if len(warm) > 0 {
				line.MedianMs, line.MaxMs = median(warm), warm[len(warm)-1]
			}
			r.emit(line)
		}
	}
	fmt.Fprintln(os.Stderr, "search-copy-measure: done")
}

func median(sorted []float64) float64 {
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}
