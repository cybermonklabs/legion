package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// defaultSnapshotTables are the tables every effect snapshot compares row by row, beside the
// case's own (identifierBuiltRequest.ExtraTables). search_coverage_deltas and
// search_coverage_counts are a request's own effect: the counted tables' triggers write
// search_coverage_deltas inside the request's write (migration 20261124011834), and the fold that
// the write gives work moves them into search_coverage_counts (embedqueue/counts.go RunCounts,
// every coverageFoldInterval, 10 s, plus up to 1 s at W, B and H), which the settle after the
// request waits for (quiesceResult). The last four are the kept backlink counts' (B's 848e8ab9fd):
// a write's triggers mark the asks it reaches in backlink_marks and backlink_pending inside the
// write, and refs.KeptCounts, which every B and H process runs, turns them into a count in
// backlink_counts after the commit and deletes them (store/migrations/20261221015400 to
// 20261221015412 at B); the settle waits for it (identifierKeptCountsOwed). W has none of the four.
var defaultSnapshotTables = []string{
	"issues",
	"near_copy_checks",
	"events",
	"graph_tuples",
	"graph_nodes",
	"request_keys",
	"request_key_steps",
	"message_send_request_keys",
	"search_coverage_deltas",
	"search_coverage_counts",
	"backlink_counts",
	"backlink_marks",
	"backlink_pending",
	"backlink_count_epochs",
}

// identifierKeptCountsOwedQuery reads the work the kept backlink counts' worker owes: the marks it
// has yet to count, the pending rows it has yet to turn into marks, and the asks with no count,
// which it fills (refs/kept_counts_worker.go fillNext at B). Only a database with backlink_marks
// has these tables.
const identifierKeptCountsOwedQuery = `SELECT (SELECT count(*) FROM backlink_marks), (SELECT count(*) FROM backlink_pending),
	(SELECT count(*) FROM asks a WHERE NOT EXISTS (SELECT FROM backlink_counts c WHERE c.target_kind = 'ask' AND c.target_id = a.id::text))`

// identifierKeptCountsOwed is a settle's reading of the kept backlink counts' worker on a database
// that has its tables (present): owed while a mark, a pending row or an ask with no count stands.
// Each such fact is its own kind, so that a settle's waits name the fact it waited for, and the
// reason names each with its table and count.
func identifierKeptCountsOwed(present bool, marks, pending, uncounted int) (kinds []string, reason string) {
	if !present {
		return nil, ""
	}
	var facts []string
	for _, fact := range []struct {
		kind, text string
		n          int
	}{
		{"kept_counts_marks", "backlink_marks rows the kept backlink counts' worker has not counted", marks},
		{"kept_counts_pending", "backlink_pending rows the kept backlink counts' worker has not expanded", pending},
		{"kept_counts_uncounted", "asks with no backlink_counts row", uncounted},
	} {
		if fact.n > 0 {
			kinds = append(kinds, fact.kind)
			facts = append(facts, fmt.Sprintf("%s: %d", fact.text, fact.n))
		}
	}
	return kinds, strings.Join(facts, "; ")
}

// identifierKeptCountsSettle is a settle's reading of the kept backlink counts' worker: the marks,
// pending rows and asks with no count its first check found (identifierKeptCountsOwedQuery), and how
// long it then waited until none was owed. read is false on a database with none of the worker's
// tables (W's).
type identifierKeptCountsSettle struct {
	read                      bool
	marks, pending, uncounted int
	waited                    time.Duration
}

// String is the reading as a settle's log line states it, the same whether the settle waited or
// not.
func (k *identifierKeptCountsSettle) String() string {
	switch {
	case k == nil:
		return "kept_counts=[unread]"
	case !k.read:
		return "kept_counts=[no tables]"
	}
	return fmt.Sprintf("kept_counts=[marks=%d pending=%d uncounted=%d waited=%s]", k.marks, k.pending, k.uncounted, k.waited.Round(time.Millisecond))
}

// identifierKeylessComparedTables are tables whose key is a number drawn in the order concurrent
// writers commit, so an equal key on two sides names no same row: legion_reads.id is drawn as each
// project's runner records its read (legion/store.go insertRead), and one settings wake runs every
// configured project's runner at once (legion/intake.go SettingsChanged). An effect snapshot keys
// their rows as it keys a keyless table's, so the comparison pairs them one to one by their columns
// (identifierBindKeylessRows). The table is append-only but for retention deletes, so a row's key
// stays the same between one side's own snapshots.
var identifierKeylessComparedTables = map[string]bool{"legion_reads": true}

// compareBeforeAfter is the mode of the table guard's records in the difference inventory: each
// compares one stack's storage before a request with its storage after it, not two builds.
const compareBeforeAfter identifierComparisonMode = "before-after"

// identifierTableFingerprint is how a snapshot holds a table outside its compared set: the rows the
// table held, and the MD5 of every row version's ctid and xmin in ctid order, for a partitioned
// table every partition's under the root's name, each also by the partition that holds it. An
// insert, a delete and an update each change it, an update that writes every value as it was among
// them, since an update writes a row version of its own ctid and xmin. Nothing else a case runs
// moves a live row version: VACUUM keeps its ctid and freezing keeps the xmin it reads; only VACUUM
// FULL and CLUSTER rewrite a table. Images is, for a table of identifierJudgedTables alone, its rows
// by their key and what its rule reads beside them (identifierTableImage), read in the same
// statement.
type identifierTableFingerprint struct {
	Rows     int64
	Versions string
	Images   string
}

// captureEffectTables reads the storage of one effect snapshot from pool: every row of
// defaultSnapshotTables and of extraTables, the case's compared set, with its xmin (XMin), the
// render stamp witness of each artifact_versions row it reads (RenderStamps), the default expiry of
// each token row it reads (TokenLifetimeEnds), the last_seq of each
// owner its events rows name whose table it reads no rows of (identifierReadOwnerSeqs), the
// fingerprint of every other table of schema public (identifierGuardedTable), which
// identifierTableGuard holds unchanged between two snapshots, each partition with its root and
// bound (readIdentifierPartitionBounds), the rows a document compaction writes
// (readIdentifierDocRows), by which it names one, and, after those, each project's meaning vector
// partition (readProjectPartitions). Each table of readTables outside the compared set it reads
// alike into ReadRows, for the W-to-B list's builders, with no digest or render stamp, and
// fingerprints as every other table; a table the schema does not have is in neither.
func captureEffectTables(ctx context.Context, pool *pgxpool.Pool, extraTables, readTables []string) (identifierEffectSnapshot, error) {
	tableSet := map[string]struct{}{}
	for _, tbl := range defaultSnapshotTables {
		tableSet[tbl] = struct{}{}
	}
	for _, tbl := range extraTables {
		if tbl != "" && isSafeSQLIdent(tbl) {
			tableSet[tbl] = struct{}{}
		}
	}
	readOnly := map[string]bool{}
	for _, tbl := range readTables {
		if _, compared := tableSet[tbl]; !compared && tbl != "" && isSafeSQLIdent(tbl) {
			readOnly[tbl] = true
		}
	}
	tables := make([]string, 0, len(tableSet)+len(readOnly))
	for tbl := range tableSet {
		tables = append(tables, tbl)
	}
	for tbl := range readOnly {
		tables = append(tables, tbl)
	}
	slices.Sort(tables)

	snap := identifierEffectSnapshot{
		Tables: map[string]string{},
		Counts: map[string]int{},
		Probes: map[string]int64{},
		Rows:   map[string]identifierSnapshotTable{},
		At:     time.Now(),
	}
	if len(readOnly) > 0 {
		snap.ReadRows = make(map[string]identifierSnapshotTable, len(readOnly))
	}
	xactStart, err := identifierReadXact(ctx, pool)
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	snap.XactStart = xactStart

	for _, tbl := range tables {
		var exists bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`, tbl).Scan(&exists)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("check table %s existence: %w", tbl, err)
		}
		if !exists {
			continue
		}
		pkRows, err := pool.Query(ctx, `
			SELECT a.attname
			FROM pg_index i
			JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
			WHERE i.indrelid = (quote_ident('public') || '.' || quote_ident($1))::regclass
			  AND i.indisprimary
			ORDER BY array_position(i.indkey, a.attnum)`, tbl)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("read primary key of %s: %w", tbl, err)
		}
		var pkCols []string
		for pkRows.Next() {
			var col string
			if err := pkRows.Scan(&col); err != nil {
				pkRows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("scan primary key column of %s: %w", tbl, err)
			}
			pkCols = append(pkCols, col)
		}
		pkRows.Close()
		if err := pkRows.Err(); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("iterate primary key columns of %s: %w", tbl, err)
		}
		if identifierKeylessComparedTables[tbl] {
			pkCols = nil
		}

		// Each row's xmin, the transaction that last wrote it, is read in the row's own statement and
		// kept apart from its JSON (identifierSnapshotTable.XMin): the row's bytes and the table's
		// digest hold its columns alone. A read-only table has no digest and no render stamps, which
		// only a comparison reads.
		query := fmt.Sprintf(`SELECT row_to_json(r)::text, NULL::text, r.xmin::text FROM %s r ORDER BY 1`, tbl)
		if tbl == "artifact_versions" && !readOnly[tbl] {
			// A version's doc_update_row is the xmin of the doc_updates row standing at its
			// head_version (docs' RenderStampValues), a system column no row the snapshot reads
			// carries, so the snapshot reads it beside each version row. A build that stamps no
			// version has no head_version.
			var stamped bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'artifact_versions' AND column_name = 'head_version')`).Scan(&stamped); err != nil {
				return identifierEffectSnapshot{}, fmt.Errorf("check the render stamp of artifact_versions: %w", err)
			}
			if stamped {
				query = `SELECT row_to_json(r)::text,
					(SELECT u.xmin::text FROM doc_updates u WHERE u.artifact_id = r.artifact_id AND u.version = r.head_version),
					r.xmin::text
					FROM artifact_versions r ORDER BY 1`
			}
		}
		lifetime := false
		if slices.Contains(identifierTokenTables, tbl) && !readOnly[tbl] {
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND column_name = 'expires_at')`, tbl).Scan(&lifetime); err != nil {
				return identifierEffectSnapshot{}, fmt.Errorf("check the expiry of %s: %w", tbl, err)
			}
			if lifetime {
				query = fmt.Sprintf(`SELECT row_to_json(r)::text, %s, r.xmin::text FROM %s r ORDER BY 1`, identifierTokenLifetimeEnd, tbl)
			}
		}
		rows, err := pool.Query(ctx, query)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("snapshot table %s: %w", tbl, err)
		}
		var h hash.Hash
		if !readOnly[tbl] {
			h = sha256.New()
		}
		count := 0
		rowMap := map[string]map[string]json.RawMessage{}
		xmins := map[string]string{}
		for rows.Next() {
			var line, xmin string
			var stamp *string
			if err := rows.Scan(&line, &stamp, &xmin); err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("scan snapshot row of %s: %w", tbl, err)
			}
			if h != nil {
				_, _ = h.Write([]byte(line))
				_, _ = h.Write([]byte{'\n'})
			}
			count++
			var cols map[string]json.RawMessage
			if err := json.Unmarshal([]byte(line), &cols); err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("decode snapshot row of %s: %w", tbl, err)
			}
			rowKey, err := identifierSnapshotRowKey(pkCols, cols)
			if err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("key snapshot row of %s: %w", tbl, err)
			}
			rowMap[rowKey] = cols
			xmins[rowKey] = xmin
			switch {
			case stamp != nil && lifetime:
				if snap.TokenLifetimeEnds == nil {
					snap.TokenLifetimeEnds = map[string]string{}
				}
				snap.TokenLifetimeEnds[rowKey] = *stamp
			case stamp != nil:
				if snap.RenderStamps == nil {
					snap.RenderStamps = map[string]string{}
				}
				snap.RenderStamps[rowKey] = *stamp
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("iterate snapshot rows of %s: %w", tbl, err)
		}
		table := identifierSnapshotTable{PrimaryKey: pkCols, Rows: rowMap, XMin: xmins}
		if readOnly[tbl] {
			snap.ReadRows[tbl] = table
			continue
		}
		snap.Tables[tbl] = hex.EncodeToString(h.Sum(nil))
		snap.Counts[tbl] = count
		snap.Rows[tbl] = table
	}
	if _, read := snap.Rows["search_text_versions_spec"]; read {
		if snap.FillToken, err = identifierReadFillToken(ctx, pool); err != nil {
			return identifierEffectSnapshot{}, err
		}
	}
	if snap.OwnerSeqs, err = identifierReadOwnerSeqs(ctx, pool, snap); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.DecisionBlocks, err = identifierReadDecisionBlocks(ctx, pool, snap); err != nil {
		return identifierEffectSnapshot{}, err
	}
	unlisted, err := readUnlistedTableFingerprints(ctx, pool, tableSet)
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	snap.Unlisted = unlisted
	if snap.PartitionBounds, err = readIdentifierPartitionBounds(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.DocRows, err = readIdentifierDocRows(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.Partitions, err = readProjectPartitions(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.XactEnd, err = identifierReadXact(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	return snap, nil
}

// identifierReadXact reads the database's transaction snapshot, pg_current_snapshot(), which an
// effect snapshot keeps at its two ends (identifierEffectSnapshot.XactStart, XactEnd).
func identifierReadXact(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var snap string
	if err := pool.QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&snap); err != nil {
		return "", fmt.Errorf("read the transaction snapshot: %w", err)
	}
	return snap, nil
}

// identifierReadFillToken reads the token of the keyword fill's cursor row (search_text_versions_fill
// id 1), which every search_text_versions_spec row that cursor's passes wrote carries, "" where the
// fill has no cursor row.
func identifierReadFillToken(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var token *string
	if err := pool.QueryRow(ctx, `SELECT (SELECT token::text FROM search_text_versions_fill WHERE id = 1)`).Scan(&token); err != nil {
		return "", fmt.Errorf("read the keyword fill's cursor token: %w", err)
	}
	if token == nil {
		return "", nil
	}
	return *token, nil
}

// identifierReadOwnerSeqs reads, by the owner's key, the last_seq of each owner an events row of
// snap names (identifierEventOwners) whose table snap reads no rows of, as snap reads the issues its
// events rows name, so each owed_seq a window wrote has its owner's last_seq after the window to be
// judged against (judgeOwedSeqs), whatever tables the case compares.
func identifierReadOwnerSeqs(ctx context.Context, pool *pgxpool.Pool, snap identifierEffectSnapshot) (map[string]int64, error) {
	out := map[string]int64{}
	for _, owner := range identifierEventOwners {
		if _, read := snap.Rows[owner.table]; read {
			continue
		}
		seen := map[string]bool{}
		var keys []string
		for _, row := range snap.Rows["events"].Rows {
			v, err := decodeStrictJSON(row[owner.column])
			if err != nil || v == nil || seen[fmt.Sprint(v)] {
				continue
			}
			seen[fmt.Sprint(v)] = true
			keys = append(keys, fmt.Sprint(v))
		}
		if len(keys) == 0 {
			continue
		}
		rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT %s::text, last_seq FROM %s WHERE %s::text = ANY($1)`, owner.key, owner.table, owner.key), keys)
		if err != nil {
			return nil, fmt.Errorf("read the last_seq of the %s events rows name: %w", owner.table, err)
		}
		for rows.Next() {
			var key string
			var last int64
			if err := rows.Scan(&key, &last); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan the last_seq of the %s events rows name: %w", owner.table, err)
			}
			out[owner.column+"="+key] = last
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the last_seq of the %s events rows name: %w", owner.table, err)
		}
	}
	return out, nil
}

// identifierDecisionBlock is a decision_keeps row's document and block as a snapshot read them
// beside the row: its artifact's ref_key and issue_key ("" for a project's document), and whether
// document_blocks holds the row's block of that artifact.
type identifierDecisionBlock struct {
	RefKey, IssueKey string
	Held             bool
}

// identifierReadDecisionBlocks reads, for each decision_keeps row of snap, its document's ref_key
// and issue_key and whether document_blocks holds its block (identifierDecisionBlock), by
// "<artifact_id>/<block_id>", so a keep's tuples from its block's node can be held to the address
// its build forms from them (identifierOwnDecisionBlocks); nil where snap reads no decision_keeps
// rows. A row whose artifact no artifacts row holds is left out, and the judge names it.
func identifierReadDecisionBlocks(ctx context.Context, pool *pgxpool.Pool, snap identifierEffectSnapshot) (map[string]identifierDecisionBlock, error) {
	keeps, read := snap.Rows["decision_keeps"]
	if !read {
		return nil, nil
	}
	var artifacts, blocks []string
	for _, row := range keeps.Rows {
		var artifact, block string
		if json.Unmarshal(row["artifact_id"], &artifact) != nil || json.Unmarshal(row["block_id"], &block) != nil {
			return nil, fmt.Errorf("read a decision_keeps row's artifact_id and block_id")
		}
		artifacts, blocks = append(artifacts, artifact), append(blocks, block)
	}
	rows, err := pool.Query(ctx, `SELECT k.artifact_id, k.block_id, a.ref_key, coalesce(a.issue_key, ''),
			EXISTS (SELECT FROM document_blocks b WHERE b.artifact_id = a.id AND b.block_id = k.block_id)
		FROM unnest($1::text[], $2::text[]) AS k(artifact_id, block_id) JOIN artifacts a ON a.id = k.artifact_id::uuid`, artifacts, blocks)
	if err != nil {
		return nil, fmt.Errorf("read the documents and blocks of the decision_keeps rows: %w", err)
	}
	out := map[string]identifierDecisionBlock{}
	for rows.Next() {
		var artifact, block string
		var found identifierDecisionBlock
		if err := rows.Scan(&artifact, &block, &found.RefKey, &found.IssueKey, &found.Held); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan the document and block of a decision_keeps row: %w", err)
		}
		out[artifact+"/"+block] = found
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the documents and blocks of the decision_keeps rows: %w", err)
	}
	return out, nil
}

// identifierGuardedTable is the catalog's condition, over pg_class c, for a table as every guard
// names it: an ordinary or a partitioned table that is no partition. A guard reads a partitioned
// table's rows through it, so each row a partition holds reads under the name of the table at the
// root of its tree (pg_partition_root), never under the partition's own name, and the partitions
// themselves are schema, read apart with their bounds and compared by name
// (readIdentifierPartitionBounds, identifierPartitionChanges). An ordinary table that only looks
// like a partition by its name is a table of its own.
const identifierGuardedTable = `c.relkind IN ('r', 'p') AND NOT c.relispartition`

// readUnlistedTableFingerprints fingerprints every table of schema public that compared does not
// name in two statements: the catalog's list of the tables (identifierGuardedTable), and one
// statement that scans each of them once and reads only the ctid and xmin of its row versions, and
// for each table of identifierJudgedTables its rows and what its rule reads beside them (Images), so
// every image holds the database as of one moment. A partitioned table is scanned through itself,
// its row versions also by the partition that holds each, since a ctid names a place in one
// partition alone.
func readUnlistedTableFingerprints(ctx context.Context, pool *pgxpool.Pool, compared map[string]struct{}) (map[string]identifierTableFingerprint, error) {
	listed, err := pool.Query(ctx, `
		SELECT c.relname::text, c.relkind = 'p' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND `+identifierGuardedTable+` ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list the tables of schema public: %w", err)
	}
	type table struct {
		name        string
		partitioned bool
	}
	all, err := pgx.CollectRows(listed, func(row pgx.CollectableRow) (table, error) {
		var tbl table
		err := row.Scan(&tbl.name, &tbl.partitioned)
		return tbl, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the tables of schema public: %w", err)
	}
	var tables []table
	for _, tbl := range all {
		if _, ok := compared[tbl.name]; !ok {
			tables = append(tables, tbl)
		}
	}
	out := make(map[string]identifierTableFingerprint, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	var query strings.Builder
	for i, tbl := range tables {
		if i > 0 {
			query.WriteString("\nUNION ALL ")
		}
		images := "NULL::text"
		if key, judged := identifierJudgedTables[tbl.name]; judged {
			images = identifierImageSQL(tbl.name, key)
		}
		versions, order := `r.ctid::text || ' ' || r.xmin::text`, `r.ctid`
		if tbl.partitioned {
			versions, order = `r.tableoid::text || ' ' || `+versions, `r.tableoid, r.ctid`
		}
		fmt.Fprintf(&query, `SELECT %d, count(*), coalesce(md5(string_agg(%s, ',' ORDER BY %s)), ''), %s FROM %s r`,
			i, versions, order, images, pgx.Identifier{"public", tbl.name}.Sanitize())
	}
	fingerprints, err := pool.Query(ctx, query.String())
	if err != nil {
		return nil, fmt.Errorf("fingerprint the tables outside the compared set: %w", err)
	}
	defer fingerprints.Close()
	for fingerprints.Next() {
		var at int
		var fingerprint identifierTableFingerprint
		var images *string
		if err := fingerprints.Scan(&at, &fingerprint.Rows, &fingerprint.Versions, &images); err != nil {
			return nil, fmt.Errorf("scan a table fingerprint: %w", err)
		}
		if images != nil {
			image, err := identifierCompleteImage(pool.Config().ConnString(), tables[at].name, *images)
			if err != nil {
				return nil, err
			}
			fingerprint.Images = image
		}
		out[tables[at].name] = fingerprint
	}
	if err := fingerprints.Err(); err != nil {
		return nil, fmt.Errorf("read the table fingerprints: %w", err)
	}
	return out, nil
}

// identifierPartitionSchema is one partition of a partitioned table of schema public as the catalog
// holds it: the table at the root of its tree (pg_partition_root), under whose name the guards read
// its rows, its bound as pg_get_expr writes it, and whether a detach of it is pending.
type identifierPartitionSchema struct {
	Root, Bound string
	Pending     bool
}

// String is the partition's schema as a guard's finding names it.
func (p identifierPartitionSchema) String() string {
	if p.Pending {
		return fmt.Sprintf("of %s %s, detach pending", p.Root, p.Bound)
	}
	return fmt.Sprintf("of %s %s", p.Root, p.Bound)
}

// readIdentifierPartitionBounds reads, by name, every partition of schema public that is a table,
// ordinary or partitioned, with the table at the root of its tree and its bound
// (identifierPartitionSchema): none, an empty map, on a database with no partitioned table, as W's.
// A partitioned table's index has partitions too, which have no bound. It writes each bound with
// pg_get_expr(relpartbound, 0), as store.TextTreePartitions does, so it opens no partition and
// waits behind no lock on one.
func readIdentifierPartitionBounds(ctx context.Context, pool *pgxpool.Pool) (map[string]identifierPartitionSchema, error) {
	rows, err := pool.Query(ctx, `
		SELECT c.relname::text, r.relname::text, pg_get_expr(c.relpartbound, 0), i.inhdetachpending
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_class r ON r.oid = pg_partition_root(c.oid)
		JOIN pg_inherits i ON i.inhrelid = c.oid
		WHERE n.nspname = 'public' AND c.relispartition AND c.relkind IN ('r', 'p')`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of schema public: %w", err)
	}
	defer rows.Close()
	out := map[string]identifierPartitionSchema{}
	for rows.Next() {
		var name string
		var partition identifierPartitionSchema
		if err := rows.Scan(&name, &partition.Root, &partition.Bound, &partition.Pending); err != nil {
			return nil, fmt.Errorf("scan a partition of schema public: %w", err)
		}
		out[name] = partition
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the partitions of schema public: %w", err)
	}
	return out, nil
}

// identifierPartitionChange is a partition two snapshots' catalogs hold apart: created or attached
// between them (Before nil), detached or dropped (After nil), or held under another root, with
// another bound, or into or out of a pending detach.
type identifierPartitionChange struct {
	Before, After *identifierPartitionSchema
}

func (p identifierPartitionChange) detail() string {
	switch {
	case p.Before == nil:
		return "a partition was created or attached between its two snapshots, " + p.After.String()
	case p.After == nil:
		return "a partition was detached or dropped between its two snapshots, " + p.Before.String()
	}
	return fmt.Sprintf("a partition moved between its two snapshots, %s before and %s after", p.Before, p.After)
}

// identifierPartitionChanges is each partition before's and after's catalogs hold apart
// (identifierPartitionChange), by its name, in name order, but for the partition of the one project
// the window created (identifierProjectWindowPartition): the guards fold a partition's rows into its
// root's name, but a partition one side has and the other lacks, or has with another bound, is a
// difference of its own, whether or not its root is compared and whatever rows it holds. None where
// either snapshot read no catalog.
func identifierPartitionChanges(before, after identifierEffectSnapshot) []identifierTableChange {
	if before.PartitionBounds == nil || after.PartitionBounds == nil {
		return nil
	}
	own := identifierProjectWindowPartition(before, after)
	var changes []identifierTableChange
	for _, name := range sortedMapKeys(before.PartitionBounds, after.PartitionBounds) {
		old, had := before.PartitionBounds[name]
		next, has := after.PartitionBounds[name]
		if (had == has && old == next) || (!had && name == own) {
			continue
		}
		change := identifierPartitionChange{}
		if had {
			change.Before = &old
		}
		if has {
			change.After = &next
		}
		changes = append(changes, identifierTableChange{Table: name, Partition: &change})
	}
	return changes
}

// identifierTableChange is a table outside a pair of snapshots' compared set that changed between
// them, with its fingerprint in each, nil where the table was absent, and for a table of
// identifierJudgedTables the writes its rule refused (identifierJudgedViolations). Landed names each
// document compaction that wrote the table between them (identifierCompactionLandings); such a
// change of a compared table, or one the snapshots hold no fingerprint of, has no fingerprint.
// Partition is set where Table names a partition their catalogs hold apart
// (identifierPartitionChanges), which has no fingerprint either.
type identifierTableChange struct {
	Table         string
	Before, After *identifierTableFingerprint
	Partition     *identifierPartitionChange
	Violations    []string
	Landed        []string
}

func (c identifierTableChange) detail() string {
	switch {
	case c.Partition != nil:
		return c.Partition.detail()
	case len(c.Landed) > 0:
		return "a document compaction landed between its two snapshots: " + strings.Join(c.Landed, "; ")
	case c.Before == nil:
		return "a table outside the case's compared set was created between its two snapshots"
	case c.After == nil:
		return "a table outside the case's compared set was dropped between its two snapshots"
	case len(c.Violations) > 0:
		return "a write its table's rule refuses: " + strings.Join(c.Violations, "; ")
	}
	return "a row of a table outside the case's compared set was inserted, updated or deleted between its two snapshots"
}

func (c identifierTableChange) message() string {
	if c.Partition != nil {
		return fmt.Sprintf("partition %s: %s", c.Table, c.detail())
	}
	if c.Before == nil && c.After == nil {
		return fmt.Sprintf("table %s: %s", c.Table, c.detail())
	}
	rows := func(fingerprint *identifierTableFingerprint) string {
		if fingerprint == nil {
			return "absent"
		}
		return fmt.Sprint(fingerprint.Rows)
	}
	return fmt.Sprintf("table %s outside the compared set changed: %s (rows before=%s after=%s)", c.Table, c.detail(), rows(c.Before), rows(c.After))
}

// identifierDocRows is how a snapshot holds the rows a document compaction writes: by artifact,
// the xmin of each doc_updates row by its version, and each artifact doc_compaction_owed names.
type identifierDocRows struct {
	Updates map[string]map[int64]string
	Owed    map[string]bool
}

// readIdentifierDocRows reads identifierDocRows from pool in one statement, so both tables hold the
// database as of one moment; nil where the database has no doc_updates table.
func readIdentifierDocRows(ctx context.Context, pool *pgxpool.Pool) (*identifierDocRows, error) {
	var hasUpdates, hasOwed bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.doc_updates') IS NOT NULL, to_regclass('public.doc_compaction_owed') IS NOT NULL`).Scan(&hasUpdates, &hasOwed); err != nil {
		return nil, fmt.Errorf("find the document tables: %w", err)
	}
	if !hasUpdates {
		return nil, nil
	}
	query := `SELECT artifact_id::text, version, xmin::text FROM doc_updates`
	if hasOwed {
		query += ` UNION ALL SELECT artifact_id::text, NULL::bigint, NULL::text FROM doc_compaction_owed`
	}
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read the document rows a compaction writes: %w", err)
	}
	defer rows.Close()
	out := &identifierDocRows{Updates: map[string]map[int64]string{}, Owed: map[string]bool{}}
	for rows.Next() {
		var artifact string
		var version *int64
		var xmin *string
		if err := rows.Scan(&artifact, &version, &xmin); err != nil {
			return nil, fmt.Errorf("scan a document row a compaction writes: %w", err)
		}
		if version == nil {
			out.Owed[artifact] = true
			continue
		}
		if out.Updates[artifact] == nil {
			out.Updates[artifact] = map[int64]string{}
		}
		out.Updates[artifact][*version] = *xmin
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document rows a compaction writes: %w", err)
	}
	return out, nil
}

// identifierCompactionLanding is one document compaction's write between two snapshots: the table
// it wrote and a line naming it.
type identifierCompactionLanding struct{ Table, Line string }

// identifierCompactionLandings is each document compaction that wrote between before and after, by
// the writes only a compaction makes, the same at W 6cece6d2, B d00d0711 and H: a fold
// (writeCompaction, compaction.go:211-218), which rewrites one row of a document in place, its xmin
// changed, and deletes every row below it; and doc_compaction_owed letting go of a document one of
// whose rows stands in both snapshots (writeCompaction at compaction.go:221, the sweep's
// forgetCompactionCandidate at compaction_sweep.go:116). An append only adds rows; a rebuild, a
// document's delete and an artifact's removal take every row and the entry with them (RebuildTx and
// PgVersioned.Delete in persistence.go, api's artifactRemovalClears at W); a prune deletes only rows
// above the head it keeps (persistence.go finishPruneStatement). None of those is named.
func identifierCompactionLandings(before, after *identifierDocRows) []identifierCompactionLanding {
	if before == nil || after == nil {
		return nil
	}
	var out []identifierCompactionLanding
	for _, artifact := range slices.Sorted(maps.Keys(before.Updates)) {
		old, next := before.Updates[artifact], after.Updates[artifact]
		var deleted []int64
		for version := range old {
			if _, stands := next[version]; !stands {
				deleted = append(deleted, version)
			}
		}
		if len(deleted) == 0 {
			continue
		}
		below := slices.Max(deleted)
		for _, version := range slices.Sorted(maps.Keys(next)) {
			if xmin, had := old[version]; had && version > below && xmin != next[version] {
				out = append(out, identifierCompactionLanding{Table: "doc_updates", Line: fmt.Sprintf("artifact %s folded %d rows below version %d into it", artifact, len(deleted), version)})
				break
			}
		}
	}
	for _, artifact := range slices.Sorted(maps.Keys(before.Owed)) {
		if after.Owed[artifact] {
			continue
		}
		for version := range before.Updates[artifact] {
			if _, stands := after.Updates[artifact][version]; stands {
				out = append(out, identifierCompactionLanding{Table: "doc_compaction_owed", Line: fmt.Sprintf("doc_compaction_owed let go of artifact %s, whose rows still stand", artifact)})
				break
			}
		}
	}
	return out
}

