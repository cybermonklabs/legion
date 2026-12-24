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

const identifierKeptCountsOwedQuery = `SELECT (SELECT count(*) FROM backlink_marks), (SELECT count(*) FROM backlink_pending),
	(SELECT count(*) FROM asks a WHERE NOT EXISTS (SELECT FROM backlink_counts c WHERE c.target_kind = 'ask' AND c.target_id = a.id::text))`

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

var identifierKeylessComparedTables = map[string]bool{"legion_reads": true}

const compareBeforeAfter identifierComparisonMode = "before-after"

type identifierTableFingerprint struct {
	Rows     int64
	Versions string
	Images   string
}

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

		query := fmt.Sprintf(`SELECT row_to_json(r)::text, NULL::text, r.xmin::text FROM %s r ORDER BY 1`, tbl)
		if tbl == "artifact_versions" && !readOnly[tbl] {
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

func identifierReadXact(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var snap string
	if err := pool.QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&snap); err != nil {
		return "", fmt.Errorf("read the transaction snapshot: %w", err)
	}
	return snap, nil
}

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

type identifierDecisionBlock struct {
	RefKey, IssueKey string
	Held             bool
}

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

const identifierGuardedTable = `c.relkind IN ('r', 'p') AND NOT c.relispartition`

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

type identifierDocRows struct {
	Updates map[string]map[int64]string
	Owed    map[string]bool
}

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

type identifierCompactionLanding struct{ Table, Line string }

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

type identifierProjectPartition struct {
	Table       string
	Attached    bool
	DefaultRows int64
}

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

const identifierPartitionBound = 2*time.Minute + 30*time.Second

func identifierPartitionsMissing(partitions map[string]identifierProjectPartition) []string {
	var missing []string
	for _, key := range slices.Sorted(maps.Keys(partitions)) {
		if !partitions[key].Attached {
			missing = append(missing, key)
		}
	}
	return missing
}

type identifierPartitionSettle struct {
	Missing int
	Ensured bool
	Waited  time.Duration
}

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

var identifierOwnRowTables = map[string]bool{"duty_holds": true, "duty_passes": true, "server_processes": true}

var identifierOwnRequestTables = map[string]bool{"dpop_proofs": true, "agent_tokens": true, "agent_read_tokens": true, "people": true, "session_owners": true}

type identifierBrokerTie struct{ Session, Login string }

var (
	identifierBrokerTiesMu sync.Mutex
	identifierBrokerTies   = map[string]identifierBrokerTie{}
)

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

func identifierBrokerTieOf(token string) identifierBrokerTie {
	if token == "" {
		return identifierBrokerTie{}
	}
	identifierBrokerTiesMu.Lock()
	defer identifierBrokerTiesMu.Unlock()
	return identifierBrokerTies[sha256HexString(token)]
}

var identifierSignInRefreshColumns = []string{"confirmed_at", "refresh_token"}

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

func identifierImageSQL(table, key string) string {
	fields := fmt.Sprintf(`'rows', coalesce(json_object_agg(%[1]s, row_to_json(r) ORDER BY %[1]s), '{}'::json)`, key)
	if table == "event_horizon" {
		fields += `, 'log_max', (SELECT max(e.id) FROM public.events e)` +
			`, 'safe_created_at', coalesce(json_object_agg(r.id::text, (SELECT e.created_at FROM public.events e WHERE e.id = r.safe)), '{}'::json)`
	}
	return "json_build_object(" + fields + ")::text"
}

func identifierDecodeImage(raw string) (*identifierTableImage, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var image identifierTableImage
	if err := decoder.Decode(&image); err != nil {
		return nil, err
	}
	return &image, nil
}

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

func identifierSnapshotImage(snap identifierEffectSnapshot, table string) (*identifierTableImage, error) {
	fingerprint, ok := snap.Unlisted[table]
	if !ok || fingerprint.Images == "" {
		return nil, fmt.Errorf("the snapshot holds no image of table %s", table)
	}
	return identifierDecodeImage(fingerprint.Images)
}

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

var identifierRelayRenewalTables = map[string]bool{"comment_deliveries": true, "message_deliveries": true, "delivery_intents": true}

type identifierRelayRow struct {
	table, key    string
	before, after map[string]any
}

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

const identifierRelayHold = "dispatch-outbox"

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

const identifierCIPositionDurable = "dispatch-ci"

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

var (
	identifierPresentedMu  sync.Mutex
	identifierDatabaseOf   = map[string]string{}
	identifierPresentedTo  = map[string][]identifierPresentation{}
	identifierHorizonFloor = map[string]int64{}
	identifierTableHeld    = map[string]bool{}
)

func identifierDatabaseKey(databaseURL string) string {
	return sha256HexString(databaseURL)[:16]
}

func identifierServesDatabase(origin, databaseURL string) {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	identifierDatabaseOf[strings.TrimSuffix(origin, "/")] = identifierDatabaseKey(databaseURL)
}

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

