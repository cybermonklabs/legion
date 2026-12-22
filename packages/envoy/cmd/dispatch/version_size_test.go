package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The environment of TestHundredSmallEditsAddATenthOfTheVersionTextBytes, each with its default
// beside it in the test: the bytes of the primary document's prose, the uploads that each replace
// one six-letter word of it, and the versions of equal text in the second document's run.
const (
	versionSizeBytesEnv = "VERSION_SIZE_BYTES"
	versionSizeEditsEnv = "VERSION_SIZE_EDITS"
	versionSizeRunEnv   = "VERSION_SIZE_RUN"
)

// versionTextRelations are the relations whose sizes, less the stored bytes of the versions'
// search vectors, are the storage of version text: artifact_versions, the table of the versions'
// forms, and the version pass's two tables. versionOtherRelations are the other tables a version
// writes, once every deferred writer has processed it. Each is measured where it exists.
var (
	versionTextRelations  = []string{"artifact_versions", "artifact_version_forms", "artifact_version_pass_owed", "artifact_version_pass_sweep"}
	versionOtherRelations = []string{"text_trees", "document_block_texts", "search_text_versions", "document_search"}
)

// versionSizePoll is the pace of the wait for a version's deferred writers: each reading is three
// statements, too costly to ask a hundred times a second beside the server the test measures.
const versionSizePoll = 200 * time.Millisecond

// versionWritesSettle is how long the rows-written counters of versionOtherRelations must stand
// unchanged before a measure reads them. A backend of the server flushes its counters to the
// cumulative statistics once it has been idle for PGSTAT_IDLE_INTERVAL, 10 s (Postgres's
// src/include/pgstat.h), and pg_stat_force_next_flush() reaches only the backend that calls it.
const versionWritesSettle = 11 * time.Second