// identifierCompactionChanges puts each compaction landing on the change of the table it wrote,
// and adds a change for each table it wrote that changes holds none of: one the snapshots compare,
// or hold no fingerprint of.
func identifierCompactionChanges(changes []identifierTableChange, landings []identifierCompactionLanding) []identifierTableChange {
	byTable := map[string][]string{}
	for _, landing := range landings {
		byTable[landing.Table] = append(byTable[landing.Table], landing.Line)
	}
	for i := range changes {
		if lines, ok := byTable[changes[i].Table]; ok {
			changes[i].Landed = lines
			delete(byTable, changes[i].Table)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		changes = append(changes, identifierTableChange{Table: table, Landed: byTable[table]})
	}
	return changes
}

// identifierUnlistedTableChanges is each table outside before's and after's compared set whose
// fingerprint differs between them, and each that one of them holds and the other holds nowhere,
// created or dropped between them, and then each partition their catalogs hold apart, compared set
// or not (identifierPartitionChanges). A table that one of them compares is left to the compared
// tables' diff, which names it (identifierSnapshotTableDiffs).
func identifierUnlistedTableChanges(before, after identifierEffectSnapshot) []identifierTableChange {
	var changes []identifierTableChange
	if before.Unlisted != nil && after.Unlisted != nil {
		for _, table := range sortedMapKeys(before.Unlisted, after.Unlisted) {
			old, had := before.Unlisted[table]
			next, has := after.Unlisted[table]
			_, comparedBefore := before.Tables[table]
			_, comparedAfter := after.Tables[table]
			switch {
			case had && has:
				if violations, judged := identifierJudgedViolations(table, before, after); judged {
					if len(violations) > 0 {
						changes = append(changes, identifierTableChange{Table: table, Before: &old, After: &next, Violations: violations})
					}
					continue
				}
				if old != next {
					changes = append(changes, identifierTableChange{Table: table, Before: &old, After: &next})
				}
			case comparedBefore || comparedAfter:
			case had:
				changes = append(changes, identifierTableChange{Table: table, Before: &old})
			default:
				changes = append(changes, identifierTableChange{Table: table, After: &next})
			}
		}
	}
	return append(changes, identifierPartitionChanges(before, after)...)
}

// identifierProjectPartition is one project's meaning vector partition as a snapshot reads it: the
// table the project's key names (meaning_vectors_partition_name, migration 20261212052520:29-32 at
// B d00d0711 and H), whether the catalog holds that table attached to meaning_vectors, and how many
// rows of the project meaning_vectors_default holds, which the partition step moves into the table
// it creates (store/meaning_vectors_partitions.go:110-115 at B and H).
type identifierProjectPartition struct {
	Table       string
	Attached    bool
	DefaultRows int64
}

// readProjectPartitions reads, by project key, the meaning vector partition of each project of the
// database at pool, as the index build loop's pass finds the ones it lacks
// (store/meaning_vectors_partitions.go:25-28 at B d00d0711 and H), and nil for a database with no
// table meaning_vectors, as W's.
func readProjectPartitions(ctx context.Context, pool *pgxpool.Pool) (map[string]identifierProjectPartition, error) {
	var partitioned bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.meaning_vectors') IS NOT NULL`).Scan(&partitioned); err != nil {
		return nil, fmt.Errorf("find table meaning_vectors: %w", err)
	}
	if !partitioned {
		return nil, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT p.key, public.meaning_vectors_partition_name(p.key), EXISTS (
			SELECT 1 FROM pg_inherits h JOIN pg_class c ON c.oid = h.inhrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE h.inhparent = 'public.meaning_vectors'::regclass AND n.nspname = 'public'
			  AND c.relname = public.meaning_vectors_partition_name(p.key)),
			(SELECT count(*) FROM public.meaning_vectors_default d WHERE d.project_key = p.key)
		FROM public.projects p`)
	if err != nil {
		return nil, fmt.Errorf("read the meaning vector partitions of the projects: %w", err)
	}
	defer rows.Close()
	partitions := map[string]identifierProjectPartition{}
	for rows.Next() {
		var key string
		var partition identifierProjectPartition
		if err := rows.Scan(&key, &partition.Table, &partition.Attached, &partition.DefaultRows); err != nil {
			return nil, fmt.Errorf("scan a project's meaning vector partition: %w", err)
		}
		partitions[key] = partition
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the meaning vector partitions of the projects: %w", err)
	}
	return partitions, nil
}

// identifierPartitionBound is how long a settle waits for every project's meaning vector partition.
// The settle runs the partition step itself, but an attach that waits past its 500 ms
// lock_timeout, behind any statement reading meaning_vectors_default, the table guard's fingerprint
// among them, leaves its project to the next pass of RunMeaningVectorIndexBuild
// (store/meaning_vectors_partitions.go:55-60,72,92 at B d00d0711 and H), which every process runs
// with no lease and no setting and which sleeps a minute after each pass's index builds
// (api/meaning_vectors_indexes.go:14-32 and cmd/dispatch/startup_store_loops.go:278 at B and H), so
// the bound holds two passes and 30 s for their statements.
const identifierPartitionBound = 2*time.Minute + 30*time.Second

// identifierPartitionsMissing is, in key order, each project of partitions whose meaning vector
// partition the catalog does not hold attached. A database with no table meaning_vectors has none.
func identifierPartitionsMissing(partitions map[string]identifierProjectPartition) []string {
	var missing []string
	for _, key := range slices.Sorted(maps.Keys(partitions)) {
		if !partitions[key].Attached {
			missing = append(missing, key)
		}
	}
	return missing
}

// identifierPartitionSettle is what one settle's partition step did: how many projects lacked their
// partition as it began, whether it ran the product's partition step, and how long it took.
type identifierPartitionSettle struct {
	Missing int
	Ensured bool
	Waited  time.Duration
}

// identifierAwaitPartitions is the partition step of a settle before a window: where read, the
// database's projects and their partitions (readProjectPartitions), finds a project without its
// attached partition, it runs ensure once, the product's own partition step, and then reads again
// until every project has one, failing at bound naming each project that still lacks it. The index
// build loop would otherwise create those tables at its next pass, inside whatever window that
// pass falls in. A project whose rows meaning_vectors_default holds is refused before ensure runs:
// the step would move them and queue their owners' repairs between windows, where no guard reads
// them, and the harness runs every build without vectors.
func identifierAwaitPartitions(ctx context.Context, read func(context.Context) (map[string]identifierProjectPartition, error), ensure func(context.Context) error, bound time.Duration) (identifierPartitionSettle, error) {
	start := time.Now()
	var settle identifierPartitionSettle
	finish := func(err error) (identifierPartitionSettle, error) {
		settle.Waited = time.Since(start)
		return settle, err
	}
	partitions, err := read(ctx)
	if err != nil {
		return finish(fmt.Errorf("read the meaning vector partitions: %w", err))
	}
	missing := identifierPartitionsMissing(partitions)
	settle.Missing = len(missing)
	if len(missing) == 0 {
		return finish(nil)
	}
	var moving []string
	for _, key := range missing {
		if rows := partitions[key].DefaultRows; rows > 0 {
			moving = append(moving, fmt.Sprintf("%s (%d rows)", key, rows))
		}
	}
	if len(moving) > 0 {
		return finish(fmt.Errorf("meaning_vectors_default holds rows of projects %s, which the partition step would move", strings.Join(moving, ", ")))
	}
	settle.Ensured = true
	if err := ensure(ctx); err != nil {
		return finish(fmt.Errorf("run the partition step for projects %s: %w", strings.Join(missing, ", "), err))
	}
	deadline := start.Add(bound)
	for {
		if partitions, err = read(ctx); err != nil {
			return finish(fmt.Errorf("read the meaning vector partitions of projects %s: %w", strings.Join(missing, ", "), err))
		}
		if missing = identifierPartitionsMissing(partitions); len(missing) == 0 {
			return finish(nil)
		}
		if !time.Now().Before(deadline) {
			return finish(fmt.Errorf("meaning vector partitions still unattached %s after the settle began, of projects %s", bound, strings.Join(missing, ", ")))
		}
		select {
		case <-ctx.Done():
			return finish(fmt.Errorf("%w with meaning vector partitions still unattached, of projects %s", ctx.Err(), strings.Join(missing, ", ")))
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// identifierProjectWindowPartition is the one partition a window may create: the attached meaning
// vector partition of the one project the window created on its side. The settle before the
// window leaves no other project without one (identifierAwaitPartitions), but the index build
// loop's pass creates and attaches that project's in one transaction at whatever moment its minute
// brings (store/meaning_vectors_partitions.go:65-120 at B d00d0711 and H), the window's own
// included. It is "" where either snapshot read no project partitions, the window created no
// project or more than one, the partition is not attached to meaning_vectors, or the window
// created any table or partition but that one: each such window's new partitions then fail as every
// other partition change does (identifierPartitionChanges), and its new tables as every other new
// table.
func identifierProjectWindowPartition(before, after identifierEffectSnapshot) string {
	if before.Partitions == nil || after.Partitions == nil {
		return ""
	}
	var created []string
	for key := range after.Partitions {
		if _, had := before.Partitions[key]; !had {
			created = append(created, key)
		}
	}
	if len(created) != 1 {
		return ""
	}
	partition := after.Partitions[created[0]]
	held := func(snap identifierEffectSnapshot, name string) bool {
		_, unlisted := snap.Unlisted[name]
		_, compared := snap.Tables[name]
		_, read := snap.Rows[name]
		_, partitioned := snap.PartitionBounds[name]
		return unlisted || compared || read || partitioned
	}
	var names []string
	for _, name := range slices.Concat(slices.Collect(maps.Keys(after.Unlisted)), slices.Collect(maps.Keys(after.Tables)),
		slices.Collect(maps.Keys(after.Rows)), slices.Collect(maps.Keys(after.PartitionBounds))) {
		if !held(before, name) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if !partition.Attached || len(names) != 1 || names[0] != partition.Table || after.PartitionBounds[partition.Table].Root != "meaning_vectors" {
		return ""
	}
	return partition.Table
}

// identifierJudgedTables are the tables outside a case's compared set whose writes a rule of their
// own judges in place of the fingerprint, by the key expression of their rows: the stack's own
// renewals (identifierOwnRowTables, identifierOwnRowChanges), the persisted event horizon
// (identifierEventHorizonViolations), the worker cursors (identifierCursorTables,
// identifierCursorViolations), the CI intake's position (identifierCIPositionViolations), what a
// request's own credential writes (identifierOwnRequestTables, identifierOwnRequestRowChanges) and
// the claim renewals of B's relay (identifierRelayRenewalTables, identifierRelayRenewals).
var identifierJudgedTables = map[string]string{
	"duty_holds":                "r.name",
	"duty_passes":               "r.lease",
	"server_processes":          "r.instance::text",
	"event_horizon":             "r.id::text",
	"search_text_versions_fill": "r.id::text",
	"issue_facts_cursor":        "r.name",
	"ci_event_positions":        "r.durable || ' ' || r.worker::text",
	"dpop_proofs":               "r.jti || ' ' || r.htu",
	"agent_tokens":              "r.id::text",
	"agent_read_tokens":         "r.id::text",
	"people":                    "r.email",
	"session_owners":            "r.ctid::text",
	"comment_deliveries":        "r.comment_id::text || ' ' || r.target || ' ' || r.attempt::text",
	"message_deliveries":        "r.message_id::text || ' ' || r.attempt::text",
	"delivery_intents":          "r.id::text",
}

// identifierOwnRowTables are the tables a Dispatch process's own background loops write on a
// schedule of their own, beside every request: the holds it renews (duty_holds, duty.Hold,
// migration 20261101143201), the record of each leased timer's last pass (duty_passes,
// duty.Exclusive, migration 0115) and the registry row its heartbeat stamps (server_processes,
// processes.Registration, migration 0135). No server setting stops the first two; the heartbeat
// runs long (identifierProcessHeartbeat) and can still land in a window.
var identifierOwnRowTables = map[string]bool{"duty_holds": true, "duty_passes": true, "server_processes": true}

// identifierOwnRequestTables are the tables a request's own credential writes outside any case's
// compared set, by the credential's own value: the proof a DPoP request spends (dpop_proofs,
// CheckAndSetDPoPProofUsed, the one writer, in store/dpop_proofs.go at W 6cece6d2 and
// store/dpopreplay/dpop_proofs.go at B d00d0711 and H), the last use a personal token
// stamps (agent_tokens and agent_read_tokens, api/agent_tokens.go agentTokenUse), the
// confirmation a session cookie's sign-in renews once it has lapsed (people,
// identifierSignInRefreshColumns) and the tie of the session a broker token proves to the person it
// names (session_owners, identifierSessionTieChanges). session_owners has no key, so its image
// names a row by where it stands, which no write moves: the tie is written once and never changed.
var identifierOwnRequestTables = map[string]bool{"dpop_proofs": true, "agent_tokens": true, "agent_read_tokens": true, "people": true, "session_owners": true}

// identifierBrokerTie is what the verification of one broker token ties: the session the token
// proves and the canonical login (model.CanonicalLogin) of the person it names, the pair
// recordSessionToken writes to session_owners once no row holds it (api/broker_token.go:181 and
// :263-286, access.TieSession at access/store.go:712-729, at B d00d0711 and H; W 6cece6d2 writes no
// tie). Login is empty for a token that names no person or is a results token, which ties nothing
// (:631).
type identifierBrokerTie struct{ Session, Login string }

// identifierBrokerTies is, by the SHA-256 of each token the stub broker answers, the tie its
// verification writes (identifierBrokerSays).
var (
	identifierBrokerTiesMu sync.Mutex
	identifierBrokerTies   = map[string]identifierBrokerTie{}
)

// identifierBrokerSays has broker answer token with answer and records the tie a process that
// verifies the token writes, so the guard can tell the one row a presented token owes from any other
// (identifierSessionTieChanges).
func identifierBrokerSays(broker *ciphertokentest.StubBroker, token string, answer ciphertoken.Introspection) {
	broker.Says(token, answer)
	tie := identifierBrokerTie{Session: answer.Session}
	if answer.Person != "" && answer.ProjectScope != ciphertoken.ProjectScopeResults {
		tie.Login = model.CanonicalLogin(answer.Person)
	}
	identifierBrokerTiesMu.Lock()
	defer identifierBrokerTiesMu.Unlock()
	identifierBrokerTies[sha256HexString(token)] = tie
}

// identifierBrokerTieOf is the tie the verification of token writes (identifierBrokerSays), zero
// for no token and for one the stub broker was never told to answer.
func identifierBrokerTieOf(token string) identifierBrokerTie {
	if token == "" {
		return identifierBrokerTie{}
	}
	identifierBrokerTiesMu.Lock()
	defer identifierBrokerTiesMu.Unlock()
	return identifierBrokerTies[sha256HexString(token)]
}

// identifierSignInRefreshColumns are the columns of people a session cookie's request writes, in
// order. Its sign-in (identity.CookieIdentity.Login) confirms the person's membership
// (identity/identity.go:72 at W 6cece6d2, :125 at B d00d0711 and H, Membership.Confirm at
// membership.go:76), which returns at :81 while the confirmation is fresh (:157-158: the age the
// store reads as the database's now() - confirmed_at, store/people.go:184 at W,
// store/peoplestore/people.go:224 at B and H, under MembershipMaxAge, one hour, membership.go:21).
// Once it has lapsed, the refresh (membership.go:104-142) writes the issuer's new refresh token,
// sealed, and the server's now() on that person's row alone: the people store's Confirm
// (store/people.go:206-207 at W, store/peoplestore/people.go:246-247 at B and H; the group rule's,
// group_rule.go:91 at W, :97 at B and H) and ConfirmSubject (store/people.go:219-220 at W, store/peoplestore/people.go:259-260 at B and H;
// the domain rule's, domain_rule.go:117 at W, :123 at B and H). membership.go's lines are the same
// at all three. The request's access line then names that person as its user (internal/dispatch/api/server.go:1657
// at W, :2315 at B and H; accesslog.KindUser).
var identifierSignInRefreshColumns = []string{"confirmed_at", "refresh_token"}

// identifierTableImage is a judged table as one snapshot read it: its rows by key, and what its
// rule reads beside them. For event_horizon, the log's largest event id (LogMax) and the created_at
// of the event each row's safe names (SafeCreatedAt), read in the same statement, the highest safe
// any earlier snapshot of the same database read (Floor), and whether any earlier snapshot of it
// held the row (Held), as for each cursor table (identifierCursorTables). For a table of
// identifierOwnRequestTables, the database (a digest of its
// URL), how many requests the harness had sent to it when the snapshot was read (PresentedAt), so
// the presentations between two snapshots are the ledger's entries between their two counts, and
// how long the output of each process the stack launched on it was then (AccessLinesAt), so the
// access lines written after a snapshot are those past its lengths (identifierAccessLinesAround).
type identifierTableImage struct {
	Rows          map[string]map[string]any `json:"rows"`
	LogMax        *json.Number              `json:"log_max,omitempty"`
	SafeCreatedAt map[string]any            `json:"safe_created_at,omitempty"`
	Floor         int64                     `json:"floor,omitempty"`
	Held          bool                      `json:"held,omitempty"`
	Database      string                    `json:"database,omitempty"`
	PresentedAt   int                       `json:"presented_at,omitempty"`
	AccessLinesAt []int                     `json:"access_lines_at,omitempty"`
}

// identifierImageSQL is the expression, over a table aliased r whose rows key reads, that reads
// table's identifierTableImage in the fingerprint statement.
func identifierImageSQL(table, key string) string {
	fields := fmt.Sprintf(`'rows', coalesce(json_object_agg(%[1]s, row_to_json(r) ORDER BY %[1]s), '{}'::json)`, key)
	if table == "event_horizon" {
		fields += `, 'log_max', (SELECT max(e.id) FROM public.events e)` +
			`, 'safe_created_at', coalesce(json_object_agg(r.id::text, (SELECT e.created_at FROM public.events e WHERE e.id = r.safe)), '{}'::json)`
	}
	return "json_build_object(" + fields + ")::text"
}

// identifierDecodeImage reads an identifierTableImage, with numbers kept as written.
func identifierDecodeImage(raw string) (*identifierTableImage, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var image identifierTableImage
	if err := decoder.Decode(&image); err != nil {
		return nil, err
	}
	return &image, nil
}

// identifierCompleteImage is the image a snapshot of the database at databaseURL read of table
// (raw), with what the harness itself knows beside it: event_horizon's Floor, which it then raises
// to the safe this image holds; for event_horizon and each cursor table (identifierCursorTables),
// Held, which it then raises where this image holds a row; and an own-request table's database,
// PresentedAt and AccessLinesAt.
func identifierCompleteImage(databaseURL, table, raw string) (string, error) {
	image, err := identifierDecodeImage(raw)
	if err != nil {
		return "", fmt.Errorf("read the image of table %s: %w", table, err)
	}
	database := identifierDatabaseKey(databaseURL)
	identifierPresentedMu.Lock()
	if table == "event_horizon" || identifierCursorTables[table] {
		held := database + " " + table
		image.Held = identifierTableHeld[held]
		if len(image.Rows) > 0 {
			identifierTableHeld[held] = true
		}
	}
	switch {
	case table == "event_horizon":
		image.Floor = identifierHorizonFloor[database]
		if safe, ok := identifierHorizonSafe(image); ok && safe > image.Floor {
			identifierHorizonFloor[database] = safe
		}
	case identifierOwnRequestTables[table]:
		image.Database, image.PresentedAt = database, len(identifierPresentedTo[database])
		image.AccessLinesAt = identifierAccessOffsetsLocked(database)
	}
	identifierPresentedMu.Unlock()
	out, err := json.Marshal(image)
	if err != nil {
		return "", fmt.Errorf("write the image of table %s: %w", table, err)
	}
	return string(out), nil
}

// identifierSnapshotImage is table's image in snap, which holds it outside its compared set.
func identifierSnapshotImage(snap identifierEffectSnapshot, table string) (*identifierTableImage, error) {
	fingerprint, ok := snap.Unlisted[table]
	if !ok || fingerprint.Images == "" {
		return nil, fmt.Errorf("the snapshot holds no image of table %s", table)
	}
	return identifierDecodeImage(fingerprint.Images)
}

// identifierJudgedViolations is the rule of table, one of identifierJudgedTables, over its images in
// before and after, within the window from before's start to now, the guard's own reading, which
// follows every write after holds; judged is false for any other table, or one either snapshot
// holds no image of, which the guard holds to its fingerprint.
func identifierJudgedViolations(table string, before, after identifierEffectSnapshot) (violations []string, judged bool) {
	if _, ok := identifierJudgedTables[table]; !ok {
		return nil, false
	}
	old, errOld := identifierSnapshotImage(before, table)
	next, errNext := identifierSnapshotImage(after, table)
	if errOld != nil || errNext != nil {
		return nil, false
	}
	window := identifierTimeWindow{Start: before.At, End: time.Now()}
	switch {
	case identifierOwnRowTables[table]:
		rows := func(snap identifierEffectSnapshot, table string) map[string]map[string]any {
			if image, err := identifierSnapshotImage(snap, table); err == nil {
				return image.Rows
			}
			return nil
		}
		own := identifierOwnRowsOf(rows(before, "server_processes"), rows(after, "server_processes"), rows(before, "duty_holds"), before.At)
		return identifierOwnRowChanges(table, old.Rows, next.Rows, own, window), true
	case table == "event_horizon":
		return identifierEventHorizonViolations(old, next, window), true
	case table == "ci_event_positions":
		return identifierCIPositionViolations(old.Rows, next.Rows, window), true
	case identifierCursorTables[table]:
		horizonBefore, errBefore := identifierSnapshotImage(before, "event_horizon")
		horizonAfter, errAfter := identifierSnapshotImage(after, "event_horizon")
		holds := func(snap identifierEffectSnapshot) map[string]map[string]any {
			if image, err := identifierSnapshotImage(snap, "duty_holds"); err == nil {
				return image.Rows
			}
			return nil
		}
		if errBefore != nil || errAfter != nil {
			return nil, false
		}
		return identifierCursorViolations(table, old, next, horizonBefore, horizonAfter, identifierFillHolders(before.At, nil, holds(after), holds(before)), window), true
	case identifierRelayRenewalTables[table]:
		rows := func(snap identifierEffectSnapshot, table string) map[string]map[string]any {
			if image, err := identifierSnapshotImage(snap, table); err == nil {
				return image.Rows
			}
			return nil
		}
		own := identifierOwnRowsOf(rows(before, "server_processes"), rows(after, "server_processes"), rows(before, "duty_holds"), before.At)
		var changed []identifierRelayRow
		for relayTable := range identifierRelayRenewalTables {
			changed = append(changed, identifierRelayRowsOfImages(relayTable, rows(before, relayTable), rows(after, relayTable))...)
		}
		renewed := identifierRelayRenewals(changed, rows(before, "duty_holds"), rows(after, "duty_holds"), own, window)
		return identifierRelayRowViolations(table, old.Rows, next.Rows, renewed[table]), true
	default:
		read := func() identifierAccessSpan {
			if old.Database != next.Database {
				return identifierAccessSpan{}
			}
			return identifierAccessSpanOf(next.Database, old.PresentedAt, next.PresentedAt, old.AccessLinesAt)
		}
		owed := func(window []identifierPresentation) []string {
			return identifierAccessLinesOwed(table, window, old.Rows, next.Rows)
		}
		span := identifierAwaitAccessSpan(read, owed, identifierAccessLineBound)
		return identifierOwnRequestRowChanges(table, old.Rows, next.Rows, span, window, false), true
	}
}

// identifierRelayRenewalTables are the tables of B's delivery attempts and their intents, whose
// claim B's relay renews while an intent waits (identifierRelayRenewals).
var identifierRelayRenewalTables = map[string]bool{"comment_deliveries": true, "message_deliveries": true, "delivery_intents": true}

// identifierRelayRow is a row a window changed of a table of identifierRelayRenewalTables: its key
// in the reading that holds it and its images before and after.
type identifierRelayRow struct {
	table, key    string
	before, after map[string]any
}

// identifierRelayRowsOfImages is each row of table keyed alike in before and after whose image
// differs between them; an insert and a delete are no renewal and stay out.
func identifierRelayRowsOfImages(table string, before, after map[string]map[string]any) []identifierRelayRow {
	var rows []identifierRelayRow
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		if had && has && !reflect.DeepEqual(old, next) {
			rows = append(rows, identifierRelayRow{table: table, key: key, before: old, after: next})
		}
	}
	return rows
}

// identifierRelayRowsOfDelta is each changed row of delta's tables of identifierRelayRenewalTables,
// keyed as the delta keys it.
func identifierRelayRowsOfDelta(delta *identifierRequestEffectDelta) []identifierRelayRow {
	var rows []identifierRelayRow
	for _, table := range slices.Sorted(maps.Keys(identifierRelayRenewalTables)) {
		for _, row := range delta.Tables[table] {
			old, _ := row.Columns["before"].(map[string]any)
			next, _ := row.Columns["after"].(map[string]any)
			if row.Columns["operation"] == "changed" && old != nil && next != nil {
				rows = append(rows, identifierRelayRow{table: table, key: row.Key, before: old, after: next})
			}
		}
	}
	return rows
}

// identifierRelayRenewals is the rows of changed that are claim renewals of the stack's own relay,
// by table and key: an attempt row of comment_deliveries or message_deliveries and its delivery
// intent's row, each changed in claimed_at alone, forward from a claim to one stamp inside the
// window, the attempt and the intent pending before and after. Those are the two updates of the
// relay's renewal statement, which stamps both with one now() (intentClaimMirrorSQL,
// api/relay_intent.go:447-463 at B d00d0711, which renews with no further column from
// api/relay_message_intent.go:78 and api/relay_comment_intent.go:95). The relay runs under the
// dispatch-outbox hold (publisherHold, outbox/lease.go:23 at B), so its holder must be an own holder
// (own.Holders) before the window and after it. A row renewed without its pair, a column changed
// beside claimed_at, a renewal while another holder holds the outbox and every other write are no
// renewal.
func identifierRelayRenewals(changed []identifierRelayRow, holdsBefore, holdsAfter map[string]map[string]any, own identifierOwnRows, window identifierTimeWindow) map[string]map[string]bool {
	renewed := map[string]map[string]bool{}
	holder := func(holds map[string]map[string]any) (string, bool) {
		row, held := holds[identifierRelayHold]
		if !held {
			return "", false
		}
		return fmt.Sprint(row["holder"]), true
	}
	hb, heldBefore := holder(holdsBefore)
	ha, heldAfter := holder(holdsAfter)
	if !heldBefore || !heldAfter || !own.Holders[hb] || !own.Holders[ha] {
		return renewed
	}
	stamp := func(row identifierRelayRow) (string, bool) {
		for column := range maps.Keys(row.after) {
			if column != "claimed_at" && !reflect.DeepEqual(row.before[column], row.after[column]) {
				return "", false
			}
		}
		if row.before["state"] != "pending" || row.after["state"] != "pending" {
			return "", false
		}
		was, errWas := time.Parse(time.RFC3339Nano, fmt.Sprint(row.before["claimed_at"]))
		now, errNow := time.Parse(time.RFC3339Nano, fmt.Sprint(row.after["claimed_at"]))
		if errWas != nil || errNow != nil || !now.After(was) || now.Before(window.Start) || now.After(window.End) {
			return "", false
		}
		return fmt.Sprint(row.after["claimed_at"]), true
	}
	intents := map[string]identifierRelayRow{}
	for _, row := range changed {
		if row.table != "delivery_intents" {
			continue
		}
		if at, ok := stamp(row); ok {
			kind := fmt.Sprint(row.after["post_kind"])
			if kind == "broadcast" {
				kind = "message"
			}
			target := fmt.Sprint(row.after["target"])
			if kind == "message" {
				target = ""
			}
			intents[strings.Join([]string{kind, fmt.Sprint(row.after["post_id"]), target, fmt.Sprint(row.after["attempt"]), at}, "\x00")] = row
		}
	}
	for _, row := range changed {
		var kind, post, target string
		switch row.table {
		case "comment_deliveries":
			kind, post, target = "comment", fmt.Sprint(row.after["comment_id"]), fmt.Sprint(row.after["target"])
		case "message_deliveries":
			kind, post = "message", fmt.Sprint(row.after["message_id"])
		default:
			continue
		}
		at, ok := stamp(row)
		if !ok {
			continue
		}
		intent, paired := intents[strings.Join([]string{kind, post, target, fmt.Sprint(row.after["attempt"]), at}, "\x00")]
		if !paired {
			continue
		}
		for _, r := range []identifierRelayRow{row, intent} {
			if renewed[r.table] == nil {
				renewed[r.table] = map[string]bool{}
			}
			renewed[r.table][r.key] = true
		}
	}
	return renewed
}

// identifierRelayHold is the hold the outbox, and with it the relay, runs under (publisherHold,
// outbox/lease.go:23 at B d00d0711).
const identifierRelayHold = "dispatch-outbox"

// identifierRelayRowViolations is each write to table between its rows before and after, keyed
// alike, that renewed (identifierRelayRenewals) does not name: an insert, a delete and every other
// change, each named with its key.
func identifierRelayRowViolations(table string, before, after map[string]map[string]any, renewed map[string]bool) []string {
	var violations []string
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		switch {
		case !had:
			violations = append(violations, fmt.Sprintf("%s row %s inserted", table, key))
		case !has:
			violations = append(violations, fmt.Sprintf("%s row %s deleted", table, key))
		case !reflect.DeepEqual(old, next) && !renewed[key]:
			violations = append(violations, fmt.Sprintf("%s row %s changed, which is no claim renewal of the stack's own relay", table, key))
		}
	}
	return violations
}

// identifierDropRelayRenewals takes out of delta each row that is a claim renewal of the stack's
// own relay (identifierRelayRenewals), which a window can catch while an intent of an earlier write
// waits for its next try; every other row of those tables stays in the delta.
func identifierDropRelayRenewals(delta *identifierRequestEffectDelta, holdsBefore, holdsAfter map[string]map[string]any, own identifierOwnRows, window identifierTimeWindow) {
	renewed := identifierRelayRenewals(identifierRelayRowsOfDelta(delta), holdsBefore, holdsAfter, own, window)
	for table, keys := range renewed {
		delta.Tables[table] = slices.DeleteFunc(delta.Tables[table], func(row r4TableRow) bool { return keys[row.Key] })
		if len(delta.Tables[table]) == 0 {
			delete(delta.Tables, table)
		}
	}
}

// TestIdentifierRelayClaimRenewalsAreTheOwnRelaysAlone holds the relay renewal rule
// (identifierRelayRenewals) to a message attempt and its intent each moved in claimed_at alone, to
// one stamp inside the window, pending, while an own holder holds the outbox: the delta loses both
// rows and an outside-the-compared-set judgment finds nothing. Each control keeps both rows and
// fails the judgment naming the table and the row: the outbox held by another holder, the intent
// also moving attempt_count, the intent also moving last_error, a stamp after the window, the
// attempt settled, and an attempt renewed with no intent renewed beside it.
func TestIdentifierRelayClaimRenewalsAreTheOwnRelaysAlone(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(20 * time.Second)}
	stamp := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	own := identifierOwnRows{Holders: map[string]bool{"holder-own": true}}
	holds := func(holder string) map[string]map[string]any {
		return map[string]map[string]any{identifierRelayHold: {"name": identifierRelayHold, "holder": holder}}
	}
	attempt := func(state, claimed string) map[string]any {
		return map[string]any{"message_id": "m-1", "attempt": json.Number("1"), "state": state, "claimed_at": claimed, "error": nil}
	}
	intent := func(claimed, count, lastError string) map[string]any {
		return map[string]any{"id": "i-1", "post_kind": "message", "post_id": "m-1", "target": "session:s", "attempt": json.Number("1"),
			"state": "pending", "claimed_at": claimed, "attempt_count": json.Number(count), "last_error": lastError}
	}
	type tables struct{ attempts, intents [2]map[string]map[string]any }
	build := func(attemptAfter, intentAfter map[string]any) tables {
		var out tables
		out.attempts = [2]map[string]map[string]any{{"m-1 1": attempt("pending", stamp(-10*time.Second))}, {"m-1 1": attemptAfter}}
		out.intents = [2]map[string]map[string]any{{"i-1": intent(stamp(-10*time.Second), "1", "unknown session")}, {"i-1": intentAfter}}
		if intentAfter == nil {
			out.intents[1] = out.intents[0]
		}
		return out
	}
	judge := func(tb tables, holder string) (map[string]map[string]bool, []string) {
		changed := append(identifierRelayRowsOfImages("message_deliveries", tb.attempts[0], tb.attempts[1]),
			identifierRelayRowsOfImages("delivery_intents", tb.intents[0], tb.intents[1])...)
		renewed := identifierRelayRenewals(changed, holds(holder), holds(holder), own, window)
		violations := append(identifierRelayRowViolations("message_deliveries", tb.attempts[0], tb.attempts[1], renewed["message_deliveries"]),
			identifierRelayRowViolations("delivery_intents", tb.intents[0], tb.intents[1], renewed["delivery_intents"])...)
		return renewed, violations
	}
	renewal := build(attempt("pending", stamp(5*time.Second)), intent(stamp(5*time.Second), "1", "unknown session"))
	if renewed, violations := judge(renewal, "holder-own"); len(violations) > 0 || !renewed["message_deliveries"]["m-1 1"] || !renewed["delivery_intents"]["i-1"] {
		t.Fatalf("the own relay's renewal of an attempt and its intent must pass: renewed=%v violations=%v", renewed, violations)
	}
	delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{
		"message_deliveries": {{Key: "message_id=m-1,attempt=1", Columns: map[string]any{"operation": "changed",
			"before": renewal.attempts[0]["m-1 1"], "after": renewal.attempts[1]["m-1 1"]}}},
		"delivery_intents": {{Key: "id=i-1", Columns: map[string]any{"operation": "changed",
			"before": renewal.intents[0]["i-1"], "after": renewal.intents[1]["i-1"]}}},
		"events": {{Key: "id=9"}},
	}}
	identifierDropRelayRenewals(delta, holds("holder-own"), holds("holder-own"), own, window)
	if _, kept := delta.Tables["message_deliveries"]; kept || len(delta.Tables["delivery_intents"]) > 0 || len(delta.Tables["events"]) != 1 {
		t.Errorf("the window's delta must lose the renewal's two rows and keep every other: %v", delta.Tables)
	}
	for name, c := range map[string]struct {
		tables tables
		holder string
	}{
		"another-holder":      {renewal, "holder-other"},
		"attempt-count-moved": {build(attempt("pending", stamp(5*time.Second)), intent(stamp(5*time.Second), "2", "unknown session")), "holder-own"},
		"last-error-moved":    {build(attempt("pending", stamp(5*time.Second)), intent(stamp(5*time.Second), "1", "listener refused")), "holder-own"},
		"stamp-after-window":  {build(attempt("pending", stamp(30*time.Second)), intent(stamp(30*time.Second), "1", "unknown session")), "holder-own"},
		"attempt-settled":     {build(attempt("sent", stamp(5*time.Second)), intent(stamp(5*time.Second), "1", "unknown session")), "holder-own"},
		"no-intent-renewed":   {build(attempt("pending", stamp(5*time.Second)), nil), "holder-own"},
	} {
		renewed, violations := judge(c.tables, c.holder)
		if len(renewed) > 0 || !slices.ContainsFunc(violations, func(v string) bool { return strings.HasPrefix(v, "message_deliveries row m-1 1 changed") }) {
			t.Errorf("%s: the attempt's change must stay a difference named by its table and row: renewed=%v violations=%v", name, renewed, violations)
		}
	}
}

// identifierCIPositionDurable is the durable of the one ci_event_positions row a 298a7f84 or H
// process's CI intake writes, at worker 0 (delivery/ci_event_intake_gaps.go:151-167 at d00d0711).
const identifierCIPositionDurable = "dispatch-ci"

// identifierCIPositionViolations is the rule of ci_event_positions on one side, over its rows before
// and after a window, keyed alike: only the CI intake's row (identifierCIPositionDurable, worker 0)
// may change. With no CI message on the stream, the intake's watch after every fetch, about every
// 5 s, finds the durable quiet and stores the NATS server's clock as behind_since, which moves that
// column alone (delivery/ci_event_intake_gaps.go:107-108,157-167; ciFetchWait,
// ci_event_intake_tuning.go:14 at d00d0711): forward, past its value before, to a time no later
// than the window's end. The row is inserted only at a database's first bind (ci_event_intake_gaps.go:151-156 at d00d0711), which
// stamps last_commit_at with the insert's now(), so an insert passes only where no row stood and
// last_commit_at falls in the window. Any other row, column, insert or delete fails, named.
func identifierCIPositionViolations(before, after map[string]map[string]any, window identifierTimeWindow) []string {
	at := func(v any) (time.Time, bool) {
		parsed, err := time.Parse(time.RFC3339Nano, fmt.Sprint(v))
		return parsed, v != nil && err == nil
	}
	var out []string
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		if had && has && jsonEqualExact(old, next) {
			continue
		}
		row := next
		if !has {
			row = old
		}
		if fmt.Sprint(row["durable"]) != identifierCIPositionDurable || fmt.Sprint(row["worker"]) != "0" {
			out = append(out, fmt.Sprintf("ci_event_positions %s changed, which is no row of the CI intake's durable %s at worker 0", key, identifierCIPositionDurable))
			continue
		}
		switch {
		case !has:
			out = append(out, fmt.Sprintf("ci_event_positions %s was deleted, which no statement of the CI intake does", key))
		case !had:
			if commit, ok := at(next["last_commit_at"]); !ok || commit.Before(window.Start.Truncate(time.Microsecond)) || commit.After(window.End) {
				out = append(out, fmt.Sprintf("ci_event_positions %s was inserted with last_commit_at %v outside the window, where only a database's first bind inside it inserts the row", key, next["last_commit_at"]))
			}
		default:
			for _, column := range sortedMapKeys(old, next) {
				if column == "behind_since" || jsonEqualExact(old[column], next[column]) {
					continue
				}
				remade := ""
				if column == "consumer_created" || column == "stream_epoch" {
					remade = ", a durable or stream made again"
				}
				out = append(out, fmt.Sprintf("ci_event_positions %s changed %s from %v to %v, where a quiet watch moves behind_since alone%s", key, column, old[column], next[column], remade))
			}
			if jsonEqualExact(old["behind_since"], next["behind_since"]) {
				continue
			}
			moved, ok := at(next["behind_since"])
			if was, held := at(old["behind_since"]); !ok || held && !moved.After(was) || moved.After(window.End) {
				out = append(out, fmt.Sprintf("ci_event_positions %s moved behind_since from %v to %v, where a quiet watch moves it forward to a time no later than the window's end",
					key, old["behind_since"], next["behind_since"]))
			}
		}
	}
	return out
}

// identifierPresentation is what one request presented to a Dispatch process: the claims of the
// DPoP proof it carried, the SHA-256 of the token its Authorization carried, never the token, and
// whether it carried a cookie, with the User-Agent it carried, which its access line repeats
// (identifierAccessOf), the time the harness recorded it, right before sending it, and the time its
// answer was read whole, zero where its sender records none. A request that carried none of the
// three is recorded too, by its User-Agent, since its access line counts among that User-Agent's
// lines.
type identifierPresentation struct {
	JTI         string    `json:"jti,omitempty"`
	HTU         string    `json:"htu,omitempty"`
	IAT         int64     `json:"iat,omitempty"`
	TokenSHA256 string    `json:"token_sha256,omitempty"`
	Cookie      bool      `json:"cookie,omitempty"`
	UserAgent   string    `json:"user_agent,omitempty"`
	At          time.Time `json:"at"`
	Answered    time.Time `json:"answered"`
}

// The ledger of what the harness presented to each database's processes, the highest
// event_horizon safe each database's snapshots read, by identifierDatabaseKey, and whether any of
// them held a row of event_horizon or of a cursor table, by that key and the table.
var (
	identifierPresentedMu  sync.Mutex
	identifierDatabaseOf   = map[string]string{}
	identifierPresentedTo  = map[string][]identifierPresentation{}
	identifierHorizonFloor = map[string]int64{}
	identifierTableHeld    = map[string]bool{}
)

// identifierDatabaseKey names the database at databaseURL in the ledger without its credentials.
func identifierDatabaseKey(databaseURL string) string {
	return sha256HexString(databaseURL)[:16]
}

// identifierServesDatabase records that the Dispatch process at origin serves the database at
// databaseURL, so what a request to origin presents is presented to that database.
func identifierServesDatabase(origin, databaseURL string) {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	identifierDatabaseOf[strings.TrimSuffix(origin, "/")] = identifierDatabaseKey(databaseURL)
}

// identifierRecordPresentation records what a request to target presents (header's DPoP proof,
// Authorization token and cookie) and the User-Agent it carries against the database the process
// at target's origin serves, with the time, before the request is sent, so a snapshot read after
// any write it makes counts it, and answers what records the time its answer was read. A request to
// no such process, or one that carries nothing of the four, records nothing.
func identifierRecordPresentation(target string, header http.Header) (answered func()) {
	answered = func() {}
	parsed, err := url.Parse(target)
	if err != nil {
		return answered
	}
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	database, ok := identifierDatabaseOf[parsed.Scheme+"://"+parsed.Host]
	if !ok {
		return answered
	}
	var presented identifierPresentation
	if _, token, found := strings.Cut(header.Get("Authorization"), " "); found && token != "" {
		presented.TokenSHA256 = sha256HexString(token)
	}
	presented.Cookie = header.Get("Cookie") != ""
	if proof := strings.Split(header.Get("DPoP"), "."); len(proof) == 3 {
		if payload, err := base64.RawURLEncoding.DecodeString(proof[1]); err == nil {
			_ = json.Unmarshal(payload, &presented)
		}
	}
	presented.UserAgent = header.Get("User-Agent")
	if presented == (identifierPresentation{}) {
		return answered
	}
	presented.At = time.Now()
	at := len(identifierPresentedTo[database])
	identifierPresentedTo[database] = append(identifierPresentedTo[database], presented)
	return func() {
		identifierPresentedMu.Lock()
		defer identifierPresentedMu.Unlock()
		identifierPresentedTo[database][at].Answered = time.Now()
	}
}

// identifierAccessSpan is what ties a window's requests to their access lines on its database
// (identifierAccessOf): the requests the harness recorded presenting to it before the window opened
// (Before), in the window (Window) and after it closed (After), up to the reading, and the access
// lines the processes the stack launched on it wrote before the window opened (LinesBefore) and
// since (Lines). A window still open at the reading has no After.
type identifierAccessSpan struct {
	Before, Window, After []identifierPresentation
	LinesBefore, Lines    []identifierAccessLine
}

// identifierAccessSpanOf reads the span of the database named database (identifierDatabaseKey) for
// a window that opened when the ledger held opened presentations and each launch's output had the
// length at holds (identifierAccessMarkOf), and closed when the ledger held closed; closed < 0 is a
// window still open. It reads the lines first and the ledger after them, so the ledger it reads
// holds the presentation of every request whose line it read. Counts the ledger does not hold read
// an empty span.
func identifierAccessSpanOf(database string, opened, closed int, at []int) identifierAccessSpan {
	linesBefore, lines := identifierAccessLinesAround(database, at)
	identifierPresentedMu.Lock()
	ledger := slices.Clone(identifierPresentedTo[database])
	identifierPresentedMu.Unlock()
	if closed < 0 {
		closed = len(ledger)
	}
	if opened > closed || closed > len(ledger) {
		return identifierAccessSpan{}
	}
	return identifierAccessSpan{Before: ledger[:opened], Window: ledger[opened:closed], After: ledger[closed:], LinesBefore: linesBefore, Lines: lines}
}

// identifierAccessMarkOf is where a window on the database at databaseURL opens in the ledger and
// in its launches' outputs: how many presentations the ledger holds, and each launch's output
// length (identifierAccessOffsetsLocked), read together, so a request is in the window exactly when
// its line is written past those lengths or it is still in flight.
func identifierAccessMarkOf(databaseURL string) (presented int, at []int) {
	database := identifierDatabaseKey(databaseURL)
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	return len(identifierPresentedTo[database]), identifierAccessOffsetsLocked(database)
}

// identifierPresentedCount is how many presentations the ledger holds for the database at
// databaseURL.
func identifierPresentedCount(databaseURL string) int {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	return len(identifierPresentedTo[identifierDatabaseKey(databaseURL)])
}

// identifierPresentedSince is what the harness presented to the database at databaseURL after the
// ledger held from presentations.
func identifierPresentedSince(databaseURL string, from int) []identifierPresentation {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	ledger := identifierPresentedTo[identifierDatabaseKey(databaseURL)]
	if from > len(ledger) {
		return nil
	}
	return slices.Clone(ledger[from:])
}

// identifierSnapshotRowsOf is the rows snap compares of table, each column's value decoded with its
// numbers kept as written (identifierSnapshotColumn), by the row's snapshot key.
func identifierSnapshotRowsOf(snap identifierEffectSnapshot, table string) map[string]map[string]any {
	rows := map[string]map[string]any{}
	for key, row := range snap.Rows[table].Rows {
		decoded := make(map[string]any, len(row))
		for column, raw := range row {
			decoded[column] = identifierSnapshotColumn(raw)
		}
		rows[key] = decoded
	}
	return rows
}

// identifierSnapshotColumn is a snapshot column's value decoded with its numbers kept as written,
// or its text where it is no JSON.
func identifierSnapshotColumn(raw json.RawMessage) any {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(raw)
	}
	return value
}

// identifierProofRetention is how long past a DPoP proof's acceptance window dpop_proofs keeps it
// (store/dpop_proofs.go jtiRetentionMargin at W 6cece6d2, store/dpopreplay/dpop_proofs.go at B
// ccd91893 and H), and identifierProofAcceptance how long after the check the window can end
// (ciphertoken ProofLifespan plus ProofClockSkew); each value is the same at W, B and H.
const (
	identifierProofRetention  = time.Minute
	identifierProofAcceptance = time.Second + time.Minute
)

// identifierOwnRequestRowChanges is each write to table, one of identifierOwnRequestTables, between
// its rows before and after a window that is not the own effect of a credential presented in the
// window (span.Window). A dpop_proofs row may only be inserted, and only as a presented proof: its
// jti and its htu exactly the proof's, the htu as the proof named it without query or fragment;
// expires_at is the server's own time, the end of the proof's acceptance window on the checking
// process's clock plus identifierProofRetention, so it falls between the proof's iat plus the
// retention and the window's end plus the acceptance and the retention. An agent_tokens or
// agent_read_tokens row may only move last_used_at, forward, into the window, and only on the row
// of a presented token (its token_hash). Where a request that presented the token wrote an access
// line naming its owner (identifierTokenAuthenticated, over span), that row's own earlier last
// use decides whether it must, may or must not move (identifierTokenUseOwed); where none did, the
// build never authenticated the token and it must not move. Where the case's compared set holds the
// token table (caseCompares), only last_used_at is judged here, the one column a token's use writes
// (agentTokenUse, api/agent_tokens.go:45-48 at W 6cece6d2, :74-78 at B d00d0711 and H): the comparison
// judges every other column and every row the case's request added or deleted. A people row may
// only take a sign-in refresh (identifierSignInRefreshProblems). A session_owners row is judged
// whole by identifierSessionTieChanges, in or out of the compared set. Any other insert, delete or
// column fails.
func identifierOwnRequestRowChanges(table string, before, after map[string]map[string]any, span identifierAccessSpan, window identifierTimeWindow, caseCompares bool) []string {
	if table == "session_owners" {
		return identifierSessionTieChanges(before, after, span)
	}
	var violations []string
	refuse := func(key, format string, args ...any) {
		violations = append(violations, fmt.Sprintf("%s row %s ", table, key)+fmt.Sprintf(format, args...))
	}
	presented := span.Window
	tokens := slices.Contains(identifierTokenTables, table)
	useOnly := tokens && caseCompares
	presentedToken := func(row map[string]any) bool {
		return slices.ContainsFunc(presented, func(p identifierPresentation) bool {
			return p.TokenSHA256 != "" && `\x`+p.TokenSHA256 == fmt.Sprint(row["token_hash"])
		})
	}
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		if useOnly && !(had && has) {
			continue
		}
		var moved []string
		if had && has {
			for _, column := range sortedMapKeys(old, next) {
				if !jsonEqualExact(old[column], next[column]) && (!useOnly || column == "last_used_at") {
					moved = append(moved, column)
				}
			}
			if tokens && presentedToken(old) {
				authenticated, err := identifierTokenAuthenticated(old, span)
				if err != nil {
					refuse(key, "%v", err)
					continue
				}
				mustMove, mayMove := false, false
				if authenticated {
					mustMove, mayMove = identifierTokenUseOwed(old["last_used_at"], window)
				}
				switch {
				case len(moved) == 0 && mustMove:
					refuse(key, "last_used_at=%v did not move, though it was null or more than %s before the window opened", old["last_used_at"], identifierTokenUseGap+identifierIdentityCacheTTL)
					continue
				case len(moved) > 0 && !authenticated:
					refuse(key, "moved %s, though no access line of a request that presented the token names its owner %v", strings.Join(moved, ", "), old["owner"])
					continue
				case len(moved) > 0 && !mayMove:
					refuse(key, "moved %s, though last_used_at=%v was less than a minute before the window closed", strings.Join(moved, ", "), old["last_used_at"])
					continue
				}
			}
			if len(moved) == 0 {
				continue
			}
		}
		switch {
		case !has:
			refuse(key, "deleted")
		case table == "dpop_proofs" && had:
			refuse(key, "changed %s: a request spends a proof once", strings.Join(moved, ", "))
		case table == "dpop_proofs":
			at := slices.IndexFunc(presented, func(p identifierPresentation) bool {
				return p.JTI != "" && p.JTI == fmt.Sprint(next["jti"]) && identifierProofHTU(p.HTU) == fmt.Sprint(next["htu"])
			})
			if at < 0 {
				refuse(key, "inserted, but no request in the window presented a proof of that jti and htu")
				continue
			}
			expires, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["expires_at"]))
			earliest := time.Unix(presented[at].IAT, 0).Add(identifierProofRetention)
			latest := window.End.Add(identifierProofAcceptance + identifierProofRetention)
			if err != nil || expires.Before(earliest) || expires.After(latest) {
				refuse(key, "expires_at=%v outside %s..%s", next["expires_at"], earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano))
			}
		case !had:
			refuse(key, "inserted")
		case table == "people":
			for _, problem := range identifierSignInRefreshProblems(old, next, moved, span, window) {
				refuse(key, "%s", problem)
			}
		case !slices.Equal(moved, []string{"last_used_at"}):
			refuse(key, "changed %s, not only its last_used_at", strings.Join(moved, ", "))
		case !presentedToken(old):
			refuse(key, "is the row of no token a request in the window presented")
		default:
			used, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["last_used_at"]))
			was, errWas := time.Parse(time.RFC3339Nano, fmt.Sprint(old["last_used_at"]))
			switch {
			case err != nil:
				refuse(key, "last_used_at=%v is no time", next["last_used_at"])
			case old["last_used_at"] != nil && (errWas != nil || !used.After(was)):
				refuse(key, "last_used_at went backwards (before=%v after=%v)", old["last_used_at"], next["last_used_at"])
			case !window.contains(used):
				refuse(key, "last_used_at=%s outside the window %s..%s", used.Format(time.RFC3339Nano), window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
			}
		}
	}
	return violations
}

// identifierSessionTieChanges is each write to session_owners between its rows before and after a
// window that is not the tie a broker token presented in the window (span.Window) owes: the
// verification of a token that names a person ties the session it proves to that person's
// canonical login once, where no row holds the pair (identifierBrokerTie), on whatever route the
// request takes and whether or not that route refuses it. So the window may add one row of a pair a
// presented token ties, where no row before it held that pair. A second row of that pair, a row of
// any other pair, a row of a token that names no person, a change and a delete each fail, named
// by the row's key, never by its session or login.
func identifierSessionTieChanges(before, after map[string]map[string]any, span identifierAccessSpan) []string {
	owed := map[identifierBrokerTie]bool{}
	identifierBrokerTiesMu.Lock()
	for _, p := range span.Window {
		if tie, ok := identifierBrokerTies[p.TokenSHA256]; ok && p.TokenSHA256 != "" && tie.Login != "" {
			owed[tie] = true
		}
	}
	identifierBrokerTiesMu.Unlock()
	pair := func(row map[string]any) identifierBrokerTie {
		session, _ := row["session_id"].(string)
		login, _ := row["login"].(string)
		return identifierBrokerTie{Session: session, Login: login}
	}
	held := map[identifierBrokerTie]bool{}
	for _, row := range before {
		held[pair(row)] = true
	}
	var violations []string
	refuse := func(key, why string) {
		violations = append(violations, fmt.Sprintf("session_owners row %s %s", key, why))
	}
	added := map[identifierBrokerTie]int{}
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		switch {
		case had && !has:
			refuse(key, "deleted: a session's tie to its person is never taken back")
		case had:
			if !jsonEqualExact(old, next) {
				refuse(key, "changed: a session's tie to its person is written once")
			}
		default:
			tie := pair(next)
			added[tie]++
			switch {
			case !owed[tie]:
				refuse(key, "inserted, but no broker token naming a person that a request in the window presented ties that session to that login")
			case held[tie]:
				refuse(key, "inserted, though a row before the window already tied that session to that login")
			case added[tie] > 1:
				refuse(key, "inserted a second tie of one session to one login in the window")
			}
		}
	}
	return violations
}

// identifierSignInRefreshProblems is what keeps a people row's change, from row to next (moved,
// its changed columns), from being a sign-in refresh in window and nothing else: a column the
// refresh does not write (identifierSignInRefreshColumns), and what keeps the move of the columns
// it does write from being a refresh (identifierSignInRefreshFailures).
func identifierSignInRefreshProblems(row, next map[string]any, moved []string, span identifierAccessSpan, window identifierTimeWindow) []string {
	var problems []string
	for _, column := range moved {
		if !slices.Contains(identifierSignInRefreshColumns, column) {
			problems = append(problems, fmt.Sprintf("changed %s, which a sign-in refresh does not write", column))
		}
	}
	return append(problems, identifierSignInRefreshFailures(row, next, moved, span, window)...)
}

// identifierSignInRefreshFailures is what keeps a people row's change, from row to next (moved, its
// changed columns), from holding a sign-in refresh in window, whatever else it changed: a
// confirmed_at that did not move or lies outside the window, or the row of a person whom no request
// in the window that carried a cookie was taken for, by an access line tied to it naming that
// person as its user (identifierAccessOf). A request whose access lines cannot be tied is named
// only where no tied line names the person. No value of refresh_token is named: it is the person's
// sealed credential.
func identifierSignInRefreshFailures(row, next map[string]any, moved []string, span identifierAccessSpan, window identifierTimeWindow) []string {
	var problems []string
	confirmed, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["confirmed_at"]))
	switch {
	case !slices.Contains(moved, "confirmed_at"):
		problems = append(problems, "changed without moving confirmed_at, which a sign-in refresh stamps")
	case err != nil:
		problems = append(problems, fmt.Sprintf("confirmed_at=%v is no time", next["confirmed_at"]))
	case !window.contains(confirmed):
		problems = append(problems, fmt.Sprintf("confirmed_at=%s outside the window %s..%s", confirmed.Format(time.RFC3339Nano), window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano)))
	}
	email := fmt.Sprint(row["email"])
	var untied []string
	for _, p := range span.Window {
		if !p.Cookie {
			continue
		}
		tied, _, err := identifierAccessOf(p, span)
		if err != nil {
			untied = append(untied, err.Error())
			continue
		}
		if slices.ContainsFunc(tied, func(line identifierAccessLine) bool { return line.CallerKind == "user" && line.Caller == email }) {
			return problems
		}
	}
	problem := fmt.Sprintf("is the row of %s, whom no access line of a request in the window that carried a cookie names as its user", email)
	if len(untied) > 0 {
		problem += ": " + strings.Join(untied, "; ")
	}
	return append(problems, problem)
}

// identifierSignInRefreshesOf is the email of each people row whose change between before and
// after holds a sign-in refresh in window (identifierSignInRefreshFailures finds nothing), whatever
// else the row changed: a comparison leaves out that row's refresh columns
// (leaveOutSignInRefreshes), and the guard judges its other columns on this side
// (identifierSignInRefreshProblems).
func identifierSignInRefreshesOf(before, after map[string]map[string]any, span identifierAccessSpan, window identifierTimeWindow) []string {
	var refreshed []string
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		if !had || !has {
			continue
		}
		var moved []string
		for _, column := range sortedMapKeys(old, next) {
			if !jsonEqualExact(old[column], next[column]) {
				moved = append(moved, column)
			}
		}
		if len(moved) > 0 && len(identifierSignInRefreshFailures(old, next, moved, span, window)) == 0 {
			refreshed = append(refreshed, fmt.Sprint(old["email"]))
		}
	}
	return refreshed
}

// identifierTokenUseGap is how old a token's last use must be before a request's use of it stamps
// it again (api/agent_tokens.go agentTokenUse, :45-48 at W 6cece6d2, :74-78 at B d00d0711 and H).
const identifierTokenUseGap = time.Minute

// identifierTokenLifetimeEnd is a snapshot's read of a token row r's expiry where its mint named
// none, in the database's own arithmetic and as JSON renders a timestamptz: the column's default,
// now() + interval '90 days' (migration 20261222114300_agent_token_expiry.up.sql:28 and :30 at B
// d00d0711 and H), which agentTokenInsert leaves to decide (api/agent_tokens.go:47-50,60-62), beside
// created_at's default now() of the same insert.
const identifierTokenLifetimeEnd = `to_jsonb(r.created_at + interval '90 days') #>> '{}'`

// identifierIdentityCacheTTL is the longest a process serves a personal token from its identity
// cache with no lookup, and so with no stamp of its use: the time to the token's expiry cut to
// identity.IdentityCacheTTL, 5 s, from the lookup that kept it (internal/dispatch/identity/cache.go:24
// and :464, lookUpPersonalToken in api/agent_tokens.go:622-636, at B d00d0711 and H; W 6cece6d2
// keeps no token).
const identifierIdentityCacheTTL = 5 * time.Second

// identifierTokenUseOwed is whether a presented token's last_used_at must, may or must not move:
// agentTokenUse writes it at most once per identifierTokenUseGap, so the side's own earlier value
// (before) decides. A lookup that found the use not yet due, at most the gap after the last use,
// keeps the token for up to identifierIdentityCacheTTL, and a request inside that time is served
// with no lookup and no stamp. So null, or more than the gap and that time before the window
// opened, and the request's use must move it (mustMove); less than the gap before the window
// closed, and it must not move (mayMove false); between the two, either holds. So a move on one
// side alone is no difference between the sides.
func identifierTokenUseOwed(before any, window identifierTimeWindow) (mustMove, mayMove bool) {
	if before == nil {
		return true, true
	}
	was, err := time.Parse(time.RFC3339Nano, fmt.Sprint(before))
	if err != nil {
		return false, true
	}
	switch {
	case was.Before(window.Start.Add(-identifierTokenUseGap - identifierIdentityCacheTTL)):
		return true, true
	case was.After(window.End.Add(-identifierTokenUseGap)):
		return false, false
	}
	return false, true
}

// identifierAccessLine is the caller part of one request's access line (accesslog's "dispatch:
// request"): the User-Agent it repeats, which ties it to the request that carried it, and whom
// the build took the sender for. The fields are the same at W 6cece6d2, B d00d0711 and H:
// caller_kind and caller (internal/dispatch/accesslog/accesslog.go:788-789 at W, :1352-1353 at B,
// :1361-1362 at H) and credential (:803 at W, :1371 at B, :1380 at H). caller_kind is anonymous
// where no credential was resolved (KindAnonymous, :78 at W, :109 at B, :111 at H). A personal
// token, of either table, is noted as caller_kind token with its owner as caller (internal/dispatch/api/server.go:1646
// at W, :2307 at B and H); a session it then names takes the caller, and the token stays as
// credential token:<owner> (accesslog.go Note, :399 at W, :602 at B, :604 at H). A session cookie
// is noted as user with the person its sign-in names as caller, the person whose people row a
// sign-in refresh writes (identifierSignInRefreshColumns); the shared agent token as shared-token
// with no caller, and a broker token as broker-token with the person it acts for. None of these
// names a personal token's owner.
type identifierAccessLine struct {
	UserAgent, CallerKind, Caller, Credential string
}

// identifierAccessLinesOf is every access line of a process's output.
func identifierAccessLinesOf(output string) []identifierAccessLine {
	var lines []identifierAccessLine
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != "dispatch: request" {
			continue
		}
		attrs := map[string]string{}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			attrs[attr[1]] = strings.Trim(attr[2], `"`)
		}
		lines = append(lines, identifierAccessLine{UserAgent: attrs["user_agent"], CallerKind: attrs["caller_kind"], Caller: attrs["caller"], Credential: attrs["credential"]})
	}
	return lines
}

