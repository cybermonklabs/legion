//go:build twobuild

// The rollback of this release to the previous one, and the roll forward (Verification's
// c-rollback), server half: on one database this tree migrated, documents made through this
// tree's writers - widened documents A, B, C and D, a document whose list was made and then
// removed, documents that never held widened content, and fresh documents given their first list
// while both builds serve - meet the previous release (DISPATCH_PREVIOUS_BUILD), first beside
// this tree's process and then alone, and then this tree again, which derives again what the
// previous release wrote without the lists, and whose operator finds and restores what a repair
// dropped. The steps are subtests of the one flow, run in order: a step runs only with those
// before it, `-run '^TestTheRollback$/^(seed|while_both_serve)$'`. Its browser half, the page's
// admission and its pending rows, is packages/dispatch/e2e/lists-rollback.multiprocess.e2e.ts's.

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The words only one list of the row holds, which its readers find: B's list item, which also
// mentions a never-widened issue; C's list, which fits in one window of C; E's list; the first
// list the edits route, an upload, a Markdown replace and a seed each give a fresh document; A's
// and D's lists, which a repair drops; the list a later upload removes; and the never-widened
// document the previous release uploads.
const (
	rollbackWord        = "zymurgyrollback"
	windowWord          = "quillwortwindow"
	untouchedWord       = "eyebrightuntouched"
	editsRouteWord      = "tansyedits"
	firstUploadWord     = "boragefirstupload"
	replaceWord         = "chervilreplace"
	seedWord            = "lovageseed"
	restoreWord         = "amaranthrestore"
	repairWord          = "dittanyrepair"
	removedWord         = "rushremoved"
	previousReleaseWord = "sorrelprevious"
)

// widenedDocument is a widened document the roll forward reads back: what the row calls it, its
// id, the block its list is in, the word only that list holds, and the issue it is the spec of,
// whose coverage reads that block, "" for a document other than a spec, which a search finds.
type widenedDocument struct {
	what, id, block, word, spec string
}

// rollbackEmbeddings is the deployment of the Azure embeddings fake both builds embed with.
const rollbackEmbeddings = "rollback-embeddings"

// rollbackEnv is the environment of the rollback's processes: deployEnv with the settlement delay
// settle, and the embeddings fake as the embedder, which both builds read from the same settings
// and which keeps header identity and the pair's one signing key, as a dev embedder's sign-in
// does not.
func rollbackEnv(fake *azureEmbeddingsFake, settle time.Duration) map[string]string {
	env := deployEnv(settle)
	maps.Copy(env, fake.settings(rollbackEmbeddings))
	return env
}

// reindexScanBatch is docs' reindexScanBatch, the most document_block_versions rows one tick of the
// roll forward's re-derivation reads, which package main cannot read.
const reindexScanBatch = 500

// embedDrainBound is how long the row lets the embed queue take to give the windows a tick wrote
// their vectors: the fake answers at once, so it is the queue's own pace and a loaded runner's.
const embedDrainBound = 2 * time.Minute

// rederivation is how long the roll forward's re-derivation takes over the store this row reads
// now: rows document_block_versions rows, which a wrap of its cursor reads ticks-1 batches of, and
// a tick more, each tick at the block index's idle period (docs.BlockIndexReconcileInterval), and
// one round of the documents arm, which derives again what a tick marked.
type rederivation struct {
	rows, ticks int
	bound       time.Duration
}

func readRederivation(t *testing.T, database *store.Store) rederivation {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from document_block_versions`).Scan(&rows); err != nil {
		t.Fatalf("count the block index's rows: %v", err)
	}
	ticks := (rows+reindexScanBatch-1)/reindexScanBatch + 1
	r := rederivation{rows: rows, ticks: ticks, bound: time.Duration(ticks+1) * docs.BlockIndexReconcileInterval}
	t.Logf("the store holds %d block index rows: a wrap of the re-derivation is %d ticks, bound %s, and the embed queue's drain %s more", rows, ticks, r.bound, embedDrainBound)
	return r
}

// wrap is a wrap of the re-derivation's cursor at the idle period, ceil(rows / reindexScanBatch)
// ticks.
func (r rederivation) wrap() time.Duration {
	return time.Duration(r.ticks-1) * docs.BlockIndexReconcileInterval
}

// untilWithin waits until read holds, within bound, and answers what read read last and whether it
// held. A bound, not the test's own give-up, where the steps after the wait need the binary's time
// and a wait that never ends is the failure a control looks for.
func untilWithin[T any](t *testing.T, bound time.Duration, what string, read func() (T, bool)) (T, bool) {
	t.Helper()
	deadline := time.Now().Add(bound)
	held := false
	got := testwait.Until(t, what, func() (T, bool) {
		var reading T
		reading, held = read()
		return reading, held || time.Now().After(deadline)
	})
	return got, held
}

// awaitWithin is untilWithin for a wait the steps after it need: it fails the test naming what read
// read at the bound.
func awaitWithin[T any](t *testing.T, bound time.Duration, what string, read func() (T, bool)) T {
	t.Helper()
	got, held := untilWithin(t, bound, what, read)
	if !held {
		t.Fatalf("%s: not within %s: %v", what, bound, got)
	}
	return got
}

// rederivedLine matches the count of documents a block-index tick's re-derivation marked.
var rederivedLine = regexp.MustCompile(`\brederived=([0-9]+)\b`)

// rederivedLines is each block-index line of output that names documents the re-derivation marked.
func rederivedLines(output string) []string {
	var marked []string
	for line := range strings.Lines(output) {
		if !strings.Contains(line, `msg="dispatch: block index"`) {
			continue
		}
		if field := rederivedLine.FindStringSubmatch(line); field != nil && field[1] != "0" {
			marked = append(marked, strings.TrimSpace(line))
		}
	}
	return marked
}

// blockIndexRead is where the document's derived state stands: its block index's version, its
// latest version, whether a mark owes it a block index and whether it owes its windows, and the
// block rows, the window rows and the window rows holding a vector of their text it holds.
type blockIndexRead struct {
	version                  *int
	latest                   int
	marked, windowsOwed      bool
	blocks, windows, vectors int
}

func (r blockIndexRead) String() string {
	version := "none"
	if r.version != nil {
		version = strconv.Itoa(*r.version)
	}
	return fmt.Sprintf("indexed at %s of %d, marked %t, windows owed %t, %d blocks, %d windows, %d with vectors",
		version, r.latest, r.marked, r.windowsOwed, r.blocks, r.windows, r.vectors)
}

// stands is whether the block index stands at the latest version, no mark owing it one.
func (r blockIndexRead) stands() bool { return r.version != nil && *r.version == r.latest && !r.marked }

func readBlockIndex(t *testing.T, database *store.Store, artifactID string) blockIndexRead {
	t.Helper()
	var read blockIndexRead
	if err := database.Pool.QueryRow(context.Background(), `
		select v.version,
		       (select coalesce(max(number), 0) from artifact_versions where artifact_id = a.id),
		       coalesce(v.store_owed_at is not null, false), coalesce(v.windows_owed_at is not null, false),
		       (select count(*) from document_blocks where artifact_id = a.id),
		       (select count(*) from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = a.id::text),
		       (select count(*) from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = a.id::text
		          and e.embedding is not null and e.embedded_hash = e.content_hash)
		from (select $1::uuid as id) a left join document_block_versions v on v.artifact_id = a.id`,
		artifactID).Scan(&read.version, &read.latest, &read.marked, &read.windowsOwed, &read.blocks, &read.windows, &read.vectors); err != nil {
		t.Fatalf("read the block index of %s: %v", artifactID, err)
	}
	return read
}

// blockHolds is whether the document's block index holds a row of its block blockID whose latest
// text holds words.
func blockHolds(t *testing.T, database *store.Store, artifactID, blockID, words string) bool {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_blocks where artifact_id = $1 and block_id = $2)
		  and coalesce((select strpos(x.text, $3) > 0 from document_block_texts x
		                where x.artifact_id = $1 and x.block_id = $2 order by x.version desc limit 1), false)`,
		artifactID, blockID, words).Scan(&holds); err != nil {
		t.Fatalf("read the block %s of %s: %v", blockID, artifactID, err)
	}
	return holds
}