type identifierAccessSpan struct {
	Before, Window, After []identifierPresentation
	LinesBefore, Lines    []identifierAccessLine
}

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

func identifierAccessMarkOf(databaseURL string) (presented int, at []int) {
	database := identifierDatabaseKey(databaseURL)
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	return len(identifierPresentedTo[database]), identifierAccessOffsetsLocked(database)
}

func identifierPresentedCount(databaseURL string) int {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	return len(identifierPresentedTo[identifierDatabaseKey(databaseURL)])
}

func identifierPresentedSince(databaseURL string, from int) []identifierPresentation {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	ledger := identifierPresentedTo[identifierDatabaseKey(databaseURL)]
	if from > len(ledger) {
		return nil
	}
	return slices.Clone(ledger[from:])
}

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

func identifierSnapshotColumn(raw json.RawMessage) any {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(raw)
	}
	return value
}

const (
	identifierProofRetention  = time.Minute
	identifierProofAcceptance = time.Second + time.Minute
)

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

func identifierSignInRefreshProblems(row, next map[string]any, moved []string, span identifierAccessSpan, window identifierTimeWindow) []string {
	var problems []string
	for _, column := range moved {
		if !slices.Contains(identifierSignInRefreshColumns, column) {
			problems = append(problems, fmt.Sprintf("changed %s, which a sign-in refresh does not write", column))
		}
	}
	return append(problems, identifierSignInRefreshFailures(row, next, moved, span, window)...)
}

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

const identifierTokenUseGap = time.Minute

const identifierTokenLifetimeEnd = `to_jsonb(r.created_at + interval '90 days') #>> '{}'`

const identifierIdentityCacheTTL = 5 * time.Second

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

type identifierAccessLine struct {
	UserAgent, CallerKind, Caller, Credential string
}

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

func identifierAccessOffsetsLocked(database string) []int {
	outputs := identifierLaunches[database]
	at := make([]int, len(outputs))
	for i, output := range outputs {
		at[i] = output.Len()
	}
	return at
}

const identifierAccessLineBound = 5 * time.Second

func identifierAwait(bound time.Duration, arrived func() bool) bool {
	deadline := time.Now().Add(bound)
	var came bool
	_ = testwait.InHelper("identifierAwait", "the awaited fact, or "+bound.String()+" to pass", func() bool {
		came = arrived()
		return came || !time.Now().Before(deadline)
	})
	return came
}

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

type identifierAccessCount struct {
	tied                    []identifierAccessLine
	counted                 []identifierPresentation
	inFlight, window, after int
}

func (c identifierAccessCount) want() int { return c.inFlight + c.window + c.after }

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

func identifierAccessNamesOwner(line identifierAccessLine, owner string) bool {
	return owner != "" && ((line.CallerKind == "token" && line.Caller == owner) || line.Credential == "token:"+owner)
}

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

func identifierProofHTU(htu string) string {
	parsed, err := url.Parse(htu)
	if err != nil {
		return htu
	}
	parsed.RawQuery, parsed.ForceQuery, parsed.Fragment, parsed.RawFragment = "", false, "", ""
	return parsed.String()
}

func identifierHorizonSafe(image *identifierTableImage) (int64, bool) {
	row, ok := image.Rows["1"]
	if !ok {
		return 0, false
	}
	safe, err := strconv.ParseInt(fmt.Sprint(row["safe"]), 10, 64)
	return safe, err == nil
}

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

func identifierEventHorizonMayHoldNoRow(image *identifierTableImage) bool {
	return !image.Held
}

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

func identifierEventHorizonRefusal(before, after identifierEffectSnapshot) []string {
	old, errOld := identifierSnapshotImage(before, "event_horizon")
	next, errNext := identifierSnapshotImage(after, "event_horizon")
	if errOld != nil || errNext != nil {
		return nil
	}
	return identifierEventHorizonRefusalViolations(old, next)
}

var identifierImageKeyColumn = map[string]string{
	"duty_holds":                "name",
	"duty_passes":               "lease",
	"server_processes":          "instance",
	"event_horizon":             "id",
	"search_text_versions_fill": "id",
	"issue_facts_cursor":        "name",
}

func identifierRowsByColumn(rows map[string]map[string]any, column string) map[string]map[string]any {
	out := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		out[fmt.Sprint(row[column])] = row
	}
	return out
}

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

var identifierCursorTables = map[string]bool{"search_text_versions_fill": true, "issue_facts_cursor": true}

var identifierFactsCursorRows = []string{"events", "legion_observations", "legion_observations_ahead", "delivery_changes", "stamped_builds_roll"}

var identifierCursorColumns = map[string][]string{
	"search_text_versions_fill": {"event_id", "event_at", "reach", "holder", "rules", "updated_at"},
	"issue_facts_cursor":        {"position", "at", "updated_at"},
}

const identifierFillRulesVersion = 2