// TestHundredSmallEditsAddATenthOfTheVersionTextBytes measures what small edits of a large
// document add to the storage of version text and to each other table a version writes. It starts
// this commit's server, makes an issue whose primary document holds VERSION_SIZE_BYTES (default
// 1,000,000) bytes of generated prose, and uploads VERSION_SIZE_EDITS (default 100) versions of it,
// each naming its base and replacing one six-letter word with another. After the seed and after
// each upload it waits until every deferred writer has processed the newest version and vacuums
// each measured relation. Each measure first runs VACUUM FULL on each measured relation, so a size
// counts the rows a relation holds and their indexes, not the free space the order of the writes
// left. It logs one `version size:` line for each relation and each column sum before the uploads
// and after them, and what the uploads added: the bytes of the version text storage, the vectors
// and each other relation, and the rows inserted, updated and deleted in each other relation,
// which VACUUM FULL would otherwise hide. The pass condition compares what the uploads added at
// this commit with what they added at the merge base, from a run of this file at each.
//
// Its subtests assert that a save of unchanged text stores no second body, and that a run of
// VERSION_SIZE_RUN (default 300) versions of equal text stores one body, whose middle version reads
// back through artifact_version_text in one step past the run.
func TestHundredSmallEditsAddATenthOfTheVersionTextBytes(t *testing.T) {
	t.Parallel()
	size := versionSizeKnob(t, versionSizeBytesEnv, 1_000_000, 1_000)
	edits := versionSizeKnob(t, versionSizeEditsEnv, 100, 1)
	// Four versions or more leave a member between the run's middle version and its highest, whose
	// delta the run's read breaks.
	run := versionSizeKnob(t, versionSizeRunEnv, 300, 4)
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_HOOKS":                 "1",
		"DISPATCH_TEST_VERSION_PASS_INTERVAL": "200ms",
		// The display-tree fill ticks once an hour, so no wait could follow it; it keys its rows by
		// the text's SHA-256, which no version write here changes.
		"DISPATCH_TEXT_TREE_FILL": "off",
	}})
	process.waitHealthy(t)
	rig := newVersionSizeRig(t, database, process)
	process.createProject(t, "SIZE", "Version size")

	began := time.Now()
	prose := versionSizeProse(1, size)
	key, spec := process.createIssueIn(t, "SIZE", "One document near the size limit", prose)
	if spec == "" {
		t.Fatalf("the issue %s answered no primary document", key)
	}
	rig.issue = key
	rig.settle(t, spec, 1)
	t.Logf("the seed of %d bytes of prose, stored as %d bytes, and its writers took %v",
		len(prose), len(rig.text(t, spec).Markdown), time.Since(began).Round(time.Millisecond))
	before := rig.measure(t, "before")

	began = time.Now()
	for edit := range edits {
		current := rig.text(t, spec)
		edited := sixLetterEdit(t, current.Markdown, edit, edits)
		if _, number := rig.upload(t, "spec.md", edited, current.Token); number != edit+2 {
			t.Fatalf("upload %d of the primary document wrote version %d, want %d", edit+1, number, edit+2)
		}
		rig.settle(t, spec, edit+2)
	}
	took := time.Since(began)
	t.Logf("%d uploads and their writers took %v, %v each", edits, took.Round(time.Millisecond), (took / time.Duration(edits)).Round(time.Millisecond))
	after := rig.measure(t, "after")
	rig.compare(t, before, after)
	t.Logf("version size: after the primary document's %d versions, %d hold markdown", edits+1, rig.wholeRows(t, spec))

	t.Run("an unchanged save stores no second body", func(t *testing.T) {
		newest := edits + 1
		whole := rig.wholeRows(t, spec)
		if number := rig.nameVersion(t, spec); number != newest+1 {
			t.Fatalf("the named save of the primary document wrote version %d, want %d", number, newest+1)
		}
		rig.await(t, spec, newest+1)
		if saved := rig.wholeRows(t, spec); saved > whole {
			t.Errorf("a named save of version %d's unchanged text left %d of the primary document's versions holding markdown, where %d did before it: the save stored a second body",
				newest, saved, whole)
		} else {
			t.Logf("a named save of version %d's unchanged text left %d versions holding markdown, as before it", newest, saved)
		}
	})

	t.Run("a run of 300 equal versions stores one body", func(t *testing.T) {
		began := time.Now()
		document, first := rig.upload(t, "run.md", versionSizeProse(2, 2_000), "")
		_, second := rig.upload(t, "run.md", versionSizeProse(3, 2_000), rig.text(t, document).Token)
		if first != 1 || second != 2 {
			t.Fatalf("the run's document's two uploads wrote versions %d and %d, want 1 and 2", first, second)
		}
		equal := rig.text(t, document)
		if equal.Unsettled || equal.Version != second {
			t.Fatalf("the run's document reads back as version %d (unsettled %v) after its upload of version %d", equal.Version, equal.Unsettled, second)
		}
		top := second + run - 1
		for want := second + 1; want <= top; want++ {
			if number := rig.nameVersion(t, document); number != want {
				t.Fatalf("named save %d of the run's document wrote version %d, want %d", want-second, number, want)
			}
		}
		_, newest := rig.upload(t, "run.md", versionSizeProse(4, 2_000), rig.text(t, document).Token)
		if newest != top+1 {
			t.Fatalf("the upload after the run wrote version %d, want %d", newest, top+1)
		}
		rig.await(t, document, newest)
		t.Logf("the run's %d writes and their writers took %v", run+2, time.Since(began).Round(time.Millisecond))

		ctx := t.Context()
		holding, err := versionNumbers(ctx, database, `
			select number from artifact_versions
			where artifact_id = $1::uuid and number between $2 and $3 and markdown is not null
			order by number`, document, second, top-1)
		if err != nil {
			t.Fatalf("read which versions of the run hold markdown: %v", err)
		}
		if len(holding) > 0 {
			t.Fatalf("%d of the run's versions below its highest, %d, hold markdown, want none: %s", len(holding), top, abbreviatedNumbers(holding))
		}
		malformed, err := versionNumbers(ctx, database, `
			select v.number from artifact_versions v
			left join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1::uuid and v.number between $2 and $3
			  and (f.delta is distinct from jsonb_build_array(jsonb_build_array(0, f.text_length)) or f.delta_base is distinct from $4)
			order by v.number`, document, second, top-1, top)
		if err != nil {
			t.Fatalf("read the form rows of the run's versions: %v", err)
		}
		if len(malformed) > 0 {
			t.Errorf("%d of the run's versions below its highest have no form row whose delta is [[0, text_length]] and whose delta_base is the run's highest version, %d: %s",
				len(malformed), top, abbreviatedNumbers(malformed))
		}

		middle := second + (run-1)/2
		read, elapsed, err := readThroughBrokenMembers(ctx, database, document, middle, top)
		if err != nil {
			t.Fatalf("read version %d of the run through artifact_version_text with the deltas of versions %d to %d broken: %v", middle, middle+1, top-1, err)
		}
		if read != equal.Markdown {
			t.Errorf("version %d of the run, read through artifact_version_text with the deltas of versions %d to %d broken, holds %d bytes that differ from the run's text of %d bytes",
				middle, middle+1, top-1, len(read), len(equal.Markdown))
		} else {
			t.Logf("version %d of the run reads back as the run's text through artifact_version_text in %v, with the deltas of versions %d to %d broken",
				middle, elapsed.Round(time.Microsecond), middle+1, top-1)
		}
	})
}