// windowHolds is whether a window row of the document covers its block blockID and holds words in
// the text it embeds (text_snapshot), with a vector of that text.
func windowHolds(t *testing.T, database *store.Store, artifactID, blockID, words string) bool {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1
		  and $2 = any(e.covers) and strpos(e.text_snapshot, $3) > 0
		  and e.embedding is not null and e.embedded_hash = e.content_hash)`, artifactID, blockID, words).Scan(&holds); err != nil {
		t.Fatalf("read the windows of %s: %v", artifactID, err)
	}
	return holds
}

// mentionExcerpt is the excerpt the document's mention of issue key holds, and the version it is
// stamped at, each nil where it holds none.
func mentionExcerpt(t *testing.T, database *store.Store, artifactID, key string) (*string, *int) {
	t.Helper()
	row, ok := readStoredExcerptRow(t, "the rollback", database, artifactID, "issue", key)
	if !ok {
		t.Fatalf("%s writes no mention of %s", artifactID, key)
	}
	return row.Text, row.Version
}

// excerptOwedVersion is the version of the document's owed-excerpt row (reference_excerpt_owed),
// 0 where it holds none.
func excerptOwedVersion(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var version int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select version from reference_excerpt_owed where artifact_id = $1::uuid), 0)`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the owed-excerpt row of %s: %v", artifactID, err)
	}
	return version
}

// documentRecord is what the row records of a document: its decoded state (storedState), its
// versions, and its derived index rows - block rows, block texts, block references - and the
// excerpt of each mention it writes.
type documentRecord struct {
	state, versions, derived string
}

func recordDocument(t *testing.T, database *store.Store, artifactID string) documentRecord {
	t.Helper()
	record := documentRecord{state: storedState(t, database, artifactID)}
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(number::text || ':' || md5(coalesce(artifact_version_text(artifact_id, number), '')), ',' order by number) from artifact_versions where artifact_id = $1), ''),
		       concat_ws(' | ',
		         (select string_agg(concat_ws(':', block_id, type, text_sha256, md5(excerpt), changed_version::text), ',' order by block_id) from document_blocks where artifact_id = $1),
		         (select string_agg(concat_ws(':', block_id, version::text, md5(text)), ',' order by block_id, version) from document_block_texts where artifact_id = $1),
		         (select string_agg(concat_ws(':', block_id, to_kind, to_id, kind), ',' order by block_id, to_kind, to_id, kind) from block_refs where artifact_id = $1),
		         (select string_agg(concat_ws(':', to_kind, to_id, excerpt_version::text, md5(excerpt_text)), ',' order by to_kind, to_id) from refs where from_kind = 'artifact' and from_id = $1::text))`,
		artifactID).Scan(&record.versions, &record.derived); err != nil {
		t.Fatalf("read the versions and derived rows of %s: %v", artifactID, err)
	}
	return record
}

// storedRows is the digest of the document's stored rows, doc_updates and doc_snapshots, which
// nothing that derives its index or its windows writes.
func storedRows(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select string_agg(version::text || ':' || md5(update), ',' order by version) from doc_updates where artifact_id = $1),
			(select string_agg(name || ':' || version::text || ':' || md5(state), ',' order by name, version) from doc_snapshots where artifact_id = $1))`,
		artifactID).Scan(&rows); err != nil {
		t.Fatalf("read the stored rows of %s: %v", artifactID, err)
	}
	return rows
}

// agedRows counts the document's stored updates older than the store's compaction age, which a
// compaction folds into one.
func agedRows(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var aged int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1 and created_at < now() - interval '50 minutes'`, artifactID).Scan(&aged); err != nil {
		t.Fatalf("read the aged rows of %s: %v", artifactID, err)
	}
	return aged
}

// ageForCompaction brings each document's stored rows past the compaction age and frees this
// hour's compaction sweep, so the next process to boot folds every document a compaction may fold,
// by its own code. Both builds record a sweep's pass in two duty_passes rows, the lease's name and
// the name with its period (duty's passKey), and either row serves the hour.
func ageForCompaction(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range documents {
		if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`, id); err != nil {
			t.Fatalf("age the rows of %s: %v", id, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `delete from duty_passes where lease = 'document-compaction' or lease like 'document-compaction/%'`); err != nil {
		t.Fatalf("free this hour's compaction sweep: %v", err)
	}
}