// identifierAccessLinesAround is every access line the processes the stack launched on the
// database named database (identifierDatabaseKey) wrote, split at at, each launch's output length
// when a window opened (identifierAccessMarkOf): the lines written before it (before) and past it
// (since). A launch that at holds no length for started after the window opened and is read whole
// as since. A line a process was still writing at that moment began before it and is before.
func identifierAccessLinesAround(database string, at []int) (before, since []identifierAccessLine) {
	identifierPresentedMu.Lock()
	outputs := slices.Clone(identifierLaunches[database])
	identifierPresentedMu.Unlock()
	for i, output := range outputs {
		text := output.String()
		from := 0
		if i < len(at) {
			from = min(at[i], len(text))
			if from > 0 && text[from-1] != '\n' {
				if end := strings.IndexByte(text[from:], '\n'); end >= 0 {
					from += end + 1
				} else {
					from = len(text)
				}
			}
		}
		before = append(before, identifierAccessLinesOf(text[:from])...)
		since = append(since, identifierAccessLinesOf(text[from:])...)
	}
	return before, since
}

// identifierAccessOffsetsLocked is the output length of each process the stack launched on the
// database named database, in launch order. Its caller holds identifierPresentedMu.
func identifierAccessOffsetsLocked(database string) []int {
	outputs := identifierLaunches[database]
	at := make([]int, len(outputs))
	for i, output := range outputs {
		at[i] = output.Len()
	}
	return at
}

// identifierAccessLineBound is how long a request's access line may take to reach its process's
// output once its answer has been read: the access log writes the line once the handler returns
// (accesslog serveLogged), which can be after the client has read the whole answer.
const identifierAccessLineBound = 5 * time.Second

// identifierAwait calls arrived until it reports true or bound has passed, and reports whether it
// did.
func identifierAwait(bound time.Duration, arrived func() bool) bool {
	deadline := time.Now().Add(bound)
	var came bool
	// A give-up at the test binary's deadline answers false, as the end of bound does.
	_ = testwait.InHelper("identifierAwait", "the awaited fact, or "+bound.String()+" to pass", func() bool {
		came = arrived()
		return came || !time.Now().Before(deadline)
	})
	return came
}

// identifierAccessLinesOwed is the User-Agent of each request of presented whose access line the
// rule of table reads between its rows before and after, named once for each request of presented
// that carried it: for agent_tokens and agent_read_tokens, the User-Agent of each request that
// presented the token of a row of before (its token_hash); for people, where a row changed, that of
// each request that carried a cookie. A request that carried no User-Agent is owed none, and fails
// where the rule ties it (identifierAccessOf).
func identifierAccessLinesOwed(table string, presented []identifierPresentation, before, after map[string]map[string]any) []string {
	read := map[string]bool{}
	switch {
	case slices.Contains(identifierTokenTables, table):
		hashes := map[string]bool{}
		for _, row := range before {
			hashes[fmt.Sprint(row["token_hash"])] = true
		}
		for _, p := range presented {
			if p.TokenSHA256 != "" && p.UserAgent != "" && hashes[`\x`+p.TokenSHA256] {
				read[p.UserAgent] = true
			}
		}
	case table == "people" && !maps.EqualFunc(before, after, func(l, r map[string]any) bool { return maps.EqualFunc(l, r, jsonEqualExact) }):
		for _, p := range presented {
			if p.Cookie && p.UserAgent != "" {
				read[p.UserAgent] = true
			}
		}
	}
	var owed []string
	for _, p := range presented {
		if read[p.UserAgent] {
			owed = append(owed, p.UserAgent)
		}
	}
	return owed
}

// identifierAwaitAccessSpan reads the span (read) until, for each User-Agent owed names over the
// reading's window (identifierAccessLinesOwed), the lines since the window opened are at least as
// many as the requests they owe (identifierAccessCountOf), or a line no recorded request explains
// has come, or bound has passed, and answers that last reading: the requests and the lines the rule
// reads end at the same reading. Where none is owed, it answers the first reading at once. A
// User-Agent whose lines are still fewer at the bound fails there (identifierAccessOf), naming it
// and both counts.
func identifierAwaitAccessSpan(read func() identifierAccessSpan, owed func(window []identifierPresentation) []string, bound time.Duration) identifierAccessSpan {
	span := read()
	agents := owed(span.Window)
	if len(agents) == 0 {
		return span
	}
	identifierAwait(bound, func() bool {
		for _, agent := range agents {
			if count, err := identifierAccessCountOf(agent, span); err == nil && len(count.tied) < count.want() {
				span = read()
				return false
			}
		}
		return true
	})
	return span
}

// identifierAccessCount is how the access lines that carry one User-Agent since a window opened
// (tied) stand against the requests that carried it: inFlight, those the harness recorded before
// the opening less the lines of the User-Agent written before it, still in flight then; window and
// after, those of the window and after it up to the reading. counted holds the requests the lines
// can be: those of the window and after it and, where any was in flight, every one recorded before
// the opening, since the ledger does not say which.
type identifierAccessCount struct {
	tied                    []identifierAccessLine
	counted                 []identifierPresentation
	inFlight, window, after int
}

func (c identifierAccessCount) want() int { return c.inFlight + c.window + c.after }

// identifierAccessCountOf is the identifierAccessCount of User-Agent agent over span. A line of
// agent written before the window opened that no request recorded by then explains, or a counted
// request without the time the harness recorded it, is an error.
func identifierAccessCountOf(agent string, span identifierAccessSpan) (identifierAccessCount, error) {
	var count identifierAccessCount
	carrying := func(requests []identifierPresentation) []identifierPresentation {
		var out []identifierPresentation
		for _, request := range requests {
			if request.UserAgent == agent {
				out = append(out, request)
			}
		}
		return out
	}
	linesBefore := 0
	for _, line := range span.LinesBefore {
		if line.UserAgent == agent {
			linesBefore++
		}
	}
	for _, line := range span.Lines {
		if line.UserAgent == agent {
			count.tied = append(count.tied, line)
		}
	}
	before, window, after := carrying(span.Before), carrying(span.Window), carrying(span.After)
	if linesBefore > len(before) {
		return count, fmt.Errorf("%d access lines with User-Agent %q were written before the window opened, but the harness recorded %d requests carrying it by then: a line no recorded presentation explains", linesBefore, agent, len(before))
	}
	count.inFlight, count.window, count.after = len(before)-linesBefore, len(window), len(after)
	if count.inFlight > 0 {
		count.counted = before
	}
	count.counted = append(append(slices.Clone(count.counted), window...), after...)
	for _, request := range count.counted {
		if request.At.IsZero() {
			return count, fmt.Errorf("a request with User-Agent %q that its access lines can be has no time the harness recorded it at", agent)
		}
	}
	return count, nil
}

// identifierAccessOf is the access lines tied to presented, a request of span's window, by the
// User-Agent it carried, and the requests they can be (identifierAccessCountOf): as one group,
// exactly one line since the window opened for each request of that User-Agent in the window, after
// it up to the reading, or still in flight when it opened, so a client that sends one User-Agent on
// all its requests ties wherever the lines read reach its requests. A request that carried no
// User-Agent, or a group with more or fewer lines than requests, is no tie.
func identifierAccessOf(presented identifierPresentation, span identifierAccessSpan) ([]identifierAccessLine, []identifierPresentation, error) {
	if presented.UserAgent == "" {
		return nil, nil, fmt.Errorf("the request that presented the credential carried no User-Agent to tie its access line to")
	}
	count, err := identifierAccessCountOf(presented.UserAgent, span)
	if err != nil {
		return nil, nil, err
	}
	if len(count.tied) != count.want() {
		times := make([]string, 0, len(count.counted))
		for _, request := range count.counted {
			times = append(times, request.At.UTC().Format(time.RFC3339Nano))
		}
		return nil, nil, fmt.Errorf("%d access lines with User-Agent %q were written since the window opened, not one for each of its %d requests: %d still in flight when it opened, %d in the window and %d after it (recorded at %s)",
			len(count.tied), presented.UserAgent, count.want(), count.inFlight, count.window, count.after, strings.Join(times, ", "))
	}
	return count.tied, count.counted, nil
}

// identifierAccessNamesOwner reports whether line names owner as the personal token's owner: as
// the caller of a token that named no session, or as the credential a named session kept.
func identifierAccessNamesOwner(line identifierAccessLine, owner string) bool {
	return owner != "" && ((line.CallerKind == "token" && line.Caller == owner) || line.Credential == "token:"+owner)
}

// identifierTokenAuthenticated reports whether a request of span's window that presented the
// personal token of row (its token_hash and owner) wrote an access line naming the owner, among the
// lines tied to its User-Agent (identifierAccessOf). Those lines are the token's own only where
// every request they can be that carried a token carried this one: two tokens among them are no
// tie. A request the build answered without resolving the token (a route it does not mount, a
// refusal before authentication) writes an anonymous line, and only an authenticated use stamps
// the token's last use (api/agent_tokens.go agentTokenUse, :444-446 at W, :627-629 at B and H).
func identifierTokenAuthenticated(row map[string]any, span identifierAccessSpan) (bool, error) {
	hash, owner := fmt.Sprint(row["token_hash"]), fmt.Sprint(row["owner"])
	authenticated := false
	for _, p := range span.Window {
		if p.TokenSHA256 == "" || `\x`+p.TokenSHA256 != hash {
			continue
		}
		tied, counted, err := identifierAccessOf(p, span)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(counted, func(other identifierPresentation) bool {
			return other.TokenSHA256 != "" && other.TokenSHA256 != p.TokenSHA256
		}) {
			return false, fmt.Errorf("the requests the access lines with User-Agent %q can be presented more than one token, so those lines tie to none of them", p.UserAgent)
		}
		if slices.ContainsFunc(tied, func(line identifierAccessLine) bool { return identifierAccessNamesOwner(line, owner) }) {
			authenticated = true
		}
	}
	return authenticated, nil
}

// identifierProofHTU is the htu a proof names as dpop_proofs stores it: without its query and
// fragment, which RFC 9449 section 4.2 leaves out of htu.
func identifierProofHTU(htu string) string {
	parsed, err := url.Parse(htu)
	if err != nil {
		return htu
	}
	parsed.RawQuery, parsed.ForceQuery, parsed.Fragment, parsed.RawFragment = "", false, "", ""
	return parsed.String()
}

// identifierHorizonSafe is the safe of image's one row, id 1.
func identifierHorizonSafe(image *identifierTableImage) (int64, bool) {
	row, ok := image.Rows["1"]
	if !ok {
		return 0, false
	}
	safe, err := strconv.ParseInt(fmt.Sprint(row["safe"]), 10, 64)
	return safe, err == nil
}

// identifierEventHorizonViolations is the rule of event_horizon, which holds each side to its own
// log and never compares the row between sides. Its one writer, persistHorizonSQL
// (events/horizon.go:360-365), runs after any horizon observation, at most once every
// horizonPersistEvery, and only raises the value (horizon.go:1155-1157 and :1189-1190 at B d00d0711): a
// write the interval skipped leaves no mark that one is owed, so no settle can observe the row
// settled, and one request can leave it moved on one side and unmoved on the other. So each
// snapshot of a side must hold exactly one row, id 1, whose safe is an id of the side's own events
// at that snapshot (SafeCreatedAt), whose safe_at is that event's created_at, and whose safe is at
// most the log's largest id (LogMax) and at least the highest safe an earlier snapshot of the side
// read (Floor); a snapshot without the row fails unless identifierEventHorizonMayHoldNoRow allows
// it. Between before and after, no column but safe, safe_at and updated_at moves, the row is never
// deleted, and updated_at moves by the clock rule, into window, exactly where the row changed in
// the window, and stays as it was otherwise.
func identifierEventHorizonViolations(before, after *identifierTableImage, window identifierTimeWindow) []string {
	var violations []string
	refuse := func(format string, args ...any) {
		violations = append(violations, "event_horizon "+fmt.Sprintf(format, args...))
	}
	for _, side := range []struct {
		name  string
		image *identifierTableImage
	}{{"before", before}, {"after", after}} {
		image := side.image
		if len(image.Rows) == 0 {
			if !identifierEventHorizonMayHoldNoRow(image) {
				refuse("%s holds no row, want exactly one, id 1 (an earlier snapshot of the side read safe %d)", side.name, image.Floor)
			}
			continue
		}
		row, ok := image.Rows["1"]
		if len(image.Rows) != 1 || !ok {
			refuse("%s holds rows %v, want exactly one, id 1", side.name, slices.Sorted(maps.Keys(image.Rows)))
			continue
		}
		safe, ok := identifierHorizonSafe(image)
		created, inLog := image.SafeCreatedAt["1"]
		var logMax int64 = -1
		if image.LogMax != nil {
			logMax, _ = image.LogMax.Int64()
		}
		switch {
		case !ok:
			refuse("%s safe=%v is no event id", side.name, row["safe"])
		case !inLog || created == nil:
			refuse("%s safe=%d is no id of the side's own events", side.name, safe)
		case fmt.Sprint(row["safe_at"]) != fmt.Sprint(created):
			refuse("%s safe_at=%v is not the created_at %v of event %d", side.name, row["safe_at"], created, safe)
		case safe > logMax:
			refuse("%s safe=%d exceeds the side's largest event id %d", side.name, safe, logMax)
		case safe < image.Floor:
			refuse("%s safe=%d is below the safe %d an earlier snapshot of the side read", side.name, safe, image.Floor)
		}
	}
	old, had := before.Rows["1"]
	next, has := after.Rows["1"]
	switch {
	case had && !has:
		refuse("row deleted")
	case !has:
	default:
		var moved []string
		if had {
			for _, column := range sortedMapKeys(old, next) {
				if !jsonEqualExact(old[column], next[column]) {
					moved = append(moved, column)
				}
			}
		}
		for _, column := range moved {
			if column != "safe" && column != "safe_at" && column != "updated_at" {
				refuse("column %s changed", column)
			}
		}
		changed := !had || slices.Contains(moved, "safe") || slices.Contains(moved, "safe_at")
		updated, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["updated_at"]))
		switch {
		case changed && (err != nil || !window.contains(updated)):
			refuse("updated_at=%v of a write in the window lies outside it, %s..%s", next["updated_at"], window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
		case !changed && slices.Contains(moved, "updated_at"):
			refuse("updated_at moved (before=%v after=%v) where safe and safe_at did not", old["updated_at"], next["updated_at"])
		}
	}
	return violations
}

// identifierEventHorizonMayHoldNoRow is whether a side may hold no event_horizon row: a snapshot
// may hold none only while its
// database has never held the row, before the writer's first write; once any snapshot of that side
// read it (Held), holding none fails.
func identifierEventHorizonMayHoldNoRow(image *identifierTableImage) bool {
	return !image.Held
}

// identifierEventHorizonRefusalViolations is the refusal's part of the event_horizon rule: a
// refusal creates no event, so the safe after it is at most the largest event id before it.
func identifierEventHorizonRefusalViolations(before, after *identifierTableImage) []string {
	safe, ok := identifierHorizonSafe(after)
	if !ok {
		return nil
	}
	var logMax int64
	if before.LogMax != nil {
		logMax, _ = before.LogMax.Int64()
	}
	if safe > logMax {
		return []string{fmt.Sprintf("event_horizon safe=%d after the refusal exceeds the largest event id %d before it", safe, logMax)}
	}
	return nil
}

// identifierTimerFirstPass is whether an insert into duty_passes is a timer's first pass: only the
// first pass of a timer on the stack's own list
// (identifierOwnTimers) inserts, once per timer, so before holds no row of the timer; a row of it
// that before held makes this insert a second one, and a later pass changes only the timer's own
// rows (identifierOwnRowChanges). The first pass's statement, recordPass (duty/exclusive.go:176 at
// W 6cece6d2, :175 at B d00d0711 and H), inserts exactly the pair <name>/<period_ns> (passKey, :186
// at W, :185 at B and H) and <name>, with one boundary and one period, and nothing else. Its boundary
// is periodBoundary (:194 at W, :193 at B and H) of the tick's due time: the start of the period the
// tick was due in, at most one period before that time, which Exclusive reads before the pass runs
// (periodServed, :359 at W, :358 at B and H) and records after it (recordPassOn, :419 at W, :418 at
// B and H). So a pass in the window whose tick was due at most one period before it has its boundary
// in window.Start minus two periods up to window.End.
func identifierTimerFirstPass(key string, before, after map[string]map[string]any, window identifierTimeWindow) error {
	timer, _, _ := strings.Cut(key, "/")
	if !identifierOwnTimers[timer] {
		return fmt.Errorf("%s is a pass of no timer the stack runs", timer)
	}
	for held := range before {
		if name, _, _ := strings.Cut(held, "/"); name == timer {
			return fmt.Errorf("a second insert of timer %s, whose row %s the database already held", timer, held)
		}
	}
	row := after[key]
	period, err := strconv.ParseInt(fmt.Sprint(row["period_ns"]), 10, 64)
	if err != nil || period <= 0 {
		return fmt.Errorf("timer %s's row has no period (%v)", timer, row["period_ns"])
	}
	pair := []string{timer, timer + "/" + strconv.FormatInt(period, 10)}
	var inserted []string
	for candidate, other := range after {
		if name, _, _ := strings.Cut(candidate, "/"); name != timer {
			continue
		}
		if _, had := before[candidate]; had {
			continue
		}
		inserted = append(inserted, candidate)
		if !jsonEqualExact(other["boundary"], row["boundary"]) || !jsonEqualExact(other["period_ns"], row["period_ns"]) {
			return fmt.Errorf("timer %s's first pass inserted %s and %s with another boundary or period", timer, key, candidate)
		}
	}
	slices.Sort(inserted)
	if !slices.Equal(inserted, pair) {
		return fmt.Errorf("timer %s's first pass inserted %v, not exactly the pair %v", timer, inserted, pair)
	}
	boundary, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["boundary"]))
	earliest := window.Start.Add(-2 * time.Duration(period))
	if err != nil || boundary.Before(earliest) || boundary.After(window.End) {
		return fmt.Errorf("timer %s's pass time %v lies outside %s..%s", timer, row["boundary"], earliest.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
	}
	return nil
}

// identifierEventHorizonRefusal is identifierEventHorizonRefusalViolations over the event_horizon
// images of a refusal's two snapshots, nothing where either holds none.
func identifierEventHorizonRefusal(before, after identifierEffectSnapshot) []string {
	old, errOld := identifierSnapshotImage(before, "event_horizon")
	next, errNext := identifierSnapshotImage(after, "event_horizon")
	if errOld != nil || errNext != nil {
		return nil
	}
	return identifierEventHorizonRefusalViolations(old, next)
}

// identifierImageKeyColumn is the column whose text keys the rows of each table a guard image holds
// by row (identifierImageSQL over identifierJudgedTables), where a whole-schema snapshot keys the
// same rows by its primary key's JSON (identifierSnapshotRowKey).
var identifierImageKeyColumn = map[string]string{
	"duty_holds":                "name",
	"duty_passes":               "lease",
	"server_processes":          "instance",
	"event_horizon":             "id",
	"search_text_versions_fill": "id",
	"issue_facts_cursor":        "name",
}

// identifierRowsByColumn is rows keyed as a guard image keys them: by the text of column.
func identifierRowsByColumn(rows map[string]map[string]any, column string) map[string]map[string]any {
	out := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		out[fmt.Sprint(row[column])] = row
	}
	return out
}

// identifierWindowImages is the image of event_horizon and of each cursor table
// (identifierCursorTables) of a whole-schema snapshot, as the guard's fingerprint statement reads
// them (identifierImageSQL): rows by their key column, and for event_horizon the largest id among
// the snapshot's events and the created_at of the event each row's safe names, null where none
// is; each completed for the database at databaseURL as every guard image is
// (identifierCompleteImage), so its Floor and Held follow the same database's earlier snapshots.
// Of each event it decodes only the two columns the image reads.
func identifierWindowImages(databaseURL string, snap identifierEffectSnapshot) (map[string]*identifierTableImage, error) {
	horizon := identifierTableImage{SafeCreatedAt: map[string]any{}}
	column := func(row map[string]json.RawMessage, name string) any {
		raw, ok := row[name]
		if !ok {
			return nil
		}
		return identifierSnapshotColumn(raw)
	}
	created := map[string]map[string]json.RawMessage{}
	var logMax int64
	for _, event := range snap.Rows["events"].Rows {
		id, err := strconv.ParseInt(fmt.Sprint(column(event, "id")), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("event id %v is no number", column(event, "id"))
		}
		created[strconv.FormatInt(id, 10)] = event
		if horizon.LogMax == nil || id > logMax {
			logMax = id
			number := json.Number(strconv.FormatInt(id, 10))
			horizon.LogMax = &number
		}
	}
	images := map[string]*identifierTableImage{}
	for _, table := range append([]string{"event_horizon"}, slices.Sorted(maps.Keys(identifierCursorTables))...) {
		image := identifierTableImage{}
		if table == "event_horizon" {
			image = horizon
		}
		image.Rows = identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
		if table == "event_horizon" {
			for key, row := range image.Rows {
				image.SafeCreatedAt[key] = column(created[fmt.Sprint(row["safe"])], "created_at")
			}
		}
		raw, err := json.Marshal(image)
		if err != nil {
			return nil, err
		}
		completed, err := identifierCompleteImage(databaseURL, table, string(raw))
		if err != nil {
			return nil, err
		}
		if images[table], err = identifierDecodeImage(completed); err != nil {
			return nil, err
		}
	}
	return images, nil
}

// identifierJudgeR4Window judges, on one side alone, the tables of a whole-schema window
// (identifierR4Window) whose rows a stack writes for its own process alone, which no row of another
// stack can match and so are never compared across sides: the stack's own renewals
// (identifierOwnRowTables, identifierOwnRowChanges), with what each process the stack launched or
// stopped inside the window (processes, the stack's launches named from their own logs,
// identifierWindowProcesses) wrote at its start or shutdown, event_horizon
// (identifierEventHorizonViolations), the worker cursors (identifierCursorTables,
// identifierCursorViolations), whose images before the window (beforeImages,
// identifierWindowImages) were read when the window opened, and the CI intake's position
// (identifierCIPositionViolations). Each such table whose judgment passes
// leaves the window's delta (drop); one whose judgment fails stays in it, beside the case's
// failure. Where the stack stopped or launched a process, changes is the set of what those
// processes did (identifierProcessChanges), which the window's delta carries for the comparison
// across sides. It also judges what the window's own credentials wrote (identifierOwnRequestTables,
// identifierOwnRequestRowChanges, against the span read settles, identifierAwaitAccessSpan), a
// token table's columns other than its use left to the comparison
// where the window's case compares that table (caseTables). What they wrote
// stays in the delta for the comparison across sides: a proof and a token's use to bind, and each
// people row whose change holds a sign-in refresh, named in refreshes
// (identifierSignInRefreshesOf), to have its refresh columns left out (leaveOutSignInRefreshes).
// The window runs from before's snapshot to closed.
func identifierJudgeR4Window(databaseURL string, before, after identifierEffectSnapshot, beforeImages map[string]*identifierTableImage, processes []identifierStackProcess, read func() identifierAccessSpan, closed time.Time, caseTables []string) (violations, drop, changes, refreshes []string) {
	window := identifierTimeWindow{Start: before.At, End: closed}
	keyed := func(snap identifierEffectSnapshot, table string) map[string]map[string]any {
		return identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
	}
	own := identifierOwnRowsOf(keyed(before, "server_processes"), keyed(after, "server_processes"), keyed(before, "duty_holds"), before.At)
	identifierStackOwn(&own, processes, keyed(after, "server_processes"), window)
	for _, table := range slices.Sorted(maps.Keys(identifierOwnRowTables)) {
		found := identifierOwnRowChanges(table, keyed(before, table), keyed(after, table), own, window)
		if violations = append(violations, found...); len(found) == 0 {
			drop = append(drop, table)
		}
	}
	rows := func(snap identifierEffectSnapshot) map[string]map[string]map[string]any {
		return map[string]map[string]map[string]any{
			"server_processes":          keyed(snap, "server_processes"),
			"duty_holds":                keyed(snap, "duty_holds"),
			"search_text_versions_fill": keyed(snap, "search_text_versions_fill"),
		}
	}
	changes, found := identifierProcessChanges(rows(before), rows(after), own, window)
	violations = append(violations, found...)
	afterImages, err := identifierWindowImages(databaseURL, after)
	if err != nil {
		return append(violations, fmt.Sprintf("images after the window: %v", err)), drop, changes, nil
	}
	judged := func(table string, found []string) {
		if violations = append(violations, found...); len(found) == 0 {
			drop = append(drop, table)
		}
	}
	if beforeImages["event_horizon"] == nil {
		violations = append(violations, "event_horizon image before the window was not read")
	} else {
		judged("event_horizon", identifierEventHorizonViolations(beforeImages["event_horizon"], afterImages["event_horizon"], window))
		fillHolders := identifierFillHolders(before.At, own.Launched, keyed(after, "duty_holds"), keyed(before, "duty_holds"))
		for _, table := range slices.Sorted(maps.Keys(identifierCursorTables)) {
			if beforeImages[table] == nil {
				violations = append(violations, table+" image before the window was not read")
				continue
			}
			judged(table, identifierCursorViolations(table, beforeImages[table], afterImages[table], beforeImages["event_horizon"], afterImages["event_horizon"], fillHolders, window))
		}
	}
	judged("ci_event_positions", identifierCIPositionViolations(identifierSnapshotRowsOf(before, "ci_event_positions"), identifierSnapshotRowsOf(after, "ci_event_positions"), window))
	for _, table := range slices.Sorted(maps.Keys(identifierOwnRequestTables)) {
		beforeRows, afterRows := identifierSnapshotRowsOf(before, table), identifierSnapshotRowsOf(after, table)
		owed := func(window []identifierPresentation) []string {
			return identifierAccessLinesOwed(table, window, beforeRows, afterRows)
		}
		span := identifierAwaitAccessSpan(read, owed, identifierAccessLineBound)
		violations = append(violations, identifierOwnRequestRowChanges(table, beforeRows, afterRows, span, window, slices.Contains(caseTables, table))...)
		if table == "people" {
			refreshes = identifierSignInRefreshesOf(beforeRows, afterRows, span, window)
		}
	}
	return violations, drop, changes, refreshes
}