// versionSizeKnob is the whole number the environment variable name holds, at least least, or value
// where it is unset.
func versionSizeKnob(t *testing.T, name string, value, least int) int {
	t.Helper()
	text, set := os.LookupEnv(name)
	if !set {
		return value
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < least {
		t.Fatalf("%s=%q: want a whole number of at least %d", name, text, least)
	}
	return number
}

// versionSizeRig is the server the size test writes through, the issue it writes on, its
// database, and the measured relations that database holds (versionTextRelations and
// versionOtherRelations), in their order.
type versionSizeRig struct {
	database  *store.Store
	process   *dispatchProcess
	issue     string
	relations []string
	exists    map[string]bool
}

func newVersionSizeRig(t *testing.T, database *store.Store, process *dispatchProcess) *versionSizeRig {
	t.Helper()
	rig := &versionSizeRig{database: database, process: process, exists: map[string]bool{}}
	for _, relation := range append(append([]string{}, versionTextRelations...), versionOtherRelations...) {
		var exists bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.' || $1) is not null`, relation).Scan(&exists); err != nil {
			t.Fatalf("look up the relation %s: %v", relation, err)
		}
		if exists {
			rig.relations = append(rig.relations, relation)
			rig.exists[relation] = true
		}
	}
	return rig
}

// versionText is what GET /api/v1/artifacts/{id}/text answers of a document, read with no
// Dispatch-Trees header, so the read stores no display tree.
type versionText struct {
	Markdown  string `json:"markdown"`
	Token     string `json:"token"`
	Version   int    `json:"version"`
	Unsettled bool   `json:"unsettled"`
}

func (r *versionSizeRig) text(t *testing.T, artifactID string) versionText {
	t.Helper()
	var text versionText
	if err := json.Unmarshal(r.process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", http.StatusOK), &text); err != nil || text.Token == "" {
		t.Fatalf("read the text of %s: %v", artifactID, err)
	}
	return text
}