// queueSearchItems leaves each document a search-item queue row, as a write of the head leaves one
// that its worker has not taken yet, so the next process to serve takes those rows.
func queueSearchItems(t *testing.T, database *store.Store, documents ...string) {
	t.Helper()
	for _, id := range documents {
		if _, err := database.Pool.Exec(context.Background(), `insert into search_items_queue (kind, item_id) values ('document', $1)`, id); err != nil {
			t.Fatalf("queue the search row of %s: %v", id, err)
		}
	}
}

// searchQueueRead is what a search worker has left: the rows search_items_queue holds, and
// whether a document's search row holds a word.
type searchQueueRead struct {
	queued  int
	indexed bool
}

func readSearchQueue(t *testing.T, database *store.Store, artifactID, word string) searchQueueRead {
	t.Helper()
	var read searchQueueRead
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from search_items_queue),
		       exists (select 1 from search_items where kind = 'document' and id = $1 and strpos(text, $2) > 0)`,
		artifactID, word).Scan(&read.queued, &read.indexed); err != nil {
		t.Fatalf("read the search queue and the search row of %s: %v", artifactID, err)
	}
	return read
}

// savedRead is what a save of a document left derived from it: whether its block index stands at
// its latest version and holds a block text of words, whether its search row holds words, and
// whether a window row of it holds words and a vector of its text.
type savedRead struct {
	index                    blockIndexRead
	text, searched, windowed bool
}

func readSaved(t *testing.T, database *store.Store, artifactID, words string) savedRead {
	t.Helper()
	read := savedRead{index: readBlockIndex(t, database, artifactID)}
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_block_texts where artifact_id = $1 and strpos(text, $2) > 0),
		       exists (select 1 from search_items where kind = 'document' and id = $1::text and strpos(text, $2) > 0),
		       exists (select 1 from embeddings e where e.kind = 'document_block' and split_part(e.id, '#', 1) = $1::text
		         and strpos(e.text_snapshot, $2) > 0 and e.embedding is not null and e.embedded_hash = e.content_hash)`,
		artifactID, words).Scan(&read.text, &read.searched, &read.windowed); err != nil {
		t.Fatalf("read what the save of %s left: %v", artifactID, err)
	}
	return read
}

func (r savedRead) done() bool { return r.index.stands() && r.text && r.searched && r.windowed }

// repairUpload sends content as the document name of issue key, whose id is id, through p as a
// page's repair upload is sent (ArtifactUpload.tsx's base read): the person's login, the page's
// Dispatch-Login, and the precondition naming the token p answers for the document, or none where p
// answers 409 DOC_SCHEMA, since a tree outside p's schema has no token and the server takes the
// repair naming no base.
func repairUpload(t *testing.T, p *dispatchProcess, key, name, id, content string) httpAnswer {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	body := map[string]any{"name": name, "content": content}
	read := p.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text", "", asUser(dispatchTestLogin))
	var text struct {
		Code  string `json:"code"`
		Token string `json:"token"`
	}
	decodeAnswer(t, read, &text)
	switch {
	case read.status == http.StatusOK && text.Token != "":
		body["precondition"] = map[string]string{"document": text.Token}
	case read.status == http.StatusConflict && text.Code == "DOC_SCHEMA":
		t.Logf("the base read of %s answers %s, so the repair names no base", id, read)
	default:
		t.Fatalf("the base read of %s for its repair upload: %s", id, read)
	}
	header := asUser(dispatchTestLogin)
	header.Set(contracts.DispatchLoginHeader, dispatchTestLogin)
	return p.send(t, http.MethodPost, artifacts, jsonBody(t, body), header)
}

// nameDaemon names project's Legion daemon in legion_settings, as an operator names one, through
// p's route (PUT /api/v2/projects/{key}/legion/daemon).
func nameDaemon(t *testing.T, p *dispatchProcess, project string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v2/projects/"+project+"/legion/daemon",
		jsonBody(t, map[string]string{"state_url": "https://legion-" + strings.ToLower(project) + ".example"}), asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("name %s's Legion daemon: %s", project, answer)
	}
}

// requireAdmitted fails the test unless p admits a socket of page on the document as scope.
func requireAdmitted(t *testing.T, p *dispatchProcess, artifactID string, page pageParameters, scope, what string) {
	t.Helper()
	if socket := openDocumentSocket(t, p, artifactID, page); socket.scope != scope {
		t.Fatalf("%s (%s) was admitted %q, want %q", what, page, socket.scope, scope)
	}
}

// requireTaken fails the test unless answer is 200 or 201 and the document id holds words at once,
// in what p serves and in its real stored load.
func requireTaken(t *testing.T, p *dispatchProcess, database *store.Store, answer httpAnswer, id, words, what string) {
	t.Helper()
	if (answer.status != http.StatusOK && answer.status != http.StatusCreated) || id == "" {
		t.Fatalf("%s: %s, want 200 or 201", what, answer)
	}
	if text := p.documentText(t, id); !strings.Contains(text, words) {
		t.Fatalf("%s answered %d, and the document reads %q, without %q", what, answer.status, text, words)
	}
	if state := storedState(t, database, id); !strings.Contains(state, words) {
		t.Fatalf("%s answered %d, and the store holds %s, without %q", what, answer.status, state, words)
	}
}

// blockMarkdown is the Markdown of the typed block whose block id is id in markdown, from its
// opening fence to the fence that closes it.
func blockMarkdown(t *testing.T, markdown, typ, id string) string {
	t.Helper()
	var block []string
	for line := range strings.Lines(markdown) {
		if len(block) == 0 && !strings.HasPrefix(line, ":::"+typ+"{#"+id) {
			continue
		}
		block = append(block, line)
		if len(block) > 1 && strings.TrimSpace(line) == ":::" {
			return strings.Join(block, "")
		}
	}
	t.Fatalf("the Markdown holds no whole %s block %s:\n%s", typ, id, markdown)
	return ""
}