// identifierCursorTables are the worker cursors judged on each side alone
// (identifierCursorViolations): the keyword fill's one row, search_text_versions_fill
// (textversions/fill.go), and the Legion facts loop's five, issue_facts_cursor (legionfacts). Their
// loops pass again on retries no window can observe to completion, so a window that wrote nothing
// can find them rewritten on one side only.
var identifierCursorTables = map[string]bool{"search_text_versions_fill": true, "issue_facts_cursor": true}

// identifierFactsCursorRows are the rows of issue_facts_cursor by name, cursorRows
// (legionfacts/consumer.go:129-138 at W 6cece6d2, :139-148 at B d00d0711 and H). Every pass writes
// all five in one upsert (advanceCursors, legionfacts/feeds.go:948 at W, :982 at B and H), which
// creates them together on the first pass a database commits, and no statement deletes them.
var identifierFactsCursorRows = []string{"events", "legion_observations", "legion_observations_ahead", "delivery_changes", "stamped_builds_roll"}

// identifierCursorColumns are the columns each cursor's statements move. The fill's batch writes
// event_id, event_at, reach, holder, rules and updated_at (advanceCursorQuery,
// textversions/fill.go:362-366 at W 6cece6d2, :375-379 at B d00d0711 and H) and its re-read rules
// and updated_at (raiseRulesQuery, :370 at W, :383 at B and H); token takes its default once, as
// createCursorQuery (:335 at W, :348 at B and H) makes the row, and no statement moves it. The
// facts' upsert writes position, at and updated_at.
var identifierCursorColumns = map[string][]string{
	"search_text_versions_fill": {"event_id", "event_at", "reach", "holder", "rules", "updated_at"},
	"issue_facts_cursor":        {"position", "at", "updated_at"},
}

// identifierFillRulesVersion is the rules version every build writes into the fill's cursor row:
// textversions.RulesVersion, store.TextVersionsRules (store/text_versions.go:35,
// textversions/rules.go:35), 2 at W 6cece6d2, B d00d0711 and H. A batch keeps the lower of the
// stored version and its own (advanceCursorQuery) and a re-read raises it to its own
// (raiseRulesQuery), so a row's rules either stays or becomes this.
const identifierFillRulesVersion = 2

// identifierFactsStampedOnRead are the facts rows whose updated_at a pass need not move as it moves
// position: the observations cursor's stamp moves only with a pass that ends holding no row, and
// the change cursor's only with a read of the change log to its end (advanceCursors).
var identifierFactsStampedOnRead = map[string]bool{"legion_observations": true, "delivery_changes": true}

// identifierFillHolder is the holder of the keyword fill's hold (fillHoldName,
// "search-text-versions-fill", textversions/fill.go:73 at W 6cece6d2, :75 at B d00d0711 and H) that
// is live at start, in the first of holds (duty_holds rows by name) that holds it. Each batch writes
// the cursor row only while that hold is live under its own holder (holdCheckQuery, :339-345 at W,
// :352-358 at B and H) and records that holder in it (advanceCursorQuery, :362 at W, :375 at B and
// H, given at :544 at W, :560 at B and H); the holder is the fill runner's own, made once per
// process (textversions/run.go:215 at W, :246 at B and H) and the one it takes the hold as (:310 at
// W, :341 at B and H).
func identifierFillHolder(start time.Time, holds ...map[string]map[string]any) string {
	for _, rows := range holds {
		row, ok := rows["search-text-versions-fill"]
		if !ok {
			continue
		}
		if expires, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["expires_at"])); err == nil && expires.After(start) {
			return fmt.Sprint(row["holder"])
		}
	}
	return ""
}

// identifierFillHolders are the holders a fill cursor row written in a window may name: the
// holder of the fill's hold live at start (identifierFillHolder), where one is, and the fill holder
// each process the stack launched inside the window logged as it took the hold
// (identifierStackProcess.Holders). Only that process's batches write under its holder
// (holdCheckQuery, textversions/fill.go:337-345 at W 6cece6d2, :350-358 at B d00d0711 and H), and
// it releases its hold as it stops (textversions/run.go:251-253 at W, :282-284 at B and H), so a
// process stopped inside the window leaves no hold live at the end to name it.
func identifierFillHolders(start time.Time, launched []identifierStackProcess, holds ...map[string]map[string]any) map[string]bool {
	holders := map[string]bool{}
	if holder := identifierFillHolder(start, holds...); holder != "" {
		holders[holder] = true
	}
	for _, process := range launched {
		if holder := process.Holders["search-text-versions-fill"]; holder != "" {
			holders[holder] = true
		}
	}
	return holders
}

// identifierCursorBound is the highest event a side's cursor may stand at in a snapshot: that
// snapshot's largest event id (LogMax of its event_horizon image), 0 for a log with no event. Each
// cursor reads events only up to its process's safe horizon, which never passes the log.
func identifierCursorBound(horizon *identifierTableImage) int64 {
	if horizon == nil || horizon.LogMax == nil {
		return 0
	}
	bound, _ := horizon.LogMax.Int64()
	return bound
}

// identifierCursorViolations is the rule of a worker cursor, one of identifierCursorTables, on one
// side alone, over its images before and after a window, with that side's event_horizon images
// beside them (the log's largest event id in each, identifierCursorBound) and the holders its fill
// row may name (identifierFillHolders). The table holds its rows exactly, the fill's row id 1 or
// the five facts rows (identifierFactsCursorRows), or none while its database has never held them
// (Held): created once, together, and never deleted. Only the cursor's own columns move
// (identifierCursorColumns). The event cursor, the fill's event_id and the facts' events row,
// stands at or past every event the window wrote and at most at the snapshot's bound, and no
// cursor's position moves backwards. The fill's reach never decreases, its rules stays or becomes
// the build's own (identifierFillRulesVersion), and a row the fill wrote names one of the fill
// holders and moved updated_at, which each of its writes stamps with now(). An updated_at that moved
// passes identifierCursorStamp; a facts row other than the observations and change cursors
// (identifierFactsStampedOnRead) that moved also moved updated_at.
func identifierCursorViolations(table string, before, after, horizonBefore, horizonAfter *identifierTableImage, fillHolders map[string]bool, window identifierTimeWindow) []string {
	var violations []string
	refuse := func(format string, args ...any) {
		violations = append(violations, table+" "+fmt.Sprintf(format, args...))
	}
	fill := table == "search_text_versions_fill"
	names, position, eventsRow := identifierFactsCursorRows, "position", "events"
	if fill {
		names, position, eventsRow = []string{"1"}, "event_id", "1"
	}
	for _, side := range []struct {
		name  string
		image *identifierTableImage
	}{{"before", before}, {"after", after}} {
		held := 0
		for _, key := range slices.Sorted(maps.Keys(side.image.Rows)) {
			if slices.Contains(names, key) {
				held++
			} else {
				refuse("%s holds row %s, which is no cursor's", side.name, key)
			}
		}
		if held != len(names) && (held > 0 || side.image.Held) {
			refuse("%s holds %d of its rows %v, after the database held them all", side.name, held, names)
		}
	}
	if len(before.Rows) == 0 && len(after.Rows) > 0 && before.Held {
		refuse("created a second time: an earlier snapshot of the database held its rows")
	}
	var wrote int64
	if bound := identifierCursorBound(horizonAfter); bound > identifierCursorBound(horizonBefore) {
		wrote = bound
	}
	bound := identifierCursorBound(horizonAfter)
	for _, name := range names {
		old, had := before.Rows[name]
		next, has := after.Rows[name]
		if !has {
			continue
		}
		var moved []string
		if had {
			for _, column := range sortedMapKeys(old, next) {
				if !jsonEqualExact(old[column], next[column]) {
					moved = append(moved, column)
				}
			}
		}
		for _, column := range moved {
			if !slices.Contains(identifierCursorColumns[table], column) {
				refuse("row %s moved column %s", name, column)
			}
		}
		at, err := strconv.ParseInt(fmt.Sprint(next[position]), 10, 64)
		if err != nil {
			refuse("row %s %s=%v is no position", name, position, next[position])
			continue
		}
		if was, err := strconv.ParseInt(fmt.Sprint(old[position]), 10, 64); had && (err != nil || at < was) {
			refuse("row %s moved backwards (%s before=%v after=%d)", name, position, old[position], at)
		}
		if name == eventsRow {
			if at < wrote {
				refuse("row %s stands at event %d, behind event %d its window wrote", name, at, wrote)
			}
			if at > bound {
				refuse("row %s stands at event %d, past its side's largest event id %d", name, at, bound)
			}
		}
		if had && len(moved) == 0 {
			continue
		}
		stamped := !had || slices.Contains(moved, "updated_at")
		if stamped && (fill || had) {
			if err := identifierCursorStamp(old, next, had, position, name == eventsRow, identifierCursorBound(horizonBefore), window); err != nil {
				refuse("row %s %v", name, err)
			}
		}
		if !stamped && (fill || !identifierFactsStampedOnRead[name]) {
			refuse("row %s moved %s without moving updated_at, which each write of it stamps", name, strings.Join(moved, ", "))
		}
		if !fill {
			continue
		}
		if !fillHolders[fmt.Sprint(next["holder"])] {
			refuse("row %s holder=%v is neither the holder of the fill hold live at the window's start or end nor a fill holder a process the window launched logged (%v)",
				name, next["holder"], slices.Sorted(maps.Keys(fillHolders)))
		}
		if rules := fmt.Sprint(next["rules"]); rules != strconv.Itoa(identifierFillRulesVersion) && (!had || rules != fmt.Sprint(old["rules"])) {
			refuse("row %s rules=%v is neither the build's own %d nor the stored %v", name, next["rules"], identifierFillRulesVersion, old["rules"])
		}
		if reach, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["reach"])); had && old["reach"] != nil {
			if was, errWas := time.Parse(time.RFC3339Nano, fmt.Sprint(old["reach"])); errWas != nil || err != nil || reach.Before(was) {
				refuse("row %s reach decreased (before=%v after=%v)", name, old["reach"], next["reach"])
			}
		}
	}
	return violations
}

// identifierCursorStamp is the check of a cursor row's updated_at where it moved (next, against old
// where the row stood before the window): later than the stamp before, and at or before the
// window's end. A stamp is the time its pass or batch began (the fill's now(), its transaction's
// start; the facts' ran, its pass's), so one that began before the window and committed inside it
// stamps a time before the window's start. Such an early stamp holds only where the row carries no
// progress made inside the window: an event cursor (eventCursor) stands at most at the last event
// committed before the window (settledBefore), and any other cursor's position did not move.
func identifierCursorStamp(old, next map[string]any, had bool, position string, eventCursor bool, settledBefore int64, window identifierTimeWindow) error {
	updated, err := time.Parse(time.RFC3339Nano, fmt.Sprint(next["updated_at"]))
	if err != nil {
		return fmt.Errorf("updated_at=%v is no time", next["updated_at"])
	}
	if had {
		if was, err := time.Parse(time.RFC3339Nano, fmt.Sprint(old["updated_at"])); err != nil || !updated.After(was) {
			return fmt.Errorf("updated_at=%v is not after the stamp %v before the window", next["updated_at"], old["updated_at"])
		}
	}
	if updated.After(window.End) {
		return fmt.Errorf("updated_at=%v lies after the window's end %s", next["updated_at"], window.End.Format(time.RFC3339Nano))
	}
	if !updated.Before(window.Start) {
		return nil
	}
	at, err := strconv.ParseInt(fmt.Sprint(next[position]), 10, 64)
	switch {
	case err != nil:
		return fmt.Errorf("%s=%v is no position", position, next[position])
	case eventCursor && at > settledBefore:
		return fmt.Errorf("updated_at=%v, before the window's start %s, stamps event %d, past the last event %d committed before the window", next["updated_at"], window.Start.Format(time.RFC3339Nano), at, settledBefore)
	case !eventCursor && had && !jsonEqualExact(old[position], next[position]):
		return fmt.Errorf("updated_at=%v, before the window's start %s, stamps a position moved in the window", next["updated_at"], window.Start.Format(time.RFC3339Nano))
	}
	return nil
}

// identifierSuggestionSettle is how old an event or a suggestion must be before the suggestion
// outcome pass judges it, and identifierSuggestionPassGrace how long past that a pass can still
// come: the loop runs a pass when the oldest held-back row settles, but never sooner than a
// minimum gap after its last pass (api/suggestion_outcomes.go suggestionOutcomeSchedule, settle
// and minGap a minute each at W 6cece6d2, B d00d0711 and H), plus 5 s for the pass itself.
const (
	identifierSuggestionSettle    = time.Minute
	identifierSuggestionPassGrace = time.Minute + 5*time.Second
)

// r4LeasedPassesIn counts the passes of the leased loop lease that a process's own log, output,
// records: duty.Exclusive writes one line naming the lease for each pass that ran and for each pass a
// shutdown cut short (duty/exclusive.go:416 and :431 at W 6cece6d2, :415 and :430 at B d00d0711 and
// H), and another line for a tick it skipped, which is no pass.
func r4LeasedPassesIn(output, lease string) int {
	passes := 0
	for line := range strings.SplitSeq(output, "\n") {
		fields := parseSlogTextLine(strings.TrimSpace(line))
		if fields["lease"] != lease {
			continue
		}
		switch fields["msg"] {
		case "dispatch duty: leased pass ran", "dispatch duty: leased pass cut short by shutdown; its period is left unserved":
			passes++
		}
	}
	return passes
}

// r4OnePassIn is nil where output, a process's log over a window, records exactly one pass of the
// leased loop lease (r4LeasedPassesIn).
func r4OnePassIn(output, lease string) error {
	if passes := r4LeasedPassesIn(output, lease); passes != 1 {
		return fmt.Errorf("the process logged %d %s passes in the window, want exactly one", passes, lease)
	}
	return nil
}

// identifierFixtureRenewalDue reports whether a request's send must register the stack's fixture
// sessions again: exactly where no renewal finished after the stack's last request was sent. A
// renewal since then was a settle's, which a caller may have followed with its own before snapshot,
// so a renewal now could write inside that caller's window.
func identifierFixtureRenewalDue(renewedAt, lastSentAt time.Time) bool {
	return !renewedAt.After(lastSentAt)
}

// identifierFixtureRenewalPrecedes is the check that the last renewal before a request, finished at
// renewedAt (zero for none), was done before the request's window opened at windowOpen. Where
// caseRenewal is set, that renewal is the case's renewal of its replier, which follows the fixture
// sessions' (identifierBuiltRequest.Renew), and the failure names it.
func identifierFixtureRenewalPrecedes(renewedAt, windowOpen time.Time, caseRenewal bool) error {
	if renewedAt.IsZero() || renewedAt.Before(windowOpen) {
		return nil
	}
	renewal := "the fixture sessions' renewal"
	if caseRenewal {
		renewal = "the case's renewal of its replier"
	}
	return fmt.Errorf("%s finished at %s, not before the window opened at %s", renewal, renewedAt.UTC().Format(time.RFC3339Nano), windowOpen.UTC().Format(time.RFC3339Nano))
}

// identifierWindowMargin is how far a request's clock window reaches on either side of the
// exchange the harness timed.
const identifierWindowMargin = 100 * time.Millisecond

// identifierFixtureRenewalClearance is how long a send at now waits, where its window opens at the
// send and reaches back identifierWindowMargin, so that the fixture sessions' renewal, finished at
// renewedAt (zero for none), lies before the window opens.
func identifierFixtureRenewalClearance(renewedAt, now time.Time) time.Duration {
	if renewedAt.IsZero() {
		return 0
	}
	return max(0, renewedAt.Add(identifierWindowMargin+time.Millisecond).Sub(now))
}

// identifierRegistrationAgeBucket is the coarse age of a fixture session's last registration that
// the fixture-sessions log line shows, against the listener's session windows: live within
// contracts.SessionLiveWindow (5 minutes) and reaped past session.GoneHorizon (1 hour).
func identifierRegistrationAgeBucket(age time.Duration) string {
	for _, bucket := range []struct {
		bound time.Duration
		label string
	}{{time.Second, "<1s"}, {10 * time.Second, "<10s"}, {time.Minute, "<1m"}, {5 * time.Minute, "<5m"}, {time.Hour, "<1h"}} {
		if age < bucket.bound {
			return bucket.label
		}
	}
	return ">=1h"
}

// identifierOwnHolds is each hold a Dispatch process of W (6cece6d2), B (d00d0711) and H takes, by
// name, with the TTL each renewal stamps its expires_at with, now() + TTL on the database's clock
// (duty/hold.go renewHold). The events outbox's publisher (outbox/lease.go publisherHold,
// publisherHoldOptions), the keyword fill (textversions/fill.go fillHoldName, run.go holdOptions)
// and each held durable's, delivery-intake-<durable> (delivery/held_durable.go intakeHoldName,
// intakeHoldTTL), for the delivery intakes' two durables (consumernames/family.go) and the Legion
// state intake's (bus/stream.go DispatchLegionStateDurable), have the same names and TTLs at the
// three builds. B and H take two more, which W has no code for. The CI record watch's,
// dispatch-ci-record-watch: at B and H, a process with NATS and no GitHub App key takes it
// (delivery/intakes.go:165, startRecordWatchOnly :192-208 at d00d0711) on intakeHoldTTL
// (delivery/ci_record_marks.go:230-232 at d00d0711). The CI intake's, delivery-intake-dispatch-ci:
// at 298a7f84 and H, every process with NATS starts the CI intake (cmd/dispatch/startup_delivery.go:68,122-143
// at d00d0711), which takes it before it binds its durable (delivery/ci_event_intake.go:150-162)
// on intakeHoldTTL (delivery/held_durable.go:29,34) and releases it when it stops
// (ci_event_intake.go:107-111).
var identifierOwnHolds = map[string]time.Duration{
	"dispatch-outbox":                     6 * time.Second,
	"search-text-versions-fill":           15 * time.Second,
	"delivery-intake-delivery-events":     15 * time.Second,
	"delivery-intake-delivery-jobs":       15 * time.Second,
	"delivery-intake-legion-state-events": 15 * time.Second,
	"dispatch-ci-record-watch":            15 * time.Second,
	"delivery-intake-dispatch-ci":         15 * time.Second,
}

// identifierOwnTimers is each leased timer a Dispatch process of W, B and H records its passes of
// in duty_passes, by lease name: every loop that hands duty.Exclusive a period (duty.RunLeased,
// RunLeasedTo, RunLeasedOn and RunLeasedAfterEachPassTo, and the loops that call Exclusive with a
// period of their own). The names are the same at the three builds, but for hnsw-freeze, which W
// has no code for: B and H run it hourly (hnswfreeze/freeze.go Run, duty.RunLeasedTo). A pass
// row's key is the timer's name, or its name and the period, <name>/<period_ns>
// (duty/exclusive.go passKey).
var identifierOwnTimers = map[string]bool{
	"architecture-import":    true,
	"ci-reconcile":           true,
	"delivery-reconcile":     true,
	"document-compaction":    true,
	"block-index":            true,
	"hnsw-freeze":            true,
	"issue-ask-repair":       true,
	"merge-window-reconcile": true,
	"refs-forms-result":      true,
	"search-term-stats":      true,
	"server-processes":       true,
	"settlement-resumption":  true,
	"suggestion-outcomes":    true,
	"text-tree-fill":         true,
	"webhook-redelivery":     true,
}

// identifierOwnRows is whose rows of identifierOwnRowTables a stack's database owns: the registry
// rows of the Dispatch processes that serve it and the holders those processes hold under, and the
// processes the stack itself launched on it (Processes), with those it stopped or launched inside
// the window and each registry row live at the window's end that none of them names
// (identifierStackOwn).
type identifierOwnRows struct {
	Instances         map[string]bool
	Holders           map[string]bool
	Processes         []identifierStackProcess
	Stopped, Launched []identifierStackProcess
	UnnamedLive       []string
}

// identifierOwnRowsOf is the own rows of a database through a window that starts at start: each
// registry row both images hold, a process that stayed registered through the window, and the
// holder of each hold of identifierOwnHolds that was live at start. A hold is renewed only by its
// holder (duty/hold.go renewHold), and a holder is a hold's own value (uuid.New() at each taker), so
// a live hold's holder is a serving process's; a lapsed row's holder is a process that let it go.
func identifierOwnRowsOf(processesBefore, processesAfter, holds map[string]map[string]any, start time.Time) identifierOwnRows {
	own := identifierOwnRows{Instances: map[string]bool{}, Holders: map[string]bool{}}
	for instance := range processesBefore {
		if _, kept := processesAfter[instance]; kept {
			own.Instances[instance] = true
		}
	}
	if len(own.Instances) == 0 {
		return own
	}
	for name, row := range holds {
		expires, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["expires_at"]))
		if _, listed := identifierOwnHolds[name]; listed && err == nil && expires.After(start) {
			own.Holders[fmt.Sprint(row["holder"])] = true
		}
	}
	return own
}

// identifierOwnRowChanges is each write to table, one of identifierOwnRowTables, between its rows
// before and after a window that is not a renewal of the stack's own: only the renewal column of
// an own row may move, forward, to a value the clock rule binds to window. A hold of
// identifierOwnHolds under an own holder moves expires_at, to now() + its TTL (duty/hold.go
// renewHold), a stamp after the before image's and no later than the window's end; a pass row of a
// timer of identifierOwnTimers moves boundary, to the start of the period its tick was due in
// (duty/exclusive.go recordPass, periodBoundary), a tick due at most one period before the window;
// an own registry row moves heartbeat_at, to now(). A process the stack stopped or launched in the
// window writes what its shutdown or start writes (identifierProcessRowChange). Any insert but a
// timer's first pass (identifierTimerFirstPass) or a launched process's own row, any delete but a
// stopped process's own row, any other column, any row of another holder, timer or process, and a
// renewal going backwards or outside its bounds is a violation. The table guard calls it on a
// stack's two snapshots (identifierJudgedViolations); a comparator or an R4 window that holds both
// tables' rows calls it as well.
func identifierOwnRowChanges(table string, before, after map[string]map[string]any, own identifierOwnRows, window identifierTimeWindow) []string {
	var violations []string
	refuse := func(key, format string, args ...any) {
		violations = append(violations, fmt.Sprintf("%s row %s ", table, key)+fmt.Sprintf(format, args...))
	}
	renewed := func(key, column string, old, next any, earliest, latest time.Time, shift time.Duration) {
		was, errWas := time.Parse(time.RFC3339Nano, fmt.Sprint(old))
		now, errNow := time.Parse(time.RFC3339Nano, fmt.Sprint(next))
		switch {
		case errWas != nil || errNow != nil:
			refuse(key, "%s is no time (before=%v after=%v)", column, old, next)
		case !now.After(was):
			refuse(key, "%s went backwards (before=%s after=%s)", column, was.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
		case !earliest.IsZero() && now.Add(-shift).Before(earliest):
			refuse(key, "%s=%s before the window %s..%s", column, now.Format(time.RFC3339Nano), window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
		case now.Add(-shift).After(latest):
			refuse(key, "%s=%s after the window %s..%s", column, now.Format(time.RFC3339Nano), window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
		}
	}
	for _, key := range sortedMapKeys(before, after) {
		old, had := before[key]
		next, has := after[key]
		if change, ok, err := identifierProcessRowChange(table, key, old, next, own, window); ok {
			if err != nil {
				refuse(key, "%s: %v", change, err)
			}
			continue
		}
		if !had {
			if table != "duty_passes" {
				refuse(key, "inserted")
			} else if err := identifierTimerFirstPass(key, before, after, window); err != nil {
				refuse(key, "inserted: %v", err)
			}
			continue
		}
		if !has {
			refuse(key, "deleted")
			continue
		}
		var moved []string
		for _, column := range sortedMapKeys(old, next) {
			if !jsonEqualExact(old[column], next[column]) {
				moved = append(moved, column)
			}
		}
		if len(moved) == 0 {
			continue
		}
		switch table {
		case "duty_holds":
			ttl, listed := identifierOwnHolds[key]
			switch {
			case !listed:
				refuse(key, "is no hold the stack takes")
			case !own.Holders[fmt.Sprint(old["holder"])]:
				refuse(key, "is another holder's (%v)", old["holder"])
			case !slices.Equal(moved, []string{"expires_at"}):
				refuse(key, "changed %s, not only its renewal's expires_at", strings.Join(moved, ", "))
			default:
				// No window.Start: a renewal the window sees committed after the before snapshot, but
				// its now() is its statement's start, and one goroutine sends a hold's renewals in turn
				// (duty/hold.go:269-299 at W 6cece6d2, :324-354 at B d00d0711 and H), so a renewal whose
				// statement waited, or that its context abandoned and that reached the database later
				// (:142), stamps an instant before the window. The renewal before it, the before image's
				// stamp, bounds it from below through the went-backwards check.
				renewed(key, "expires_at", old["expires_at"], next["expires_at"], time.Time{}, window.End, ttl)
			}
		case "duty_passes":
			timer, _, _ := strings.Cut(key, "/")
			period, err := strconv.ParseInt(fmt.Sprint(next["period_ns"]), 10, 64)
			switch {
			case !identifierOwnTimers[timer]:
				refuse(key, "is a pass of no timer the stack runs")
			case !slices.Equal(moved, []string{"boundary"}):
				refuse(key, "changed %s, not only its pass's boundary", strings.Join(moved, ", "))
			case err != nil || period <= 0:
				refuse(key, "has no period (%v)", next["period_ns"])
			default:
				renewed(key, "boundary", old["boundary"], next["boundary"], window.Start.Add(-2*time.Duration(period)), window.End, 0)
			}
		case "server_processes":
			switch {
			case !own.Instances[key]:
				refuse(key, "is the registry row of no process that served the window")
			case !slices.Equal(moved, []string{"heartbeat_at"}):
				refuse(key, "changed %s, not only its heartbeat_at", strings.Join(moved, ", "))
			default:
				renewed(key, "heartbeat_at", old["heartbeat_at"], next["heartbeat_at"], window.Start, window.End, 0)
			}
		default:
			refuse(key, "is in no table of a stack's own rows")
		}
	}
	return violations
}

// identifierStackProcess is one Dispatch process a stack launched, as the process names itself in
// its own log: the instance of its registry row, when it registered and deregistered it, the
// holder it took each hold under where its log names one, and each hold it logged taking. The
// lines are the same at W 6cece6d2, B d00d0711 and H: "registered this server process"
// (cmd/dispatch/registry.go:82 at W, :100 at B and H) and "deregistered this server process" (:119
// at W, :186 at B and H) with the instance; the outbox's publisher hold, taken under the outbox's
// instance ("took the publisher hold", internal/dispatch/outbox/lease.go:497 at W, :542 at B and
// H); the keyword fill's, taken under the fill's holder (tookHoldMessage, textversions/run.go:228
// at W, :259 at B and H); and each delivery intake's, whose line names the hold and not its holder
// ("took the intake's hold", delivery/held_durable.go:550 at W, :304 at B and H). B and H alone
// also log the CI record watch's take, which names the hold and not its holder either ("took the
// CI record watch's hold", delivery/ci_record_marks.go:243 at d00d0711 and H).
type identifierStackProcess struct {
	Instance                 string
	Registered, Deregistered time.Time
	Holders                  map[string]string
	Took                     map[string]bool
	// IntakeTakes is when the process logged taking each hold whose line names no holder
	// (identifierHoldLogsHolder), by hold name.
	IntakeTakes map[string][]time.Time
}

// identifierProcessLogLine is one line of a Dispatch process's text log: its time, its message and
// its attributes.
var (
	identifierProcessLogLine = regexp.MustCompile(`^\s*time=(\S+) level=\S+ msg="((?:[^"\\]|\\.)*)"(.*)$`)
	identifierProcessLogAttr = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)
)

// identifierStackProcessOf reads a process's identity from its own log (identifierStackProcess).
func identifierStackProcessOf(output string) identifierStackProcess {
	process := identifierStackProcess{Holders: map[string]string{}, Took: map[string]bool{}, IntakeTakes: map[string][]time.Time{}}
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, parts[1])
		attrs := map[string]string{}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			attrs[attr[1]] = strings.Trim(attr[2], `"`)
		}
		switch parts[2] {
		case "dispatch: registered this server process":
			process.Instance, process.Registered = attrs["instance"], at
		case "dispatch: deregistered this server process":
			process.Deregistered = at
		case "dispatch outbox: took the publisher hold":
			process.Holders["dispatch-outbox"], process.Took["dispatch-outbox"] = attrs["instance"], true
		case "dispatch: the keyword fill took its hold; this process fills the keyword table":
			process.Holders["search-text-versions-fill"], process.Took["search-text-versions-fill"] = attrs["holder"], true
		case "dispatch delivery: took the intake's hold", "dispatch delivery: took the CI record watch's hold":
			process.Took[attrs["hold"]] = true
			process.IntakeTakes[attrs["hold"]] = append(process.IntakeTakes[attrs["hold"]], at)
		case "dispatch ci intake: took the hold":
			// The CI intake logs its durable, not its hold (delivery/ci_event_intake.go:162 at d00d0711).
			hold := "delivery-intake-" + attrs["durable"]
			process.Took[hold] = true
			process.IntakeTakes[hold] = append(process.IntakeTakes[hold], at)
		}
	}
	return process
}

// identifierHoldsAs reports whether process held name under holder: the holder its log names, or,
// for a hold whose line names none, a hold it logged taking.
func (p identifierStackProcess) identifierHoldsAs(name, holder string) bool {
	if logged, ok := p.Holders[name]; ok {
		return logged == holder
	}
	return p.Took[name]
}

// identifierInsideWindow reports whether a process's log time lies in window. The log times are
// the process's clock, the host's, to the millisecond.
func identifierInsideWindow(at time.Time, window identifierTimeWindow) bool {
	return !at.IsZero() && !at.Before(window.Start.Truncate(time.Millisecond)) && !at.After(window.End)
}

// identifierWindowProcesses is, of the processes a stack launched on a database, each that its own
// log says deregistered inside the window (stopped) and each that registered inside it (launched).
func identifierWindowProcesses(processes []identifierStackProcess, window identifierTimeWindow) (stopped, launched []identifierStackProcess) {
	for _, process := range processes {
		if identifierInsideWindow(process.Deregistered, window) {
			stopped = append(stopped, process)
		}
		if identifierInsideWindow(process.Registered, window) {
			launched = append(launched, process)
		}
	}
	return stopped, launched
}

// identifierStoppedBefore is the stack's process that its own log says deregistered last before
// window opened, where no stack process was live at the window's start: the stopped process of a
// restart whose case stops the process before it opens the window
// (r4PreparedRestartReconcileWindowed, r4PreparedReconcilePass). ok is false where a stack process
// was live at the start or none had stopped before it.
func identifierStoppedBefore(processes []identifierStackProcess, window identifierTimeWindow) (last identifierStackProcess, ok bool) {
	start := window.Start.Truncate(time.Millisecond)
	for _, process := range processes {
		stopped := !process.Deregistered.IsZero() && process.Deregistered.Before(start)
		if !process.Registered.IsZero() && process.Registered.Before(start) && !stopped {
			return identifierStackProcess{}, false
		}
		if stopped && (!ok || process.Deregistered.After(last.Deregistered)) {
			last, ok = process, true
		}
	}
	return last, ok
}

// identifierStackOwn adds to own the processes the stack launched on the window's database
// (processes), those it stopped and launched inside the window, and each registry row live at the
// window's end (live, server_processes rows by instance) that no process's registry line names.
func identifierStackOwn(own *identifierOwnRows, processes []identifierStackProcess, live map[string]map[string]any, window identifierTimeWindow) {
	own.Processes = processes
	own.Stopped, own.Launched = identifierWindowProcesses(processes, window)
	own.UnnamedLive = nil
	for _, instance := range slices.Sorted(maps.Keys(live)) {
		if !slices.ContainsFunc(processes, func(p identifierStackProcess) bool { return p.Instance != "" && p.Instance == instance }) {
			own.UnnamedLive = append(own.UnnamedLive, instance)
		}
	}
}

// identifierHoldLogsHolder reports whether the take of hold name logs the holder it writes: the
// outbox's publisher hold and the keyword fill's do, a delivery intake's and the CI record watch's
// do not.
func identifierHoldLogsHolder(name string) bool {
	return name == "dispatch-outbox" || name == "search-text-versions-fill"
}

// identifierIntakeTakeExplained answers why the row of hold name, a delivery intake's or the CI
// record watch's (old before the window, nil where none was, next after it), is not the take of
// the process the window launched, nil where it is. An intake takes its hold under a holder of its
// own (delivery/held_durable.go:305 at W, :140 at B and H) and logs the take without it (:550 at
// W, :304 at B and H), as the CI record watch of B and H does (delivery/intakes.go:200,
// ci_record_marks.go:230 and :243 at d00d0711 and H), and takeHold (duty/hold.go:64 at W, :79 at
// B and H) is the only writer of duty_holds that sets its holder. At B and H a take that compares
// tokens (HoldOptions.CompareToken) also needs the row's token to be the take's, which decides
// only whether the take writes the row, not what it writes: so the one taker the stack's
// processes logged inside the window, on a database whose every live registry row one of them
// names, wrote the row, under a holder other than the one the row had before.
func identifierIntakeTakeExplained(name string, old, next map[string]any, own identifierOwnRows, window identifierTimeWindow) error {
	if len(own.UnnamedLive) > 0 {
		return fmt.Errorf("live registry rows %v that no process of the stack names", own.UnnamedLive)
	}
	var takers []identifierStackProcess
	for _, process := range own.Processes {
		if slices.ContainsFunc(process.IntakeTakes[name], func(at time.Time) bool { return identifierInsideWindow(at, window) }) {
			takers = append(takers, process)
		}
	}
	if len(takers) != 1 {
		return fmt.Errorf("%d of the stack's processes logged taking %s inside the window, not exactly one", len(takers), name)
	}
	if takers[0].Instance == "" || !slices.ContainsFunc(own.Launched, func(p identifierStackProcess) bool { return p.Instance == takers[0].Instance }) {
		return fmt.Errorf("the process that logged taking %s is not the one the window launched", name)
	}
	if old != nil && jsonEqualExact(old["holder"], next["holder"]) {
		return fmt.Errorf("the holder %v is the one the row had before the window", next["holder"])
	}
	return nil
}

// identifierProcessRowChange judges a row of server_processes or duty_holds that a process the
// stack stopped or launched in the window wrote as its shutdown or start writes it, the same at W
// 6cece6d2, B d00d0711 and H. Its registry row: inserted at its start (processes.go:522 at W, :701
// at B and H), with started_at and heartbeat_at in the window, and deleted at its shutdown (:755 at
// W, :951 at B and H). A hold of identifierOwnHolds: taken by takeHold (duty/hold.go:64 at W, :79
// at B and H), which inserts the row or takes over a lapsed one, setting holder, token and
// expires_at to now() + its TTL; and ended by the stopped process's holder through releaseHold
// (:75 at W, :102 at B and H), which deletes the row, or lapseHold (:81 at W, :108 at B and H), which
// keeps it with expires_at at now(). The outbox ends its hold with
// Release (outbox/lease.go:522 at W, :577 at B and H), the keyword fill with Release
// (textversions/run.go:471 at W, :502 at B and H), an intake with Release or Lapse
// (delivery/held_durable.go:671 and :734 at W, :370 and :413 at B and H), and the CI record watch
// of B and H with Release (delivery/ci_record_marks.go:268 at d00d0711 and H). The keyword fill's
// and the outbox's holds move only from the stopped process's logged holder to the launched one's;
// a delivery intake's and the CI record watch's, whose takes log no holder, only as
// identifierIntakeTakeExplained allows. ok is false for a row no such process wrote, which the
// renewal rules judge; change names what the row went through, with its process named only as
// stopped or launched.
func identifierProcessRowChange(table, key string, old, next map[string]any, own identifierOwnRows, window identifierTimeWindow) (change string, ok bool, err error) {
	had, has := old != nil, next != nil
	stoppedHolds := func(name string, holder any) bool {
		return slices.ContainsFunc(own.Stopped, func(p identifierStackProcess) bool { return p.identifierHoldsAs(name, fmt.Sprint(holder)) })
	}
	launchedTook := func(name string, old, next map[string]any) bool {
		if identifierHoldLogsHolder(name) {
			return slices.ContainsFunc(own.Launched, func(p identifierStackProcess) bool { return p.identifierHoldsAs(name, fmt.Sprint(next["holder"])) })
		}
		return identifierIntakeTakeExplained(name, old, next, own, window) == nil
	}
	inWindow := func(column string, value any, shift time.Duration) error {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
		if err != nil || !window.contains(at.Add(-shift)) {
			return fmt.Errorf("%s=%v outside the window %s..%s", column, value, window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano))
		}
		return nil
	}
	switch table {
	case "server_processes":
		switch {
		case !had && slices.ContainsFunc(own.Launched, func(p identifierStackProcess) bool { return p.Instance == key }):
			if err := inWindow("started_at", next["started_at"], 0); err != nil {
				return "the launched process's row inserted", true, err
			}
			return "the launched process's row inserted", true, inWindow("heartbeat_at", next["heartbeat_at"], 0)
		case !has && slices.ContainsFunc(own.Stopped, func(p identifierStackProcess) bool { return p.Instance == key }):
			return "the stopped process's row deleted", true, nil
		}
	case "duty_holds":
		ttl, listed := identifierOwnHolds[key]
		if !listed {
			return "", false, nil
		}
		switch {
		case !had && launchedTook(key, nil, next):
			return "taken by the launched process", true, inWindow("expires_at", next["expires_at"], ttl)
		case !has && stoppedHolds(key, old["holder"]):
			return "released by the stopped process", true, nil
		case !had || !has:
			return "", false, nil
		case !jsonEqualExact(old["holder"], next["holder"]) && stoppedHolds(key, old["holder"]) && launchedTook(key, old, next):
			return "taken over from the stopped process by the launched process", true, inWindow("expires_at", next["expires_at"], ttl)
		case jsonEqualExact(old["holder"], next["holder"]) && jsonEqualExact(old["token"], next["token"]) && !jsonEqualExact(old["expires_at"], next["expires_at"]) && stoppedHolds(key, old["holder"]):
			return "lapsed by the stopped process", true, inWindow("expires_at", next["expires_at"], 0)
		}
	}
	return "", false, nil
}