// upload stores content under name on the issue (POST /api/v1/issues/{key}/artifacts), naming
// base, the token of the version it replaces, where base is set, and answers the document's id and
// the version it wrote.
func (r *versionSizeRig) upload(t *testing.T, name, content, base string) (string, int) {
	t.Helper()
	body := map[string]any{"name": name, "content": content, "summary": "version size"}
	if base != "" {
		body["precondition"] = map[string]string{"document": base}
	}
	answer := r.process.call(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/artifacts", jsonBody(t, body), http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" || uploaded.Version.Number == 0 {
		t.Fatalf("the upload of %s answered no document and version: %v: %.300s", name, err, answer)
	}
	return uploaded.Artifact.ID, uploaded.Version.Number
}

// nameVersion names the document's live text as a new version (POST /api/v1/artifacts/{id}/versions),
// whatever it holds, and answers the version it wrote.
func (r *versionSizeRig) nameVersion(t *testing.T, artifactID string) int {
	t.Helper()
	answer := r.process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions", `{"summary":"version size"}`, http.StatusCreated)
	var named struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &named); err != nil || named.Number == 0 {
		t.Fatalf("the named save of %s answered no version: %v: %.300s", artifactID, err, answer)
	}
	return named.Number
}

// await waits until every deferred writer of a version write has processed version number of the
// document, its newest: the keyword fill's cursor has reached the newest event written by then,
// the block index (document_block_versions) and document_search stand at that version, and, where
// the version pass's tables exist, the document has no owed mark and the sweep has finished.
func (r *versionSizeRig) await(t *testing.T, artifactID string, number int) {
	t.Helper()
	ctx := t.Context()
	var event int64
	if err := r.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&event); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	pass := r.exists["artifact_version_pass_owed"]
	what := fmt.Sprintf("the deferred writers to process version %d of %s and event %d (the keyword fill's cursor, the block index's version, document_search's number, and the version pass's owed mark and sweep)",
		number, artifactID, event)
	testwait.UntilPolling(t, versionSizePoll, what, func() (string, bool) {
		cursor := textversionstest.Cursor(t, r.database)
		var blocks, search int
		if err := r.database.Pool.QueryRow(ctx, `
			select coalesce((select version from document_block_versions where artifact_id = $1::uuid), 0),
			       coalesce((select number from document_search where artifact_id = $1::uuid), 0)`, artifactID).Scan(&blocks, &search); err != nil {
			t.Fatalf("read the block index's version and document_search's number of %s: %v", artifactID, err)
		}
		reading := fmt.Sprintf("keyword fill cursor %d, block index at version %d, document_search at version %d", cursor, blocks, search)
		done := cursor >= event && blocks == number && search == number
		if pass {
			var owed, swept bool
			if err := r.database.Pool.QueryRow(ctx, `
				select exists (select from artifact_version_pass_owed where artifact_id = $1::uuid),
				       coalesce((select finished_at is not null from artifact_version_pass_sweep), false)`, artifactID).Scan(&owed, &swept); err != nil {
				t.Fatalf("read the version pass's owed mark of %s and its sweep: %v", artifactID, err)
			}
			reading += fmt.Sprintf(", owed mark %v, sweep finished %v", owed, swept)
			done = done && !owed && swept
		}
		return reading, done
	})
}

// settle waits for the version's deferred writers (await), then vacuums each measured relation.
func (r *versionSizeRig) settle(t *testing.T, artifactID string, number int) {
	t.Helper()
	r.await(t, artifactID, number)
	if _, err := r.database.Pool.Exec(t.Context(), "vacuum "+strings.Join(r.relations, ", ")); err != nil {
		t.Fatalf("vacuum %s: %v", strings.Join(r.relations, ", "), err)
	}
}

// versionSizes is one measure: pg_total_relation_size of each measured relation, the sum over its
// partitions for a partitioned one, the sums of pg_column_size over artifact_versions' search and
// markdown and over artifact_version_forms' delta, and the rows written to each of
// versionOtherRelations since the statistics began.
type versionSizes struct {
	relations                map[string]int64
	vectors, markdown, delta int64
	writes                   map[string]versionWrites
}