// coverageOf is the coverage route's requirement blockID of issue key on p: its words and the
// checks that serve it, and false where the route names no such requirement.
func coverageOf(t *testing.T, p *dispatchProcess, key, blockID string) (string, int, bool) {
	t.Helper()
	var coverage struct {
		Requirements []struct {
			BlockID string `json:"block_id"`
			Text    string `json:"text"`
			Checks  int    `json:"checks"`
		} `json:"requirements"`
	}
	getJSON(t, p, "/api/v1/issues/"+key+"/coverage", &coverage)
	for _, requirement := range coverage.Requirements {
		if requirement.BlockID == blockID {
			return requirement.Text, requirement.Checks, true
		}
	}
	return "", 0, false
}

// searchHit is the hit a search of q on p, in project where it is not "", answers for the
// document artifactID: the block it names, "" for none, and false where it answers no hit of it.
func searchHit(t *testing.T, p *dispatchProcess, q, project, artifactID string) (string, bool) {
	t.Helper()
	query := url.Values{"q": {q}}
	if project != "" {
		query.Set("project", project)
	}
	var answer struct {
		Results []struct {
			ID       string  `json:"id"`
			BlockID  *string `json:"block_id"`
			Artifact *struct {
				ID string `json:"id"`
			} `json:"artifact"`
		} `json:"results"`
	}
	getJSON(t, p, "/api/v1/search?"+query.Encode(), &answer)
	for _, hit := range answer.Results {
		if hit.ID != artifactID && (hit.Artifact == nil || hit.Artifact.ID != artifactID) {
			continue
		}
		if hit.BlockID == nil {
			return "", true
		}
		return *hit.BlockID, true
	}
	return "", false
}

// rollbackWidenedLosses runs `envoy-dispatch widened-losses --since since` through this tree's binary
// against the row's database, and answers what it printed.
func rollbackWidenedLosses(t *testing.T, d *rollingDeploy, since time.Time) string {
	t.Helper()
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), d.executable.path, "widened-losses", "--since", since.UTC().Format(time.RFC3339Nano))
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "DATABASE_URL=" + d.databaseURL(t)}
	output, err := runTwoBuildCommand(t, d.executable, cmd)
	if err != nil {
		t.Fatalf("widened-losses: %v\n%s", err, output)
	}
	return string(output)
}

