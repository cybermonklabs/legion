//go:build versionmeasure && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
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

const versionSizeBytesEnv = "VERSION_SIZE_BYTES"

var (
	versionTextRelations  = []string{"artifact_versions", "artifact_version_forms", "artifact_version_pass_owed", "artifact_version_pass_sweep"}
	versionOtherRelations = []string{"text_trees", "document_block_texts", "search_text_versions", "document_search"}
)

const (
	largeDocumentBytes = 1_000_000
	smallDocumentBytes = 4_000
	smallEdits         = 100
	largeEdits         = 10
	equalVersions      = 300

	largeTextsForOneStored = 20
	smallTextsForOneStored = 5
)

func TestASaveAfterEdits1To10OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 0)
}

func TestASaveAfterEdits11To20OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 10)
}

func TestASaveAfterEdits21To30OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 20)
}

func TestASaveAfterEdits31To40OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 30)
}

func TestASaveAfterEdits41To50OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 40)
}

func TestASaveAfterEdits51To60OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 50)
}

func TestASaveAfterEdits61To70OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 60)
}

func TestASaveAfterEdits71To80OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 70)
}

func TestASaveAfterEdits81To90OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 80)
}

func TestASaveAfterEdits91To100OfALargeDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	saveAfterLargeEditsStoresNoSecondBody(t, 90)
}

func TestASaveAfter100EditsOfASmallDocumentStoresNoSecondBody(t *testing.T) {
	t.Parallel()
	rig := newVersionSizeRig(t)
	spec := rig.createIssue(t, versionSizeProse(1, versionSizeKnob(t, versionSizeBytesEnv, smallDocumentBytes, 1_000)))
	rig.await(t, spec, 1)
	saveAfterEditsStoresNoSecondBody(t, rig, spec, 1, 0, smallEdits, smallTextsForOneStored)
}

// saveAfterLargeEditsStoresNoSecondBody edits a small document before it grows, so that the versions
// of the large one pass the steps that a chain of deltas may take (versions/plan.go) after few edits.
func saveAfterLargeEditsStoresNoSecondBody(t *testing.T, from int) {
	t.Helper()
	rig := newVersionSizeRig(t)
	spec := rig.createIssue(t, versionSizeProse(1, smallDocumentBytes))
	rig.await(t, spec, 1)
	newest := rig.edit(t, spec, 1, from, from+largeEdits)
	began := time.Now()
	rig.uploadNext(t, spec, versionSizeProse(1, largeDocumentBytes), rig.text(t, spec).Token, newest)
	newest++
	rig.await(t, spec, newest)
	t.Logf("version %d, of %d bytes, and its writers took %v", newest, len(rig.text(t, spec).Markdown), time.Since(began).Round(time.Millisecond))
	saveAfterEditsStoresNoSecondBody(t, rig, spec, newest, from, from+largeEdits, largeTextsForOneStored)
}

// The ten TestASaveAfterEdits… tests share the 100 places in a document of 1,000,000 bytes at which
// an edit replaces one six-letter word with another: each makes 10 of the edits, on a server and a
// database of its own. TestASaveAfter100EditsOfASmallDocumentStoresNoSecondBody makes all 100, one
// after the other, in one document of VERSION_SIZE_BYTES bytes (default 4,000). Each then saves the
// unchanged text, and fails when that save stores a second body, when an upload or the save writes
// another version than the next one, or when a deferred writer does not process a version.
//
// Each logs what these edits and that save added to the storage of version text and to each other
// table a version writes: one `version size:` line for each relation and each column sum before the
// edits and after the save, the bytes added, and the rows inserted, updated and deleted, which
// VACUUM FULL would otherwise hide. A size counts the rows a relation holds and their indexes: each
// measure first runs VACUUM FULL. The stop before it can cut off the keyword fill while that narrows
// the replaced versions, so the figures of search_text_versions differ from run to run. One size
// fails the test: the whole texts and the deltas that these edits add may take a twentieth of as
// many whole texts in the large document. In the small one they may take a fifth, since a delta is
// as long there, and a chain of deltas begins with a whole text every few versions.
func saveAfterEditsStoresNoSecondBody(t *testing.T, rig *versionSizeRig, spec string, newest, from, to int, textsForOneStored int64) {
	t.Helper()
	before := rig.measure(t, "before")
	rig.start(t)

	newest = rig.edit(t, spec, newest, from, to)
	whole := rig.wholeRows(t, spec)
	t.Logf("version size: after the primary document's %d versions, %d hold markdown", newest, whole)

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
	texts := int64(to-from+1) * int64(len(rig.text(t, spec).Markdown))
	after := rig.measure(t, "after")
	rig.compare(t, before, after)
	stored := after.markdown + after.delta - before.markdown - before.delta
	t.Logf("version size: %d small edits and a save add %d bytes of whole texts and deltas, and as many whole texts are %d bytes", to-from, stored, texts)
	if stored*textsForOneStored > texts {
		t.Errorf("%d small edits and a save add %d bytes of whole texts and deltas, want at most one %dth of the %d bytes of as many whole texts", to-from, stored, textsForOneStored, texts)
	}
}