// versionWrites is the rows inserted, updated and deleted in one relation, its partitions summed,
// as pg_stat_user_tables counts them.
type versionWrites struct {
	inserted, updated, deleted int64
}

func (r *versionSizeRig) measure(t *testing.T, when string) versionSizes {
	t.Helper()
	ctx := t.Context()
	if _, err := r.database.Pool.Exec(ctx, "vacuum full "+strings.Join(r.relations, ", ")); err != nil {
		t.Fatalf("vacuum full %s: %v", strings.Join(r.relations, ", "), err)
	}
	sizes := versionSizes{relations: map[string]int64{}, writes: r.writes(t)}
	for _, relation := range versionOtherRelations {
		if w, ok := sizes.writes[relation]; ok {
			t.Logf("version size: %s %s rows inserted %d, updated %d, deleted %d (pg_stat_user_tables)", when, relation, w.inserted, w.updated, w.deleted)
		}
	}
	for _, relation := range r.relations {
		// pg_partition_tree lists no row for a table that is not partitioned, and a partitioned
		// table's own size is none of its partitions'.
		var bytes int64
		if err := r.database.Pool.QueryRow(ctx, `
			with measured (relation) as (select to_regclass('public.' || $1))
			select coalesce((select sum(pg_total_relation_size(tree.relid)) from measured, pg_partition_tree(measured.relation) tree),
			                (select pg_total_relation_size(relation) from measured))::bigint`,
			relation).Scan(&bytes); err != nil {
			t.Fatalf("measure %s: %v", relation, err)
		}
		sizes.relations[relation] = bytes
		t.Logf("version size: %s %s %d bytes", when, relation, bytes)
	}
	if err := r.database.Pool.QueryRow(ctx, `
		select coalesce(sum(pg_column_size(search)), 0)::bigint, coalesce(sum(pg_column_size(markdown)), 0)::bigint from artifact_versions`).Scan(&sizes.vectors, &sizes.markdown); err != nil {
		t.Fatalf("measure the vectors and the markdown of artifact_versions: %v", err)
	}
	t.Logf("version size: %s artifact_versions.search %d bytes (pg_column_size summed)", when, sizes.vectors)
	t.Logf("version size: %s artifact_versions.markdown %d bytes (pg_column_size summed)", when, sizes.markdown)
	if r.exists["artifact_version_forms"] {
		if err := r.database.Pool.QueryRow(ctx, `select coalesce(sum(pg_column_size(delta)), 0)::bigint from artifact_version_forms`).Scan(&sizes.delta); err != nil {
			t.Fatalf("measure the deltas of artifact_version_forms: %v", err)
		}
		t.Logf("version size: %s artifact_version_forms.delta %d bytes (pg_column_size summed)", when, sizes.delta)
	}
	return sizes
}

// writes reads the rows written to each of versionOtherRelations that exists, once the counters
// have stood unchanged for versionWritesSettle: the server's backends flush them on their own.
func (r *versionSizeRig) writes(t *testing.T) map[string]versionWrites {
	t.Helper()
	ctx := t.Context()
	read := func() map[string]versionWrites {
		if _, err := r.database.Pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the test connection's statistics: %v", err)
		}
		counts := map[string]versionWrites{}
		for _, relation := range versionOtherRelations {
			if !r.exists[relation] {
				continue
			}
			var w versionWrites
			if err := r.database.Pool.QueryRow(ctx, `
				with measured (relation) as (select to_regclass('public.' || $1))
				select coalesce(sum(s.n_tup_ins), 0)::bigint, coalesce(sum(s.n_tup_upd), 0)::bigint, coalesce(sum(s.n_tup_del), 0)::bigint
				  from pg_stat_user_tables s
				 where s.relid in (select tree.relid from measured, pg_partition_tree(measured.relation) tree
				                   union select relation from measured)`, relation).Scan(&w.inserted, &w.updated, &w.deleted); err != nil {
				t.Fatalf("read the rows written to %s: %v", relation, err)
			}
			counts[relation] = w
		}
		return counts
	}
	last, since := read(), time.Now()
	return testwait.UntilPolling(t, time.Second, "the rows-written counters of "+strings.Join(versionOtherRelations, ", ")+" to stand", func() (map[string]versionWrites, bool) {
		if counts := read(); !maps.Equal(counts, last) {
			last, since = counts, time.Now()
		}
		return last, time.Since(since) >= versionWritesSettle
	})
}