// versionText is the text of the document's version number as the store keeps it
// (artifact_version_text).
func versionText(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(artifact_version_text($1::uuid, $2), '')`, artifactID, number).Scan(&text); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	return text
}

// databaseNow is the database's clock now, the cut a read at a past time names.
func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// The rollback and the roll forward, server half (Verification's c-rollback), in nine steps on one
// database the head migrated, each a subtest that runs only once the ones before it have passed.
//
// seed: through the head's writers, widened documents A, B, C, D and E - B's requirement holding a
// list whose item mentions a never-widened issue, and served by a check; C alone in a project of
// its own, its list in one window; E written by no step before the roll forward - a document whose
// list was made, settled and removed, and never-widened documents, each recorded; then a daemon
// that has declared nothing named in legion_settings. The reference-excerpt, block-index and forms
// leases are held from the first write until the head has stopped, so neither process's tick or
// woken excerpt pass drains a debt the steps make before that.
//
// while both serve: beside a process of the previous release, a test client presenting this build's
// numbers and an older client are admitted read-only on a never-widened document; the edits route,
// an upload, a Markdown replace and a seed each give a fresh document its first list, stored at
// once; the previous release's repair upload for D, its base read on the head, is stored as a
// replacement without D's lists; then B takes an upload of more than 2,000 blocks, which leaves B's
// block index and excerpts to their passes, and C a paragraph edit outside its list, which leaves
// it owing its windows.
//
// the head stops cleanly, and its settlement leaves every acknowledged edit in a version.
//
// the repair upload: the previous release's repair upload replaces A without its lists, and the
// previous release edits a paragraph of A.
//
// the previous release's passes: alone, it indexes B with no block row and stamps B's mention with
// no excerpt, and stamps C's windows current with no window row; its compaction folds a
// never-widened document, its search worker takes every queue row, and the never-widened documents
// and the document whose list was removed open, save and are indexed, searched and embedded.
//
// roll forward: the head serves again alone; a never-widened document and every widened document
// but A and D are admitted writable, each widened one in the decoded state last recorded, also
// once the head's re-derivation has marked documents and its cursor has wrapped.
//
// roll forward derives again what the earlier build wrote without the lists: each widened document
// but A and D holds a block row of its list's block whose text holds the list's words, and a
// window covering that block whose embedded text holds them, and its coverage or a search reads
// them; B's requirement is served by its check and B's mention's excerpt is the list item's text,
// C's meaning-search hit names its requirement, and B's and C's stored rows stay as they were.
//
// the widened documents take an edit: each widened document but A and D takes an edit inside its
// list's block through the edits route, stored at once, and its derived state stands again at the
// version that holds the edit.
//
// restore the dropped block: widened-losses lists A, D and the document whose list was removed and
// no never-widened document; A's version before the repair, read at a cut and by number, holds the
// dropped requirement and its list, which the edits route's anchored insert brings back beside the
// previous release's paragraph; one more wrap of the head's cursor marks no document.
func TestTheRollback(t *testing.T) {
	t.Parallel()
	d := newRollingDeploy(t, 2)
	skipBesideThisRelease(t, d.build, "a rollback to a release that cannot read the widened content")
	// Each list word a search below wants a block for has a vector of its own, so the hit names the
	// block only from a window whose embedded text holds the list: a keyword hit names no block.
	fake := startAzureEmbeddingsFake(t, windowWord, firstUploadWord, replaceWord)
	firstStart := databaseNow(t, d.database)
	head := d.twoBuilds.startCurrent(t, rollbackEnv(fake, time.Hour))
	var previous *dispatchProcess
	// A process a step starts serves the steps after it, and a process ends with the test it was
	// started under, so each one starts under the row's own t.
	row := t
	releaseLeases := holdExcerptWorkerLeases(t, "the rollback", d.database, head)

	// recorded is the decoded state last recorded for each document: the seed's, and, for the
	// widened documents the roll forward reads back, B's and C's after their writes while both
	// builds serve and each fresh first-list document's as it was stored.
	recorded := map[string]string{}
	var (
		neverKey, neverID, otherNeverID string
		aKey, aID, dKey, dID            string
		bKey, bID, cID, cProject        string
		removedID                       string
		aBefore                         int
		aCut                            time.Time
		// widened is each widened document but A and D, which a repair leaves without its lists.
		widened    []widenedDocument
		atStepFive = map[string]string{}
	)
	bItem := "Listed for " + rollbackWord + ", citing dispatch://"

	// A step runs only once every step before it has passed, since each reads what those made; a
	// step after a failed one is skipped, named as not run.
	failed := ""
	step := func(name string, run func(t *testing.T)) {
		if failed != "" {
			t.Run(name, func(t *testing.T) { t.Skipf("not run: the step %q before it failed", failed) })
			return
		}
		if !t.Run(name, run) {
			failed = name
		}
	}
	var r rederivation

	step("seed", func(t *testing.T) {
		neverKey, neverID = d.document(t, head, "Never widened", deploySeed)
		for _, words := range []string{"A first later edit of the never-widened spec.", "A second later edit of the never-widened spec."} {
			if answer := editsWrite(t, head, neverID, []map[string]any{{"op": "insert", "after": "block:d1", "markdown": words}}); answer.status != http.StatusOK {
				t.Fatalf("a later edit of the never-widened spec: %s", answer)
			}
		}
		_, otherNeverID = d.document(t, head, "Also never widened", deploySeed)

		aKey, aID = d.document(t, head, "A, whose list a repair drops", widenedSeed("a-listed", "Listed for "+restoreWord+"."))
		dKey, dID = d.document(t, head, "D, whose list a repair through the head drops", widenedSeed("d-listed", "Listed for "+repairWord+"."))
		eKey, eID := d.document(t, head, "E, which no step writes before the roll forward", widenedSeed("e-listed", "Listed for "+untouchedWord+"."))
		bItem += neverKey + "."
		bKey, bID = d.document(t, head, "B, whose list mentions an issue", "Earlier.\n\n"+requirementWithList("b-requirement", bItem))
		if made, _ := uploadWrite(t, head, bKey, "verification.md", ":::check{#b-check serves=\"dispatch://"+bKey+"/spec#b-b-requirement\" surface=\"cli\" run=\"go test ./...\"}\nThe check that proves it.\n:::\n"); made.status != http.StatusCreated {
			t.Fatalf("the check that serves B's requirement: %s", made)
		}
		cProject = uniqueProjectKey(t, "ROLC")
		head.createProject(t, cProject, "C's project")
		var cKey string
		cKey, cID = head.createIssueIn(t, cProject, "C, whose list fits in one window", "Before C's list.\n\n"+requirementWithList("c-requirement", "Windowed for "+windowWord+"."))

		var removedKey string
		removedKey, removedID = d.document(t, head, "A document whose list was removed", widenedSeed("r-listed", "Listed for "+removedWord+"."))
		if removed, _ := uploadWrite(t, head, removedKey, "spec.md", deploySeed); removed.status != http.StatusCreated {
			t.Fatalf("the upload that removes the list: %s", removed)
		}
		if text := head.documentText(t, removedID); strings.Contains(text, removedWord) {
			t.Fatalf("the document whose list was removed still reads %q", text)
		}

		for what, document := range map[string]struct{ id, words string }{
			"A": {aID, restoreWord}, "B": {bID, rollbackWord}, "C": {cID, windowWord}, "D": {dID, repairWord},
		} {
			if text := versionText(t, d.database, document.id, readBlockIndex(t, d.database, document.id).latest); !strings.Contains(text, document.words) {
				t.Fatalf("%s's latest version reads %q, without its list", what, text)
			}
		}
		aBefore = readBlockIndex(t, d.database, aID).latest
		aCut = databaseNow(t, d.database)
		for _, id := range []string{neverID, otherNeverID, aID, bID, cID, dID, eID, removedID} {
			record := recordDocument(t, d.database, id)
			t.Logf("seeded %s: versions %s; derived %s", id, record.versions, record.derived)
			recorded[id] = record.state
		}
		widened = []widenedDocument{
			{"B", bID, "b-requirement", rollbackWord, bKey},
			{"C", cID, "c-requirement", windowWord, cKey},
			{"E", eID, "e-listed", untouchedWord, eKey},
		}
		if excerpt, _ := mentionExcerpt(t, d.database, bID, neverKey); excerpt == nil || !strings.Contains(*excerpt, rollbackWord) {
			t.Fatalf("B's mention of %s holds the excerpt %v, want the list item's text", neverKey, excerpt)
		}
		nameDaemon(t, head, d.project)
	})

	step("while both serve", func(t *testing.T) {
		previous = d.twoBuilds.startPrevious(row, rollbackEnv(fake, time.Hour))
		testwait.Until(t, "both builds' processes to be live in the registry", func() (int, bool) {
			live := d.fleet(t).live
			return live, live == 2
		})
		requireAdmitted(t, head, neverID, d.head, readOnlyScope, "a test client presenting this build's numbers on a never-widened document, with both builds live")
		requireAdmitted(t, head, neverID, d.older, readOnlyScope, "an older client on a never-widened document, with both builds live")

		editedKey, editedID := d.document(t, head, "A first list through the edits route", deploySeed)
		requireTaken(t, head, d.database, editsWrite(t, head, editedID, []map[string]any{{"op": "insert", "into": "block:requirement", "markdown": "- First list by the edits route, " + editsRouteWord + "."}}),
			editedID, editsRouteWord, "the edits route's first list in a requirement")
		holderKey, _ := d.document(t, head, "The uploads' issue", deploySeed)
		uploaded, uploadedID := uploadWrite(t, head, holderKey, "first-upload", widenedSeed("u-listed", "First list by an upload, "+firstUploadWord+"."))
		requireTaken(t, head, d.database, uploaded, uploadedID, firstUploadWord, "an upload's first list in a requirement")
		if made, _ := uploadWrite(t, head, holderKey, "first-replace", deploySeed); made.status != http.StatusCreated {
			t.Fatalf("the upload a Markdown replace replaces: %s", made)
		}
		replaced, replacedID := uploadWrite(t, head, holderKey, "first-replace", widenedSeed("m-listed", "First list by a replace, "+replaceWord+"."))
		requireTaken(t, head, d.database, replaced, replacedID, replaceWord, "a Markdown replace's first list in a requirement")
		seededIssue := head.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
			"project": d.project, "title": "A first list through a seed", "spec": widenedSeed("s-listed", "First list by a seed, "+seedWord+"."), "force": true, "actor": rollActor(),
		}), agentBearer())
		var created struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if seededIssue.status == http.StatusCreated {
			decodeAnswer(t, seededIssue, &created)
		}
		requireTaken(t, head, d.database, seededIssue, created.PrimaryArtifactID, seedWord, "a seed's first list in a requirement")
		fresh := []widenedDocument{
			{"the edits route's first-list document", editedID, "requirement", editsRouteWord, editedKey},
			{"the upload's first-list document", uploadedID, "u-listed", firstUploadWord, ""},
			{"the Markdown replace's first-list document", replacedID, "m-listed", replaceWord, ""},
			{"the seed's first-list document", created.PrimaryArtifactID, "s-listed", seedWord, created.Key},
		}
		for _, document := range fresh {
			recorded[document.id] = storedState(t, d.database, document.id)
		}
		widened = append(widened, fresh...)

		repaired := repairUpload(t, head, dKey, "spec.md", dID, deploySeed)
		if repaired.status != http.StatusCreated {
			t.Fatalf("the previous release's repair upload of D through the head: %s, want it stored as a replacement", repaired)
		}
		if text := head.documentText(t, dID); strings.Contains(text, repairWord) || !strings.Contains(text, "We chose Friday.") {
			t.Fatalf("after the repair upload D reads %q, want the repair's text without D's list", text)
		}

		upload := "Earlier.\n\n" + requirementWithList("b-requirement", bItem) + "\n" + largeListTail(excerptItemsOverBlockBound)
		if made, _ := uploadWrite(t, head, bKey, "spec.md", upload); made.status != http.StatusCreated {
			t.Fatalf("the upload of more than 2,000 blocks to B: %s", made)
		}
		if answer := editsWrite(t, head, cID, []map[string]any{{"op": "insert", "after": "end", "markdown": "A paragraph outside C's list."}}); answer.status != http.StatusOK {
			t.Fatalf("the paragraph edit of C: %s", answer)
		}
		for what, id := range map[string]string{"B": bID, "C": cID} {
			recorded[id] = storedState(t, d.database, id)
			record := recordDocument(t, d.database, id)
			t.Logf("%s after its write: versions %s; derived %s", what, record.versions, record.derived)
		}
		excerpt, stamped := mentionExcerpt(t, d.database, bID, neverKey)
		t.Logf("B's mention of %s after the upload: excerpt %v stamped at %v", neverKey, excerpt, stamped)
		if b := readBlockIndex(t, d.database, bID); b.stands() {
			t.Errorf("B's block index stands after the upload (%s), want it owed to the tick", b)
		} else if owed := excerptOwedVersion(t, d.database, bID); owed != b.latest {
			t.Errorf("B's owed-excerpt row is at version %d, want the upload's, %d", owed, b.latest)
		}
		if c := readBlockIndex(t, d.database, cID); !c.windowsOwed || c.windows > 0 {
			t.Errorf("C after its paragraph edit: %s, want its windows owed and none written", c)
		}
	})

	step("the head stops cleanly", func(t *testing.T) {
		stop(t, head)
		if settlementOwed(t, d.database, cID) {
			t.Error("C owes a settlement after the head's clean stop")
		}
		if text := versionText(t, d.database, cID, readBlockIndex(t, d.database, cID).latest); !strings.Contains(text, "A paragraph outside C's list.") {
			t.Errorf("C's latest version after the head's stop reads %q, without its acknowledged edit", text)
		}
		releaseLeases()
		queueSearchItems(t, d.database, neverID, otherNeverID, aID, bID, cID, dID, removedID)
	})

	step("the repair upload", func(t *testing.T) {
		repaired := repairUpload(t, previous, aKey, "spec.md", aID, deploySeed)
		if repaired.status != http.StatusCreated {
			t.Fatalf("the previous release's repair upload of A: %s, want it stored", repaired)
		}
		if text := previous.documentText(t, aID); strings.Contains(text, restoreWord) {
			t.Fatalf("after the repair upload A reads %q, want it without its list", text)
		}
		if answer := editsWrite(t, previous, aID, []map[string]any{{"op": "insert", "after": "block:d1", "markdown": "A paragraph the previous release wrote."}}); answer.status != http.StatusOK {
			t.Fatalf("the previous release's paragraph edit of A: %s", answer)
		}
		awaitStored(t, d.database, aID, "A paragraph the previous release wrote.")
	})

	step("the previous release's passes", func(t *testing.T) {
		// A compaction folds no document that owes a settlement, which the head's stop committed,
		// and a process sweeps the hour's compaction at its boot.
		if settlementOwed(t, d.database, neverID) {
			t.Fatal("the never-widened document owes a settlement after the head's clean stop")
		}
		ageForCompaction(t, d.database, neverID)
		if aged := agedRows(t, d.database, neverID); aged < 2 {
			t.Fatalf("the never-widened document holds %d aged rows, want more than one, so a compaction has rows to fold", aged)
		}
		stop(t, previous)
		previous = d.twoBuilds.startPrevious(row, rollbackEnv(fake, time.Hour))
		testwait.Until(t, "the previous release to index B at its latest version and to take C's windows", func() (string, bool) {
			b, c := readBlockIndex(t, d.database, bID), readBlockIndex(t, d.database, cID)
			_, stamped := mentionExcerpt(t, d.database, bID, neverKey)
			return fmt.Sprintf("B %s, mention stamped at %v; C %s", b, stamped, c),
				b.stands() && stamped != nil && *stamped == b.latest && !c.windowsOwed
		})
		if b := readBlockIndex(t, d.database, bID); b.blocks != 0 {
			t.Errorf("the previous release left B %s, want no block row", b)
		}
		if excerpt, _ := mentionExcerpt(t, d.database, bID, neverKey); excerpt != nil && *excerpt != "" {
			t.Errorf("the previous release left B's mention the excerpt %q, want none", *excerpt)
		}
		if c := readBlockIndex(t, d.database, cID); c.windows != 0 || c.windowsOwed {
			t.Errorf("the previous release left C %s, want no window row and its windows stamped current", c)
		}

		testwait.Until(t, "the previous release's compaction to fold the never-widened document", func() (int, bool) {
			aged := agedRows(t, d.database, neverID)
			return aged, aged <= 1
		})
		made, notesID := uploadWrite(t, previous, neverKey, "never-notes", "# Never widened\n\nUploaded by the previous release: "+previousReleaseWord+".\n")
		if made.status != http.StatusCreated {
			t.Fatalf("the previous release's upload of a never-widened document: %s", made)
		}
		testwait.Until(t, "the previous release's search worker to take every queue row", func() (searchQueueRead, bool) {
			read := readSearchQueue(t, d.database, notesID, previousReleaseWord)
			return read, read.queued == 0 && read.indexed
		})

		for what, id := range map[string]string{"a never-widened document": neverID, "another never-widened document": otherNeverID, "the document whose list was removed": removedID} {
			requireAdmitted(t, previous, id, d.older, writableScope, "an older client on "+what+" with the previous release alone")
			words := "Saved by the previous release " + strings.ReplaceAll(id, "-", "")
			if answer := editsWrite(t, previous, id, []map[string]any{{"op": "insert", "after": "end", "markdown": words + "."}}); answer.status != http.StatusOK {
				t.Fatalf("the previous release's save of %s: %s", what, answer)
			}
			testwait.Until(t, "the previous release to index, search and embed its save of "+what, func() (savedRead, bool) {
				read := readSaved(t, d.database, id, words)
				return read, read.done()
			})
		}
		for _, id := range []string{bID, cID} {
			atStepFive[id] = storedRows(t, d.database, id)
		}
	})

	step("roll forward", func(t *testing.T) {
		r = readRederivation(t, d.database)
		head = d.twoBuilds.startCurrent(row, rollbackEnv(fake, time.Second))
		stop(t, previous)
		waitForThePreviousBuildToLeaveTheFleet(t, d.twoBuilds)
		requireAdmitted(t, head, neverID, d.head, writableScope, "a test client on a never-widened document after the roll forward")
		requireAsRecorded := func(when string) {
			t.Helper()
			for _, document := range widened {
				if state := storedState(t, d.database, document.id); state != recorded[document.id] {
					t.Errorf("%s, %s (%s) holds\n%s\nwant the state last recorded\n%s", when, document.what, document.id, state, recorded[document.id])
				}
			}
		}
		for _, document := range widened {
			requireAdmitted(t, head, document.id, d.head, writableScope, "a test client on "+document.what+" after the roll forward")
		}
		requireAsRecorded("after the roll forward")

		line, marked := untilWithin(t, r.bound, "the head's re-derivation to mark documents (rederived= above 0)", func() (string, bool) {
			marked := rederivedLines(head.Output.String())
			if len(marked) == 0 {
				return "no block-index line names rederived= above 0", false
			}
			return marked[0], true
		})
		if marked {
			t.Logf("the head's first marking tick: %s", line)
		} else {
			t.Errorf("the head's re-derivation marked no document within %s: %s", r.bound, line)
		}
		testwait.Span(t, r.wrap(), "the re-derivation's cursor wraps the store in ceil(rows / 500) ticks at the idle period, and a "+
			"write of a document it marked would show in the decoded state only once its round has run, which no state "+
			"announces; a rewrite of a widened document would be stored within the span")
		requireAsRecorded("once the head's cursor had wrapped")
	})

	step("roll forward derives again what the earlier build wrote without the lists", func(t *testing.T) {
		awaitWithin(t, r.bound+embedDrainBound, "the block index to owe nothing and each widened document's new windows to hold vectors", func() (string, bool) {
			var reads []string
			done := true
			for _, document := range widened {
				read := readBlockIndex(t, d.database, document.id)
				reads = append(reads, document.what+" "+read.String())
				done = done && read.stands() && !read.windowsOwed && read.blocks > 0 && read.windows > 0 && read.vectors == read.windows
			}
			return strings.Join(reads, "; "), done
		})
		for _, document := range widened {
			if !blockHolds(t, d.database, document.id, document.block, document.word) {
				t.Errorf("%s holds no block row of %s whose text holds its list's %q", document.what, document.block, document.word)
			}
			if !windowHolds(t, d.database, document.id, document.block, document.word) {
				t.Errorf("no window of %s covers %s with its list's %q in the text it embeds", document.what, document.block, document.word)
			}
			if document.spec != "" {
				if text, _, held := coverageOf(t, head, document.spec, document.block); !held || !strings.Contains(text, document.word) {
					t.Errorf("the coverage of %s names %s as %q (named %t), want its list's %q", document.what, document.block, text, held, document.word)
				}
				continue
			}
			block, held := untilWithin(t, embedDrainBound, "a search for the list of "+document.what+" to name its block", func() (string, bool) {
				block, held := searchHit(t, head, document.word, d.project, document.id)
				return block, held && block == document.block
			})
			if !held {
				t.Errorf("a search for %q answers %s with the block %q, want %s", document.word, document.what, block, document.block)
			}
		}
		if _, checks, _ := coverageOf(t, head, bKey, "b-requirement"); checks < 1 {
			t.Errorf("the coverage of B's requirement names %d serving checks, want its check", checks)
		}
		if excerpt, _ := mentionExcerpt(t, d.database, bID, neverKey); excerpt == nil || !strings.Contains(*excerpt, rollbackWord) {
			t.Errorf("B's mention of %s holds the excerpt %v, want the list item's text", neverKey, excerpt)
		}
		testwait.Until(t, "the references of B to name "+neverKey, func() (string, bool) {
			answer := head.send(t, http.MethodGet, "/api/v1/artifacts/"+bID+"/references", "", asReaderOfAsks(dispatchTestLogin))
			return answer.String(), answer.status == http.StatusOK && strings.Contains(string(answer.body), neverKey)
		})
		block, held := untilWithin(t, embedDrainBound, "a meaning search for C's list to name C's requirement", func() (string, bool) {
			block, held := searchHit(t, head, windowWord, cProject, cID)
			return block, held && block == "c-requirement"
		})
		if held {
			t.Logf("C's search hit names block %s", block)
		} else {
			t.Errorf("a meaning search for %q answers C with the block %q, want c-requirement", windowWord, block)
		}
		for what, id := range map[string]string{"B": bID, "C": cID} {
			if now := storedRows(t, d.database, id); now != atStepFive[id] {
				t.Errorf("the re-derivation changed %s's stored rows:\nbefore %s\nafter  %s", what, atStepFive[id], now)
			}
		}
	})

	step("the widened documents take an edit", func(t *testing.T) {
		edits := map[string]string{}
		for _, document := range widened {
			words := "Edited after the roll forward " + strings.ReplaceAll(document.id, "-", "")
			edits[document.id] = words
			requireTaken(t, head, d.database, editsWrite(t, head, document.id, []map[string]any{{"op": "insert", "into": "block:" + document.block, "markdown": "- " + words + "."}}),
				document.id, words, "an edit inside the list's block of "+document.what)
			if state := storedState(t, d.database, document.id); !strings.Contains(state, document.word) {
				t.Errorf("after its edit %s holds %s, without its list's %q", document.what, state, document.word)
			}
		}
		// The restore step counts the documents the re-derivation marks over a wrap, so each edit's
		// version is indexed, windowed and excerpted before it starts.
		awaitWithin(t, r.bound+embedDrainBound, "each edited document's derived state to stand at the version holding its edit", func() (string, bool) {
			var reads []string
			done := true
			for _, document := range widened {
				read := readBlockIndex(t, d.database, document.id)
				edited := !settlementOwed(t, d.database, document.id) && strings.Contains(versionText(t, d.database, document.id, read.latest), edits[document.id])
				reads = append(reads, fmt.Sprintf("%s edited in its latest version %t, %s", document.what, edited, read))
				done = done && edited && read.stands() && !read.windowsOwed && read.vectors == read.windows
			}
			owed := excerptOwedVersion(t, d.database, bID)
			excerpt, _ := mentionExcerpt(t, d.database, bID, neverKey)
			listed := excerpt != nil && strings.Contains(*excerpt, rollbackWord)
			reads = append(reads, fmt.Sprintf("B owes its excerpts at version %d, and its mention's excerpt is its list item's text %t", owed, listed))
			return strings.Join(reads, "; "), done && owed == 0 && listed
		})
	})

	step("restore the dropped block", func(t *testing.T) {
		listing := rollbackWidenedLosses(t, d, firstStart)
		t.Logf("widened-losses --since %s:\n%s", firstStart.UTC().Format(time.RFC3339Nano), listing)
		// A line of a version the command cannot read, or of a document that owes a settlement,
		// names no lost block, so a lost block of A, D or the document whose list was removed is
		// read from the other lines; a never-widened document is named on no line at all.
		var losses strings.Builder
		for line := range strings.Lines(listing) {
			if !strings.HasPrefix(line, "unreadable ") && !strings.HasPrefix(line, "settlement owed ") {
				losses.WriteString(line)
			}
		}
		for what, id := range map[string]string{"A": aID, "D": dID, "the document whose list was removed": removedID} {
			if !strings.Contains(losses.String(), id) {
				t.Errorf("widened-losses lists no lost block of %s (%s)", what, id)
			}
		}
		for what, id := range map[string]string{"a never-widened document": neverID, "another never-widened document": otherNeverID} {
			if strings.Contains(listing, id) {
				t.Errorf("widened-losses names %s (%s), which never held widened content", what, id)
			}
		}
		var version struct {
			Markdown string `json:"markdown"`
		}
		getJSON(t, head, "/api/v1/artifacts/"+aID+"/versions/"+strconv.Itoa(aBefore), &version)
		var cut struct {
			Markdown string `json:"markdown"`
		}
		getJSON(t, head, "/api/v1/artifacts/"+aID+"/text?"+url.Values{"as_of": {aCut.UTC().Format(time.RFC3339Nano)}}.Encode(), &cut)
		dropped := blockMarkdown(t, version.Markdown, "requirement", "a-listed")
		if !strings.Contains(dropped, restoreWord) {
			t.Fatalf("A's version %d holds the requirement a-listed as %q, without its list", aBefore, dropped)
		}
		if atCut := blockMarkdown(t, cut.Markdown, "requirement", "a-listed"); atCut != dropped {
			t.Fatalf("A at the cut %s holds the requirement a-listed as %q, and its version %d as %q", aCut, atCut, aBefore, dropped)
		}
		if answer := editsWrite(t, head, aID, []map[string]any{{"op": "insert", "after": "block:check", "markdown": dropped}}); answer.status != http.StatusOK {
			t.Fatalf("the anchored insert of A's dropped requirement: %s", answer)
		}
		text := head.documentText(t, aID)
		if !strings.Contains(text, restoreWord) || !strings.Contains(text, "A paragraph the previous release wrote.") {
			t.Fatalf("after the restore A reads %q, want its list back and the previous release's paragraph kept", text)
		}
		testwait.Until(t, "the coverage of A to read its restored list", func() (string, bool) {
			text, _, held := coverageOf(t, head, aKey, "a-listed")
			return text, held && strings.Contains(text, restoreWord)
		})
		testwait.Until(t, "a search for A's restored list to find A", func() (string, bool) {
			block, held := searchHit(t, head, restoreWord, "", aID)
			return block, held
		})

		awaitWithin(t, r.bound+embedDrainBound, "A's windows to stand for its restored blocks", func() (string, bool) {
			a := readBlockIndex(t, d.database, aID)
			return a.String(), a.stands() && !a.windowsOwed && a.vectors > 0 && a.vectors == a.windows && windowHolds(t, d.database, aID, "a-listed", restoreWord)
		})
		from := len(head.Output.String())
		watch := r.wrap() + 2*docs.BlockIndexReconcileInterval
		testwait.Span(t, watch, "a wrap of the re-derivation's cursor and two ticks more at the idle period, in which a document "+
			"it marks again shows as a block-index line naming rederived= above 0")
		if marked := rederivedLines(head.Output.String()[from:]); len(marked) > 0 {
			t.Errorf("after the restore, the head's re-derivation marked documents again within %s: %q", watch, marked)
		}
	})
}