// identifierProcessChanges is the set of what the processes the stack stopped and launched in the
// window did to server_processes, duty_holds and the keyword fill's cursor (before and after, rows
// by table and key), with each process named only as stopped or launched, so the sets of two
// builds compare equal exactly where their shutdowns and starts wrote alike: a hold the stopped
// process left as it was is in the set as left held, which another build's release does not match.
// The keyword fill cursor's holder moves only to the launched process's logged fill holder, and only
// from the logged fill holder of a process the stack stopped inside the window or, where the case
// stopped its process before it opened the window, of the stack's process that stopped last before
// it (identifierStoppedBefore): the cursor row's value before the window must be that holder
// exactly.
func identifierProcessChanges(before, after map[string]map[string]map[string]any, own identifierOwnRows, window identifierTimeWindow) (changes, violations []string) {
	if len(own.Stopped) == 0 && len(own.Launched) == 0 {
		return nil, nil
	}
	for _, table := range []string{"server_processes", "duty_holds"} {
		for _, key := range sortedMapKeys(before[table], after[table]) {
			old, next := before[table][key], after[table][key]
			change, ok, _ := identifierProcessRowChange(table, key, old, next, own, window)
			if !ok && table == "duty_holds" && old != nil && jsonEqualExact(old, next) && slices.ContainsFunc(own.Stopped, func(p identifierStackProcess) bool {
				return p.identifierHoldsAs(key, fmt.Sprint(old["holder"]))
			}) {
				change, ok = "left held by the stopped process", true
			}
			if !ok {
				continue
			}
			name := key
			if table == "server_processes" {
				name = "registry"
			}
			changes = append(changes, table+" "+name+": "+change)
		}
	}
	old, had := before["search_text_versions_fill"]["1"]
	next, has := after["search_text_versions_fill"]["1"]
	if had && has && !jsonEqualExact(old["holder"], next["holder"]) {
		holds := func(holder any) func(identifierStackProcess) bool {
			text, isText := holder.(string)
			return func(p identifierStackProcess) bool {
				logged := p.Holders["search-text-versions-fill"]
				return isText && logged != "" && text == logged
			}
		}
		stopped := slices.ContainsFunc(own.Stopped, holds(old["holder"]))
		if last, ok := identifierStoppedBefore(own.Processes, window); ok && holds(old["holder"])(last) {
			stopped = true
		}
		launched := slices.ContainsFunc(own.Launched, holds(next["holder"]))
		if !stopped || !launched {
			violations = append(violations, fmt.Sprintf("search_text_versions_fill holder moved from %v to %v, not from the stopped process's fill holder to the launched one's", old["holder"], next["holder"]))
		} else {
			changes = append(changes, "search_text_versions_fill holder: moved from the stopped process to the launched process")
		}
	}
	slices.Sort(changes)
	return changes, violations
}

// identifierProcessChangesTable names the rows an R4 window's delta carries for the set of
// identifierProcessChanges, one row per change, which the comparison of two sides' deltas pairs by
// that change.
const identifierProcessChangesTable = "own_process_changes"

// identifierProcessChangeRows is changes as rows of identifierProcessChangesTable.
func identifierProcessChangeRows(changes []string) []r4TableRow {
	rows := make([]r4TableRow, 0, len(changes))
	for _, change := range changes {
		rows = append(rows, r4TableRow{Key: change, Columns: map[string]any{"operation": "added", "after": map[string]any{"change": change}}})
	}
	return rows
}

// identifierPartitionChangesTable begins the name of the table under which an R4 window's delta
// carries each partition the window created, dropped or moved (identifierPartitionChanges): one
// table for each such partition, named for it, of one row keyed by its name, whose images are its
// schema before and after. The comparison of two sides' deltas then names a partition one side
// changed and the other did not by the presence of its table, and one both changed apart by its
// schema; a window judged on its own names each (identifierJudgeOwnRows).
const identifierPartitionChangesTable = "partition:"

// identifierPartitionChangeTables is changes, each a partition's (identifierPartitionChanges), as
// tables of identifierPartitionChangesTable, by name.
func identifierPartitionChangeTables(changes []identifierTableChange) map[string][]r4TableRow {
	tables := make(map[string][]r4TableRow, len(changes))
	for _, change := range changes {
		columns := map[string]any{"operation": "changed"}
		for image, partition := range map[string]*identifierPartitionSchema{"before": change.Partition.Before, "after": change.Partition.After} {
			if partition != nil {
				columns[image] = map[string]any{"schema": partition.String()}
			}
		}
		switch {
		case change.Partition.Before == nil:
			columns["operation"] = "added"
		case change.Partition.After == nil:
			columns["operation"] = "deleted"
		}
		tables[identifierPartitionChangesTable+change.Table] = []r4TableRow{{Key: change.Table, Columns: columns}}
	}
	return tables
}

// identifierLaunchOutput is a launched process's output: the whole of it so far, and its length,
// which marks a place in it (identifierAccessOffsetsLocked).
type identifierLaunchOutput interface {
	String() string
	Len() int
}

// The launch ledger: every Dispatch process a stack launched on each database, by
// identifierDatabaseKey, as its output.
var identifierLaunches = map[string][]identifierLaunchOutput{}

// identifierRecordLaunch records a Dispatch process the stack launched on the database at
// databaseURL, read through output, so a window on that database can name it from its own log.
func identifierRecordLaunch(databaseURL string, output identifierLaunchOutput) {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	key := identifierDatabaseKey(databaseURL)
	identifierLaunches[key] = append(identifierLaunches[key], output)
}

// identifierLaunchedProcesses is each process the stack launched on the database at databaseURL,
// as its log names it now.
func identifierLaunchedProcesses(databaseURL string) []identifierStackProcess {
	identifierPresentedMu.Lock()
	outputs := slices.Clone(identifierLaunches[identifierDatabaseKey(databaseURL)])
	identifierPresentedMu.Unlock()
	processes := make([]identifierStackProcess, 0, len(outputs))
	for _, output := range outputs {
		processes = append(processes, identifierStackProcessOf(output.String()))
	}
	return processes
}

// identifierProcessLogsOwed is each registry row and hold of identifierOwnHolds that a process
// started or ended in the window (inserted, deleted, or a hold taken under another holder) and
// that no process the stack stopped or launched names in its log yet. A process logs each line
// right after the write it records, so a window ends once its stack's processes have logged every
// such write, or names what stayed unexplained.
func identifierProcessLogsOwed(before, after map[string]map[string]map[string]any, processes []identifierStackProcess, window identifierTimeWindow) []string {
	var own identifierOwnRows
	identifierStackOwn(&own, processes, after["server_processes"], window)
	var owed []string
	for _, table := range []string{"server_processes", "duty_holds"} {
		for _, key := range sortedMapKeys(before[table], after[table]) {
			old, had := before[table][key]
			next, has := after[table][key]
			if _, listed := identifierOwnHolds[key]; table == "duty_holds" && !listed {
				continue
			}
			if had && has && (table == "server_processes" || jsonEqualExact(old["holder"], next["holder"])) {
				continue
			}
			if _, ok, _ := identifierProcessRowChange(table, key, old, next, own, window); !ok {
				owed = append(owed, table+" "+key)
			}
		}
	}
	return owed
}

// identifierTableGuard is the table guard of one pair of snapshots: a line naming each table
// outside their compared set that changed between them (identifierUnlistedTableChanges), and each
// document compaction that wrote between them, whether or not they compare the table it wrote
// (identifierCompactionLandings). Every assertion that diffs two snapshots reports these lines
// (identifierSnapshotTableDiffs), so a write in the window, by the request or by any background
// work, fails the case and names the table. With the difference inventory on, each finding is also
// recorded as an unexplained difference of the case whose test runs on this goroutine
// (recordTableGuard).
func identifierTableGuard(before, after identifierEffectSnapshot) []string {
	changes := identifierCompactionChanges(identifierUnlistedTableChanges(before, after), identifierCompactionLandings(before.DocRows, after.DocRows))
	if len(changes) == 0 {
		return nil
	}
	c := identifierInventoryCurrentCase()
	if c == nil {
		if inv, _ := identifierInventoryGlobal(); inv != nil {
			c = inv.unattributedCase(identifierInventoryGoroutineID())
		}
	}
	if c != nil {
		c.inv.recordTableGuard(c, changes)
	}
	out := make([]string, len(changes))
	for i, change := range changes {
		out[i] = change.message()
	}
	return out
}