// TestARunOf300EqualVersionsStoresOneBody: the middle version of the run also reads back through
// artifact_version_text in one step past the run.
func TestARunOf300EqualVersionsStoresOneBody(t *testing.T) {
	t.Parallel()
	rig := newVersionSizeRig(t)
	rig.createIssue(t, versionSizeProse(1, 1_000))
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
	top := second + equalVersions - 1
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
	t.Logf("the run's %d writes and their writers took %v", equalVersions+2, time.Since(began).Round(time.Millisecond))

	ctx := t.Context()
	holding, err := versionNumbers(ctx, rig.database, `
		select number from artifact_versions
		where artifact_id = $1::uuid and number between $2 and $3 and markdown is not null
		order by number`, document, second, top-1)
	if err != nil {
		t.Fatalf("read which versions of the run hold markdown: %v", err)
	}
	if len(holding) > 0 {
		t.Fatalf("%d of the run's versions below its highest, %d, hold markdown, want none: %s", len(holding), top, abbreviatedNumbers(holding))
	}
	malformed, err := versionNumbers(ctx, rig.database, `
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

	middle := second + (equalVersions-1)/2
	read, elapsed, err := readThroughBrokenMembers(ctx, rig.database, document, middle, top)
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
}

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

type versionSizeRig struct {
	database  *store.Store
	process   *dispatchProcess
	issue     string
	relations []string
	exists    map[string]bool
}

func newVersionSizeRig(t *testing.T) *versionSizeRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &versionSizeRig{database: database, exists: map[string]bool{}}
	rig.start(t)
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
	rig.process.createProject(t, "SIZE", "Version size")
	return rig
}

func (r *versionSizeRig) start(t *testing.T) {
	t.Helper()
	r.process = startDispatchProcessWith(t, r.database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_VERSION_PASS_INTERVAL": "200ms",
		"DISPATCH_TEXT_TREE_FILL":             "off",
		blockIndexWakeSetting:                 "1",
	}})
	r.process.waitHealthy(t)
}

// eventually waits almost to the end of the test binary's time: testwait.Until gives up at three
// quarters of it, before the last edits of a large document.
func eventually(t *testing.T, what string, read func() (string, bool)) {
	t.Helper()
	var reading string
	var done bool
	defer func() {
		if !done {
			t.Logf("the last reading of the wait for %s: %s", what, reading)
		}
	}()
	testwait.Eventually(t, what, func() bool {
		reading, done = read()
		return done
	})
}

// stop ends the server and waits for the end of its sessions: a session's counts are in
// pg_stat_user_tables once it has ended.
func (r *versionSizeRig) stop(t *testing.T) {
	t.Helper()
	roles := logLine("dispatch: roles")
	r.process.awaitLoggedLine(t, roles)
	server, _ := r.process.linesMatching(roles)[0].Attrs["process"].(string)
	if server == "" {
		t.Fatal("the running server's roles line has no process id")
	}
	sessions := func() int {
		var count int
		if err := r.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and right(application_name, 36) = $1`, server).Scan(&count); err != nil {
			t.Fatalf("count the sessions of the server %s: %v", server, err)
		}
		return count
	}
	if sessions() == 0 {
		t.Fatalf("no session carries the process id of the running server, %s, so the test cannot see its sessions end", server)
	}
	r.process.Terminate(t)
	eventually(t, "the server to exit after SIGTERM and its sessions to end", func() (string, bool) {
		select {
		case <-r.process.Exited:
			count := sessions()
			return fmt.Sprintf("it exited, and %d of its sessions stand", count), count == 0
		default:
			return "it runs", false
		}
	})
}

func (r *versionSizeRig) createIssue(t *testing.T, prose string) string {
	t.Helper()
	key, spec := r.process.createIssueIn(t, "SIZE", "One document", prose)
	if spec == "" {
		t.Fatalf("the issue %s answered no primary document", key)
	}
	r.issue = key
	return spec
}

type versionText struct {
	Markdown  string `json:"markdown"`
	Token     string `json:"token"`
	Version   int    `json:"version"`
	Unsettled bool   `json:"unsettled"`
}

func (r *versionSizeRig) text(t *testing.T, artifactID string) versionText {
	t.Helper()
	var text versionText
	if err := json.Unmarshal(r.process.call(t, http.MethodGet, "/api/v2/artifacts/"+artifactID+"?include=text", "", http.StatusOK), &text); err != nil || text.Token == "" {
		t.Fatalf("read the text of %s: %v", artifactID, err)
	}
	return text
}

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