var identifierFactsStampedOnRead = map[string]bool{"legion_observations": true, "delivery_changes": true}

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

func identifierCursorBound(horizon *identifierTableImage) int64 {
	if horizon == nil || horizon.LogMax == nil {
		return 0
	}
	bound, _ := horizon.LogMax.Int64()
	return bound
}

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

const (
	identifierSuggestionSettle    = time.Minute
	identifierSuggestionPassGrace = time.Minute + 5*time.Second
)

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

func r4OnePassIn(output, lease string) error {
	if passes := r4LeasedPassesIn(output, lease); passes != 1 {
		return fmt.Errorf("the process logged %d %s passes in the window, want exactly one", passes, lease)
	}
	return nil
}

func identifierFixtureRenewalDue(renewedAt, lastSentAt time.Time) bool {
	return !renewedAt.After(lastSentAt)
}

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

const identifierWindowMargin = 100 * time.Millisecond

func identifierFixtureRenewalClearance(renewedAt, now time.Time) time.Duration {
	if renewedAt.IsZero() {
		return 0
	}
	return max(0, renewedAt.Add(identifierWindowMargin+time.Millisecond).Sub(now))
}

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

var identifierOwnHolds = map[string]time.Duration{
	"dispatch-outbox":                     6 * time.Second,
	"search-text-versions-fill":           15 * time.Second,
	"delivery-intake-delivery-events":     15 * time.Second,
	"delivery-intake-delivery-jobs":       15 * time.Second,
	"delivery-intake-legion-state-events": 15 * time.Second,
	"dispatch-ci-record-watch":            15 * time.Second,
	"delivery-intake-dispatch-ci":         15 * time.Second,
}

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

type identifierOwnRows struct {
	Instances         map[string]bool
	Holders           map[string]bool
	Processes         []identifierStackProcess
	Stopped, Launched []identifierStackProcess
	UnnamedLive       []string
}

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

type identifierStackProcess struct {
	Instance                 string
	Registered, Deregistered time.Time
	Holders                  map[string]string
	Took                     map[string]bool
	IntakeTakes              map[string][]time.Time
}

var (
	identifierProcessLogLine = regexp.MustCompile(`^\s*time=(\S+) level=\S+ msg="((?:[^"\\]|\\.)*)"(.*)$`)
	identifierProcessLogAttr = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)
)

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
			hold := "delivery-intake-" + attrs["durable"]
			process.Took[hold] = true
			process.IntakeTakes[hold] = append(process.IntakeTakes[hold], at)
		}
	}
	return process
}

func (p identifierStackProcess) identifierHoldsAs(name, holder string) bool {
	if logged, ok := p.Holders[name]; ok {
		return logged == holder
	}
	return p.Took[name]
}

func identifierInsideWindow(at time.Time, window identifierTimeWindow) bool {
	return !at.IsZero() && !at.Before(window.Start.Truncate(time.Millisecond)) && !at.After(window.End)
}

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

func identifierHoldLogsHolder(name string) bool {
	return name == "dispatch-outbox" || name == "search-text-versions-fill"
}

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

const identifierProcessChangesTable = "own_process_changes"

func identifierProcessChangeRows(changes []string) []r4TableRow {
	rows := make([]r4TableRow, 0, len(changes))
	for _, change := range changes {
		rows = append(rows, r4TableRow{Key: change, Columns: map[string]any{"operation": "added", "after": map[string]any{"change": change}}})
	}
	return rows
}

const identifierPartitionChangesTable = "partition:"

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

type identifierLaunchOutput interface {
	String() string
	Len() int
}

var identifierLaunches = map[string][]identifierLaunchOutput{}

func identifierRecordLaunch(databaseURL string, output identifierLaunchOutput) {
	identifierPresentedMu.Lock()
	defer identifierPresentedMu.Unlock()
	key := identifierDatabaseKey(databaseURL)
	identifierLaunches[key] = append(identifierLaunches[key], output)
}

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

const (
	identifierCompactMinRows    = 16
	identifierCompactMaxTailAge = 15 * time.Minute
	identifierCompactTail       = 2 * time.Minute
	identifierCompactionGrace   = time.Minute
	identifierCompactionSlack   = time.Second
)

const (
	identifierRoomIdleTimeout = time.Minute
	identifierRoomIdleSweep   = 30 * time.Second
)

const identifierRoomEvictionSlack = 5 * time.Second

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

func identifierCompactionToNote(doc identifierCompactionDoc, lead time.Duration) bool {
	if doc.Noted || doc.Unfoldable {
		return false
	}
	return doc.DueIn <= 0 || (!doc.Written && doc.DueIn <= lead+identifierCompactTail)
}

func identifierCompactionCompactsIn(doc identifierCompactionDoc) (in time.Duration, ok bool) {
	in, _, ok = identifierNextCompaction(doc)
	return in, ok
}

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

type identifierFixtureTokenRow struct{ Table, ID string }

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