// recordTableGuard records each change the table guard found as an unexplained difference of c, as
// recordComparison records a comparison's: located at the table (storage:<table>), with the
// table's rows before and after as its two sides, or for a partition its schema before and after
// (identifierPartitionSchema), and numbered comparison 0, since it compares no two builds.
func (inv *identifierDifferenceInventory) recordTableGuard(c *identifierInventoryCase, changes []identifierTableChange) {
	side := func(fingerprint *identifierTableFingerprint) identifierFactSide {
		if fingerprint == nil {
			return identifierFactPresence(false, nil)
		}
		return identifierFactOf(fingerprint.Rows)
	}
	schema := func(partition *identifierPartitionSchema) identifierFactSide {
		if partition == nil {
			return identifierFactPresence(false, nil)
		}
		return identifierFactOf(partition.String())
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	for _, change := range changes {
		location := "storage:" + change.Table
		loc, group := inv.locationLocked(location)
		kind, left, right := "unlisted-table", side(change.Before), side(change.After)
		if change.Partition != nil {
			kind, left, right = "partition", schema(change.Partition.Before), schema(change.Partition.After)
		}
		rec := identifierDifferenceRecord{
			Record:        "difference",
			Mode:          compareBeforeAfter,
			CaseID:        c.id,
			Comparator:    "table-guard",
			Area:          identifierInventoryArea(location),
			Kind:          kind,
			Location:      loc,
			LocationGroup: group,
			Detail:        change.detail(),
			Left:          inv.sideLocked("before", left, location),
			Right:         inv.sideLocked("after", right, location),
			MessageSHA256: sha256HexString(change.message())[:16],
		}
		inv.writeLineLocked(inv.diffs, rec)
		inv.groupLocked(rec)
		c.wToB.differences++
		inv.differences++
	}
}

// TestIdentifierTableGuardNamesEachUnlistedTableThatChanged holds the table guard to a real
// database, through the snapshot and the diff every case's assertion runs (captureEffectTables,
// identifierSnapshotTableDiffs). With a compared set naming one table, and a read list naming that
// table, a table outside the set and a table the database does not have, the snapshot compares the
// first, reads the second's rows apart from the set while still fingerprinting it, and reads
// nothing of the third. A write to the compared table alone leaves the guard silent and is the
// compared tables' diff to report; an insert into, an update of and a delete from the read table
// outside the set each fail it naming that table and no other, the update one that writes every
// value as it was, and so does a table created in the window; VACUUM FREEZE in the window leaves
// it silent. With the difference inventory on, a finding is recorded as an unexplained difference
// of its case.
func TestIdentifierTableGuardNamesEachUnlistedTableThatChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the guard's database: %v", err)
	}
	t.Cleanup(pool.Close)
	exec := func(t *testing.T, statement string) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`create table guard_listed (id int primary key, v text)`,
		`create table guard_unlisted (id int primary key, v text)`,
		`create table guard_quiet (id int primary key)`,
		`insert into guard_listed values (1, 'a')`,
		`insert into guard_unlisted values (1, 'a'), (2, 'b')`,
		`insert into guard_quiet values (1)`,
	} {
		exec(t, statement)
	}
	compared, read := []string{"guard_listed"}, []string{"guard_listed", "guard_unlisted", "guard_absent"}
	window := func(t *testing.T, writes ...string) (identifierEffectSnapshot, identifierEffectSnapshot) {
		t.Helper()
		before, err := captureEffectTables(ctx, pool, compared, read)
		if err != nil {
			t.Fatalf("before snapshot: %v", err)
		}
		for _, write := range writes {
			exec(t, write)
		}
		after, err := captureEffectTables(ctx, pool, compared, read)
		if err != nil {
			t.Fatalf("after snapshot: %v", err)
		}
		return before, after
	}
	naming := func(diffs []string, table string) []string {
		var out []string
		for _, diff := range diffs {
			if strings.HasPrefix(diff, "table "+table+" ") {
				out = append(out, diff)
			}
		}
		return out
	}

	t.Run("a-window-with-no-write-is-silent", func(t *testing.T) {
		before, after := window(t)
		if _, fingerprinted := before.Unlisted["guard_listed"]; fingerprinted {
			t.Fatal("the compared table must not be fingerprinted as outside the set")
		}
		if len(before.Unlisted) != 2 {
			t.Fatalf("fingerprinted %d tables outside the set, want guard_unlisted and guard_quiet", len(before.Unlisted))
		}
		if _, readOnly := before.ReadRows["guard_listed"]; readOnly {
			t.Fatal("a read table the compared set names must be read as compared, not apart")
		}
		if rows, readOnly := before.ReadRows["guard_unlisted"]; !readOnly || len(rows.Rows) != 2 || len(rows.XMin) != 2 {
			t.Fatalf("a read table outside the compared set must hold each row with its xmin: %+v", rows)
		}
		_, rowsCompared := before.Rows["guard_unlisted"]
		_, digested := before.Tables["guard_unlisted"]
		if rowsCompared || digested {
			t.Fatal("a read table outside the compared set must stay out of it")
		}
		if _, readOnly := before.ReadRows["guard_absent"]; readOnly || len(before.ReadRows) != 1 {
			t.Fatalf("a read table the database does not have must be absent: %v", slices.Sorted(maps.Keys(before.ReadRows)))
		}
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 0 {
			t.Fatalf("an unchanged database must diff empty: %v", diffs)
		}
	})

	t.Run("a-write-to-the-compared-table-alone-is-its-diff's-not-the-guard's", func(t *testing.T) {
		before, after := window(t, `insert into guard_listed values (2, 'b')`, `update guard_listed set v = 'c' where id = 1`)
		if guard := identifierTableGuard(before, after); len(guard) != 0 {
			t.Fatalf("a write to the compared table must leave the guard silent: %v", guard)
		}
		diffs := identifierSnapshotTableDiffs(before, after, nil)
		if len(naming(diffs, "guard_listed")) == 0 || len(naming(diffs, "guard_unlisted"))+len(naming(diffs, "guard_quiet")) != 0 {
			t.Fatalf("the diff must name the compared table and no other: %v", diffs)
		}
	})

	for _, tc := range []struct{ name, write string }{
		{"an-insert-outside-the-set-fails-naming-its-table", `insert into guard_unlisted values (3, 'c')`},
		{"an-update-writing-every-value-as-it-was-fails-naming-its-table", `update guard_unlisted set v = v where id = 1`},
		{"a-delete-outside-the-set-fails-naming-its-table", `delete from guard_unlisted where id = 2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := window(t, tc.write)
			diffs := identifierSnapshotTableDiffs(before, after, nil)
			if len(naming(diffs, "guard_unlisted")) != 1 || len(diffs) != 1 {
				t.Fatalf("the diff must hold one line, naming guard_unlisted: %v", diffs)
			}
			if allowed := identifierSnapshotTableDiffs(before, after, map[string]bool{"guard_unlisted": true}); len(allowed) != 1 {
				t.Fatalf("allowing a table must not lift the guard: %v", allowed)
			}
		})
	}

	t.Run("vacuum-freeze-in-the-window-is-silent", func(t *testing.T) {
		before, after := window(t, `vacuum (freeze) guard_unlisted`, `vacuum (freeze) guard_quiet`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 0 {
			t.Fatalf("VACUUM FREEZE writes no row and must diff empty: %v", diffs)
		}
	})

	t.Run("a-table-created-in-the-window-fails-naming-it", func(t *testing.T) {
		before, after := window(t, `create table guard_created (id int)`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(naming(diffs, "guard_created")) != 1 || len(diffs) != 1 {
			t.Fatalf("the diff must hold one line, naming guard_created: %v", diffs)
		}
	})

	t.Run("collect-mode-records-each-finding-as-an-unexplained-difference", func(t *testing.T) {
		dir := t.TempDir()
		inv, err := newIdentifierDifferenceInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		const caseID = "TestIdentifierRefusalsLive/refusal-build/table-guard/ordinary"
		fake := &fakeInventoryT{name: caseID}
		inv.bind(fake, "request")
		before, after := window(t, `insert into guard_unlisted values (4, 'd')`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 1 {
			t.Fatalf("the finding must still fail its case: %v", diffs)
		}
		fake.end()
		if _, err := inv.writeSummary(nil); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, idRefInventoryDifferencesFile))
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			CaseID     string                   `json:"case_id"`
			Mode       identifierComparisonMode `json:"mode"`
			Comparator string                   `json:"comparator"`
			Area       string                   `json:"area"`
			Kind       string                   `json:"kind"`
			Location   string                   `json:"location"`
			Left       identifierInventorySide  `json:"left"`
			Right      identifierInventorySide  `json:"right"`
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 1 {
			t.Fatalf("recorded %d differences, want the one finding: %s", len(lines), data)
		}
		if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.CaseID != caseID || rec.Mode != compareBeforeAfter || rec.Comparator != "table-guard" || rec.Area != "storage" ||
			rec.Kind != "unlisted-table" || rec.Location != "storage:guard_unlisted" ||
			string(rec.Left.Literal) != fmt.Sprint(before.Unlisted["guard_unlisted"].Rows) || string(rec.Right.Literal) != fmt.Sprint(after.Unlisted["guard_unlisted"].Rows) {
			t.Fatalf("the finding must be recorded at its table with the rows before and after: %s", lines[0])
		}
	})
}

// TestIdentifierTableGuardNamesAPartitionedTableByItsRoot holds the guards' partition rule
// (identifierGuardedTable, identifierPartitionChanges) to a database that carries every migration,
// whose text_trees is partitioned by display tree version, with this version's partition made as a
// B or H boot makes it (store.EnsureTextTreePartition), through the snapshot and the diff every
// case's assertion runs (captureEffectTables, identifierSnapshotTableDiffs). (a) A display tree
// stored in a window whose compared set holds text_trees is that table's diff alone, and no snapshot
// holds a partition's rows under the partition's name. (b) A write into a partition of a
// partitioned table outside the compared set, through its root or into the partition itself, fails
// naming the root, and meaning_vectors, partitioned by project, is fingerprinted under its root's
// name alone. (c) An ordinary table named like a partition and not attached is a table of its own:
// its creation and a write into it fail naming it, though text_trees is compared. (d) A partition
// created, attached again with another bound, detached, attached again and dropped in a window
// fails naming the partition and its bound, though its root is compared.
func TestIdentifierTableGuardNamesAPartitionedTableByItsRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersion
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
		t.Fatalf("make the display tree partition of version %d: %v", version, err)
	}
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the guard's database: %v", err)
	}
	t.Cleanup(pool.Close)
	leaf := fmt.Sprintf("text_trees_v%d", version)
	tree := func(table string, sum int) string {
		return fmt.Sprintf(`INSERT INTO %s (sum, mode, version, tree) VALUES ('\x%04x', 0, %d, '\x00')`, table, sum, version)
	}
	window := func(t *testing.T, compared []string, writes ...string) (identifierEffectSnapshot, identifierEffectSnapshot) {
		t.Helper()
		before, err := captureEffectTables(ctx, pool, compared, nil)
		if err != nil {
			t.Fatalf("before snapshot: %v", err)
		}
		for _, write := range writes {
			if _, err := pool.Exec(ctx, write); err != nil {
				t.Fatalf("%s: %v", write, err)
			}
		}
		after, err := captureEffectTables(ctx, pool, compared, nil)
		if err != nil {
			t.Fatalf("after snapshot: %v", err)
		}
		for _, snap := range []identifierEffectSnapshot{before, after} {
			for _, name := range slices.Concat(slices.Collect(maps.Keys(snap.Unlisted)), slices.Collect(maps.Keys(snap.Rows))) {
				if _, partition := snap.PartitionBounds[name]; partition {
					t.Errorf("the snapshot holds the rows of partition %s under the partition's name", name)
				}
			}
		}
		return before, after
	}
	trees := []string{"text_trees"}

	t.Run("a-display-tree-stored-where-text-trees-is-compared-is-its-diff-alone", func(t *testing.T) {
		before, after := window(t, trees, tree("text_trees", 1))
		if got, want := after.PartitionBounds[leaf], (identifierPartitionSchema{Root: "text_trees", Bound: fmt.Sprintf("FOR VALUES FROM (%d) TO (%d)", version, version+1)}); got != want {
			t.Fatalf("the catalog holds %s as %+v, want %+v", leaf, got, want)
		}
		if guard := identifierTableGuard(before, after); len(guard) != 0 {
			t.Fatalf("a display tree stored where text_trees is compared must leave the guard silent: %v", guard)
		}
		diffs := identifierSnapshotTableDiffs(before, after, nil)
		if len(diffs) == 0 || slices.ContainsFunc(diffs, func(diff string) bool { return !strings.HasPrefix(diff, "table text_trees ") }) {
			t.Fatalf("the diff must name text_trees and no other table: %v", diffs)
		}
		if before.Counts["text_trees"]+1 != after.Counts["text_trees"] {
			t.Fatalf("text_trees must read the stored tree under its own name: %d rows before, %d after", before.Counts["text_trees"], after.Counts["text_trees"])
		}
	})

	t.Run("a-write-into-a-partition-outside-the-compared-set-fails-naming-its-root", func(t *testing.T) {
		for _, write := range []string{tree("text_trees", 2), tree(leaf, 3)} {
			before, after := window(t, nil, write)
			guard := identifierTableGuard(before, after)
			rows := before.Unlisted["text_trees"].Rows
			want := fmt.Sprintf("table text_trees outside the compared set changed: a row of a table outside the case's compared set was inserted, updated or deleted between its two snapshots (rows before=%d after=%d)", rows, rows+1)
			if !slices.Equal(guard, []string{want}) {
				t.Errorf("%s: the guard found %q, want only %q", write, guard, want)
			}
		}
		before, _ := window(t, nil)
		_, root := before.Unlisted["meaning_vectors"]
		_, partition := before.Unlisted["meaning_vectors_default"]
		if !root || partition {
			t.Errorf("meaning_vectors must be fingerprinted under its own name alone: root %t, meaning_vectors_default %t", root, partition)
		}
	})

	t.Run("an-ordinary-table-named-like-a-partition-is-a-table-of-its-own", func(t *testing.T) {
		const plain = "text_trees_v99"
		before, after := window(t, trees, `CREATE TABLE `+plain+` (LIKE text_trees INCLUDING ALL)`)
		created := "table " + plain + " outside the compared set changed: a table outside the case's compared set was created between its two snapshots (rows before=absent after=0)"
		if guard := identifierTableGuard(before, after); !slices.Equal(guard, []string{created}) {
			t.Fatalf("the guard found %q, want only %q", guard, created)
		}
		before, after = window(t, trees, fmt.Sprintf(`INSERT INTO %s (sum, mode, version, tree) VALUES ('\x0004', 0, 99, '\x00')`, plain))
		written := "table " + plain + " outside the compared set changed: a row of a table outside the case's compared set was inserted, updated or deleted between its two snapshots (rows before=0 after=1)"
		if diffs := identifierSnapshotTableDiffs(before, after, nil); !slices.Equal(diffs, []string{written}) {
			t.Fatalf("a row of %s must be named by that table and never read as text_trees': %q", plain, diffs)
		}
	})

	t.Run("a-partition-changed-in-the-window-fails-naming-it-and-its-bound", func(t *testing.T) {
		const part = "text_trees_v90"
		of := func(to int) string { return fmt.Sprintf("of text_trees FOR VALUES FROM (90) TO (%d)", to) }
		table := func(detail, rows string) string {
			return "table " + part + " outside the compared set changed: a table outside the case's compared set was " + detail + " between its two snapshots (" + rows + ")"
		}
		for _, step := range []struct {
			name   string
			writes []string
			want   []string
		}{
			{"created", []string{`CREATE TABLE ` + part + ` PARTITION OF text_trees FOR VALUES FROM (90) TO (91)`},
				[]string{"partition " + part + ": a partition was created or attached between its two snapshots, " + of(91)}},
			{"attached-again-with-another-bound", []string{`ALTER TABLE text_trees DETACH PARTITION ` + part, `ALTER TABLE text_trees ATTACH PARTITION ` + part + ` FOR VALUES FROM (90) TO (92)`},
				[]string{"partition " + part + ": a partition moved between its two snapshots, " + of(91) + " before and " + of(92) + " after"}},
			{"detached", []string{`ALTER TABLE text_trees DETACH PARTITION ` + part},
				[]string{table("created", "rows before=absent after=0"), "partition " + part + ": a partition was detached or dropped between its two snapshots, " + of(92)}},
			{"attached-again", []string{`ALTER TABLE text_trees ATTACH PARTITION ` + part + ` FOR VALUES FROM (90) TO (92)`},
				[]string{table("dropped", "rows before=0 after=absent"), "partition " + part + ": a partition was created or attached between its two snapshots, " + of(92)}},
			{"dropped", []string{`DROP TABLE ` + part},
				[]string{"partition " + part + ": a partition was detached or dropped between its two snapshots, " + of(92)}},
		} {
			before, after := window(t, trees, step.writes...)
			if guard := identifierTableGuard(before, after); !slices.Equal(guard, step.want) {
				t.Errorf("a partition %s in the window: the guard found %q, want %q", step.name, guard, step.want)
			}
		}
	})
}

// TestIdentifierProjectWindowAdmitsOnlyItsOwnPartition holds the table guard's one exception to its
// rule that a partition created in a window fails the case (identifierProjectWindowPartition,
// through identifierUnlistedTableChanges): a window that created project NEWP may create NEWP's
// attached partition of meaning_vectors and nothing else, and the guard stays silent, as it does
// where the loop has not yet attached it. Another key's partition, a second new table beside NEWP's
// partition, a partition of a project that stood before the window, an unattached table of the
// partition's name, a window that created two projects, and a database with no meaning_vectors, as
// W's, each fail naming every table and partition the window created.
func TestIdentifierProjectWindowAdmitsOnlyItsOwnPartition(t *testing.T) {
	t.Parallel()
	const own, second = "meaning_vectors_p_newp", "meaning_vectors_p_twop"
	stood := map[string]identifierProjectPartition{"OLDP": {Table: "meaning_vectors_p_oldp", Attached: true}}
	with := func(more map[string]identifierProjectPartition) map[string]identifierProjectPartition {
		out := maps.Clone(stood)
		maps.Copy(out, more)
		return out
	}
	attached := map[string]identifierProjectPartition{"NEWP": {Table: own, Attached: true}}
	detached := map[string]identifierProjectPartition{"NEWP": {Table: own}}
	of := func(key string) identifierPartitionSchema {
		return identifierPartitionSchema{Root: "meaning_vectors", Bound: "FOR VALUES IN ('" + key + "')"}
	}
	type made struct{ tables, partitions []string }
	// A database with no meaning_vectors, as W's, has no partition at all: partitions nil.
	snapshot := func(partitions map[string]identifierProjectPartition, created made) identifierEffectSnapshot {
		snap := identifierEffectSnapshot{Tables: map[string]string{"projects": ""}, Unlisted: map[string]identifierTableFingerprint{},
			PartitionBounds: map[string]identifierPartitionSchema{}, Partitions: partitions}
		if partitions != nil {
			snap.Unlisted["meaning_vectors"] = identifierTableFingerprint{}
			snap.PartitionBounds["meaning_vectors_default"] = identifierPartitionSchema{Root: "meaning_vectors", Bound: "DEFAULT"}
			snap.PartitionBounds["meaning_vectors_p_oldp"] = of("OLDP")
		}
		for _, table := range created.tables {
			snap.Unlisted[table] = identifierTableFingerprint{}
		}
		for _, partition := range created.partitions {
			snap.PartitionBounds[partition] = of(strings.ToUpper(strings.TrimPrefix(partition, "meaning_vectors_p_")))
		}
		return snap
	}
	for _, c := range []struct {
		name          string
		before, after identifierEffectSnapshot
		reported      []string
	}{
		{"the-window's-own-project's-partition-passes", snapshot(stood, made{}), snapshot(with(attached), made{partitions: []string{own}}), nil},
		{"the-window's-project-still-without-its-partition-passes", snapshot(stood, made{}), snapshot(with(detached), made{}), nil},
		{"another-key's-partition-fails", snapshot(stood, made{}), snapshot(with(attached), made{partitions: []string{"meaning_vectors_p_other"}}), []string{"meaning_vectors_p_other"}},
		{"a-second-new-table-fails-with-the-partition", snapshot(stood, made{}), snapshot(with(attached), made{tables: []string{"guard_created"}, partitions: []string{own}}), []string{"guard_created", own}},
		{"a-partition-of-a-project-that-stood-before-the-window-fails", snapshot(with(detached), made{}), snapshot(with(attached), made{partitions: []string{own}}), []string{own}},
		{"an-unattached-table-of-the-partition's-name-fails", snapshot(stood, made{}), snapshot(with(detached), made{tables: []string{own}}), []string{own}},
		{"a-window-that-created-two-projects-fails-each-partition", snapshot(stood, made{}),
			snapshot(with(map[string]identifierProjectPartition{"NEWP": attached["NEWP"], "TWOP": {Table: second, Attached: true}}), made{partitions: []string{own, second}}), []string{own, second}},
		{"a-database-with-no-meaning-vectors-fails-the-table", snapshot(nil, made{}), snapshot(nil, made{tables: []string{own}}), []string{own}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var reported []string
			for _, change := range identifierUnlistedTableChanges(c.before, c.after) {
				createdTable := change.Partition == nil && change.Before == nil && change.After != nil
				createdPartition := change.Partition != nil && change.Partition.Before == nil && change.Partition.After != nil
				if !createdTable && !createdPartition {
					t.Errorf("want only tables and partitions created in the window, got %s", change.message())
				}
				reported = append(reported, change.Table)
			}
			if !slices.Equal(reported, c.reported) {
				t.Errorf("the guard reported %q, want %q", reported, c.reported)
			}
		})
	}
}

// TestIdentifierPartitionSettleNamesEachProjectWithoutItsPartition holds the settle's predicate
// (identifierPartitionsMissing): a database whose every project has its partition attached lacks
// none, and so does one with no project or with no meaning_vectors, as W's; each project whose
// partition the catalog does not hold attached is named, in key order.
func TestIdentifierPartitionSettleNamesEachProjectWithoutItsPartition(t *testing.T) {
	t.Parallel()
	attached := func(table string) identifierProjectPartition {
		return identifierProjectPartition{Table: table, Attached: true}
	}
	for _, partitions := range []map[string]identifierProjectPartition{
		nil,
		{},
		{"AAA": attached("meaning_vectors_p_aaa"), "BBB": attached("meaning_vectors_p_bbb")},
	} {
		if missing := identifierPartitionsMissing(partitions); len(missing) != 0 {
			t.Errorf("%v: lacks %q, want none", partitions, missing)
		}
	}
	missing := identifierPartitionsMissing(map[string]identifierProjectPartition{
		"CCC": {Table: "meaning_vectors_p_ccc"},
		"AAA": attached("meaning_vectors_p_aaa"),
		"BBB": {Table: "meaning_vectors_p_bbb"},
	})
	if !slices.Equal(missing, []string{"BBB", "CCC"}) {
		t.Errorf("two projects without their partition: got %q, want BBB, CCC", missing)
	}
}

// TestIdentifierPartitionSettleRunsTheProductsStepOnce holds the settle's partition step
// (identifierAwaitPartitions) to its order. Where every project has its partition, or the database
// has no meaning_vectors, it runs no step. Where one lacks it, it runs the product's step once and
// passes once a read finds the partition attached, whether that step or the loop's next pass
// attached it. It fails naming the project where the partition stays unattached past the bound,
// having run the step once and not at each read, where the step fails, and, before running the
// step, where meaning_vectors_default holds the project's rows.
func TestIdentifierPartitionSettleRunsTheProductsStepOnce(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	stood := identifierProjectPartition{Table: "meaning_vectors_p_oldp", Attached: true}
	newp := identifierProjectPartition{Table: "meaning_vectors_p_newp"}
	type fake struct {
		partitions     map[string]identifierProjectPartition
		ensureAttaches bool
		loopAttachesAt int
		ensureErr      error
		reads, ensures int
	}
	attach := func(f *fake) {
		p := f.partitions["NEWP"]
		p.Attached = true
		f.partitions["NEWP"] = p
	}
	run := func(f *fake) (identifierPartitionSettle, error) {
		return identifierAwaitPartitions(context.Background(),
			func(context.Context) (map[string]identifierProjectPartition, error) {
				f.reads++
				if f.loopAttachesAt > 0 && f.reads >= f.loopAttachesAt {
					attach(f)
				}
				return maps.Clone(f.partitions), nil
			},
			func(context.Context) error {
				f.ensures++
				if f.ensureAttaches {
					attach(f)
				}
				return f.ensureErr
			}, bound)
	}
	lacking := func(p identifierProjectPartition) map[string]identifierProjectPartition {
		return map[string]identifierProjectPartition{"OLDP": stood, "NEWP": p}
	}
	for _, c := range []struct {
		name    string
		fake    *fake
		missing int
		ensures int
		fails   string
	}{
		{"every-project-has-its-partition", &fake{partitions: map[string]identifierProjectPartition{"OLDP": stood}}, 0, 0, ""},
		{"a-database-with-no-meaning-vectors", &fake{}, 0, 0, ""},
		{"the-step-attaches-the-missing-partition", &fake{partitions: lacking(newp), ensureAttaches: true}, 1, 1, ""},
		{"the-loop's-next-pass-attaches-it", &fake{partitions: lacking(newp), loopAttachesAt: 4}, 1, 1, ""},
		{"a-partition-still-unattached-fails-naming-its-project", &fake{partitions: lacking(newp)}, 1, 1, "still unattached"},
		{"a-step-that-fails-names-the-project", &fake{partitions: lacking(newp), ensureErr: errors.New("lock timeout")}, 1, 1, "lock timeout"},
		{"rows-the-step-would-move-are-refused-before-it-runs", &fake{partitions: lacking(identifierProjectPartition{Table: newp.Table, DefaultRows: 2})}, 1, 0, "NEWP (2 rows)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			settle, err := run(c.fake)
			if settle.Missing != c.missing || settle.Ensured != (c.ensures > 0) || c.fake.ensures != c.ensures {
				t.Errorf("settle %+v ran the step %d times, want %d missing and %d runs", settle, c.fake.ensures, c.missing, c.ensures)
			}
			switch {
			case c.fails == "" && err != nil:
				t.Errorf("want the settle to pass: %v", err)
			case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails) || !strings.Contains(err.Error(), "NEWP")):
				t.Errorf("want the settle to fail naming NEWP and %q: %v", c.fails, err)
			}
			if c.fails == "still unattached" && c.fake.reads < 3 {
				t.Errorf("read the catalog %d times in %s, want the wait to read it again after the step", c.fake.reads, bound)
			}
		})
	}
}

// TestIdentifierSnapshotWitnessesEachVersionsRenderStamp holds the snapshot's render stamp witness
// to a real database (captureEffectTables): an artifact_versions row is witnessed by the xmin of
// the doc_updates row standing at its head_version, which its doc_update_row holds where the
// version was written beside that row; a version whose head row does not stand has no witness; a
// head row written again, as a compaction rewrites it, is witnessed anew, apart from the version's
// doc_update_row; and a database whose versions hold no render stamp reads none.
func TestIdentifierSnapshotWitnessesEachVersionsRenderStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the snapshot's database: %v", err)
	}
	t.Cleanup(pool.Close)
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		artifact = "0195d1a0-0000-7000-8000-0000000000a1"
		stamped  = "0195d1a0-0000-7000-8000-0000000000f1"
		headless = "0195d1a0-0000-7000-8000-0000000000f2"
	)
	exec(t, `create table doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`)
	exec(t, `create table artifact_versions (id uuid primary key, artifact_id uuid not null, head_version bigint, doc_update_row text)`)
	exec(t, `insert into doc_updates values ($1, 1, '\x00'), ($1, 2, '\x01')`, artifact)
	exec(t, `insert into artifact_versions values
		($1, $2, 2, (select u.xmin::text from doc_updates u where u.artifact_id = $2 and u.version = 2)),
		($3, $2, 3, null)`, stamped, artifact, headless)

	key := func(t *testing.T, id string) string {
		t.Helper()
		raw, err := json.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		k, err := identifierSnapshotRowKey([]string{"id"}, map[string]json.RawMessage{"id": raw})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	snapshot := func(t *testing.T) identifierEffectSnapshot {
		t.Helper()
		snap, err := captureEffectTables(ctx, pool, []string{"artifact_versions"}, nil)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return snap
	}
	headRow := func(t *testing.T) string {
		t.Helper()
		var xmin string
		if err := pool.QueryRow(ctx, `select xmin::text from doc_updates where artifact_id = $1 and version = 2`, artifact).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	stored := func(t *testing.T, snap identifierEffectSnapshot) string {
		t.Helper()
		var row string
		if err := json.Unmarshal(snap.Rows["artifact_versions"].Rows[key(t, stamped)]["doc_update_row"], &row); err != nil {
			t.Fatal(err)
		}
		return row
	}

	snap := snapshot(t)
	if got := snap.RenderStamps[key(t, stamped)]; got == "" || got != headRow(t) || got != stored(t, snap) {
		t.Fatalf("witness %q, want the head row's xmin %q, which the version's doc_update_row %q holds", got, headRow(t), stored(t, snap))
	}
	if got, has := snap.RenderStamps[key(t, headless)]; has {
		t.Fatalf("a version whose head row does not stand is witnessed %q, want none", got)
	}
	exec(t, `update doc_updates set update = update where artifact_id = $1 and version = 2`, artifact)
	rewritten := snapshot(t)
	if got := rewritten.RenderStamps[key(t, stamped)]; got != headRow(t) || got == stored(t, rewritten) {
		t.Fatalf("witness %q of a head row written again, want its new xmin %q, apart from doc_update_row %q", got, headRow(t), stored(t, rewritten))
	}
	exec(t, `alter table artifact_versions drop column head_version`)
	if unstamped := snapshot(t); unstamped.RenderStamps != nil {
		t.Fatalf("versions with no render stamp are witnessed %v, want none", unstamped.RenderStamps)
	}
}

// TestIdentifierSnapshotKeysLegionReadsByTheirColumns holds a snapshot to key each legion_reads row
// by its columns, as a table with no primary key (identifierKeylessComparedTables), while another
// table keyed by the same kind of serial id keeps its key.
func TestIdentifierSnapshotKeysLegionReadsByTheirColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the snapshot's database: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, table := range []string{"legion_reads", "post_body_history"} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`create table %s (id bigserial primary key, project text not null, reason text not null)`, table)); err != nil {
			t.Fatalf("create %s: %v", table, err)
		}
		if _, err := pool.Exec(ctx, fmt.Sprintf(`insert into %s (project, reason) values ('P1', 'retry'), ('P2', 'start')`, table)); err != nil {
			t.Fatalf("fill %s: %v", table, err)
		}
	}
	snap, err := captureEffectTables(ctx, pool, []string{"legion_reads", "post_body_history"}, nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	for table, pk := range map[string][]string{"legion_reads": nil, "post_body_history": {"id"}} {
		rows := snap.Rows[table]
		if !slices.Equal(rows.PrimaryKey, pk) || len(rows.Rows) != 2 {
			t.Fatalf("%s: snapshot keyed by %v with %d rows, want %v and 2 rows", table, rows.PrimaryKey, len(rows.Rows), pk)
		}
		for key, row := range rows.Rows {
			want, err := identifierSnapshotRowKey(pk, row)
			if err != nil {
				t.Fatal(err)
			}
			if key != want {
				t.Errorf("%s: row keyed %q, want %q", table, key, want)
			}
		}
	}
}

// The compaction schedule of Dispatch's documents, by which a settle reads when a document falls
// due a compaction: compactMinRows (internal/dispatch/docs/compaction_queue.go:15),
// compactMaxTailAge (:17) and compactTail (compaction.go:15). compaction.go, compaction_queue.go and
// compaction_sweep.go hold the same code at W 6cece6d2, B d00d0711 and H.
const (
	identifierCompactMinRows    = 16
	identifierCompactMaxTailAge = 15 * time.Minute
	identifierCompactTail       = 2 * time.Minute
	// identifierCompactionGrace is how long past its due moment a document's compaction may still
	// wait on the compaction queue's worker, which retries a compaction that did not finish at a
	// backoff growing to a minute (docs' defaultCompactionTiming, compaction_queue.go:25); a settle
	// fails one still owed past it (identifierCompactionWait).
	identifierCompactionGrace = time.Minute
	// identifierCompactionSlack is how far apart two reads may put one compaction's due moment: each
	// adds the database's offset to the harness's clock at its own read, so the two differ by the
	// read's latency. A due moment later than the one first read by more than this is a later
	// compaction: the first has folded the rows it was due for.
	identifierCompactionSlack = time.Second
)

// The eviction of a document's room, which compacts it (identifierNextCompaction): ygo's idle
// sweeper evicts a room idle for identifierRoomIdleTimeout (docs' roomIdleTimeout, service.go:55,
// set as Server.RoomIdleTimeout at :679-682 at B d00d0711 and H, :1259-1262 at W 6cece6d2), and
// sweeps every half of it, at most identifierRoomIdleSweep (idleSweepIntervalDur and
// defaultIdleSweepCap, provider/websocket/idle_sweep.go:9-11 and :36-48 of cybermonklabs/ygo
// v1.55.1-legion.17, which W builds, and of v1.55.1-legion.26, which B and H build), so a room goes
// between the two after it turned idle (sweepIdleRooms, idle_sweep.go:140). A room turns idle when
// an Apply on it returns with no peer in it (service.go:1246-1251 at W; ygo's markIdleIfEmpty, provider/websocket/server.go:972-985 of legion.26), as
// each server-side write does.
const (
	identifierRoomIdleTimeout = time.Minute
	identifierRoomIdleSweep   = 30 * time.Second
)

// identifierRoomEvictionSlack is how long past the latest moment of a room's eviction its
// compaction may still land: one sweep evicts the idle rooms it finds one after another, each once
// its persistence worker has exited (evictIdleRoom waits for persistDone, idle_sweep.go:243-245),
// and that exit compacts the room (maybeCompact, persistence.go:694-704), so a room's fold waits on
// the folds of the rooms the same sweep evicted before it, each a fold of a few rows.
const identifierRoomEvictionSlack = 5 * time.Second

// identifierCompactionDueIn is how long until Dispatch's compaction queue is due to compact a
// document, read from the ages of its rows after its first, oldest first, of which it needs the
// identifierCompactMinRows oldest: due once the oldest has stood identifierCompactMaxTailAge, or
// the identifierCompactMinRows-th oldest identifierCompactTail (docs' checkCompaction). A document
// with no row after its first has nothing to fold, and ok is false.
func identifierCompactionDueIn(ages []time.Duration) (dueIn time.Duration, ok bool) {
	if len(ages) == 0 {
		return 0, false
	}
	dueIn = identifierCompactMaxTailAge - ages[0]
	if len(ages) >= identifierCompactMinRows {
		dueIn = min(dueIn, identifierCompactTail-ages[identifierCompactMinRows-1])
	}
	return dueIn, true
}

// identifierCompactionDoc is what a settle reads of one document with rows after its first, at or
// below its head, on the database's clock (compactionsDue): how long until docs' due rule makes it
// due (identifierCompactionDueIn); whether the stack's serving Dispatch process wrote one of those
// rows since it registered, how long ago it wrote the oldest of them, and when and how long ago it
// wrote its newest row of the document; whether two of the document's rows were created a tail
// before that newest write plus identifierRoomIdleTimeout, so the eviction of its room folds them
// whenever it comes (EvictionFolds), or a tail before that write plus identifierRoomIdleTimeout and
// identifierRoomIdleSweep, so it folds them if it comes late enough (EvictionMayFold); whether
// that process has logged since its newest write that a compaction found the rows do not fold
// (identifierUnfoldableRooms); and whether a settle noted the document's room on that process's
// compaction queue itself, and how long ago (identifierCompactionNotes).
type identifierCompactionDoc struct {
	DueIn           time.Duration
	Written         bool
	FirstWritten    time.Duration
	LastWritten     time.Time
	LastWrittenAgo  time.Duration
	EvictionFolds   bool
	EvictionMayFold bool
	Unfoldable      bool
	Noted           bool
	NotedAgo        time.Duration
}

// identifierNextCompaction is the next compaction the serving process makes of doc, by docs' rules
// at W 6cece6d2, B d00d0711 and H: how long until it lands at the latest (in), how much sooner it
// may land (early), and ok false where that process makes none, which leaves it to the hourly sweep
// (compaction_sweep.go:15-25).
//
// Its compaction queue holds only a room its own process noted: each append it commits whose head
// is past 1 notes the room (noteStoredUpdates, compaction_queue.go:31-36; room_appends.go:104 at B
// and H, :166 at W; ledger.go:1053 and :1058 at B and H, :1282 and :1287 at W; service.go:1456 at B
// and H, :2300 at W), and so does each load of more than one row (docs/persistence.go:145 at B
// and H, :197 at W), which no table records. A restart or a Shutdown drops every room
// (compaction_queue.go:348-354), so a row an earlier process wrote, before the serving one
// registered, notes nothing for it. A Quiesce drops them too (:365-385), but only the test hook
// artifacts.quiesce calls it (api/test_hooks_fanout.go:386-387 at B and H, :488-489 at W), which no
// case calls. The queue checks a noted room first identifierCompactTail after the note (firstCheck,
// compaction_queue.go:25 and :220), a later note bringing that check forward and never back (:226),
// and again as it comes due (:327), so it compacts the room once both have passed. The
// first check is the earlier of the one after that process's first write of the rows and the one
// after the settle's own note of the room (identifierCompactionToNote), the only notes the harness
// sees. A load no settle made may have noted the room sooner, so the compaction may land as soon as
// it is due (early).
//
// The eviction of the room its last write left resident compacts it too: the room's persistence
// worker exits (evictIdleRoom closes persistStop, idle_sweep.go:183-255; the strict path's exit,
// provider/websocket/persistence.go:694-704, Dispatch disabling coalescing at service.go:669 at B
// and H, :1219 at W) and calls the adapter's Compact (maybeCompact, persistence.go:545-558;
// servicePersistenceAdapter.Compact, websocket.go:372-378 at B and H, :448-456 at W), which folds
// under the tail rule every row older than identifierCompactTail then (compactRoom with tailRule,
// compaction.go:15 and :23-35) without waiting for the room's lock. Server.CompactEvery
// (service.go:672 at B and H, :1230 at W) compacts only on ygo's coalescing path, which Dispatch
// disables. That compaction lands identifierRoomIdleTimeout to that plus identifierRoomIdleSweep
// after the last write, and writes where two rows are a tail old at the moment the sweep evicts the
// room; it is the next one where it may come before the queue's. Where two are a tail old by the
// earliest of those moments it writes whenever it comes (EvictionFolds), and past its latest moment
// plus identifierCompactionGrace the room has gone, and only the queue is left. Where two are a tail
// old only by the latest moment it writes only if the sweep comes late enough (EvictionMayFold), and
// a room the sweep evicted sooner folded nothing and leaves no trace, so that compaction is owed
// until identifierRoomEvictionSlack past the latest moment, by which the sweep has evicted the room.
//
// A room whose rows do not fold is compacted by neither (compactUnfoldable, compaction.go:94; the
// queue's step ends at compaction_queue.go:141-142 and :153-154, and settle drops the room at :311)
// until a later append notes it again.
func identifierNextCompaction(doc identifierCompactionDoc) (in, early time.Duration, ok bool) {
	if doc.Unfoldable || (!doc.Written && !doc.Noted) {
		return 0, 0, false
	}
	in = max(doc.DueIn, identifierCompactTail-max(doc.FirstWritten, doc.NotedAgo))
	if doc.Written {
		evicted := identifierRoomIdleTimeout + identifierRoomIdleSweep - doc.LastWrittenAgo
		if evicted-identifierRoomIdleSweep < in {
			switch {
			case doc.EvictionFolds && evicted+identifierCompactionGrace+identifierCompactionSlack >= 0:
				return evicted, identifierRoomIdleSweep, true
			case doc.EvictionMayFold && evicted+identifierRoomEvictionSlack >= 0:
				return evicted, identifierRoomIdleSweep, true
			}
		}
	}
	return in, max(in-max(doc.DueIn, 0), 0), true
}

// identifierCompactionToNote reports whether a settle with lead notes doc's room on the serving
// process's compaction queue itself (identifierCompactionNotes) before it judges what doc owes: a
// document whose rows that process did not write, which no queue of it may hold, once it comes due
// within the lead plus identifierCompactTail, so that a note then has the queue's first check come
// by its due moment; and any overdue document, which a queue that held its room would have
// compacted. A document the settle has noted, or whose rows that process found do not fold, is not
// noted.
func identifierCompactionToNote(doc identifierCompactionDoc, lead time.Duration) bool {
	if doc.Noted || doc.Unfoldable {
		return false
	}
	return doc.DueIn <= 0 || (!doc.Written && doc.DueIn <= lead+identifierCompactTail)
}

// identifierCompactionCompactsIn is how long until the serving process's next compaction of doc
// lands at the latest (identifierNextCompaction), or ok false where that process makes none.
func identifierCompactionCompactsIn(doc identifierCompactionDoc) (in time.Duration, ok bool) {
	in, _, ok = identifierNextCompaction(doc)
	return in, ok
}

// identifierCompactionOwed reports whether a settle with lead starts waiting for doc's compaction:
// one the serving process makes that may land within the lead (identifierNextCompaction). A
// compaction rewrites the document's doc_updates rows, so one inside a window fails its case
// (identifierCompactionLandings). One due within the lead is owed however late its queue's first
// check is, since a load may have queued an earlier one. One overdue by more than
// identifierCompactionGrace past its latest landing when the settle first reads it is owed too, and
// fails the settle at once by its own bound (identifierCompactionWait).
func identifierCompactionOwed(doc identifierCompactionDoc, lead time.Duration) bool {
	in, early, ok := identifierNextCompaction(doc)
	return ok && in-early <= lead
}

// TestIdentifierCompactionSettleWaitsOutADueCompaction holds the settle's compaction decision to
// docs' due rule and its queue's, with a 20s lead. Of documents the serving process wrote, one whose
// oldest row after its first reaches the tail age, or whose identifierCompactMinRows-th oldest
// leaves the tail, within the lead is owed, and so is one overdue by any amount; one due later and
// one with no row after its first are not. One whose rows an earlier process wrote is owed by no
// queue of the serving process until the settle notes it: then one due within the lead is owed, due
// 30s ago or in 10s, whether noted now, its latest landing the queue's first check 2m on, or 3m ago,
// its landing its due moment; one due in 1m is not owed yet. One the serving process found does not
// fold is not owed, noted or not. Where the serving process wrote its first row after older ones,
// the queue's first check, the tail after that write, is when it compacts at the latest, and the
// document is owed once its older row comes due within the lead, since a load before that write may
// have queued an earlier check. A document it wrote again 50s ago, whose room's eviction folds two
// rows, is owed, since that eviction may come 10s from now, and so is one written again 100s ago,
// its eviction held to the grace; written again 20s ago, or with nothing for the eviction to fold,
// or 3m ago, its room gone, it is not. One whose eviction folds two rows only if the sweep comes
// late is owed alike written again 50s ago, and 93s ago, its latest moment 3s past and inside
// identifierRoomEvictionSlack, but not 100s ago, by when the sweep has evicted the room.
func TestIdentifierCompactionSettleWaitsOutADueCompaction(t *testing.T) {
	t.Parallel()
	const lead = 20 * time.Second
	rows := func(n int, age time.Duration) []time.Duration { return slices.Repeat([]time.Duration{age}, n) }
	written := func(ages []time.Duration, first time.Duration) identifierCompactionDoc {
		dueIn, _ := identifierCompactionDueIn(ages)
		return identifierCompactionDoc{DueIn: dueIn, Written: true, FirstWritten: first}
	}
	byEarlier := func(ages []time.Duration) identifierCompactionDoc {
		dueIn, _ := identifierCompactionDueIn(ages)
		return identifierCompactionDoc{DueIn: dueIn}
	}
	noted := func(doc identifierCompactionDoc, ago time.Duration) identifierCompactionDoc {
		doc.Noted, doc.NotedAgo = true, ago
		return doc
	}
	writtenAgain := func(ago time.Duration, folds bool) identifierCompactionDoc {
		doc := written([]time.Duration{10 * time.Minute, ago}, 10*time.Minute)
		doc.LastWrittenAgo, doc.EvictionFolds = ago, folds
		return doc
	}
	writtenLate := func(ago time.Duration) identifierCompactionDoc {
		doc := written([]time.Duration{10 * time.Minute, ago}, 10*time.Minute)
		doc.LastWrittenAgo, doc.EvictionMayFold = ago, true
		return doc
	}
	unfoldable := written(rows(1, 20*time.Minute), 20*time.Minute)
	unfoldable.Unfoldable = true
	for _, c := range []struct {
		name string
		doc  identifierCompactionDoc
		owed bool
	}{
		{"a row 14m50s old", written(rows(1, 14*time.Minute+50*time.Second), 14*time.Minute+50*time.Second), true},
		{"a row 10m old", written(rows(1, 10*time.Minute), 10*time.Minute), false},
		{"16 rows 1m50s old", written(rows(16, time.Minute+50*time.Second), time.Minute+50*time.Second), true},
		{"15 rows 1m50s old", written(rows(15, time.Minute+50*time.Second), time.Minute+50*time.Second), false},
		{"a row due 30s ago", written(rows(1, 15*time.Minute+30*time.Second), 15*time.Minute+30*time.Second), true},
		{"a row due 5m ago", written(rows(1, 20*time.Minute), 20*time.Minute), true},
		{"an earlier process's row due 30s ago", byEarlier(rows(1, 15*time.Minute+30*time.Second)), false},
		{"an earlier process's row due 5m ago", byEarlier(rows(1, 20*time.Minute)), false},
		{"an earlier process's row due 30s ago, noted now", noted(byEarlier(rows(1, 15*time.Minute+30*time.Second)), 0), true},
		{"an earlier process's row due in 10s, noted now", noted(byEarlier(rows(1, 14*time.Minute+50*time.Second)), 0), true},
		{"an earlier process's row due in 10s, noted 3m ago", noted(byEarlier(rows(1, 14*time.Minute+50*time.Second)), 3*time.Minute), true},
		{"an earlier process's row due in 1m, noted now", noted(byEarlier(rows(1, 14*time.Minute)), 0), false},
		{"rows that do not fold, due 5m ago", unfoldable, false},
		{"rows that do not fold, due 5m ago, noted now", noted(unfoldable, 0), false},
		{"an earlier process's row due 5m ago and a row written 1m50s ago", written([]time.Duration{20 * time.Minute, time.Minute + 50*time.Second}, time.Minute+50*time.Second), true},
		{"an earlier process's row due 5m ago and a row written 30s ago", written([]time.Duration{20 * time.Minute, 30 * time.Second}, 30*time.Second), true},
		{"an earlier process's row due in 10s and a row written 30s ago", written([]time.Duration{14*time.Minute + 50*time.Second, 30 * time.Second}, 30*time.Second), true},
		{"an earlier process's row due in 1m and a row written 30s ago", written([]time.Duration{14 * time.Minute, 30 * time.Second}, 30*time.Second), false},
		{"written again 50s ago, its room's eviction folding two rows", writtenAgain(50*time.Second, true), true},
		{"written again 20s ago, its room's eviction folding two rows", writtenAgain(20*time.Second, true), false},
		{"written again 100s ago, its room's eviction folding two rows", writtenAgain(100*time.Second, true), true},
		{"written again 50s ago, its room's eviction folding nothing", writtenAgain(50*time.Second, false), false},
		{"written again 3m ago, its room gone", writtenAgain(3*time.Minute, true), false},
		{"written again 50s ago, its room's eviction folding two rows only if it comes late", writtenLate(50 * time.Second), true},
		{"written again 93s ago, its room's eviction folding two rows only if it comes late", writtenLate(93 * time.Second), true},
		{"written again 100s ago, its room's eviction folding two rows only if it came late", writtenLate(100 * time.Second), false},
		{"no row after the first", identifierCompactionDoc{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if owed := identifierCompactionOwed(c.doc, lead); owed != c.owed {
				in, ok := identifierCompactionCompactsIn(c.doc)
				t.Errorf("owed=%v (compacts in %s, compacted by the serving process %v), want %v", owed, in, ok, c.owed)
			}
		})
	}
}

// TestIdentifierCompactionSettleNotesWhatNoQueueMayHold holds which documents a settle with a 30s
// lead notes on the serving process's compaction queue itself: one whose rows an earlier process
// wrote, overdue or due within the lead plus identifierCompactTail, 2m20s on, but not 2m40s on; one
// the serving process wrote only once it is overdue, not due in 10s; and none it has noted already
// or found does not fold.
func TestIdentifierCompactionSettleNotesWhatNoQueueMayHold(t *testing.T) {
	t.Parallel()
	const lead = 30 * time.Second
	earlier := func(dueIn time.Duration) identifierCompactionDoc { return identifierCompactionDoc{DueIn: dueIn} }
	written := func(dueIn time.Duration) identifierCompactionDoc {
		return identifierCompactionDoc{DueIn: dueIn, Written: true, FirstWritten: identifierCompactMaxTailAge - dueIn}
	}
	noted, unfoldable := earlier(-5*time.Minute), earlier(-5*time.Minute)
	noted.Noted, unfoldable.Unfoldable = true, true
	for _, c := range []struct {
		name  string
		doc   identifierCompactionDoc
		notes bool
	}{
		{"an earlier process's row due 5m ago", earlier(-5 * time.Minute), true},
		{"an earlier process's row due in 2m20s", earlier(2*time.Minute + 20*time.Second), true},
		{"an earlier process's row due in 2m40s", earlier(2*time.Minute + 40*time.Second), false},
		{"a row the serving process wrote, due 30s ago", written(-30 * time.Second), true},
		{"a row the serving process wrote, due in 10s", written(10 * time.Second), false},
		{"an earlier process's row due 5m ago, noted already", noted, false},
		{"an earlier process's row due 5m ago that does not fold", unfoldable, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if notes := identifierCompactionToNote(c.doc, lead); notes != c.notes {
				t.Errorf("notes=%v, want %v", notes, c.notes)
			}
		})
	}
}

// identifierFixtureTokenRow is one row of a fixture token's name on one side: the table that keeps
// it, agent_tokens or for a read-only token agent_read_tokens, and its id.
type identifierFixtureTokenRow struct{ Table, ID string }

// identifierBindFixtureTokens binds the id of each fixture token on the left to its counterpart on
// the right (bindFixtureTokenRows): each side's rows map a token name to the rows of that name the
// fixture person holds there. Each stack's fixtures mint each name once, so a name binds only where
// each side holds exactly one row of it, in one table: one owner's token of one name, the identity
// identifierBindActTokenIDs binds a token id an answer carries by. A name either side holds twice,
// holds in another table or does not hold binds nothing, and so does a pair the binder refuses, one
// of whose ids it holds with another.
func identifierBindFixtureTokens(lRows, rRows map[string][]identifierFixtureTokenRow, binder *identifierIDBinder) {
	for _, name := range slices.Sorted(maps.Keys(lRows)) {
		l, r := lRows[name], rRows[name]
		if len(l) != 1 || len(r) != 1 || l[0].Table != r[0].Table {
			continue
		}
		_ = binder.BindPair(l[0].ID, r[0].ID, l[0].Table+".id")
	}
}

// TestIdentifierFixtureTokensBindToEachSidesOwnRow holds the fixture tokens' binding to each
// side's own minting row, through the W-to-B comparison of a message each side's request stored:
// the id of the token each side sent with, under the actor's act.token_id and as a bare token_id,
// binds, while the right side's other fixture token, two right rows of the name, the right row
// under another name and the right row in another table each leave it unbound.
func TestIdentifierFixtureTokensBindToEachSidesOwnRow(t *testing.T) {
	t.Parallel()
	const (
		lPerson  = "0195d1a0-0000-7000-8000-00000000a001"
		lApprove = "0195d1a0-0000-7000-8000-00000000a002"
		rPerson  = "0195d1a0-0000-7000-8000-00000000b001"
		rApprove = "0195d1a0-0000-7000-8000-00000000b002"
		rOther   = "0195d1a0-0000-7000-8000-00000000b003"
	)
	tokens := func(table string, ids ...string) []identifierFixtureTokenRow {
		out := make([]identifierFixtureTokenRow, 0, len(ids))
		for _, id := range ids {
			out = append(out, identifierFixtureTokenRow{Table: table, ID: id})
		}
		return out
	}
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	answer := func(win identifierTimeWindow, head int64, token string) identifierObservedAnswer {
		data := fmt.Sprintf(`{"actor":{"act":{"token_id":%q}},"event_id":"dispatch-1","token_id":%q}`, token, token)
		return identifierObservedAnswer{
			Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win,
			RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Window: win, StreamHead: head,
				Calls: map[string][]map[string]any{"nats": {{
					"stream": "S", "sequence": json.Number(fmt.Sprint(head + 1)), "subject": "notifications.dispatch.issue.K-1.comment.created",
					"headers": map[string]any{}, "data": identifierEffectPayload([]byte(data)),
				}}},
			},
		}
	}
	lRows := map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", lPerson), "actrow-approve": tokens("agent_tokens", lApprove)}
	bound := func(rRows map[string][]identifierFixtureTokenRow, rToken string) bool {
		binder := newIdentifierIDBinder()
		identifierBindFixtureTokens(lRows, rRows, binder)
		return compareIdentifierAnswersUnrecorded(answer(lWin, 10, lPerson), answer(rWin, 40, rToken), identifierComparisonConfig{Mode: compareWToB, IDBinder: binder}).Equal
	}
	own := map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", rPerson), "actrow-approve": tokens("agent_tokens", rApprove)}
	if !bound(own, rPerson) {
		t.Fatal("the token each side's request was sent with must bind to its own side's row")
	}
	for _, c := range []struct {
		name   string
		rRows  map[string][]identifierFixtureTokenRow
		rToken string
	}{
		{"the right side's other fixture token", own, rApprove},
		{"two right rows of the name", map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", rPerson, rOther)}, rPerson},
		{"the right row under another name", map[string][]identifierFixtureTokenRow{"idref-read": tokens("agent_tokens", rPerson)}, rPerson},
		{"the right row in another table", map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_read_tokens", rPerson)}, rPerson},
	} {
		t.Run(c.name, func(t *testing.T) {
			if bound(c.rRows, c.rToken) {
				t.Errorf("the right side's %s bound to the left's %s", c.rToken, lPerson)
			}
		})
	}
}

// identifierRuleRows is a table's rows by key for the rule controls below, each row a copy.
func identifierRuleRows(rows map[string]map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(rows))
	for key, row := range rows {
		out[key] = maps.Clone(row)
	}
	return out
}

// TestIdentifierOwnRowRuleRejectsOtherWrites holds identifierOwnRowChanges to the stack's own
// renewals and to the first pass of a timer on its list (identifierTimerFirstPass): the own hold's
// expires_at, the CI record watch's of B and H among them, the own timer's boundary and the own
// process's heartbeat moving forward into the window pass, and a timer's first pass inserting
// exactly its pair of rows, its boundary as early as two periods before the window, passes, as
// does the CI record watch's renewal under the holder its row held live at the window's start. A
// hold renewal stamped 27 ms before the window and after the before image's stamp passes, and so
// does a hold whose expires_at did not change. Another holder's row moving, the CI record watch's
// included, a renewal of a hold no build takes, a renewal going backwards, a renewal stamped after
// the window's end, an expires_at written again at the same instant in another fraction width, an
// insert, a delete, a non-renewal column, an unlisted timer, a second insert of one timer, a third
// inserted row, one row of the pair alone, a first pass of an unlisted timer, a boundary one period
// earlier than the bound allows and a pass time after the window fail.
func TestIdentifierOwnRowRuleRejectsOtherWrites(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	own := identifierOwnRows{Instances: map[string]bool{"inst-own": true}, Holders: map[string]bool{"holder-own": true}}
	holds := map[string]map[string]any{
		"dispatch-outbox": {"name": "dispatch-outbox", "holder": "holder-own", "token": "", "expires_at": at(time.Second)},
	}
	renewedHolds := identifierRuleRows(holds)
	renewedHolds["dispatch-outbox"]["expires_at"] = at(time.Second + 6*time.Second)
	watch := map[string]map[string]any{
		"dispatch-ci-record-watch": {"name": "dispatch-ci-record-watch", "holder": "holder-own", "token": "", "expires_at": at(time.Second)},
	}
	renewedWatch := identifierRuleRows(watch)
	renewedWatch["dispatch-ci-record-watch"]["expires_at"] = at(time.Second + 15*time.Second)
	fillHold := map[string]map[string]any{
		"search-text-versions-fill": {"name": "search-text-versions-fill", "holder": "holder-own", "token": "", "expires_at": at(15*time.Second - 5*time.Second - 27*time.Millisecond)},
	}
	fillRenewedEarly := identifierRuleRows(fillHold)
	fillRenewedEarly["search-text-versions-fill"]["expires_at"] = at(15*time.Second - 27*time.Millisecond)
	holdsAt := func(expires string) map[string]map[string]any {
		rows := identifierRuleRows(holds)
		rows["dispatch-outbox"]["expires_at"] = expires
		return rows
	}
	heldBy := func(rows map[string]map[string]any, holder string) map[string]map[string]any {
		out := identifierRuleRows(rows)
		for _, row := range out {
			row["holder"] = holder
		}
		return out
	}
	renamed := func(rows map[string]map[string]any, name string) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, row := range rows {
			out[name] = maps.Clone(row)
			out[name]["name"] = name
		}
		return out
	}
	const prunePeriod = "54000000000"
	passes := map[string]map[string]any{
		"server-processes/" + prunePeriod: {"lease": "server-processes/" + prunePeriod, "boundary": at(-time.Minute), "period_ns": json.Number(prunePeriod)},
		"server-processes":                {"lease": "server-processes", "boundary": at(-time.Minute), "period_ns": json.Number(prunePeriod)},
	}
	renewedPasses := identifierRuleRows(passes)
	for _, key := range []string{"server-processes/" + prunePeriod, "server-processes"} {
		renewedPasses[key]["boundary"] = at(-5 * time.Second)
	}
	const fillPeriod = "3240000000000"
	firstPass := identifierRuleRows(passes)
	firstPass["text-tree-fill/"+fillPeriod] = map[string]any{"lease": "text-tree-fill/" + fillPeriod, "boundary": at(-10 * time.Minute), "period_ns": json.Number(fillPeriod)}
	firstPass["text-tree-fill"] = map[string]any{"lease": "text-tree-fill", "boundary": at(-10 * time.Minute), "period_ns": json.Number(fillPeriod)}
	firstPassAt := func(boundary string) map[string]map[string]any {
		rows := identifierRuleRows(firstPass)
		rows["text-tree-fill/"+fillPeriod]["boundary"] = boundary
		rows["text-tree-fill"]["boundary"] = boundary
		return rows
	}
	processes := map[string]map[string]any{
		"inst-own": {"instance": "inst-own", "commit": "c", "heartbeat_at": at(-5 * time.Minute)},
	}
	beatProcesses := identifierRuleRows(processes)
	beatProcesses["inst-own"]["heartbeat_at"] = at(time.Second)

	for _, c := range []struct {
		name          string
		table         string
		before, after map[string]map[string]any
		fails         bool
	}{
		{"own hold renewed", "duty_holds", holds, renewedHolds, false},
		{"own CI record watch hold renewed", "duty_holds", watch, renewedWatch, false},
		{"another process's CI record watch hold renewed", "duty_holds", heldBy(watch, "holder-other"), heldBy(renewedWatch, "holder-other"), true},
		{"a renewal of a hold no build takes", "duty_holds", renamed(watch, "made-up-hold"), renamed(renewedWatch, "made-up-hold"), true},
		{"own CI intake hold renewed", "duty_holds", renamed(watch, "delivery-intake-dispatch-ci"), renamed(renewedWatch, "delivery-intake-dispatch-ci"), false},
		{"another process's CI intake hold renewed", "duty_holds", heldBy(renamed(watch, "delivery-intake-dispatch-ci"), "holder-other"),
			heldBy(renamed(renewedWatch, "delivery-intake-dispatch-ci"), "holder-other"), true},
		{"own timer passed", "duty_passes", passes, renewedPasses, false},
		{"own process beat", "server_processes", processes, beatProcesses, false},
		{"a timer's first pass inserts its rows", "duty_passes", passes, firstPass, false},
		{"another holder's row moving", "duty_holds", func() map[string]map[string]any {
			rows := identifierRuleRows(holds)
			rows["dispatch-outbox"]["holder"] = "holder-other"
			return rows
		}(), func() map[string]map[string]any {
			rows := identifierRuleRows(renewedHolds)
			rows["dispatch-outbox"]["holder"] = "holder-other"
			return rows
		}(), true},
		{"a renewal going backwards", "duty_holds", holds, func() map[string]map[string]any {
			rows := identifierRuleRows(holds)
			rows["dispatch-outbox"]["expires_at"] = at(0)
			return rows
		}(), true},
		{"a hold renewal stamped 27 ms before the window, after the before image's stamp", "duty_holds", fillHold, fillRenewedEarly, false},
		{"a hold whose expires_at did not change", "duty_holds", holds, holdsAt(at(time.Second)), false},
		{"a hold renewal stamped after the window's end", "duty_holds", holds, holdsAt(at(3*time.Second + 6*time.Second)), true},
		{"an expires_at written again at the same instant in another fraction width", "duty_holds", holds, holdsAt(start.Add(time.Second).Format("2006-01-02T15:04:05.000000Z07:00")), true},
		{"an insert", "duty_holds", map[string]map[string]any{}, holds, true},
		{"a delete", "duty_holds", holds, map[string]map[string]any{}, true},
		{"a non-renewal column", "duty_holds", holds, func() map[string]map[string]any {
			rows := identifierRuleRows(renewedHolds)
			rows["dispatch-outbox"]["token"] = "taken-over"
			return rows
		}(), true},
		{"an unlisted timer's pass", "duty_passes", map[string]map[string]any{
			"made-up-timer": {"lease": "made-up-timer", "boundary": at(-time.Minute), "period_ns": json.Number(prunePeriod)},
		}, map[string]map[string]any{
			"made-up-timer": {"lease": "made-up-timer", "boundary": at(-5 * time.Second), "period_ns": json.Number(prunePeriod)},
		}, true},
		{"another process's beat", "server_processes", map[string]map[string]any{
			"inst-other": {"instance": "inst-other", "heartbeat_at": at(-5 * time.Minute)},
		}, map[string]map[string]any{
			"inst-other": {"instance": "inst-other", "heartbeat_at": at(time.Second)},
		}, true},
		{"a second insert of the same timer", "duty_passes", firstPass, func() map[string]map[string]any {
			rows := identifierRuleRows(firstPass)
			rows["text-tree-fill/1800000000000"] = map[string]any{"lease": "text-tree-fill/1800000000000", "boundary": at(-10 * time.Minute), "period_ns": json.Number("1800000000000")}
			return rows
		}(), true},
		{"a third inserted row of one timer", "duty_passes", passes, func() map[string]map[string]any {
			rows := identifierRuleRows(firstPass)
			rows["text-tree-fill/1800000000000"] = map[string]any{"lease": "text-tree-fill/1800000000000", "boundary": at(-10 * time.Minute), "period_ns": json.Number("1800000000000")}
			return rows
		}(), true},
		{"one row of the pair alone", "duty_passes", passes, func() map[string]map[string]any {
			rows := identifierRuleRows(firstPass)
			delete(rows, "text-tree-fill")
			return rows
		}(), true},
		{"an unlisted timer's first pass", "duty_passes", passes, func() map[string]map[string]any {
			rows := identifierRuleRows(passes)
			rows["made-up-timer"] = map[string]any{"lease": "made-up-timer", "boundary": at(-10 * time.Minute), "period_ns": json.Number(fillPeriod)}
			return rows
		}(), true},
		{"a boundary at the bound's earliest", "duty_passes", passes, firstPassAt(at(-2 * 3240 * time.Second)), false},
		{"a boundary one period earlier than the bound allows", "duty_passes", passes, firstPassAt(at(-3 * 3240 * time.Second)), true},
		{"a pass time after the window", "duty_passes", passes, firstPassAt(at(10 * time.Second)), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierOwnRowChanges(c.table, c.before, c.after, own, window)
			if c.fails != (len(got) > 0) {
				t.Errorf("violations=%q, want fails=%t", got, c.fails)
			}
		})
	}
	t.Run("the CI record watch's holder live at the window's start is the stack's own", func(t *testing.T) {
		learned := identifierOwnRowsOf(processes, processes, watch, start)
		if got := identifierOwnRowChanges("duty_holds", watch, renewedWatch, learned, window); len(got) > 0 {
			t.Errorf("the renewal of the CI record watch's live hold failed: %q", got)
		}
		if identifierOwnRowsOf(processes, processes, renamed(watch, "made-up-hold"), start).Holders["holder-own"] {
			t.Error("a hold no build takes gave its holder to the stack's own")
		}
	})
}

// TestIdentifierEventHorizonRuleHoldsEachSideToItsOwnLog holds identifierEventHorizonViolations and
// identifierEventHorizonRefusalViolations to each condition of its rule: an unmoved row, a persist
// in the window and no row before the database ever held it pass on each side alone, so a persist
// on one side only is no failure; a safe outside the side's own log, a safe_at of another event,
// another column's change, a second row, a row of id 2, a safe below an earlier snapshot's or above
// the side's largest event id, a refusal window whose safe passes the log before it, updated_at
// outside the window where the row changed or moving where it did not, and no row after a snapshot
// held it fail.
func TestIdentifierEventHorizonRuleHoldsEachSideToItsOwnLog(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	number := func(n int64) *json.Number {
		v := json.Number(strconv.FormatInt(n, 10))
		return &v
	}
	image := func(safe int64, safeAt, created, updated string, logMax, floor int64, held bool) *identifierTableImage {
		return &identifierTableImage{
			Rows:          map[string]map[string]any{"1": {"id": json.Number("1"), "safe": json.Number(strconv.FormatInt(safe, 10)), "safe_at": safeAt, "updated_at": updated}},
			LogMax:        number(logMax),
			SafeCreatedAt: map[string]any{"1": created},
			Floor:         floor,
			Held:          held,
		}
	}
	before := image(5, at(-time.Minute), at(-time.Minute), at(-50*time.Second), 5, 5, true)
	persisted := image(7, at(time.Second), at(time.Second), at(1500*time.Millisecond), 7, 5, true)
	empty := func(held bool) *identifierTableImage {
		return &identifierTableImage{Rows: map[string]map[string]any{}, LogMax: number(3), Held: held}
	}
	for _, c := range []struct {
		name          string
		before, after *identifierTableImage
		fails         bool
	}{
		{"an unmoved row", before, image(5, at(-time.Minute), at(-time.Minute), at(-50*time.Second), 6, 5, true), false},
		{"a persist in the window", before, persisted, false},
		{"no row before the database held one", empty(false), empty(false), false},
		{"a first persist in the window", empty(false), image(3, at(time.Second), at(time.Second), at(1500*time.Millisecond), 3, 0, false), false},
		{"a safe not in the side's own log", before, func() *identifierTableImage {
			after := image(7, at(time.Second), at(time.Second), at(1500*time.Millisecond), 7, 5, true)
			after.SafeCreatedAt = map[string]any{"1": nil}
			return after
		}(), true},
		{"a safe_at of another event", before, image(7, at(-time.Minute), at(time.Second), at(1500*time.Millisecond), 7, 5, true), true},
		{"another column's change", before, func() *identifierTableImage {
			after := image(5, at(-time.Minute), at(-time.Minute), at(-50*time.Second), 5, 5, true)
			after.Rows["1"]["id"] = json.Number("2")
			return after
		}(), true},
		{"a second row", before, func() *identifierTableImage {
			after := image(5, at(-time.Minute), at(-time.Minute), at(-50*time.Second), 5, 5, true)
			after.Rows["2"] = maps.Clone(after.Rows["1"])
			return after
		}(), true},
		{"a row whose id is not 1", empty(false), &identifierTableImage{Rows: map[string]map[string]any{"2": {"id": json.Number("2"), "safe": json.Number("3"), "safe_at": at(time.Second), "updated_at": at(time.Second)}}, LogMax: number(3)}, true},
		{"a safe below an earlier snapshot's", before, image(4, at(-2*time.Minute), at(-2*time.Minute), at(time.Second), 7, 5, true), true},
		{"a safe above the side's largest event id", before, image(7, at(time.Second), at(time.Second), at(1500*time.Millisecond), 6, 5, true), true},
		{"updated_at outside the window where the row changed", before, image(7, at(time.Second), at(time.Second), at(10*time.Second), 7, 5, true), true},
		{"updated_at moving where the row did not change", before, image(5, at(-time.Minute), at(-time.Minute), at(time.Second), 5, 5, true), true},
		{"no row after a snapshot held it", before, empty(true), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierEventHorizonViolations(c.before, c.after, window)
			if c.fails != (len(got) > 0) {
				t.Errorf("violations=%q, want fails=%t", got, c.fails)
			}
		})
	}
	t.Run("a refusal window", func(t *testing.T) {
		if got := identifierEventHorizonRefusalViolations(before, image(5, at(-time.Minute), at(-time.Minute), at(-50*time.Second), 5, 5, true)); len(got) > 0 {
			t.Errorf("a safe at the log's largest id before the refusal failed: %q", got)
		}
		if got := identifierEventHorizonRefusalViolations(before, persisted); len(got) == 0 {
			t.Error("a safe past the largest event id before the refusal passed")
		}
	})
}

// TestIdentifierSessionTieIsTheProvedSessionsOneRow holds identifierSessionTieChanges to the one
// row a presented broker token's verification owes: a token naming a person ties its proved session
// to that person's canonical login, so that one row added where none stood passes, through the
// own-request rule as the guard calls it. A second row of that pair, a row of another pair, the row
// of a token that names no person, a row of a pair a row before the window already held, a row no
// presented token owes, a changed row and a deleted row each fail, named by the row's key alone.
func TestIdentifierSessionTieIsTheProvedSessionsOneRow(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	const person, service = "tie-control-person-token", "tie-control-service-token"
	identifierBrokerSays(broker, person, ciphertoken.Introspection{Active: true, Session: "tie-control-session", Person: "Tie.Person@Example.com"})
	identifierBrokerSays(broker, service, ciphertoken.Introspection{Active: true, Session: "tie-control-service-session", Service: "tie-control-service"})
	presented := func(tokens ...string) identifierAccessSpan {
		var span identifierAccessSpan
		for _, token := range tokens {
			span.Window = append(span.Window, identifierPresentation{TokenSHA256: sha256HexString(token)})
		}
		return span
	}
	tie := func(session, login string) map[string]any {
		return map[string]any{"session_id": session, "login": login, "first_at": "2026-12-23T03:00:00Z"}
	}
	owed := tie("tie-control-session", "tie.person@example.com")
	other := map[string]any{"session_id": "other-session", "login": "someone@example.com", "first_at": "2026-12-22T03:00:00Z"}
	for _, c := range []struct {
		name          string
		before, after map[string]map[string]any
		span          identifierAccessSpan
		want          string
	}{
		{"the owed tie", map[string]map[string]any{"a": other}, map[string]map[string]any{"a": other, "b": owed}, presented(person), ""},
		{"a second row of the owed pair", nil, map[string]map[string]any{"b": owed, "c": tie("tie-control-session", "tie.person@example.com")}, presented(person), "inserted a second tie"},
		{"a row of another pair", nil, map[string]map[string]any{"b": tie("tie-control-session", "else@example.com")}, presented(person), "no broker token"},
		{"a personless token's row", nil, map[string]map[string]any{"b": tie("tie-control-service-session", "tie-control-service")}, presented(service), "no broker token"},
		{"a pair a row already held", map[string]map[string]any{"a": owed}, map[string]map[string]any{"a": owed, "b": tie("tie-control-session", "tie.person@example.com")}, presented(person), "already tied"},
		{"a tie no request presented a token for", nil, map[string]map[string]any{"b": owed}, presented(), "no broker token"},
		{"a changed row", map[string]map[string]any{"a": other}, map[string]map[string]any{"a": tie("other-session", "someone@example.com")}, presented(person), "changed"},
		{"a deleted row", map[string]map[string]any{"a": other}, nil, presented(person), "deleted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierOwnRequestRowChanges("session_owners", c.before, c.after, c.span, identifierTimeWindow{}, true)
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("the owed tie must pass: %q", got)
				}
				return
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], "session_owners row ") || !strings.Contains(got[0], c.want) {
				t.Fatalf("want one violation naming the row and %q, got %q", c.want, got)
			}
			for _, value := range []string{"tie-control-session", "tie.person@example.com", "else@example.com"} {
				if strings.Contains(got[0], value) {
					t.Errorf("the violation names a session or a login: %q", got[0])
				}
			}
		})
	}
}

// TestIdentifierOwnRequestRuleBindsEachWriteToItsPresentation holds identifierOwnRequestRowChanges
// to what the window's requests presented: the proof they sent stored with its own jti and htu,
// and a presented token's last use moving as its own earlier value decides
// (identifierTokenUseOwed) where the request's own access line names the token's owner, as the
// token's caller or as the credential a named session kept, pass; so does a token that stayed
// where the request's line is anonymous, a route the build does not mount, and one whose last use
// lies less than the gap and the identity cache's time before the window, which a kept token
// serves unstamped (identifierIdentityCacheTTL). A jti from another request, a proof's expires_at
// outside its bounds, a last use outside the window, a move the earlier value owed that is missing,
// past that band too, a move it forbade, another token's row moving, a token that
// moved under an anonymous line or one naming another caller, and a request tied to no access line
// or to two fail. Requests that share one User-Agent tie as a group, one line since the window
// opened for each of its requests in the window, after it up to the reading, and still in flight
// when it opened (identifierAccessCountOf): two requests of one token with a line each, a token's
// request beside one that carried no credential, a request in flight at the opening and one after
// the window, each with its line, pass; two requests with one line, a request after the window
// whose line is missing, two tokens under one User-Agent, in the window or after it, a line
// written before the opening that no recorded request explains, and a counted request with no
// recorded time fail. The lines are split where the window opened (identifierAccessLinesAround):
// a line written before the window, or still being written as it opened, is before it. An access
// line that reaches the log within the bound is waited for and passes, also one of a request after
// the window, and the rule reads the requests of the reading that settled them; one that never
// does fails by the request's User-Agent, and a line no recorded request explains ends the wait
// (identifierAwaitAccessSpan). A cookie request's sign-in refresh of its own
// person's row inside the window passes; another person's row, a column the refresh does not
// write, a confirmed_at outside the window, an ended membership and a line that names no user
// fail, and a people table that did not change owes no access line. The rows whose change holds a
// passing refresh (identifierSignInRefreshesOf) are the caller's refreshed row, with or without a
// column the refresh does not write beside it, and no other. In a
// case whose compared set holds agent_tokens, a revoke beside the presented token's owed use and a
// row the case's request added pass; the same revoke whose owed use is missing, and a use of a token
// no request presented, fail, and so does the same revoke in a case whose set has no agent_tokens.
// A request's cookie is recorded as presented, a request that carried no credential by its
// User-Agent alone, and one that carried neither not at all, each with the time it was recorded.
func TestIdentifierOwnRequestRuleBindsEachWriteToItsPresentation(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	const owner = "ada@example.com"
	presented := []identifierPresentation{
		{JTI: "jti-own", HTU: "https://dispatch.example/api/v1/issues?q=1", IAT: start.Unix(), At: start.Add(time.Second)},
		{TokenSHA256: "aa", UserAgent: "idref-case", At: start.Add(time.Second)},
	}
	span := func(requests []identifierPresentation, lines []identifierAccessLine) identifierAccessSpan {
		return identifierAccessSpan{Window: requests, Lines: lines}
	}
	authenticated := []identifierAccessLine{{UserAgent: "idref-case", CallerKind: "token", Caller: owner}}
	anonymous := []identifierAccessLine{{UserAgent: "idref-case", CallerKind: "anonymous"}}
	proof := func(jti string, expires time.Duration) map[string]map[string]any {
		return map[string]map[string]any{"k": {"jti": jti, "htu": "https://dispatch.example/api/v1/issues", "expires_at": at(expires)}}
	}
	token := func(hash string, lastUsed any) map[string]map[string]any {
		return map[string]map[string]any{"t": {"id": "t", "owner": owner, "name": "n", "token_hash": `\x` + hash, "last_used_at": lastUsed}}
	}
	for _, c := range []struct {
		name          string
		table         string
		before, after map[string]map[string]any
		lines         []identifierAccessLine
		fails         bool
	}{
		{"the window's own proof", "dpop_proofs", map[string]map[string]any{}, proof("jti-own", 2*time.Minute), authenticated, false},
		{"a jti from another request", "dpop_proofs", map[string]map[string]any{}, proof("jti-other", 2*time.Minute), authenticated, true},
		{"a proof's expires_at outside its bounds", "dpop_proofs", map[string]map[string]any{}, proof("jti-own", 10*time.Minute), authenticated, true},
		{"an owed move of a stale last use", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(time.Second)), authenticated, false},
		{"an owed move of a null last use", "agent_tokens", token("aa", nil), token("aa", at(time.Second)), authenticated, false},
		{"an owed move under a session that kept the token as its credential", "agent_read_tokens", token("aa", nil), token("aa", at(time.Second)),
			[]identifierAccessLine{{UserAgent: "idref-case", CallerKind: "session", Caller: "ses-1", Credential: "token:" + owner}}, false},
		{"a move between the bounds", "agent_tokens", token("aa", at(-59*time.Second)), token("aa", at(time.Second)), authenticated, false},
		{"no move between the bounds", "agent_tokens", token("aa", at(-59*time.Second)), token("aa", at(-59*time.Second)), authenticated, false},
		{"no move of a fresh last use", "agent_tokens", token("aa", at(-10*time.Second)), token("aa", at(-10*time.Second)), authenticated, false},
		{"no move of a last use 64 s old, which the identity cache may still serve", "agent_tokens", token("aa", at(-64*time.Second)),
			token("aa", at(-64*time.Second)), authenticated, false},
		{"no move of a last use 66 s old, past the gap and the identity cache's 5 s", "agent_tokens", token("aa", at(-66*time.Second)),
			token("aa", at(-66*time.Second)), authenticated, true},
		{"an unauthenticated 404 whose presented token stayed", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(-5*time.Minute)), anonymous, false},
		{"a last use outside the window", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(10*time.Second)), authenticated, true},
		{"an authenticated request whose stale presented token did not move", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(-5*time.Minute)), authenticated, true},
		{"an owed move of a null last use that is missing", "agent_read_tokens", token("aa", nil), token("aa", nil), authenticated, true},
		{"a move the fresh last use forbids", "agent_tokens", token("aa", at(-10*time.Second)), token("aa", at(time.Second)), authenticated, true},
		{"another token's row moving", "agent_tokens", token("bb", at(-5*time.Minute)), token("bb", at(time.Second)), authenticated, true},
		{"an unauthenticated 404 whose presented token moved", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(time.Second)), anonymous, true},
		{"a line that names another caller while the presented token moved", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(time.Second)),
			[]identifierAccessLine{{UserAgent: "idref-case", CallerKind: "user", Caller: "grace@example.com"}}, true},
		{"no access line tied to the request", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(-5*time.Minute)),
			[]identifierAccessLine{{UserAgent: "idref-other-case", CallerKind: "token", Caller: owner}}, true},
		{"two lines tied to the request", "agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(time.Second)), append(slices.Clone(authenticated), authenticated...), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierOwnRequestRowChanges(c.table, c.before, c.after, span(presented, c.lines), window, false)
			if c.fails != (len(got) > 0) {
				t.Errorf("violations=%q, want fails=%t", got, c.fails)
			}
		})
	}
	t.Run("requests that share a User-Agent", func(t *testing.T) {
		before, after := token("aa", at(-5*time.Minute)), token("aa", at(time.Second))
		earlier := identifierPresentation{TokenSHA256: "aa", UserAgent: "idref-case", At: start.Add(-time.Minute)}
		later := identifierPresentation{TokenSHA256: "aa", UserAgent: "idref-case", At: start.Add(3 * time.Second)}
		twice := append(slices.Clone(authenticated), authenticated...)
		for _, c := range []struct {
			name  string
			span  identifierAccessSpan
			fails bool
		}{
			{"two requests of one token with a line each", span(append(slices.Clone(presented), presented[1]), twice), false},
			{"a token's request beside one that carried no credential, a line each",
				span(append(slices.Clone(presented), identifierPresentation{UserAgent: "idref-case", At: start.Add(time.Second)}), append(slices.Clone(authenticated), anonymous...)), false},
			{"a request in flight when the window opened, with its line since",
				identifierAccessSpan{Before: []identifierPresentation{earlier, earlier}, LinesBefore: authenticated, Window: presented, Lines: twice}, false},
			{"a request after the window, with its line", identifierAccessSpan{Window: presented, After: []identifierPresentation{later}, Lines: twice}, false},
			{"two requests of one token with one line", span(append(slices.Clone(presented), presented[1]), authenticated), true},
			{"a request after the window whose line is missing", identifierAccessSpan{Window: presented, After: []identifierPresentation{later}, Lines: authenticated}, true},
			{"two tokens under one User-Agent",
				span(append(slices.Clone(presented), identifierPresentation{TokenSHA256: "bb", UserAgent: "idref-case", At: start.Add(time.Second)}), twice), true},
			{"a request after the window that presented another token",
				identifierAccessSpan{Window: presented, After: []identifierPresentation{{TokenSHA256: "bb", UserAgent: "idref-case", At: start.Add(3 * time.Second)}}, Lines: twice}, true},
			{"a line written before the window that no recorded request explains", identifierAccessSpan{LinesBefore: authenticated, Window: presented, Lines: authenticated}, true},
			{"a counted request with no recorded time", span([]identifierPresentation{{TokenSHA256: "aa", UserAgent: "idref-case"}}, authenticated), true},
		} {
			t.Run(c.name, func(t *testing.T) {
				got := identifierOwnRequestRowChanges("agent_tokens", before, after, c.span, window, false)
				if c.fails != (len(got) > 0) {
					t.Errorf("violations=%q, want fails=%t", got, c.fails)
				}
			})
		}
	})
	t.Run("the lines are split where the window opened", func(t *testing.T) {
		const line = `time=2026-12-15T01:00:00.500Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues path=/api/v1/issues caller_kind=token caller=` + owner + ` user_agent=idref-case status=200` + "\n"
		database := "postgres://lines-since/" + url.PathEscape(t.Name())
		var output strings.Builder
		output.WriteString(line)
		output.WriteString(line[:40])
		identifierRecordLaunch(database, &output)
		_, opened := identifierAccessMarkOf(database)
		output.WriteString(line[40:])
		output.WriteString(line)
		linesBefore, lines := identifierAccessLinesAround(identifierDatabaseKey(database), opened)
		if want := append(slices.Clone(authenticated), authenticated...); !slices.Equal(linesBefore, want) || !slices.Equal(lines, authenticated) {
			t.Fatalf("before=%+v since=%+v, want the line written and the one being written before the window opened, and only the one after it since", linesBefore, lines)
		}
		before, after := token("aa", at(-5*time.Minute)), token("aa", at(time.Second))
		earlier := identifierPresentation{TokenSHA256: "aa", UserAgent: "idref-case", At: start.Add(-time.Minute)}
		read := identifierAccessSpan{Before: []identifierPresentation{earlier, earlier}, LinesBefore: linesBefore, Window: presented, Lines: lines}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, after, read, window, false); len(got) > 0 {
			t.Errorf("the window's one request with its one line: violations=%q, want none", got)
		}
	})
	t.Run("a late access line is waited for up to the bound", func(t *testing.T) {
		before, after := token("aa", at(-5*time.Minute)), token("aa", at(time.Second))
		owed := func(window []identifierPresentation) []string {
			return identifierAccessLinesOwed("agent_tokens", window, before, after)
		}
		reads := 0
		late := func() identifierAccessSpan {
			reads++
			if reads < 3 {
				return span(presented, nil)
			}
			return span(presented, authenticated)
		}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, after, identifierAwaitAccessSpan(late, owed, 2*time.Second), window, false); len(got) > 0 || reads != 3 {
			t.Errorf("a line arriving on the third reading: violations=%q reads=%d, want none after 3 readings", got, reads)
		}
		reads = 0
		later := identifierPresentation{TokenSHA256: "aa", UserAgent: "idref-case", At: start.Add(3 * time.Second)}
		lateAfter := func() identifierAccessSpan {
			reads++
			lines := authenticated
			if reads >= 3 {
				lines = append(slices.Clone(authenticated), authenticated...)
			}
			return identifierAccessSpan{Window: presented, After: []identifierPresentation{later}, Lines: lines}
		}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, after, identifierAwaitAccessSpan(lateAfter, owed, 2*time.Second), window, false); len(got) > 0 || reads != 3 {
			t.Errorf("the line of a request after the window arriving on the third reading: violations=%q reads=%d, want none after 3 readings", got, reads)
		}
		never := func() identifierAccessSpan { return span(presented, nil) }
		if got := identifierOwnRequestRowChanges("agent_tokens", before, after, identifierAwaitAccessSpan(never, owed, 100*time.Millisecond), window, false); len(got) != 1 || !strings.Contains(got[0], `"idref-case"`) {
			t.Errorf("a line that never arrives: violations=%q, want one naming the request's User-Agent", got)
		}
		reads = 0
		unexplained := func() identifierAccessSpan {
			reads++
			return identifierAccessSpan{LinesBefore: authenticated, Window: presented}
		}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, after, identifierAwaitAccessSpan(unexplained, owed, 2*time.Second), window, false); len(got) != 1 || !strings.Contains(got[0], "no recorded presentation explains") || reads != 1 {
			t.Errorf("a line no recorded request explains: violations=%q reads=%d, want one naming it after 1 reading", got, reads)
		}
		reads = 0
		unowed := func(window []identifierPresentation) []string {
			return identifierAccessLinesOwed("agent_tokens", window, token("bb", nil), token("bb", nil))
		}
		if read := identifierAwaitAccessSpan(late, unowed, 2*time.Second); read.Lines != nil || reads != 1 {
			t.Errorf("a request that presented no row's token was waited for: %d readings, want the first alone", reads)
		}
	})
	t.Run("the failure of an untied request names it", func(t *testing.T) {
		got := identifierOwnRequestRowChanges("agent_tokens", token("aa", at(-5*time.Minute)), token("aa", at(-5*time.Minute)), span(presented, nil), window, false)
		if len(got) != 1 || !strings.Contains(got[0], `"idref-case"`) {
			t.Errorf("violations=%q, want one naming the request's User-Agent", got)
		}
	})
	t.Run("access lines are read from the process's own log", func(t *testing.T) {
		output := `time=2026-12-15T01:00:00.500Z level=INFO msg="dispatch: request" method=HEAD route=unmatched path=/api/v2/me/asks/waiting-count caller_kind=anonymous caller="" user_agent=idref-case status=404` + "\n" +
			`time=2026-12-15T01:00:00.600Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=ses-1 user_agent=idref-next status=200 credential=token:` + owner + "\n" +
			`time=2026-12-15T01:00:00.700Z level=INFO msg="dispatch: listening" addr=127.0.0.1:1` + "\n"
		lines := identifierAccessLinesOf(output)
		want := []identifierAccessLine{{UserAgent: "idref-case", CallerKind: "anonymous"}, {UserAgent: "idref-next", CallerKind: "session", Caller: "ses-1", Credential: "token:" + owner}}
		if !slices.Equal(lines, want) {
			t.Errorf("lines=%+v, want %+v", lines, want)
		}
	})
	t.Run("a cookie request's sign-in refresh", func(t *testing.T) {
		cookie := []identifierPresentation{{Cookie: true, UserAgent: "idref-cookie", At: start.Add(time.Second)}}
		signedIn := []identifierAccessLine{{UserAgent: "idref-cookie", CallerKind: "user", Caller: owner}}
		person := func(email string, sealed, confirmed, name any) map[string]map[string]any {
			return map[string]map[string]any{email: {"email": email, "signed_in_at": at(-48 * time.Hour), "refresh_token": sealed, "confirmed_at": confirmed, "sub": "sub-1", "name": name}}
		}
		lapsed := person(owner, "sealed-1", at(-2*time.Hour), nil)
		for _, c := range []struct {
			name          string
			before, after map[string]map[string]any
			lines         []identifierAccessLine
			fails         bool
			refreshes     []string
		}{
			{"the caller's row refreshed inside the window", lapsed, person(owner, "sealed-2", at(time.Second), nil), signedIn, false, []string{owner}},
			{"another person's row refreshed", person("grace@example.com", "sealed-1", at(-2*time.Hour), nil), person("grace@example.com", "sealed-2", at(time.Second), nil), signedIn, true, nil},
			{"a column the refresh does not write", lapsed, person(owner, "sealed-2", at(time.Second), "Ada"), signedIn, true, []string{owner}},
			{"a column the refresh does not write, with no refresh", lapsed, person(owner, "sealed-1", at(-2*time.Hour), "Ada"), signedIn, true, nil},
			{"a refresh stamped outside the window", lapsed, person(owner, "sealed-2", at(10*time.Second), nil), signedIn, true, nil},
			{"a membership ended rather than refreshed", lapsed, person(owner, nil, nil, nil), signedIn, true, nil},
			{"a refresh whose request's line names no user", lapsed, person(owner, "sealed-2", at(time.Second), nil),
				[]identifierAccessLine{{UserAgent: "idref-cookie", CallerKind: "anonymous"}}, true, nil},
		} {
			t.Run(c.name, func(t *testing.T) {
				owed := func(window []identifierPresentation) []string {
					return identifierAccessLinesOwed("people", window, c.before, c.after)
				}
				read := identifierAwaitAccessSpan(func() identifierAccessSpan { return span(cookie, c.lines) }, owed, time.Second)
				got := identifierOwnRequestRowChanges("people", c.before, c.after, read, window, false)
				if c.fails != (len(got) > 0) {
					t.Errorf("violations=%q, want fails=%t", got, c.fails)
				}
				if refreshes := identifierSignInRefreshesOf(c.before, c.after, read, window); !slices.Equal(refreshes, c.refreshes) {
					t.Errorf("refreshes=%q, want %q", refreshes, c.refreshes)
				}
				for _, violation := range got {
					if strings.Contains(violation, "sealed-") {
						t.Errorf("a violation names the sealed refresh token: %q", violation)
					}
				}
			})
		}
		if owed := identifierAccessLinesOwed("people", cookie, lapsed, person(owner, "sealed-1", at(-2*time.Hour), nil)); owed != nil {
			t.Errorf("an unchanged people table owed access lines %q, want none", owed)
		}
	})
	t.Run("a case whose compared set holds the token table", func(t *testing.T) {
		tokens := func(used, revoked any) map[string]map[string]any {
			return map[string]map[string]any{
				"t": {"id": "t", "owner": owner, "name": "n", "token_hash": `\xaa`, "last_used_at": used, "revoked_at": nil},
				"r": {"id": "r", "owner": owner, "name": "m", "token_hash": `\xcc`, "last_used_at": nil, "revoked_at": revoked},
			}
		}
		before := tokens(at(-5*time.Minute), nil)
		revoked := tokens(at(time.Second), at(time.Second))
		read := span(presented, authenticated)
		if got := identifierOwnRequestRowChanges("agent_tokens", before, revoked, read, window, true); len(got) > 0 {
			t.Errorf("a revoke beside the presented token's owed use: violations=%q, want none", got)
		}
		added := tokens(at(time.Second), nil)
		added["n"] = map[string]any{"id": "n", "owner": owner, "name": "new", "token_hash": `\xdd`, "last_used_at": nil, "revoked_at": nil}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, added, read, window, true); len(got) > 0 {
			t.Errorf("a row the case's request added: violations=%q, want none", got)
		}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, tokens(at(-5*time.Minute), at(time.Second)), read, window, true); len(got) != 1 || !strings.Contains(got[0], "did not move") {
			t.Errorf("the same revoke whose owed use is missing: violations=%q, want one naming the use", got)
		}
		unpresented := tokens(at(time.Second), at(time.Second))
		unpresented["r"]["last_used_at"] = at(time.Second)
		if got := identifierOwnRequestRowChanges("agent_tokens", before, unpresented, read, window, true); len(got) != 1 || !strings.Contains(got[0], "no token a request in the window presented") {
			t.Errorf("a use of a token no request presented: violations=%q, want one naming the row", got)
		}
		if got := identifierOwnRequestRowChanges("agent_tokens", before, revoked, read, window, false); len(got) != 1 || !strings.Contains(got[0], "changed revoked_at") {
			t.Errorf("the same revoke in a case whose set has no agent_tokens: violations=%q, want one naming revoked_at", got)
		}
	})
	t.Run("a request's cookie is recorded as presented, and a bare request by its User-Agent", func(t *testing.T) {
		const origin = "https://cookie-presentation.example"
		database := "postgres://control/cookie-presentation"
		identifierServesDatabase(origin, database)
		from := identifierPresentedCount(database)
		sent := time.Now()
		identifierRecordPresentation(origin+"/api/v1/issues", http.Header{"Cookie": {"dsession=v"}, "User-Agent": {"idref-cookie"}})
		identifierRecordPresentation(origin+"/api/v1/issues", http.Header{"User-Agent": {"idref-bare"}})
		identifierRecordPresentation(origin+"/api/v1/issues", http.Header{})
		got := identifierPresentedSince(database, from)
		for i := range got {
			if got[i].At.Before(sent) {
				t.Errorf("presentation %d was recorded at %s, before it was sent at %s", i, got[i].At, sent)
			}
			got[i].At = time.Time{}
		}
		if want := []identifierPresentation{{Cookie: true, UserAgent: "idref-cookie"}, {UserAgent: "idref-bare"}}; !slices.Equal(got, want) {
			t.Errorf("presented=%+v, want %+v", got, want)
		}
	})
}

// TestIdentifierOnePassWindowCountsTheProcessesPasses holds r4OnePassIn to the lines duty.Exclusive
// writes: one pass, ran or cut short, passes amid skipped ticks and another lease's passes, and none
// or two fail.
func TestIdentifierOnePassWindowCountsTheProcessesPasses(t *testing.T) {
	t.Parallel()
	const (
		lease   = "delivery-reconcile"
		ran     = `time=2026-12-15T10:00:01.000Z level=INFO msg="dispatch duty: leased pass ran" lease=delivery-reconcile due=2026-12-15T10:00:00.9Z period=2026-12-15T10:00:00.9Z`
		cut     = `time=2026-12-15T10:00:01.000Z level=INFO msg="dispatch duty: leased pass cut short by shutdown; its period is left unserved" lease=delivery-reconcile`
		skipped = `time=2026-12-15T10:00:02.000Z level=INFO msg="dispatch duty: leased pass skipped" lease=delivery-reconcile`
		other   = `time=2026-12-15T10:00:03.000Z level=INFO msg="dispatch duty: leased pass ran" lease=ci-reconcile due=2026-12-15T10:00:03Z period=2026-12-15T10:00:03Z`
		warn    = `time=2026-12-15T10:00:00.950Z level=WARN msg="dispatch pull request close: no more idle closes; cannot read session liveness" repo=acme/d27-prclose number=42`
	)
	for name, lines := range map[string][]string{
		"one pass that ran":  {skipped, warn, ran, skipped, other},
		"one pass cut short": {skipped, cut, other},
	} {
		if err := r4OnePassIn(strings.Join(lines, "\n"), lease); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, lines := range map[string][]string{
		"no pass":    {skipped, warn, other},
		"two passes": {warn, ran, skipped, warn, ran},
	} {
		if r4OnePassIn(strings.Join(lines, "\n"), lease) == nil {
			t.Errorf("%s: a window must hold exactly one pass", name)
		}
	}
}

// TestIdentifierFixtureRenewalPrecedesTheWindow holds the send's renewal: it is due only where no
// renewal finished since the stack's last request (identifierFixtureRenewalDue), a send whose window
// opens at the send waits until a renewal just done lies before that window's reach
// (identifierFixtureRenewalClearance), and a renewal that finished at or after the window opened
// fails the case (identifierFixtureRenewalPrecedes).
func TestIdentifierFixtureRenewalPrecedesTheWindow(t *testing.T) {
	t.Parallel()
	sent := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	if !identifierFixtureRenewalDue(time.Time{}, time.Time{}) {
		t.Error("a stack's first request did not renew")
	}
	if !identifierFixtureRenewalDue(sent.Add(-time.Second), sent) {
		t.Error("a request after another, with no settle between, did not renew")
	}
	if identifierFixtureRenewalDue(sent.Add(time.Second), sent) {
		t.Error("a request a settle renewed for renewed again inside the caller's window")
	}
	open := sent.Add(time.Minute)
	if err := identifierFixtureRenewalPrecedes(open.Add(-time.Millisecond), open, false); err != nil {
		t.Errorf("a renewal done before the window failed: %v", err)
	}
	if err := identifierFixtureRenewalPrecedes(open.Add(time.Millisecond), open, false); err == nil {
		t.Error("a renewal whose write landed after the window opened passed")
	}
	if err := identifierFixtureRenewalPrecedes(open, open, false); err == nil {
		t.Error("a renewal finished as the window opened passed")
	}
	now := open.Add(time.Hour)
	for _, c := range []struct {
		name      string
		renewedAt time.Time
	}{
		{"a renewal just done", now.Add(-30 * time.Millisecond)},
		{"a renewal as the send starts", now},
		{"a renewal long done", now.Add(-time.Minute)},
		{"no renewal", time.Time{}},
	} {
		wait := identifierFixtureRenewalClearance(c.renewedAt, now)
		if wait < 0 || wait > identifierWindowMargin+time.Millisecond {
			t.Errorf("%s: wait %s outside 0 to the window's margin", c.name, wait)
		}
		if err := identifierFixtureRenewalPrecedes(c.renewedAt, now.Add(wait).Add(-identifierWindowMargin), false); err != nil {
			t.Errorf("%s: after the wait of %s the window still opened before the renewal: %v", c.name, wait, err)
		}
	}
	if identifierFixtureRenewalClearance(now.Add(-time.Minute), now) != 0 {
		t.Error("a send waited for a renewal its window cannot reach")
	}
}

// TestIdentifierR4WindowJudgesEachSideAlone holds identifierJudgeR4Window on constructed
// whole-schema snapshots, keyed as captureSchemaRows keys them: an own renewal and a persist of
// event_horizon on this side alone pass and leave the delta; a lapsed hold's row moving and a safe
// the side's log does not hold fail and stay in it; a dpop_proofs row of a jti no request presented
// fails, and dpop_proofs never leaves the delta. A cookie request's sign-in refresh of its caller's
// people row passes, stays in the delta and is named among the side's refreshes, and a refresh of
// another person's row fails, stays and is named in none; a token revoke beside the presented
// token's owed use passes where the window's case compares agent_tokens and fails where it does
// not, and agent_tokens never leaves the delta. The CI intake's quiet watch moving its position's
// behind_since passes and leaves the delta; its position's consumer_created moving fails and stays.
func TestIdentifierR4WindowJudgesEachSideAlone(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	keys := map[string][]string{"duty_holds": {"name"}, "server_processes": {"instance"}, "events": {"id"}, "event_horizon": {"id"}, "dpop_proofs": {"jti", "htu"},
		"people": {"email"}, "agent_tokens": {"id"}, "ci_event_positions": {"durable", "worker"}}
	snapshot := func(taken time.Time, tables map[string][]map[string]any) identifierEffectSnapshot {
		snap := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}, At: taken}
		for table, rows := range tables {
			stored := identifierSnapshotTable{PrimaryKey: keys[table], Rows: map[string]map[string]json.RawMessage{}}
			for _, row := range rows {
				cols := map[string]json.RawMessage{}
				for column, value := range row {
					raw, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					cols[column] = raw
				}
				key, err := identifierSnapshotRowKey(keys[table], cols)
				if err != nil {
					t.Fatal(err)
				}
				stored.Rows[key] = cols
			}
			snap.Rows[table] = stored
		}
		return snap
	}
	events := []map[string]any{{"id": json.Number("1"), "created_at": at(-time.Minute)}, {"id": json.Number("2"), "created_at": at(time.Second)}}
	horizon := func(safe int64, safeAt, updated string) []map[string]any {
		return []map[string]any{{"id": json.Number("1"), "safe": json.Number(strconv.FormatInt(safe, 10)), "safe_at": safeAt, "updated_at": updated}}
	}
	tables := func(holder, expires string, horizonRows []map[string]any, proofs []map[string]any) map[string][]map[string]any {
		return map[string][]map[string]any{
			"duty_holds":       {{"name": "dispatch-outbox", "holder": holder, "token": "", "expires_at": expires}},
			"server_processes": {{"instance": "inst-own", "heartbeat_at": at(-5 * time.Minute)}},
			"events":           events,
			"event_horizon":    horizonRows,
			"dpop_proofs":      proofs,
		}
	}
	unmoved := horizon(1, at(-time.Minute), at(-50*time.Second))
	check := func(t *testing.T, before, after map[string][]map[string]any, presented []identifierPresentation, caseTables []string, accessLines string, fails bool, dropped, kept, refreshed []string) {
		database := "postgres://control/" + url.PathEscape(t.Name())
		read := func() identifierAccessSpan {
			return identifierAccessSpan{Window: presented, Lines: identifierAccessLinesOf(accessLines)}
		}
		beforeSnap := snapshot(start, before)
		beforeImages, err := identifierWindowImages(database, beforeSnap)
		if err != nil {
			t.Fatal(err)
		}
		violations, drop, _, refreshes := identifierJudgeR4Window(database, beforeSnap, snapshot(start.Add(2*time.Second), after), beforeImages, nil, read, start.Add(2*time.Second), caseTables)
		if !slices.Equal(refreshes, refreshed) {
			t.Errorf("refreshes=%q, want %q", refreshes, refreshed)
		}
		if fails != (len(violations) > 0) {
			t.Errorf("violations=%q, want fails=%t", violations, fails)
		}
		for _, table := range dropped {
			if !slices.Contains(drop, table) {
				t.Errorf("table %s stayed in the delta (drop=%v)", table, drop)
			}
		}
		for _, table := range kept {
			if slices.Contains(drop, table) {
				t.Errorf("table %s left the delta (drop=%v)", table, drop)
			}
		}
	}
	presented := []identifierPresentation{{JTI: "jti-own", HTU: "https://dispatch.example/api/v1/issues", IAT: start.Unix()}}
	ownProof := []map[string]any{{"jti": "jti-own", "htu": "https://dispatch.example/api/v1/issues", "expires_at": at(2 * time.Minute)}}
	position := func(behind, consumer string) map[string]any {
		return map[string]any{"durable": identifierCIPositionDurable, "worker": json.Number("0"), "behind_since": behind, "consumer_created": json.Number(consumer),
			"stream_epoch": json.Number("7"), "last_commit_at": at(-time.Hour)}
	}
	positioned := func(rows map[string][]map[string]any, position map[string]any) map[string][]map[string]any {
		rows["ci_event_positions"] = []map[string]any{position}
		return rows
	}
	for _, c := range []struct {
		name          string
		before, after map[string][]map[string]any
		fails         bool
		dropped, kept []string
	}{
		{"an own renewal and the window's own proof pass", tables("holder-own", at(time.Second), unmoved, nil), tables("holder-own", at(7*time.Second), unmoved, ownProof),
			false, []string{"duty_holds", "duty_passes", "server_processes", "event_horizon"}, []string{"dpop_proofs"}},
		{"a persist on this side alone passes", tables("holder-own", at(time.Second), unmoved, nil), tables("holder-own", at(time.Second), horizon(2, at(time.Second), at(1500*time.Millisecond)), nil),
			false, []string{"duty_holds", "event_horizon"}, []string{"dpop_proofs"}},
		{"another holder's row fails and stays", tables("holder-other", at(-10*time.Second), unmoved, nil), tables("holder-other", at(7*time.Second), unmoved, nil),
			true, []string{"event_horizon"}, []string{"duty_holds"}},
		{"a safe not in the log fails and stays", tables("holder-own", at(time.Second), unmoved, nil), tables("holder-own", at(time.Second), horizon(3, at(time.Second), at(1500*time.Millisecond)), nil),
			true, []string{"duty_holds"}, []string{"event_horizon"}},
		{"a proof of a jti never presented fails", tables("holder-own", at(time.Second), unmoved, nil), tables("holder-own", at(time.Second), unmoved, []map[string]any{{"jti": "jti-other", "htu": "https://dispatch.example/api/v1/issues", "expires_at": at(2 * time.Minute)}}),
			true, []string{"duty_holds", "event_horizon"}, []string{"dpop_proofs"}},
		{"a quiet watch of the CI intake passes and leaves the delta", positioned(tables("holder-own", at(time.Second), unmoved, nil), position(at(-5*time.Second), "1")),
			positioned(tables("holder-own", at(time.Second), unmoved, nil), position(at(time.Second), "1")), false, []string{"ci_event_positions"}, nil},
		{"a CI position whose consumer_created moved fails and stays", positioned(tables("holder-own", at(time.Second), unmoved, nil), position(at(-5*time.Second), "1")),
			positioned(tables("holder-own", at(time.Second), unmoved, nil), position(at(time.Second), "2")), true, nil, []string{"ci_event_positions"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			check(t, c.before, c.after, presented, nil, "", c.fails, c.dropped, c.kept, nil)
		})
	}

	const owner = "ada@example.com"
	credentials := []identifierPresentation{{Cookie: true, UserAgent: "r4-cookie", At: start.Add(time.Second)}, {TokenSHA256: "aa", UserAgent: "r4-token", At: start.Add(time.Second)}}
	accessLines := `time=2026-12-15T01:00:00.500Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues path=/api/v1/issues caller_kind=user caller=` + owner + ` user_agent=r4-cookie status=200` + "\n" +
		`time=2026-12-15T01:00:01.000Z level=INFO msg="dispatch: request" method=DELETE route=/api/v1/me/agent-tokens/r path=/api/v1/me/agent-tokens/r caller_kind=token caller=` + owner + ` user_agent=r4-token status=204` + "\n"
	withCredentials := func(email, sealed, confirmed string, used, revoked any) map[string][]map[string]any {
		all := tables("holder-own", at(time.Second), unmoved, nil)
		all["people"] = []map[string]any{{"email": email, "refresh_token": sealed, "confirmed_at": confirmed}}
		all["agent_tokens"] = []map[string]any{
			{"id": "t", "owner": owner, "token_hash": `\xaa`, "last_used_at": used, "revoked_at": nil},
			{"id": "r", "owner": owner, "token_hash": `\xcc`, "last_used_at": nil, "revoked_at": revoked},
		}
		return all
	}
	lapsed := withCredentials(owner, "sealed-1", at(-2*time.Hour), at(-5*time.Minute), nil)
	for _, c := range []struct {
		name          string
		caseTables    []string
		before, after map[string][]map[string]any
		fails         bool
		kept          []string
		refreshed     []string
	}{
		{"the caller's sign-in refresh passes, stays and is named", nil, lapsed, withCredentials(owner, "sealed-2", at(time.Second), at(time.Second), nil),
			false, []string{"people", "agent_tokens"}, []string{owner}},
		{"another person's sign-in refresh fails, stays and is not named", nil,
			withCredentials("grace@example.com", "sealed-1", at(-2*time.Hour), at(-5*time.Minute), nil), withCredentials("grace@example.com", "sealed-2", at(time.Second), at(time.Second), nil),
			true, []string{"people"}, nil},
		{"a revoke in a case that compares agent_tokens passes and stays", []string{"agent_tokens"}, lapsed, withCredentials(owner, "sealed-1", at(-2*time.Hour), at(time.Second), at(time.Second)),
			false, []string{"agent_tokens"}, nil},
		{"the same revoke in a case that does not compare agent_tokens fails", nil, lapsed, withCredentials(owner, "sealed-1", at(-2*time.Hour), at(time.Second), at(time.Second)),
			true, []string{"agent_tokens"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			check(t, c.before, c.after, credentials, c.caseTables, accessLines, c.fails, nil, c.kept, c.refreshed)
		})
	}
}

// TestIdentifierWindowImagesMatchAWholeDecodeOfEachEvent holds identifierWindowImages, which decodes
// only each event's id and created_at, to the images a decode of every column of every event gives
// on a snapshot whose events carry payloads, one column no JSON, and an event_horizon row whose safe
// names an event and one whose safe names none. A safe moved past the log inside a window still
// fails the window's judgment (identifierEventHorizonViolations), as
// TestIdentifierR4WindowJudgesEachSideAlone holds through identifierJudgeR4Window.
func TestIdentifierWindowImagesMatchAWholeDecodeOfEachEvent(t *testing.T) {
	t.Parallel()
	raw := func(value any) json.RawMessage {
		out, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	snap := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}}
	events := identifierSnapshotTable{PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{}}
	for id := 1; id <= 40; id++ {
		cols := map[string]json.RawMessage{
			"id":         raw(json.Number(strconv.Itoa(id))),
			"created_at": raw(fmt.Sprintf("2026-12-21T10:%02d:00.000001Z", id)),
			"payload":    raw(map[string]any{"comment_id": fmt.Sprintf("c-%d", id), "nested": []any{1, "two", nil}}),
			"note":       json.RawMessage(`not json`),
		}
		key, err := identifierSnapshotRowKey(events.PrimaryKey, cols)
		if err != nil {
			t.Fatal(err)
		}
		events.Rows[key] = cols
	}
	snap.Rows["events"] = events
	horizon := identifierSnapshotTable{PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{}}
	for id, safe := range map[int]int{1: 17, 2: 99} {
		cols := map[string]json.RawMessage{"id": raw(json.Number(strconv.Itoa(id))), "safe": raw(json.Number(strconv.Itoa(safe)))}
		key, err := identifierSnapshotRowKey(horizon.PrimaryKey, cols)
		if err != nil {
			t.Fatal(err)
		}
		horizon.Rows[key] = cols
	}
	snap.Rows["event_horizon"] = horizon

	// whole is identifierWindowImages as it read the events before: every column of every event
	// decoded (identifierSnapshotRowsOf).
	whole := func(databaseURL string) map[string]*identifierTableImage {
		image := identifierTableImage{SafeCreatedAt: map[string]any{}}
		created := map[string]any{}
		var logMax int64
		for _, event := range identifierSnapshotRowsOf(snap, "events") {
			id, err := strconv.ParseInt(fmt.Sprint(event["id"]), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			created[strconv.FormatInt(id, 10)] = event["created_at"]
			if image.LogMax == nil || id > logMax {
				logMax = id
				number := json.Number(strconv.FormatInt(id, 10))
				image.LogMax = &number
			}
		}
		images := map[string]*identifierTableImage{}
		for _, table := range append([]string{"event_horizon"}, slices.Sorted(maps.Keys(identifierCursorTables))...) {
			each := identifierTableImage{}
			if table == "event_horizon" {
				each = image
			}
			each.Rows = identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
			if table == "event_horizon" {
				for key, row := range each.Rows {
					each.SafeCreatedAt[key] = created[fmt.Sprint(row["safe"])]
				}
			}
			completed, err := identifierCompleteImage(databaseURL, table, string(raw(each)))
			if err != nil {
				t.Fatal(err)
			}
			if images[table], err = identifierDecodeImage(completed); err != nil {
				t.Fatal(err)
			}
		}
		return images
	}
	got, err := identifierWindowImages("postgres://control/"+url.PathEscape(t.Name())+"/read", snap)
	if err != nil {
		t.Fatal(err)
	}
	want := whole("postgres://control/" + url.PathEscape(t.Name()) + "/whole")
	if g, w := string(raw(got)), string(raw(want)); g != w {
		t.Fatalf("images differ from a whole decode of each event:\n got %s\nwant %s", g, w)
	}
	if at := got["event_horizon"].SafeCreatedAt["1"]; at != "2026-12-21T10:17:00.000001Z" {
		t.Fatalf("the safe event's created_at is %v", at)
	}
	if at, named := got["event_horizon"].SafeCreatedAt["2"]; !named || at != nil {
		t.Fatalf("a safe that names no event must read null, got %v (named %t)", at, named)
	}
}

// TestIdentifierCursorRuleHoldsEachSideToItsOwnLog holds identifierCursorViolations to each
// condition of the worker cursors' rule, on one side alone. A one-sided rewrite of the fill row or
// the facts rows, a row the window did not touch, a cursor advancing over the window's own
// events, a first creation, the facts observations cursor moving without its stamp, and an early
// stamp of a pass that began before the window and carried no progress past the events committed
// before it pass. A cursor behind an event its window wrote, one that moved backwards, one past its
// side's largest event id, another column moving, a fill holder of another process, a rules version
// that is neither the build's nor the stored one, a reach that decreased, a sixth facts row, a
// missing one, a deleted fill row, a second creation, a fill row or a facts events row moving
// without its updated_at, an updated_at after the window's end, one not after the stamp before the
// window, and an early stamp carrying progress made inside the window fail. In a window whose
// stack stopped one process and launched another, which wrote the fill row and released its hold
// before the window closed, the launched process's logged fill holder passes; a holder no live hold
// or launched process names, one only a process the window stopped but did not launch logged, and
// the launched holder on a row whose event_id moved past its side's largest event id or whose token
// changed fail.
func TestIdentifierCursorRuleHoldsEachSideToItsOwnLog(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	horizon := func(logMax int64) *identifierTableImage {
		number := json.Number(strconv.FormatInt(logMax, 10))
		return &identifierTableImage{Rows: map[string]map[string]any{}, LogMax: &number}
	}
	image := func(held bool, rows map[string]map[string]any) *identifierTableImage {
		return &identifierTableImage{Rows: rows, Held: held}
	}
	fillRow := map[string]any{"id": json.Number("1"), "event_id": json.Number("5"), "event_at": at(-time.Minute), "reach": at(-2 * time.Minute),
		"holder": "holder-own", "rules": json.Number("2"), "token": "token-1", "updated_at": at(-30 * time.Second)}
	fill := func(change map[string]any) *identifierTableImage {
		row := maps.Clone(fillRow)
		maps.Copy(row, change)
		return image(true, map[string]map[string]any{"1": row})
	}
	factsRows := func(change map[string]map[string]any) map[string]map[string]any {
		rows := map[string]map[string]any{}
		for _, name := range identifierFactsCursorRows {
			rows[name] = map[string]any{"name": name, "position": json.Number("3"), "at": nil, "updated_at": at(-30 * time.Second)}
			maps.Copy(rows[name], change[name])
		}
		return rows
	}
	facts := func(change map[string]map[string]any) *identifierTableImage { return image(true, factsRows(change)) }
	rewritten := map[string]any{"reach": at(time.Second), "updated_at": at(time.Second)}
	const fillTable, factsTable = "search_text_versions_fill", "issue_facts_cursor"
	for _, c := range []struct {
		name                   string
		table                  string
		before, after          *identifierTableImage
		horizonBefore, horizon int64
		fails                  bool
	}{
		{"a one-sided fill rewrite", fillTable, fill(nil), fill(rewritten), 5, 5, false},
		{"a one-sided facts rewrite", factsTable, facts(nil), facts(map[string]map[string]any{
			"events": {"updated_at": at(time.Second)}, "legion_observations_ahead": {"at": at(time.Second), "updated_at": at(time.Second)}, "stamped_builds_roll": {"updated_at": at(time.Second)},
		}), 5, 5, false},
		{"a row the window did not touch", fillTable, fill(nil), fill(nil), 5, 5, false},
		{"the fill advancing over the window's events", fillTable, fill(nil), fill(map[string]any{"event_id": json.Number("7"), "event_at": at(time.Second), "updated_at": at(time.Second)}), 5, 7, false},
		{"the facts advancing over the window's events", factsTable, facts(nil), facts(map[string]map[string]any{"events": {"position": json.Number("7"), "updated_at": at(time.Second)}}), 5, 7, false},
		{"a first creation of the fill row", fillTable, image(false, map[string]map[string]any{}), image(false, fill(map[string]any{"event_id": json.Number("0"), "event_at": nil, "reach": nil, "updated_at": at(time.Second)}).Rows), 5, 5, false},
		{"a first creation of the facts rows", factsTable, image(false, map[string]map[string]any{}), image(false, factsRows(nil)), 3, 3, false},
		{"the observations cursor moving without its stamp", factsTable, facts(nil), facts(map[string]map[string]any{"legion_observations": {"position": json.Number("4")}}), 5, 5, false},
		{"a cursor behind an event its window wrote", fillTable, fill(nil), fill(rewritten), 5, 7, true},
		{"a facts events cursor behind an event its window wrote", factsTable, facts(nil), facts(map[string]map[string]any{"events": {"updated_at": at(time.Second)}}), 3, 7, true},
		{"a cursor that moved backwards", fillTable, fill(nil), fill(map[string]any{"event_id": json.Number("4"), "updated_at": at(time.Second)}), 5, 5, true},
		{"a facts cursor that moved backwards", factsTable, facts(nil), facts(map[string]map[string]any{"delivery_changes": {"position": json.Number("2")}}), 5, 5, true},
		{"a cursor past its side's largest event id", fillTable, fill(nil), fill(map[string]any{"event_id": json.Number("6"), "updated_at": at(time.Second)}), 5, 5, true},
		{"another column moved", fillTable, fill(nil), fill(map[string]any{"token": "token-2", "updated_at": at(time.Second)}), 5, 5, true},
		{"a fill holder of another process", fillTable, fill(nil), fill(map[string]any{"holder": "holder-other", "updated_at": at(time.Second)}), 5, 5, true},
		{"a rules version neither the build's nor the stored one", fillTable, fill(nil), fill(map[string]any{"rules": json.Number("3"), "updated_at": at(time.Second)}), 5, 5, true},
		{"a reach that decreased", fillTable, fill(nil), fill(map[string]any{"reach": at(-3 * time.Minute), "updated_at": at(time.Second)}), 5, 5, true},
		{"a sixth facts row", factsTable, facts(nil), func() *identifierTableImage {
			after := facts(nil)
			after.Rows["made-up"] = map[string]any{"name": "made-up", "position": json.Number("0"), "at": nil, "updated_at": at(time.Second)}
			return after
		}(), 5, 5, true},
		{"a missing facts row", factsTable, facts(nil), func() *identifierTableImage {
			after := facts(nil)
			delete(after.Rows, "delivery_changes")
			return after
		}(), 5, 5, true},
		{"a deleted fill row", fillTable, fill(nil), image(true, map[string]map[string]any{}), 5, 5, true},
		{"a second creation in one process", fillTable, image(true, map[string]map[string]any{}), image(true, fill(map[string]any{"updated_at": at(time.Second)}).Rows), 5, 5, true},
		{"a fill row moving without its updated_at", fillTable, fill(nil), fill(map[string]any{"reach": at(time.Second)}), 5, 5, true},
		{"a facts events row moving without its updated_at", factsTable, facts(nil), facts(map[string]map[string]any{"events": {"position": json.Number("5")}}), 3, 5, true},
		{"an updated_at outside the window where the row changed", fillTable, fill(nil), fill(map[string]any{"updated_at": at(10 * time.Second)}), 5, 5, true},
		{"a facts stamp before the before-image's", factsTable, facts(nil), facts(map[string]map[string]any{"stamped_builds_roll": {"updated_at": at(-40 * time.Second)}}), 5, 5, true},
		{"a fill stamp before the before-image's", fillTable, fill(nil), fill(map[string]any{"updated_at": at(-40 * time.Second)}), 5, 5, true},
		{"an early fill stamp with in-window progress", fillTable, fill(nil), fill(map[string]any{"event_id": json.Number("7"), "event_at": at(time.Second), "updated_at": at(-time.Second)}), 5, 7, true},
		{"an early facts stamp with in-window progress", factsTable, facts(nil), facts(map[string]map[string]any{"events": {"position": json.Number("7"), "updated_at": at(-time.Second)}}), 5, 7, true},
		{"an early stamp moving another facts cursor", factsTable, facts(nil), facts(map[string]map[string]any{"legion_observations_ahead": {"position": json.Number("4"), "at": at(-time.Second), "updated_at": at(-time.Second)}}), 5, 5, true},
		{"an early fill stamp with no progress past the pre-window events", fillTable, fill(nil), fill(map[string]any{"reach": at(-time.Second), "updated_at": at(-time.Second)}), 5, 5, false},
		{"an early facts stamp with no progress past the pre-window events", factsTable, facts(nil), facts(map[string]map[string]any{"events": {"position": json.Number("5"), "updated_at": at(-time.Second)}, "stamped_builds_roll": {"updated_at": at(-time.Second)}}), 5, 5, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierCursorViolations(c.table, c.before, c.after, horizon(c.horizonBefore), horizon(c.horizon), map[string]bool{"holder-own": true}, window)
			if c.fails != (len(got) > 0) {
				t.Errorf("violations=%q, want fails=%t", got, c.fails)
			}
		})
	}
	t.Run("a cursor bound is the snapshot's largest event id", func(t *testing.T) {
		if got := identifierCursorBound(horizon(9)); got != 9 {
			t.Errorf("bound=%d, want 9", got)
		}
		if got := identifierCursorBound(&identifierTableImage{}); got != 0 {
			t.Errorf("bound of an empty log=%d, want 0", got)
		}
	})
	// The process the stack stopped took the fill's hold an hour before and let it lapse before the
	// window opened; the one it launched took the hold, wrote the row and released the hold before
	// the window closed. No hold is live at either end, so the launched process's logged holder is
	// the only fill holder.
	t.Run("a fill row of the process a restart launched", func(t *testing.T) {
		line := func(d time.Duration, msg, attrs string) string {
			return fmt.Sprintf("time=%s level=INFO msg=%q %s\n", start.Add(d).Format("2006-01-02T15:04:05.000Z07:00"), msg, attrs)
		}
		const took = "dispatch: the keyword fill took its hold; this process fills the keyword table"
		processes := []identifierStackProcess{
			identifierStackProcessOf(line(-time.Hour, "dispatch: registered this server process", "instance=inst-stopped") +
				line(-time.Hour, took, "holder=holder-stopped") + line(500*time.Millisecond, "dispatch: deregistered this server process", "instance=inst-stopped")),
			identifierStackProcessOf(line(time.Second, "dispatch: registered this server process", "instance=inst-launched") +
				line(time.Second, took, "holder=holder-launched") + line(1500*time.Millisecond, "dispatch: deregistered this server process", "instance=inst-launched")),
		}
		_, launched := identifierWindowProcesses(processes, window)
		lapsed := map[string]map[string]any{"search-text-versions-fill": {"name": "search-text-versions-fill", "holder": "holder-stopped", "token": "", "expires_at": at(-time.Second)}}
		holders := identifierFillHolders(start, launched, map[string]map[string]any{}, lapsed)
		written := func(change map[string]any) *identifierTableImage {
			row := maps.Clone(rewritten)
			maps.Copy(row, change)
			return fill(row)
		}
		for _, c := range []struct {
			name  string
			after *identifierTableImage
			fails bool
		}{
			{"the launched process's logged holder, with no hold live at the window's end", written(map[string]any{"holder": "holder-launched"}), false},
			{"a holder no live hold or launched process names", written(map[string]any{"holder": "holder-other"}), true},
			{"the holder of a process the window stopped but did not launch", written(map[string]any{"holder": "holder-stopped"}), true},
			{"the launched holder with event_id moved past its side's largest event id", written(map[string]any{"holder": "holder-launched", "event_id": json.Number("6")}), true},
			{"the launched holder with the token changed", written(map[string]any{"holder": "holder-launched", "token": "token-2"}), true},
		} {
			t.Run(c.name, func(t *testing.T) {
				got := identifierCursorViolations(fillTable, fill(nil), c.after, horizon(5), horizon(5), holders, window)
				if c.fails != (len(got) > 0) {
					t.Errorf("violations=%q, want fails=%t", got, c.fails)
				}
			})
		}
	})
}

// TestIdentifierRestartWindowJudgesTheStacksOwnProcesses holds identifierOwnRowChanges and
// identifierProcessChanges to a window in which the stack stops its process and launches it again,
// each named from its own log (identifierStackProcessOf): the stopped process's registry row
// deleted and its holds taken over by the launched one, the launched one's row inserted, the
// fill cursor's holder moving from the one's fill holder to the other's, and the CI record watch's
// and the CI intake's holds first taken, or taken over, by the launched process that logged taking
// them pass. An unregistered process's row, one registered before the window, a hold no launched
// process logged taking, the CI record watch's and the CI intake's among them, an intake hold a
// second stack process also logged taking, an intake hold taken while a live registry row no stack
// process names stands, an intake row left under the stopped process's holder, the fill hold or the
// fill cursor's holder moved to any other holder, and a launched row stamped outside the window
// fail; and two sides whose sets of changes differ, one leaving a hold held, compare unequal. Where
// the stack stopped its process just before the window and launched one inside it, a cursor moving
// from the last-stopped process's fill holder to the launched one's passes; an older process's
// holder, a holder no stack process logged, the holder of a process live at the window's start that
// did not stop, the last-stopped process's holder while another process was live at the start, and
// a before value that differs from the last-stopped process's holder fail.
func TestIdentifierRestartWindowJudgesTheStacksOwnProcesses(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	line := func(d time.Duration, msg, attrs string) string {
		return fmt.Sprintf("time=%s level=INFO msg=%q %s\n", start.Add(d).Format("2006-01-02T15:04:05.000Z07:00"), msg, attrs)
	}
	stoppedLog := line(-time.Hour, "dispatch: registered this server process", "instance=inst-old") +
		line(-time.Hour, "dispatch outbox: took the publisher hold", "instance=out-old reason=start") +
		line(-time.Hour, "dispatch: the keyword fill took its hold; this process fills the keyword table", "holder=fill-old") +
		line(-time.Hour, "dispatch delivery: took the intake's hold", "name=delivery-jobs hold=delivery-intake-delivery-jobs") +
		line(500*time.Millisecond, "dispatch: deregistered this server process", "instance=inst-old")
	launchedLog := line(time.Second, "dispatch: registered this server process", "instance=inst-new") +
		line(time.Second, "dispatch outbox: took the publisher hold", "instance=out-new reason=start") +
		line(time.Second, "dispatch: the keyword fill took its hold; this process fills the keyword table", "holder=fill-new") +
		line(time.Second, "dispatch delivery: took the intake's hold", "name=delivery-jobs hold=delivery-intake-delivery-jobs")
	processes := []identifierStackProcess{identifierStackProcessOf(stoppedLog), identifierStackProcessOf(launchedLog), identifierStackProcessOf(line(-time.Hour, "dispatch: registered this server process", "instance=inst-earlier"))}
	before := map[string]map[string]map[string]any{
		"server_processes": {"inst-old": {"instance": "inst-old", "started_at": at(-time.Hour), "heartbeat_at": at(-10 * time.Second)}},
		"duty_holds": {
			"dispatch-outbox":               {"name": "dispatch-outbox", "holder": "out-old", "token": "t1", "expires_at": at(3 * time.Second)},
			"search-text-versions-fill":     {"name": "search-text-versions-fill", "holder": "fill-old", "token": "", "expires_at": at(10 * time.Second)},
			"delivery-intake-delivery-jobs": {"name": "delivery-intake-delivery-jobs", "holder": "intake-old", "token": "s1", "expires_at": at(10 * time.Second)},
		},
		"search_text_versions_fill": {"1": {"id": json.Number("1"), "holder": "fill-old"}},
	}
	relaunched := func(change func(after map[string]map[string]map[string]any)) map[string]map[string]map[string]any {
		after := map[string]map[string]map[string]any{
			"server_processes": {"inst-new": {"instance": "inst-new", "started_at": at(time.Second), "heartbeat_at": at(time.Second)}},
			"duty_holds": {
				"dispatch-outbox":               {"name": "dispatch-outbox", "holder": "out-new", "token": "t2", "expires_at": at(7 * time.Second)},
				"search-text-versions-fill":     {"name": "search-text-versions-fill", "holder": "fill-new", "token": "", "expires_at": at(16 * time.Second)},
				"delivery-intake-delivery-jobs": {"name": "delivery-intake-delivery-jobs", "holder": "intake-new", "token": "s2", "expires_at": at(16 * time.Second)},
			},
			"search_text_versions_fill": {"1": {"id": json.Number("1"), "holder": "fill-new"}},
		}
		if change != nil {
			change(after)
		}
		return after
	}
	judge := func(before, after map[string]map[string]map[string]any, processes []identifierStackProcess) (violations, changes []string) {
		own := identifierOwnRowsOf(before["server_processes"], after["server_processes"], before["duty_holds"], start)
		identifierStackOwn(&own, processes, after["server_processes"], window)
		for _, table := range []string{"server_processes", "duty_holds"} {
			violations = append(violations, identifierOwnRowChanges(table, before[table], after[table], own, window)...)
		}
		changes, found := identifierProcessChanges(before, after, own, window)
		return append(violations, found...), changes
	}
	otherTaker := identifierStackProcessOf(line(-time.Hour, "dispatch: registered this server process", "instance=inst-other") +
		line(1500*time.Millisecond, "dispatch delivery: took the intake's hold", "name=delivery-jobs hold=delivery-intake-delivery-jobs"))
	ghost := func(rows map[string]map[string]map[string]any) map[string]map[string]map[string]any {
		out := maps.Clone(rows)
		out["server_processes"] = maps.Clone(rows["server_processes"])
		out["server_processes"]["inst-ghost"] = map[string]any{"instance": "inst-ghost", "started_at": at(-time.Hour), "heartbeat_at": at(-20 * time.Second)}
		return out
	}
	watchTake := func(d time.Duration) string {
		return line(d, "dispatch delivery: took the CI record watch's hold", "hold=dispatch-ci-record-watch")
	}
	watching := []identifierStackProcess{identifierStackProcessOf(stoppedLog + watchTake(-time.Hour)), identifierStackProcessOf(launchedLog + watchTake(time.Second)), processes[2]}
	watchRow := func(holder string, expires time.Duration) map[string]any {
		return map[string]any{"name": "dispatch-ci-record-watch", "holder": holder, "token": "", "expires_at": at(expires)}
	}
	watchedBefore := maps.Clone(before)
	watchedBefore["duty_holds"] = maps.Clone(before["duty_holds"])
	watchedBefore["duty_holds"]["dispatch-ci-record-watch"] = watchRow("watch-old", 10*time.Second)
	watchTaken := func(after map[string]map[string]map[string]any) {
		after["duty_holds"]["dispatch-ci-record-watch"] = watchRow("watch-new", 16*time.Second)
	}
	ciTake := func(d time.Duration) string {
		return line(d, "dispatch ci intake: took the hold", "durable=dispatch-ci")
	}
	ciTaking := []identifierStackProcess{identifierStackProcessOf(stoppedLog + ciTake(-time.Hour)), identifierStackProcessOf(launchedLog + ciTake(time.Second)), processes[2]}
	ciRow := func(holder string, expires time.Duration) map[string]any {
		return map[string]any{"name": "delivery-intake-dispatch-ci", "holder": holder, "token": "", "expires_at": at(expires)}
	}
	ciHeldBefore := maps.Clone(before)
	ciHeldBefore["duty_holds"] = maps.Clone(before["duty_holds"])
	ciHeldBefore["duty_holds"]["delivery-intake-dispatch-ci"] = ciRow("ci-old", 10*time.Second)
	ciTaken := func(after map[string]map[string]map[string]any) {
		after["duty_holds"]["delivery-intake-dispatch-ci"] = ciRow("ci-new", 16*time.Second)
	}
	for _, c := range []struct {
		name      string
		before    map[string]map[string]map[string]any
		after     map[string]map[string]map[string]any
		processes []identifierStackProcess
		fails     bool
	}{
		{"a stop and relaunch inside the window", nil, relaunched(nil), nil, false},
		{"the CI record watch's hold first taken by the launched process", nil, relaunched(watchTaken), watching, false},
		{"the CI record watch's hold taken over from the stopped process", watchedBefore, relaunched(watchTaken), watching, false},
		{"the CI record watch's hold taken by a process that logged no take of it", nil, relaunched(watchTaken), nil, true},
		{"the CI intake's hold first taken by the launched process", nil, relaunched(ciTaken), ciTaking, false},
		{"the CI intake's hold taken over from the stopped process", ciHeldBefore, relaunched(ciTaken), ciTaking, false},
		{"the CI intake's hold taken by a process that logged no take of it", nil, relaunched(ciTaken), nil, true},
		{"an unregistered process's row", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["server_processes"]["inst-stranger"] = map[string]any{"instance": "inst-stranger", "started_at": at(time.Second), "heartbeat_at": at(time.Second)}
		}), nil, true},
		{"a process registered before the window", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["server_processes"]["inst-earlier"] = map[string]any{"instance": "inst-earlier", "started_at": at(time.Second), "heartbeat_at": at(time.Second)}
		}), nil, true},
		{"a hold no launched process logged taking", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["duty_holds"]["delivery-intake-delivery-events"] = map[string]any{"name": "delivery-intake-delivery-events", "holder": "intake-x", "token": "", "expires_at": at(16 * time.Second)}
		}), nil, true},
		{"another stack process also logs taking the same intake hold", nil, relaunched(nil), append(slices.Clone(processes), otherTaker), true},
		{"a live registry row no stack process names", ghost(maps.Clone(before)), ghost(relaunched(nil)), nil, true},
		{"an intake row under the stopped process's earlier holder", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["duty_holds"]["delivery-intake-delivery-jobs"]["holder"] = "intake-old"
		}), nil, true},
		{"the fill hold moved to another holder", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["duty_holds"]["search-text-versions-fill"]["holder"] = "fill-other"
		}), nil, true},
		{"the fill cursor's holder moved to another holder", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["search_text_versions_fill"]["1"]["holder"] = "fill-other"
		}), nil, true},
		{"a launched row stamped outside the window", nil, relaunched(func(after map[string]map[string]map[string]any) {
			after["server_processes"]["inst-new"]["started_at"] = at(10 * time.Second)
		}), nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			was, stack := before, processes
			if c.before != nil {
				was = c.before
			}
			if c.processes != nil {
				stack = c.processes
			}
			violations, _ := judge(was, c.after, stack)
			if c.fails != (len(violations) > 0) {
				t.Errorf("violations=%q, want fails=%t", violations, c.fails)
			}
		})
	}
	t.Run("sides whose sets of changes differ compare unequal", func(t *testing.T) {
		compare := func(left, right []string) []string {
			var res identifierComparisonResult
			compareR4Tables(
				r4Observation{Tables: map[string][]r4TableRow{identifierProcessChangesTable: identifierProcessChangeRows(left)}},
				r4Observation{Tables: map[string][]r4TableRow{identifierProcessChangesTable: identifierProcessChangeRows(right)}},
				r4ComparisonConfig{Mode: compareWToB, IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{}, TableTimestamps: map[string]identifierTimestampBinding{}},
				nil, nil, &res)
			return res.Differences
		}
		violations, both := judge(before, relaunched(nil), processes)
		if len(violations) > 0 || len(both) == 0 {
			t.Fatalf("a stop and relaunch: violations=%q changes=%q", violations, both)
		}
		if differences := compare(both, both); len(differences) > 0 {
			t.Errorf("equal sets of changes differ: %q", differences)
		}
		_, heldOn := judge(before, relaunched(func(after map[string]map[string]map[string]any) {
			after["duty_holds"]["delivery-intake-delivery-jobs"] = maps.Clone(before["duty_holds"]["delivery-intake-delivery-jobs"])
		}), processes)
		if differences := compare(both, heldOn); len(differences) == 0 {
			t.Errorf("a side that left a hold held compared equal: %q against %q", heldOn, both)
		}
	})
	// A case that stops its process before it opens the window leaves only the launch inside it:
	// the cursor's holder before the window is then the holder of the stack's process that stopped
	// last before it, with no stack process live at its start (identifierStoppedBefore).
	t.Run("a stop just before the window, then a launch inside it", func(t *testing.T) {
		const took = "dispatch: the keyword fill took its hold; this process fills the keyword table"
		process := func(instance, holder string, registered, deregistered time.Duration) identifierStackProcess {
			log := line(registered, "dispatch: registered this server process", "instance="+instance) + line(registered, took, "holder="+holder)
			if deregistered != 0 {
				log += line(deregistered, "dispatch: deregistered this server process", "instance="+instance)
			}
			return identifierStackProcessOf(log)
		}
		older := process("inst-older", "fill-older", -2*time.Hour, -time.Hour)
		last := process("inst-last", "fill-last", -time.Hour, -500*time.Millisecond)
		launched := process("inst-new", "fill-new", time.Second, 0)
		live := process("inst-live", "fill-live", -time.Hour, 0)
		liveRow := map[string]any{"instance": "inst-live", "started_at": at(-time.Hour), "heartbeat_at": at(-10 * time.Second)}
		images := func(holder string, withLive bool) (before, after map[string]map[string]map[string]any) {
			before = map[string]map[string]map[string]any{
				"server_processes":          {},
				"duty_holds":                {},
				"search_text_versions_fill": {"1": {"id": json.Number("1"), "holder": holder}},
			}
			after = map[string]map[string]map[string]any{
				"server_processes":          {"inst-new": {"instance": "inst-new", "started_at": at(time.Second), "heartbeat_at": at(time.Second)}},
				"duty_holds":                {"search-text-versions-fill": {"name": "search-text-versions-fill", "holder": "fill-new", "token": "", "expires_at": at(16 * time.Second)}},
				"search_text_versions_fill": {"1": {"id": json.Number("1"), "holder": "fill-new"}},
			}
			if withLive {
				before["server_processes"]["inst-live"], after["server_processes"]["inst-live"] = liveRow, liveRow
			}
			return before, after
		}
		stack := []identifierStackProcess{older, last, launched}
		before, after := images("fill-last", false)
		violations, changes := judge(before, after, stack)
		if len(violations) > 0 || !slices.Contains(changes, "search_text_versions_fill holder: moved from the stopped process to the launched process") {
			t.Fatalf("a move from the last-stopped process's holder to the launched one's: violations=%q changes=%q", violations, changes)
		}
		for _, c := range []struct {
			name     string
			holder   string
			withLive bool
		}{
			{"an older process's holder", "fill-older", false},
			{"a holder no stack process logged", "fill-stranger", false},
			{"the holder of a process live at the window's start that did not stop", "fill-live", true},
			{"the last-stopped process's holder while another process was live at the window's start", "fill-last", true},
			{"a before value that differs from the last-stopped process's holder", "FILL-LAST", false},
		} {
			processes := stack
			if c.withLive {
				processes = append(slices.Clone(stack), live)
			}
			before, after := images(c.holder, c.withLive)
			violations, _ := judge(before, after, processes)
			if !slices.ContainsFunc(violations, func(v string) bool { return strings.HasPrefix(v, "search_text_versions_fill holder moved") }) {
				t.Errorf("%s: no fill-holder violation, got %q", c.name, violations)
			}
		}
	})
}

// TestIdentifierKeptCountsOwedNamesEachFact holds the settles' reading of the kept backlink counts'
// worker (identifierKeptCountsOwed): a mark left from before a window opens, a count not drained
// before its closing snapshot, a pending row and an ask with no count are each owed, each fact its
// own kind, named by its table and count; nothing owed, and W's database, which has none of the
// tables, owe nothing.
func TestIdentifierKeptCountsOwedNamesEachFact(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                      string
		present                   bool
		marks, pending, uncounted int
		kinds, words              []string
	}{
		{"a mark left from before the window opens", true, 1, 0, 0, []string{"kept_counts_marks"}, []string{"backlink_marks rows the kept backlink counts' worker has not counted: 1"}},
		{"a count not drained before the closing snapshot", true, 2, 1, 1, []string{"kept_counts_marks", "kept_counts_pending", "kept_counts_uncounted"},
			[]string{"backlink_marks rows the kept backlink counts' worker has not counted: 2", "backlink_pending rows the kept backlink counts' worker has not expanded: 1", "asks with no backlink_counts row: 1"}},
		{"a pending row", true, 0, 3, 0, []string{"kept_counts_pending"}, []string{"backlink_pending rows the kept backlink counts' worker has not expanded: 3"}},
		{"an ask with no count", true, 0, 0, 2, []string{"kept_counts_uncounted"}, []string{"asks with no backlink_counts row: 2"}},
		{"nothing owed", true, 0, 0, 0, nil, nil},
		{"W's database, which has none of the tables", false, 1, 1, 1, nil, nil},
	} {
		kinds, reason := identifierKeptCountsOwed(c.present, c.marks, c.pending, c.uncounted)
		if !slices.Equal(kinds, c.kinds) || (reason == "") != (len(c.words) == 0) {
			t.Errorf("%s: kinds %v reason %q, want kinds %v and a reason exactly when owed", c.name, kinds, reason, c.kinds)
		}
		for _, word := range c.words {
			if !strings.Contains(reason, word) {
				t.Errorf("%s: reason %q does not name %q", c.name, reason, word)
			}
		}
	}
}

// TestIdentifierKeptCountRowsCompareByValue holds a B-to-H comparison of the rows the kept backlink
// counts' worker writes in two windows: the rows pass equal with each side's storage identity
// paired one to one and counted_at inside each side's window; a count or a delta changed on H, a
// storage of B paired with two of H, and another definition each fail, named by their place.
func TestIdentifierKeptCountRowsCompareByValue(t *testing.T) {
	t.Parallel()
	row := func(ask, storage, count, definition string, win identifierTimeWindow) r4TableRow {
		key := "target_kind=ask,target_id=" + ask
		return wtobFxRow(key, "added", nil, map[string]any{
			"target_kind": "ask", "target_id": ask, "definition": definition, "storage": storage, "count": json.Number(count),
			"keys": []any{"a ada"}, "deltas": []any{json.Number("1")}, "counted_at": win.Start.Add(time.Second).Format(time.RFC3339Nano)})
	}
	const askA, askB = "0b6f1e52-7c3a-4d8e-9f10-2a3b4c5d6e7f", "1c7a2f63-8d4b-4e9f-a021-3b4c5d6e7f80"
	compare := func(left, right []r4TableRow) identifierComparisonResult {
		l := wtobFxNeutral(wtobFxDelta(wtobFxLWin, map[string][]r4TableRow{"backlink_counts": left}, nil, nil), nil)
		r := wtobFxNeutral(wtobFxDelta(wtobFxRWin, map[string][]r4TableRow{"backlink_counts": right}, nil, nil), nil)
		return compareIdentifierAnswersUnrecorded(l, r, identifierComparisonConfig{Mode: compareBToH, IDBinder: newIdentifierIDBinder()})
	}
	both := func(storage string, win identifierTimeWindow) []r4TableRow {
		return []r4TableRow{row(askA, storage, "2", "def", win), row(askB, storage, "0", "def", win)}
	}
	res := compare(both("storage-of-B", wtobFxLWin), both("storage-of-H", wtobFxRWin))
	if !res.Equal {
		t.Fatalf("two windows' counts, each under its own storage, must compare equal: %v", res.Differences)
	}
	if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Kind == "storage-identity" }) {
		t.Errorf("the comparison must record the storage identity's binding, got %+v", res.Bindings)
	}
	for _, c := range []struct {
		name, want string
		right      []r4TableRow
	}{
		{"a count changed on H", "after.count", []r4TableRow{row(askA, "storage-of-H", "3", "def", wtobFxRWin), row(askB, "storage-of-H", "0", "def", wtobFxRWin)}},
		{"a storage of B paired with two of H", "after.storage is not one storage identity of each side, paired one to one",
			[]r4TableRow{row(askA, "storage-of-H", "2", "def", wtobFxRWin), row(askB, "another-storage-of-H", "0", "def", wtobFxRWin)}},
		{"another definition on H", "after.definition", []r4TableRow{row(askA, "storage-of-H", "2", "other", wtobFxRWin), row(askB, "storage-of-H", "0", "def", wtobFxRWin)}},
	} {
		res := compare(both("storage-of-B", wtobFxLWin), c.right)
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, c.want) }) {
			t.Errorf("%s must fail naming %q: %v", c.name, c.want, res.Differences)
		}
	}
	changedDelta := both("storage-of-H", wtobFxRWin)
	changedDelta[0].Columns["after"].(map[string]any)["deltas"] = []any{json.Number("2")}
	if res := compare(both("storage-of-B", wtobFxLWin), changedDelta); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "after.deltas") }) {
		t.Errorf("a delta changed on H must fail at its deltas: %v", res.Differences)
	}
}

// TestIdentifierCIPositionHoldsTheQuietWatch holds identifierCIPositionViolations to what a 298a7f84
// or H process's CI intake writes with no CI message on the stream: its row's behind_since moving
// forward inside the window, an unchanged row, and the row's insert at a first bind inside the
// window pass. Each other write fails, named: another column, consumer_created or stream_epoch
// moving, behind_since moving backwards or past the window, a second row, a row of another durable,
// a delete, and an insert stamped before the window.
func TestIdentifierCIPositionHoldsTheQuietWatch(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	window := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	at := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339Nano) }
	row := func(behind string, change func(map[string]any)) map[string]map[string]any {
		r := map[string]any{"durable": identifierCIPositionDurable, "worker": json.Number("0"), "behind_since": behind, "consumer_created": json.Number("1766480000000000"),
			"stream_epoch": json.Number("1766480000000001"), "fetched_seq": json.Number("0"), "last_applied_seq": json.Number("0"), "last_commit_at": at(-time.Hour)}
		if change != nil {
			change(r)
		}
		return map[string]map[string]any{identifierCIPositionDurable + " 0": r}
	}
	before := row(at(-5*time.Second), nil)
	for _, c := range []struct {
		name          string
		before, after map[string]map[string]any
		want          string
	}{
		{"a quiet watch", before, row(at(time.Second), nil), ""},
		{"no watch in the window", before, before, ""},
		{"the first bind's insert inside the window", nil, row(at(time.Second), func(r map[string]any) { r["last_commit_at"] = at(500 * time.Millisecond) }), ""},
		{"another column", before, row(at(time.Second), func(r map[string]any) { r["fetched_seq"] = json.Number("3") }), "changed fetched_seq from 0 to 3"},
		{"the durable made again", before, row(at(time.Second), func(r map[string]any) { r["consumer_created"] = json.Number("1766480009000000") }),
			"changed consumer_created from 1766480000000000 to 1766480009000000, where a quiet watch moves behind_since alone, a durable or stream made again"},
		{"the stream made again", before, row(at(time.Second), func(r map[string]any) { r["stream_epoch"] = json.Number("1766480009000001") }), "a durable or stream made again"},
		{"behind_since backwards", before, row(at(-10*time.Second), nil), "moved behind_since from"},
		{"behind_since past the window", before, row(at(3*time.Second), nil), "moved behind_since from"},
		{"a second row", before, func() map[string]map[string]any {
			rows := row(at(time.Second), nil)
			second := maps.Clone(rows[identifierCIPositionDurable+" 0"])
			second["worker"] = json.Number("1")
			rows[identifierCIPositionDurable+" 1"] = second
			return rows
		}(), "is no row of the CI intake's durable dispatch-ci at worker 0"},
		{"a row of another durable", nil, map[string]map[string]any{"other 0": {"durable": "other", "worker": json.Number("0")}}, "is no row of the CI intake's durable"},
		{"a delete", before, nil, "was deleted, which no statement of the CI intake does"},
		{"an insert stamped before the window", nil, row(at(time.Second), nil), "was inserted with last_commit_at"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := identifierCIPositionViolations(c.before, c.after, window)
			if c.want == "" {
				if len(got) != 0 {
					t.Errorf("violations=%q, want none", got)
				}
				return
			}
			if !slices.ContainsFunc(got, func(v string) bool { return strings.Contains(v, c.want) }) {
				t.Errorf("violations=%q, want one naming %q", got, c.want)
			}
		})
	}
}