// compare logs what the uploads added between the two measures: the version text storage
// (versionTextRelations less the vectors), the vectors, and each of versionOtherRelations.
func (r *versionSizeRig) compare(t *testing.T, before, after versionSizes) {
	t.Helper()
	added := func(relation string) int64 { return after.relations[relation] - before.relations[relation] }
	vectors := after.vectors - before.vectors
	storage := -vectors
	var parts []string
	for _, relation := range versionTextRelations {
		if r.exists[relation] {
			storage += added(relation)
			parts = append(parts, fmt.Sprintf("%s %+d", relation, added(relation)))
		}
	}
	t.Logf("version size: added version text storage %d bytes (%s, less the vectors' %+d)", storage, strings.Join(parts, ", "), vectors)
	t.Logf("version size: added vectors %d bytes", vectors)
	for _, relation := range versionOtherRelations {
		if r.exists[relation] {
			t.Logf("version size: added %s %d bytes", relation, added(relation))
			b, a := before.writes[relation], after.writes[relation]
			t.Logf("version size: wrote %s rows: inserted %d, updated %d, deleted %d", relation,
				a.inserted-b.inserted, a.updated-b.updated, a.deleted-b.deleted)
		}
	}
}

// wholeRows is how many versions of the document hold markdown.
func (r *versionSizeRig) wholeRows(t *testing.T, artifactID string) int {
	t.Helper()
	var whole int
	if err := r.database.Pool.QueryRow(t.Context(),
		`select count(*) from artifact_versions where artifact_id = $1::uuid and markdown is not null`, artifactID).Scan(&whole); err != nil {
		t.Fatalf("count the versions of %s that hold markdown: %v", artifactID, err)
	}
	return whole
}

// versionNumbers is the version numbers query answers.
func versionNumbers(ctx context.Context, database *store.Store, query string, args ...any) ([]int, error) {
	rows, err := database.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var numbers []int
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			return nil, err
		}
		numbers = append(numbers, number)
	}
	return numbers, rows.Err()
}

// abbreviatedNumbers names the first ten of numbers and counts the rest.
func abbreviatedNumbers(numbers []int) string {
	shown := numbers[:min(len(numbers), 10)]
	text := strings.Trim(fmt.Sprint(shown), "[]")
	if len(numbers) > len(shown) {
		text += fmt.Sprintf(" and %d more", len(numbers)-len(shown))
	}
	return text
}

// readThroughBrokenMembers reads version middle of the document through artifact_version_text in a
// transaction that first sets the delta of every version between middle and top to "x", and rolls
// it back: a read that walks from middle through the versions above it meets a broken delta, and
// one that steps to top, the run's highest version, does not. It answers the text and the read's
// time.
func readThroughBrokenMembers(ctx context.Context, database *store.Store, artifactID string, middle, top int) (string, time.Duration, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `
		update artifact_version_forms f set delta = '"x"'::jsonb
		from artifact_versions v
		where f.version_id = v.id and v.artifact_id = $1::uuid and v.number > $2 and v.number < $3`, artifactID, middle, top); err != nil {
		return "", 0, fmt.Errorf("break the deltas: %w", err)
	}
	began := time.Now()
	var text string
	if err := tx.QueryRow(ctx, `select artifact_version_text($1::uuid, $2)`, artifactID, middle).Scan(&text); err != nil {
		return "", 0, err
	}
	return text, time.Since(began), nil
}