// edit makes the edits from to to-1 of smallEdits, one version each after newest, and answers the
// newest version.
func (r *versionSizeRig) edit(t *testing.T, spec string, newest, from, to int) int {
	t.Helper()
	began := time.Now()
	for edit := from; edit < to; edit++ {
		current := r.text(t, spec)
		r.uploadNext(t, spec, sixLetterEdit(t, current.Markdown, edit, smallEdits), current.Token, newest)
		newest++
		r.settle(t, spec, newest)
	}
	took := time.Since(began)
	t.Logf("%d uploads and their writers but the keyword fill took %v, %v each", to-from, took.Round(time.Millisecond), (took / time.Duration(to-from)).Round(time.Millisecond))
	return newest
}

func (r *versionSizeRig) uploadNext(t *testing.T, spec, content, base string, newest int) {
	t.Helper()
	if document, number := r.upload(t, "spec.md", content, base); document != spec || number != newest+1 {
		t.Fatalf("the upload after version %d of the primary document %s wrote version %d of %s, want version %d of the same document", newest, spec, number, document, newest+1)
	}
}

func (r *versionSizeRig) nameVersion(t *testing.T, artifactID string) int {
	t.Helper()
	answer := r.process.call(t, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/versions", `{"summary":"version size"}`, http.StatusCreated)
	var named struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &named); err != nil || named.Number == 0 {
		t.Fatalf("the named save of %s answered no version: %v: %.300s", artifactID, err, answer)
	}
	return named.Number
}

// await waits until every deferred writer has processed version number of the artifact.
func (r *versionSizeRig) await(t *testing.T, artifactID string, number int) {
	t.Helper()
	r.awaitVersion(t, artifactID, number)
	var event int64
	if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&event); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	eventually(t, fmt.Sprintf("the keyword fill's cursor to reach event %d", event), func() (string, bool) {
		cursor := textversionstest.Cursor(t, r.database)
		return fmt.Sprintf("cursor %d", cursor), cursor >= event
	})
}

func (r *versionSizeRig) awaitVersion(t *testing.T, artifactID string, number int) {
	t.Helper()
	ctx := t.Context()
	pass := r.exists["artifact_version_pass_owed"]
	what := fmt.Sprintf("the deferred writers to process version %d of %s (the block index's version, document_search's number, and the version pass's owed mark and sweep)",
		number, artifactID)
	eventually(t, what, func() (string, bool) {
		var blocks, search int
		if err := r.database.Pool.QueryRow(ctx, `
			select coalesce((select version from document_block_versions where artifact_id = $1::uuid), 0),
			       coalesce((select number from document_search where artifact_id = $1::uuid), 0)`, artifactID).Scan(&blocks, &search); err != nil {
			t.Fatalf("read the block index's version and document_search's number of %s: %v", artifactID, err)
		}
		reading := fmt.Sprintf("block index at version %d, document_search at version %d", blocks, search)
		if blocks != number {
			if _, err := r.database.Pool.Exec(ctx, `select pg_notify($1, '')`, blockIndexTestWakeChannel); err != nil {
				t.Fatalf("wake the block index's pass: %v", err)
			}
		}
		done := blocks == number && search == number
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

// settle leaves the keyword fill at work beside the next write. The fill takes the versions in the
// order of their events, so the await after the last write covers each of them.
func (r *versionSizeRig) settle(t *testing.T, artifactID string, number int) {
	t.Helper()
	storetest.MakeVersionWords(t, r.database)
	r.awaitVersion(t, artifactID, number)
	if _, err := r.database.Pool.Exec(t.Context(), "vacuum "+strings.Join(r.relations, ", ")); err != nil {
		t.Fatalf("vacuum %s: %v", strings.Join(r.relations, ", "), err)
	}
}

type versionSizes struct {
	relations                map[string]int64
	vectors, markdown, delta int64
	writes                   map[string]versionWrites
}

type versionWrites struct {
	inserted, updated, deleted int64
}

func (r *versionSizeRig) measure(t *testing.T, when string) versionSizes {
	t.Helper()
	ctx := t.Context()
	r.stop(t)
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

func (r *versionSizeRig) writes(t *testing.T) map[string]versionWrites {
	t.Helper()
	ctx := t.Context()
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

func (r *versionSizeRig) wholeRows(t *testing.T, artifactID string) int {
	t.Helper()
	var whole int
	if err := r.database.Pool.QueryRow(t.Context(),
		`select count(*) from artifact_versions where artifact_id = $1::uuid and markdown is not null`, artifactID).Scan(&whole); err != nil {
		t.Fatalf("count the versions of %s that hold markdown: %v", artifactID, err)
	}
	return whole
}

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

func abbreviatedNumbers(numbers []int) string {
	shown := numbers[:min(len(numbers), 10)]
	text := strings.Trim(fmt.Sprint(shown), "[]")
	if len(numbers) > len(shown) {
		text += fmt.Sprintf(" and %d more", len(numbers)-len(shown))
	}
	return text
}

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