// versionSizeWords is the size test's word list, in the order of its Zipf ranks, the most common
// first. versionSizeSixLetterWords are the six-letter words an edit puts in place of another.
var (
	versionSizeWords = strings.Fields(`the of and to in is that for it as with on by this are be from at which each
		text store change version document stored server client record number before should reader writer
		page line word value table field order point state small large write read open close first last
		always branch commit parent review option series update column insert select notice latest length
		search vector minute second letter prefer remove public detail result listen ticket launch manual
		travel garden silver summer winter spring forest planet bridge castle harbor window pocket ladder
		archive balance capture default element feature history measure network payload pattern program
		question reference schedule sequence argument boundary compiler database migration operator`)
	versionSizeSixLetterWords = func() []string {
		var words []string
		for _, word := range versionSizeWords {
			if len(word) == 6 {
				words = append(words, word)
			}
		}
		return words
	}()
)

// versionSizeProse is at most size bytes of Markdown prose, drawn from seed alone: a title, then
// blocks until the next would pass size, each a paragraph of up to 400 bytes or, one time in ten
// each, a heading or a list of two to five sentences. Its words are versionSizeWords, which a Zipf
// law draws by rank. The server stores it as it is written.
func versionSizeProse(seed uint64, size int) string {
	rng := rand.New(rand.NewPCG(seed, 0))
	zipf := rand.NewZipf(rng, 1.1, 2.7, uint64(len(versionSizeWords)-1))
	phrase := func(n int) string {
		words := make([]string, n)
		for i := range words {
			words[i] = versionSizeWords[zipf.Uint64()]
		}
		words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
		return strings.Join(words, " ")
	}
	sentence := func() string { return phrase(6+rng.IntN(15)) + "." }
	var text strings.Builder
	text.WriteString("# " + phrase(3+rng.IntN(4)))
	// A list right after a list would join it as one loose list, which the server stores with a
	// blank line between its items, so a paragraph stands in for it.
	list := false
	for {
		var block string
		kind := rng.IntN(10)
		if kind == 1 && list {
			kind = 2
		}
		list = kind == 1
		switch kind {
		case 0:
			block = "## " + phrase(2+rng.IntN(4))
		case 1:
			items := make([]string, 2+rng.IntN(4))
			for i := range items {
				items[i] = "- " + sentence()
			}
			block = strings.Join(items, "\n")
		default:
			limit := 120 + rng.IntN(281)
			paragraph := sentence()
			for next := sentence(); len(paragraph)+1+len(next) <= limit; next = sentence() {
				paragraph += " " + next
			}
			block = paragraph
		}
		if text.Len()+2+len(block) > size {
			return text.String()
		}
		text.WriteString("\n\n" + block)
	}
}

// sixLetterEdit is text with one lowercase six-letter word replaced by another of
// versionSizeSixLetterWords: the first such word at or after the point that edit of edits sets
// across the text, or, past the last one, the first in the text.
func sixLetterEdit(t *testing.T, text string, edit, edits int) string {
	t.Helper()
	letter := func(b byte) bool { return 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' }
	for _, from := range []int{len(text) * (2*edit + 1) / (2 * edits), 0} {
		at := from
		for at > 0 && at < len(text) && letter(text[at-1]) {
			at++
		}
		for at < len(text) {
			if !letter(text[at]) {
				at++
				continue
			}
			end := at
			for end < len(text) && letter(text[end]) {
				end++
			}
			if word := text[at:end]; len(word) == 6 && word == strings.ToLower(word) {
				for k := range versionSizeSixLetterWords {
					if replacement := versionSizeSixLetterWords[(edit+k)%len(versionSizeSixLetterWords)]; replacement != word {
						return text[:at] + replacement + text[end:]
					}
				}
			}
			at = end
		}
	}
	t.Fatalf("the text of %d bytes holds no lowercase six-letter word for edit %d to replace", len(text), edit+1)
	return ""
}
