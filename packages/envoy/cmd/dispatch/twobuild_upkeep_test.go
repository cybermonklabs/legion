//go:build twobuild

package main

//ci:reads packages/envoy/cmd/dispatch-seed/** the two cold-start tests build and run dispatch-seed
//ci:reads packages/envoy/internal/dispatch/embedqueue/testdata/head_coverage_query.sql the two-build tests compare the head route with the source
//ci:reads packages/envoy/internal/dispatch/embedqueue/testdata/main_coverage_query.sql the upkeep rows read main's frozen coverage texts (readCoverageOracles)
//ci:reads packages/envoy/internal/dispatch/embedqueue/testdata/main_route_coverage_statement.sql the upkeep rows read main's frozen coverage texts (readCoverageOracles)
//ci:reads packages/envoy/internal/dispatch/embedqueue/testdata/main_route_coverage_settings.sql the upkeep rows read main's frozen coverage texts (readCoverageOracles)

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const upkeepFixtureProject = "UPKP"
const rejectedUpkeepText = "upkeep fixture rejected text"

// upkeepIssueTextHash is the hash of the current text of the issue i, as a queue row and a vector
// row of that text hold it in content_hash.
const upkeepIssueTextHash = `encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')`

// releaseBeforeProcesses is the server_processes rows of the release before: those with no row of
// server_process_search_upkeep, which the head's admission writes beside its own.
const releaseBeforeProcesses = `server_processes
	where not exists (select from server_process_search_upkeep s where s.instance = server_processes.instance)`

func TestTheReleaseBeforeWritesBesideTheHeadAndBothRoutesAnswerTheSource(t *testing.T) {
	previous := openPreviousBuild(t)
	db := storetest.OpenFrom(t, "upkeep previous schema "+previous.dir, func(url string) error {
		migrateInOrder(t, url, laneStep{previous.executable(), "boot"})
		return nil
	})
	if upkeepSQLBool(t, db, `select to_regclass('embedding_queue') is not null`) {
		t.Skip("this lane uses the head as both builds; the case requires the schema from before upkeep")
	}
	// Past the skip the previous build is of another commit than this checkout, so this tree's
	// server is the stamped ordinary build, as newTwoBuildsOf takes it.
	pair := &twoBuilds{dispatchPair: newPairOn(t, db), build: previous, executable: currentTwoBuildExecutable(t)}
	older := pair.startPrevious(t, nil)
	source := readCoverageOracles(t).before
	older.call(t, http.MethodPost, "/api/v1/projects", `{"key":"UPKP","name":"Upkeep rollout"}`, http.StatusCreated)
	before := createUpkeepIssue(t, older, "Written before the migration")
	// An issue the test never writes again: its item and its document's windows stay pending through
	// the migration and the head's activation, which must keep both.
	untouched := createUpkeepIssue(t, older, "An issue the test never writes again")
	testwait.Until(t, "the earlier build to window the untouched issue's document", func() (withOutput[bool], bool) {
		windowed := upkeepSQLBool(t, db, `select exists (select from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1)`,
			untouched.PrimaryArtifactID)
		return readWith(windowed, older.Output), windowed
	})
	testwait.Eventually(t, "the earlier build to finish its boot count pass", func() bool {
		return older.logged(coverageFilledLine) || older.logged(coverageRecountedLine)
	})
	// Every item and each owner's windows before the head starts, which later reads compare with:
	// the test writes only the first issue's own document after this.
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	windows := upkeepWindows(t, db, releaseBeforeShape)
	written := "document_block:" + before.PrimaryArtifactID
	migration := coverageHold(t, db, "handoffs")
	current := pair.executable.start(t, pair.databaseURL(t), pair.options(nil))
	requireHeld(t, migration, "migration on handoffs")
	upkeepTitle(t, older, before.Key, "Written while the migration waits")
	endHold(t, migration)
	waitTwoBuildHealthy(t, current)
	requireEarlierUpkeep(t, db)
	upkeepVersion(t, older, before.Key, "An old write on the expanded schema.")
	upkeepTitle(t, current, before.Key, "A head write beside the earlier build")
	assertUpkeepRoutes(t, db, source, older, current)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape), written)

	// A restart on filled counts recounts immediately. Hold that recount away
	// from the API's write, and verify both reads before and after its correction.
	stop(t, older)
	recount := holdInTransaction(t, db, `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`)
	older = pair.startPrevious(t, nil)
	requireHeld(t, recount, "the release before's recount")
	upkeepVersion(t, older, before.Key, "An old write before its recount commits.")
	if upkeepSQLBool(t, db, `select exists(select from embedding_queue where kind='issue' and id=$1
		and text_snapshot like '%An old write before its recount commits.%')`, before.Key) {
		t.Fatal("the head applied the insert while the previous release still served")
	}
	assertUpkeepRoutes(t, db, source, older, current)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape), written)
	endHold(t, recount)
	older.waitForLog(t, 30*time.Second, coverageRecountedLine)
	assertUpkeepRoutes(t, db, source, older, current)
	holdHeadUpkeepRecount(t, db)
	// Every item as the release before leaves it, which the head's activation must keep.
	beforeActivation := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	upkeepWaitFor(t, db, "the head to take the insert after the earlier recount", `select exists (select from
		embedding_queue q join issues i on q.kind='issue' and q.id=i.key
		where i.key=$1 and q.project_key=i.project_key and q.content_hash = `+upkeepIssueTextHash+`)`, before.Key)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), current)
	requireUpkeepItemsKept(t, beforeActivation, requireUpkeepItemsMatchSource(t, db, headShape), written)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, headShape), written)
	waitForNoUpkeepMarks(t, db)
	requireQueueAgreesWithOldShape(t, db)
}

func TestARollbackToTheReleaseBeforeKeepsEveryItem(t *testing.T) {
	b := newTwoBuilds(t)
	if b.build.commit == defectsCheckoutCommit(t) {
		t.Skip("this lane uses the head as both builds; the case needs the release before's queue protocol")
	}
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, upkeepBlockIndexWake())
	prepareUpkeepProject(t, db, head)
	issue := createUpkeepIssue(t, head, "The head queues this issue")
	upkeepVersion(t, head, issue.Key, "The head already applied this version.")
	var post model.Comment
	upkeepRequire(t, json.Unmarshal(head.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		`{"body":"A comment whose window the release before writes again."}`, http.StatusCreated), &post))
	commentOwner := "comment/" + post.ID
	upkeepWaitFor(t, db, "the head to queue the pending issue", `select exists (select from embedding_queue where kind='issue' and id=$1)`, issue.Key)
	waitForBlockIndex(t, db, "the head's block index to queue its pending window", `select exists (
		select from embedding_queue where kind='document_block' and split_part(id,'#',1)=$1)`, issue.PrimaryArtifactID)
	waitForBlockIndex(t, db, "the head's block index to queue the comment's window", `select exists (
		select from embedding_queue where kind='comment_block' and split_part(id,'#',1)=$1)`, commentOwner)
	waitForNoOwnerOwedWindows(t, db)
	waitForNoUpkeepMarks(t, db)
	stop(t, head)
	// Leave the issue's document and its comment with no window and owed their windows, as a head
	// that stops before its block index has windowed them leaves them: the release before's boot
	// block index writes those windows before its registration turns marking off, so their marks
	// stand while only the release before runs. A queued window's class follows its queue row, so
	// only a window with no queue row moves a count when the release before, which writes no queue
	// row, writes it. The routes count comment windows, so the comment's marks are ones a returning
	// head that applied them twice would show. That head's activation counts those writes from the
	// source rows and deletes the window and count marks its snapshot sees (upkeep's fillCounts),
	// so each is counted once.
	for _, owner := range []struct{ kind, key string }{{"document_block", issue.PrimaryArtifactID}, {"comment_block", commentOwner}} {
		upkeepExec(t, db, `delete from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2`, owner.kind, owner.key)
		if tag, err := db.Pool.Exec(t.Context(), `delete from embeddings
			where kind = $1 and split_part(id, '#', 1) = $2`, owner.kind, owner.key); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("the head left no window of %s %s to take away: %d rows, %v", owner.kind, owner.key, tag.RowsAffected(), err)
		}
	}
	upkeepExec(t, db, `update document_block_versions set windows_owed_at = now() where artifact_id = $1::uuid`, issue.PrimaryArtifactID)
	upkeepExec(t, db, `update comment_block_state set windows_owed_at = now() where comment_id = $1::uuid`, post.ID)

	var kinds, ids, hashes, projects []string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select array_agg(kind order by kind,id), array_agg(id order by kind,id),
		array_agg(content_hash order by kind,id), array_agg(coalesce(project_key,'') order by kind,id)
		from embedding_queue where not dead`).Scan(&kinds, &ids, &hashes, &projects))
	// Hold only the scanner's due time until the first route read, so that
	// the read actually covers pending text rather than a completed store.
	upkeepExec(t, db, `update embeddings e set next_attempt_at='infinity'
		from unnest($1::text[],$2::text[]) k(kind,id) where (e.kind,e.id)=(k.kind,k.id)`, kinds, ids)
	// The setup's removals above mark too, one for each window. A head that stopped before its block
	// index windowed these owners left no such marks, and a returning head that applied marks again
	// would cancel each against the boot pass's rewrite of the same window, so no count would show
	// it. The test removes them: every mark of the worker's own sources that stands from here is the
	// boot pass's, and the returning head refills its counts from the source, since the release
	// before's registration clears activated_at.
	upkeepExec(t, db, `delete from search_upkeep_marks where source = any($1)`, upkeep.OwnSources)
	// Each owner's windows before the rollback, which later reads compare with: the test writes only
	// the issue's document, and owners of its own, after this.
	windows := upkeepWindows(t, db, releaseBeforeShape)
	written := "document_block:" + issue.PrimaryArtifactID
	// The windows the boot pass writes are pending rows the hold above does not cover, so the release
	// before's model holds every document call until the route read: no store lands between the
	// route's read and the source statement's.
	model := heldUpkeepModelOf(t, func([]string) bool { return true })
	// The release before's block index starts before it registers, but nothing orders its first
	// pass before that registration. The test deletes the block-index periods already served (the
	// lane template's boot), so that pass runs as the process starts rather than after the
	// 30-second interval, and holds the registry's lock, which each admission of
	// processes.Register takes first (rankFirstRegistryLock), until the boot pass has written a
	// comment or ask window mark: the routes count those windows, so a returning head that applied
	// such a mark twice would show it, where a run whose standing marks were the document's alone
	// compared no count they move. While the head is stopped only that registration turns marking
	// off, so marking off during the hold means the registration did not wait for the lock.
	const countedWindowMark = `select exists (select from search_upkeep_marks
		where source = 'window' and kind in ('comment_block', 'ask_part'))`
	upkeepExec(t, db, `delete from duty_passes where lease = $1 or starts_with(lease, $1 || '/')`, docs.BlockIndexLease)
	registry := holdInTransaction(t, db, fmt.Sprintf("select pg_advisory_xact_lock(%d)", rankFirstRegistryLock))
	older := b.launchPrevious(t, model.env)
	testwait.Until(t, "the release before's boot block index to leave a comment or ask window mark before it registers", func() (withOutput[bool], bool) {
		requireBooting(t, older)
		if upkeepSQLBool(t, db, `select not marking from search_upkeep_state where id`) {
			t.Fatalf("the release before registered while the test held the registry's lock. %s", older.Output)
		}
		marked := upkeepSQLBool(t, db, countedWindowMark)
		return readWith(marked, older.Output), marked
	})
	release(t, registry)
	waitTwoBuildHealthy(t, older)
	requireEarlierUpkeep(t, db)
	// The marks of the writes made before the release before registered. They stay until a head
	// activates again.
	leftover := ownUpkeepMarks(t, db)
	if !upkeepSQLBool(t, db, countedWindowMark) {
		t.Fatalf("the boot pass's comment or ask window marks were gone once the release before registered: marks %v", leftover)
	}
	source := readCoverageOracles(t).before
	assertUpkeepRoutes(t, db, source, older)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape), written)
	model.open()
	upkeepExec(t, db, `update embeddings e set next_attempt_at=now()
		from unnest($1::text[],$2::text[]) k(kind,id) where (e.kind,e.id)=(k.kind,k.id)`, kinds, ids)
	upkeepExec(t, db, `select pg_notify('dispatch_embeddings','')`)
	upkeepWaitFor(t, db, "the rollback scanner to store every item the head left pending", `select not exists (
		select from unnest($1::text[],$2::text[],$3::text[],$4::text[]) k(kind,id,hash,project)
		left join embeddings e using(kind,id)
		where e.embedding is null or e.embedded_hash is distinct from k.hash or coalesce(e.project_key,'') <> k.project
	)`, kinds, ids, hashes, projects)

	older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		`{"name":"verification.md","content":":::check{#upkeep surface=\"cli\" run=\"go test\"}\nA check with a stored result.\n:::\n"}`, http.StatusCreated)
	until := time.Now().Add(30 * time.Second)
	for n := 0; time.Now().Before(until); n++ {
		upkeepTitle(t, older, issue.Key, fmt.Sprintf("A title written after rollback %d", n))
		upkeepVersion(t, older, issue.Key, fmt.Sprintf("A version written after rollback %d.", n))
		older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"A window the older index must write."}`, http.StatusCreated)
		older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", fmt.Sprintf(`{"check":"upkeep","verdict":"pass","commit":"%040x","surface":"cli","negative_control":"Dropped the stored result's write and saw the run fail."}`, n+1), http.StatusCreated)
		recordUpkeepHandoff(t, older, issue.Key)
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(2 * time.Second):
		}
	}
	upkeepWaitFor(t, db, "the older index to write a comment window", `select exists (select from embeddings where kind='comment_block')`)
	// While only the release before runs, its writes leave no mark: its registration turned marking
	// off and set activated_at to null, which makes a returning head refill the counts.
	if !upkeepSQLBool(t, db, `select not marking and activated_at is null from search_upkeep_state where id`) {
		t.Fatal("search upkeep stayed on while only the release before ran")
	}
	if !upkeepSQLBool(t, db, `select not exists (select from search_upkeep_marks
		where source = any($1) and id <> all($2::bigint[]))`, upkeep.OwnSources, leftover) {
		t.Fatal("the release before's writes after it registered left marks of the worker's own sources")
	}
	beforeActivation := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	// Each owner's windows as the release before leaves them, the comments and documents it wrote
	// among them, which the head's reactivation must keep.
	rolled := upkeepWindows(t, db, releaseBeforeShape)
	requireUpkeepWindowsKept(t, windows, rolled, written)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	head = b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	requireQueueAgreesWithOldShape(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	requireUpkeepItemsKept(t, beforeActivation, requireUpkeepItemsMatchSource(t, db, headShape), written)
	requireUpkeepWindowsKept(t, rolled, upkeepWindows(t, db, headShape), written)
	requireNoUpkeepMarks(t, db)
}

func TestADeadMarkOfTheHeadStaysFailedAfterARollback(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	// The lane seed's windows before the head runs, which its activation, stores and dead mark must
	// keep: an owner the test writes later is its own. The lane's template holds a seed window only
	// where its boots served a block index tick, so a pending window of an owner nothing marks owed
	// is written here first, as the activation test writes Y.
	const seededOwner = "dead-mark-seed"
	upkeepExec(t, db, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"S","text":"A window the head must keep","covers":["S"]}]')`, seededOwner)
	seeded := upkeepWindows(t, db, releaseBeforeShape)
	if len(seeded["document_block:"+seededOwner]) != 1 {
		t.Fatalf("the old shape holds no window of %s before the head runs: %v", seededOwner, seeded)
	}
	seededItems := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	env, calls := upkeepModel(t, rejectedUpkeepText)
	head := b.startCurrent(t, env)
	prepareUpkeepProject(t, db, head)
	issue := createUpkeepIssue(t, head, rejectedUpkeepText)
	waitForUpkeepDeath(t, db, "embedding_queue", issue.Key)
	if !upkeepSQLBool(t, db, `select exists (select from embeddings where kind='issue' and id=$1 and dead and dead_model=$2)`, issue.Key, embed.BedrockModel) {
		t.Fatal("the head's terminal failure was not mirrored to the old queue")
	}
	waitForNoOwnerOwedWindows(t, db)
	waitForNoUpkeepMarks(t, db)
	// The head's own reading of every item and count before the rollback, which the release
	// before's rows must hold after it.
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	headItems := requireUpkeepItemsMatchSource(t, db, headShape)
	requireUpkeepItemsKept(t, seededItems, headItems, issue.Key, "document_block:"+issue.PrimaryArtifactID)
	requireUpkeepWindowsKept(t, seeded, upkeepWindows(t, db, headShape))
	windows := upkeepWindows(t, db, releaseBeforeShape)
	stop(t, head)
	failedCalls := calls.Load()
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	first := readUpkeepCoverage(t, older, "/api/v1/search/coverage")
	if first.Kinds.Issue.Failed != 1 {
		t.Fatalf("the first rollback read counts %+v, want one failed issue", first.Kinds.Issue)
	}
	requireUpkeepItemsKept(t, headItems, requireUpkeepItemsMatchSource(t, db, releaseBeforeShape))
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape))
	probe := createUpkeepIssue(t, older, "A later healthy issue proves its scanner ran")
	upkeepWaitFor(t, db, "the earlier scanner to store the healthy probe", `select exists (select from embeddings where kind='issue' and id=$1 and embedding is not null)`, probe.Key)
	if n := calls.Load(); n != failedCalls {
		t.Fatalf("the earlier scanner called the model for the dead issue %d times", n-failedCalls)
	}
	assertUpkeepRoutes(t, db, readCoverageOracles(t).before, older)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireNoUpkeepMarks(t, db)
}

func TestTheActivationReconcilesTheQueueWithTheOldShape(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, upkeepBlockIndexWake())
	prepareUpkeepProject(t, db, head)
	x := createUpkeepIssue(t, head, "Issue X at B")
	z := createUpkeepIssue(t, head, rejectedUpkeepText)
	witness := createUpkeepIssue(t, head, "A separate issue that stays searchable")
	const yOwner, y = "older-shape", "older-shape#Y"
	upkeepExec(t, db, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"Y","text":"Revision Y","covers":["Y"]}]')`, yOwner)
	var post model.Comment
	upkeepRequire(t, json.Unmarshal(head.call(t, http.MethodPost, "/api/v1/issues/"+x.Key+"/comments", `{"body":"Window W will be removed."}`, http.StatusCreated), &post))
	owner := "comment/" + post.ID
	waitForBlockIndex(t, db, "the block index to queue window W", `select exists(select from embedding_queue where kind='comment_block' and split_part(id,'#',1)=$1)`, owner)
	var w string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select id from embedding_queue where kind='comment_block' and split_part(id,'#',1)=$1`, owner).Scan(&w))
	upkeepWaitFor(t, db, "X, Y, Z and W to enter the head queue", `select count(*)=4 from embedding_queue where id=any($1)`, []string{x.Key, y, z.Key, w})
	waitForNoOwnerOwedWindows(t, db)
	waitForNoUpkeepMarks(t, db)
	// Do not let the earlier scanner win a race with the edit or the delete.
	upkeepExec(t, db, `update embeddings set next_attempt_at='infinity' where id=any($1)`, []string{x.Key, w})
	// Keep every other pending item pending through the activation too, but Y and the witness, which
	// the release before must store, and Z, which it must fail: the activation's copy of the pending
	// items then covers items the test does not name.
	upkeepExec(t, db, `update embeddings set next_attempt_at='infinity'
		where embedded_hash is distinct from content_hash and not dead and not (id = any($1))`, []string{y, witness.Key, z.Key})
	upkeepExec(t, db, `create function test_keep_old_text_due_later() returns trigger language plpgsql as $$
		begin new.next_attempt_at := 'infinity'; return new; end $$;
		create trigger test_keep_old_text_due_later before update of content_hash on embeddings for each row
		when (new.kind='issue' and new.id=`+store.QuoteLiteral(x.Key)+`) execute function test_keep_old_text_due_later()`)
	env, _ := upkeepModel(t, rejectedUpkeepText)
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, false)
	older.call(t, http.MethodDelete, "/api/v1/comments/"+post.ID, "", http.StatusOK)
	upkeepTitle(t, older, x.Key, "Issue X at C")
	upkeepWaitFor(t, db, "the earlier embedder to store Y", `select
		exists (select from embeddings where id=$1 and embedding is not null and embedded_hash=content_hash)`, y)
	upkeepWaitFor(t, db, "the release before to store the searchable issue's vector", `select
		exists (select from embeddings where kind='issue' and id=$1 and embedding is not null and embedded_hash=content_hash)`, witness.Key)
	waitForUpkeepDeath(t, db, "embeddings", z.Key)
	// The activation is a repair, so every item's expected state is read here, from the release
	// before's rows, before it runs; it must leave each item as it found it.
	before := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	requireUpkeepItemsSame(t, before, requireUpkeepItemsMatchSource(t, db, headShape))
	if !upkeepSQLBool(t, db, `select exists (select from embedding_queue where kind='issue' and id=$1 and text_snapshot like 'Issue X at C%')
		and exists (select from embedding_queue where kind='issue' and id=$2 and dead)
		and not exists (select from embedding_queue where id=any($3))
		and not exists (select from embeddings where id=$1 and embedding is not null and text_snapshot like 'Issue X at B%')`,
		x.Key, z.Key, []string{y, w}) {
		t.Fatal("activation did not replace X, remove Y and W, preserve Z's dead mark, and leave no vector for B")
	}
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	// Run an actual meaning query with an unrelated word: the fixture's
	// query vector matches every stored vector, and no keyword can match X.
	stop(t, head)
	head = b.startCurrent(t, env)
	var search displaymodel.SearchResponse
	upkeepRequire(t, json.Unmarshal(head.call(t, http.MethodGet, "/api/v1/search?q=xyzzypair", "", http.StatusOK), &search))
	if search.Degraded != "" {
		t.Fatalf("meaning search fell back to keywords: %s", search.Degraded)
	}
	foundWitness := false
	for _, hit := range search.Results {
		if hit.Kind == "issue" && hit.ID == x.Key {
			t.Fatalf("meaning search returned X before its new text was embedded: %+v", hit)
		}
		if hit.Kind == "issue" && hit.ID == witness.Key {
			foundWitness = true
		}
	}
	if !foundWitness {
		t.Fatalf("meaning search did not return the embedded control issue %s", witness.Key)
	}
	requireNoUpkeepMarks(t, db)
}

func TestAWindowTheReleaseBeforeStoredKeepsItsWriteTime(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	stop(t, head)
	// Postpone the old scanner's first pass over the comment until the test
	// records the difference between when it was written and when it was stored.
	upkeepExec(t, db, `create function test_postpone_old_comment() returns trigger language plpgsql as $$
		begin new.next_attempt_at := 'infinity'; return new; end $$;
		create trigger test_postpone_old_comment before insert on embeddings for each row
		when (new.kind='comment_block') execute function test_postpone_old_comment()`)
	env, _ := upkeepModel(t, "")
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, false)
	prepareUpkeepProjectWithoutGate(t, older)
	issue := createUpkeepIssue(t, older, "An older issue's comment window")
	var comment model.Comment
	upkeepRequire(t, json.Unmarshal(older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		`{"body":"The earlier build indexes this window and stores it under model A."}`, http.StatusCreated), &comment))
	owner := "comment/" + comment.ID
	upkeepWaitFor(t, db, "the earlier block index to write the window", `select exists(select from embeddings where kind='comment_block' and split_part(id,'#',1)=$1)`, owner)
	var window string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select id from embeddings where kind='comment_block' and split_part(id,'#',1)=$1`, owner).Scan(&window))
	upkeepExec(t, db, `update embeddings set pending_since=now()-interval '10 minutes', next_attempt_at=now() where kind='comment_block' and id=$1`, window)
	upkeepExec(t, db, `select pg_notify('dispatch_embeddings','')`)
	upkeepWaitFor(t, db, "the release before to store its window", `select exists (select from embeddings where id=$1 and embedding is not null
		and embedded_at > pending_since + interval '9 minutes')`, window)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	head = b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	modelB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "keep the foreign vector while the test reads its age", http.StatusServiceUnavailable)
	}))
	t.Cleanup(modelB.Close)
	foreign := b.startCurrent(t, map[string]string{
		"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": modelB.URL,
		"DISPATCH_AZURE_EMBED_KEY": "fixture", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "100000",
	})
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), foreign)
	for _, p := range []*dispatchProcess{head, foreign} {
		for _, path := range upkeepCoveragePaths {
			report := readUpkeepCoverage(t, p, path)
			if p == head && report.Identity != nil || p == foreign && (report.Identity == nil || !strings.HasPrefix(*report.Identity, "azure:")) {
				t.Fatalf("%s reported the wrong model identity: %v", path, report.Identity)
			}
			if age := report.Kinds.CommentBlock.OldestLackingSeconds; age == nil || *age < 9*60 {
				t.Fatalf("%s has age %v; want the oldest window's write time, at least 9 minutes ago", path, age)
			}
		}
	}
	requireNoUpkeepMarks(t, db)
}

func TestTheReleaseBeforesScannerAndTheHeadsHoldStoreEachResultOnce(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	recordUpkeepStores(t, db)
	env, _ := upkeepModel(t, "")
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	head := b.startCurrent(t, env)
	prepareUpkeepProjectWithoutGate(t, head)
	first := createUpkeepIssue(t, head, "Stored only by the release before")
	upkeepWaitFor(t, db, "the earlier scanner to store its item", `select exists(select from test_upkeep_stores where id=$1)`, first.Key)
	if upkeepSQLBool(t, db, `select exists (select from duty_holds where name='dispatch-embed-queue' and expires_at>clock_timestamp())`) {
		t.Fatal("the head acquired the embedding hold while the older process served")
	}
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	second := createUpkeepIssue(t, head, "Stored only by the head")
	upkeepWaitFor(t, db, "the head holder to store its item", `select exists(select from test_upkeep_stores where id=$1)`, second.Key)
	waitForNoUpkeepMarks(t, db)
	if !upkeepSQLBool(t, db, `select count(*)=2 and count(distinct id)=2 from test_upkeep_stores where kind='issue' and id=any($1)`, []string{first.Key, second.Key}) {
		t.Fatal("the scanner and holder did not store one result per issue")
	}
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	requireNoUpkeepMarks(t, db)
}

// The release before's scanner holds a batch outstanding, its answer held back by the model,
// when its process's registration ages out. The fleet gate opens, a head process takes the
// embedding hold and starts a batch of its own, and a second head process takes the hold over
// while that batch is outstanding. The test then lets each held answer return in its own order:
// the second head's first, then the first head's, after the second head stored, then the release
// before's, last, so each late store meets the head's guards. Once the work drains, each item of
// the run holds the vector of its current text, stored once.
func TestATakeoverWhileTheReleaseBeforesScannerRunsStoresEachResultOnce(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	recordUpkeepStores(t, db)
	olderModel := heldUpkeepModel(t)
	older := b.startPrevious(t, olderModel.env)
	requireEarlierUpkeep(t, db)
	heads := make([]upkeepHead, 2)
	for i := range heads {
		heads[i].tag = fmt.Sprintf("head-%d", i+1)
		heads[i].model = heldUpkeepModel(t)
		heads[i].process = startTaggedCurrent(t, b, heads[i].model.env, heads[i].tag)
	}
	for _, head := range heads {
		waitTwoBuildHealthy(t, head.process)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the release before's output:\n%s", older.Output.String())
			for _, head := range heads {
				t.Logf("%s's output:\n%s", head.tag, head.process.Output.String())
			}
		}
	})
	prepareUpkeepProjectWithoutGate(t, older)
	x := createUpkeepIssue(t, older, "X, held by the release before's scanner, "+heldUpkeepWord)
	olderModel.awaitHeld(t, "the release before's scanner to call the model for "+x.Key, x.Title)

	// The release before's process keeps running, its batch outstanding, while its registration
	// ages out: each of its heartbeats is refused from here, and its row goes, as the prune takes
	// the row of a process whose heartbeat lapsed.
	var instance string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select instance::text from `+releaseBeforeProcesses).Scan(&instance))
	upkeepExec(t, db, `create function test_refuse_older_heartbeat() returns trigger language plpgsql as $$
		begin raise exception 'the test keeps this process of the release before out of the registry'; end $$;
		create trigger test_refuse_older_heartbeat before insert or update on server_processes for each row
		when (new.instance = `+store.QuoteLiteral(instance)+`::uuid) execute function test_refuse_older_heartbeat();
		delete from server_processes where instance = `+store.QuoteLiteral(instance)+`::uuid`)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)

	y := createUpkeepIssue(t, heads[0].process, "Y, the head's own batch, "+heldUpkeepWord)
	var first, second *upkeepHead
	testwait.Until(t, "a head process to take the hold and call the model for "+y.Key, func() (string, bool) {
		for i := range heads {
			if heads[i].model.holds(y.Title) {
				first, second = &heads[i], &heads[1-i]
				return "", true
			}
		}
		return heads[0].model.String() + "; " + heads[1].model.String(), false
	})
	var former string
	var expires time.Time
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select holder::text, expires_at from duty_holds
		where name = $1 and expires_at > clock_timestamp()`, embedqueue.HoldName).Scan(&former, &expires))
	// A holder sees its hold lost at a renewal that finds the row another's, or at its loss
	// deadline, its last renewal's send plus the TTL less the margin. Each write of duty_holds from
	// the first holder's sessions is refused from just after a renewal, so it renews nothing and
	// finds no row another's until that deadline, and the takeover comes well inside it.
	upkeepWaitFor(t, db, "the first head process to renew its hold", `select expires_at > $3 from duty_holds
		where name = $1 and holder = $2::uuid`, embedqueue.HoldName, former, expires)
	upkeepExec(t, db, `create function test_refuse_former_holder() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses this head process''s writes of duty_holds'; end $$;
		create trigger test_refuse_former_holder before insert or update or delete on duty_holds for each statement
		when (current_setting('`+upkeepProcessSetting+`', true) = `+store.QuoteLiteral(first.tag)+`)
		execute function test_refuse_former_holder();
		update duty_holds set expires_at = clock_timestamp() where name = `+store.QuoteLiteral(embedqueue.HoldName))
	upkeepWaitFor(t, db, "the second head process to take the hold over", `select exists (select from duty_holds
		where name = $1 and holder <> $2::uuid and expires_at > clock_timestamp())`, embedqueue.HoldName, former)
	second.model.awaitHeld(t, "the second head process's batch to call the model for "+y.Key, y.Title)

	var releases []upkeepRelease
	release := func(m *heldModel, whose string) time.Time {
		t.Helper()
		var at time.Time
		upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at))
		releases = append(releases, upkeepRelease{whose: whose, at: at})
		m.release(t, whose)
		return at
	}
	storedSince := `select exists (select from test_upkeep_stores where kind = 'issue' and id = $1 and stored_at > $2)`
	at := release(second.model, "the second head process's answer")
	upkeepWaitFor(t, db, "the second head process to store "+y.Key, storedSince, y.Key, at)
	at = release(first.model, "the first head process's answer")
	testwait.Until(t, "the first head process's late answer to meet its store's fence, or to be stored", func() (*cmdtest.LockedBuffer, bool) {
		if first.process.logged("dispatch embedqueue: scan", "store embeddings: "+duty.ErrHoldLost.Error()) || upkeepSQLBool(t, db, storedSince, y.Key, at) {
			return nil, true
		}
		if first.process.logged("dispatch embedqueue: stopped holding the queue", "holder="+former) {
			t.Fatalf("the first head process saw its hold lost before its late answer reached its store, so no late store was tried:\n%s", first.process.Output.String())
		}
		return first.process.Output, false
	})
	upkeepExec(t, db, `drop trigger test_refuse_former_holder on duty_holds`)
	at = release(olderModel, "the release before's answer")
	upkeepWaitFor(t, db, "the release before's scanner to store "+x.Key, storedSince, x.Key, at)

	// The claim the activation copied into the queue lapses, as it would have in the minutes the
	// age-out stands for, and the holder takes what the queue still holds.
	upkeepExec(t, db, `update embedding_queue set next_attempt_at = now() where not dead and next_attempt_at > now()`)
	upkeepExec(t, db, `select pg_notify('dispatch_embeddings', '')`)
	upkeepWaitFor(t, db, "the queue to drain", `select not exists (select from embedding_queue where not dead)`)
	waitForNoUpkeepMarks(t, db)
	requireEachUpkeepItemStoredOnce(t, db, releases)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), first.process, second.process)
}

// With the kept triggers, a registration that writes its row of server_process_search_upkeep in
// its statement leaves marking on and the activation set, and one that writes server_processes
// alone, the release before's, turns both off: the trigger server_processes_search_upkeep_off
// reads the two forms apart. The state is read before any head process runs again, so only that
// trigger can have set it.
func TestTheRegistrationTriggerReadsBothBuildsRegistrations(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	head := b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	stop(t, head)
	head = b.startCurrent(t, nil)
	registered := `select exists (select from server_processes p join server_process_search_upkeep s using (instance))`
	upkeepWaitFor(t, db, "the head process to register with its row of server_process_search_upkeep", registered)
	if marking, activated := readUpkeepState(t, db); !marking || !activated {
		t.Fatalf("a head process's registration left marking %t and activated_at set %t; want both", marking, activated)
	}
	stop(t, head)
	b.startPrevious(t, nil)
	upkeepWaitFor(t, db, "the previous build to register", `select exists (select from server_processes)`)
	if upkeepSQLBool(t, db, registered) {
		t.Skip("this lane runs the head as both builds: the previous build's registration wrote a row of server_process_search_upkeep, so it is this build's, which leaves marking on; the step needs the release before's registration, which writes server_processes alone")
	}
	if marking, activated := readUpkeepState(t, db); marking || activated {
		t.Fatalf("the release before's registration left marking %t and activated_at set %t; want neither", marking, activated)
	}
}

func TestAColdStartWithTheKeptTriggersKeepsEverySeededItem(t *testing.T) {
	testSeededColdStart(t, false)
}

func TestAColdStartOnTheDroppedSchemaEmbedsASeededQueueOnlyItem(t *testing.T) {
	testSeededColdStart(t, true)
}

func testSeededColdStart(t *testing.T, dropped bool) {
	t.Helper()
	db := storetest.Open(t)
	if dropped {
		upkeepExec(t, db, kepttriggers.DropSQL)
	}
	holdHeadUpkeepRecount(t, db)
	seed := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../dispatch-seed"})
	// Four issues give us two stored vectors to edit, without testing the
	// throughput of the embedder on the measurement corpus.
	cmd := exec.CommandContext(t.Context(), seed, "--no-migrate", "--scale", "0.0002", "--database-url", db.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed the cold start: %v\n%s", err, output)
	}
	var kind, window, first, second string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select kind,id from embedding_queue where kind='document_block' order by id limit 1`).Scan(&kind, &window))
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select min(id),max(id) from embeddings where kind='issue' and embedding is not null`).Scan(&first, &second))
	if first == second || upkeepSQLBool(t, db, `select exists(select from embeddings where kind=$1 and id=$2 and text_snapshot <> '')`, kind, window) == dropped {
		t.Fatal("the seed did not leave two embedded issues and a window in the expected old shape")
	}
	requireNoUpkeepMarks(t, db)
	unedited := seededUpkeepSnapshot(t, db, first, second)
	// The first activation is a repair, so each item's expected state is read here, before the
	// process starts, from the rows that activation reconciles from: the kept triggers' embeddings,
	// or the queue and vectors the seed wrote on the dropped schema.
	seededShape := releaseBeforeShape
	if dropped {
		seededShape = headShape
	}
	seeded := requireUpkeepItemsMatchSource(t, db, seededShape)
	seededWindows := upkeepWindows(t, db, seededShape)
	// Comment and message windows include their issue's title. Hold the block
	// index so its startup repair cannot rewrite those windows after our edits.
	const loopLeaseNamespace int32 = 0x4C4F4F50 // duty's two-key "LOOP" namespace
	holdUpkeepSessionLock(t, db, "$1, hashtext($2)", loopLeaseNamespace, docs.BlockIndexLease)
	// Hold the worker before step 1, then hold only step 3's write to the
	// counts table. The API can keep committing while both holds stand.
	gateHold := takeUpkeepLaneHold(t, db)
	// A transaction-held table lock here would itself be an open transaction
	// that step 1 has to wait for. The statement trigger waits on a session lock.
	upkeepExec(t, db, `create function test_hold_upkeep_fill() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(hashtext('test-upkeep-fill')); return null; end $$;
		create trigger test_hold_upkeep_fill before delete on search_upkeep_counts
		for each statement execute function test_hold_upkeep_fill()`)
	fillPID, releaseFill := holdUpkeepSessionLock(t, db, "hashtext($1)", "test-upkeep-fill")
	p := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}})
	defer func() {
		if t.Failed() {
			t.Logf("Dispatch output:\n%s", p.Output.String())
		}
	}()
	p.waitHealthy(t)
	if !dropped {
		testwait.Eventually(t, "the first fill of the kept counts", func() bool { return filled(t, db) })
	}
	upkeepTitle(t, p, first, "A cold edit before marking begins")
	if dropped {
		requireBothUpkeepRoutesNotFilled(t, p)
	} else {
		assertUpkeepRoutes(t, db, readCoverageOracles(t).before, p)
	}
	upkeepRequire(t, gateHold.Release(t.Context()))
	testwait.Until(t, "activation's first fill to wait on the session lock", func() (withOutput[int], bool) {
		var waiters int
		upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select count(*) from pg_locks
			where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))`, fillPID).Scan(&waiters))
		return readWith(waiters, p.Output), waiters > 0
	})
	upkeepTitle(t, p, second, "A cold edit after marking begins")
	if dropped {
		requireBothUpkeepRoutesNotFilled(t, p)
	} else {
		assertUpkeepRoutes(t, db, readCoverageOracles(t).before, p)
	}
	releaseFill()
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	requireUpkeepItemsSame(t, seeded, requireUpkeepItemsMatchSource(t, db, headShape), first, second)
	if !upkeepSQLBool(t, db, `select count(*)=2 from embedding_queue where kind='issue' and id=any($1) and text_snapshot like 'A cold edit%'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select count(*)=2 and count(distinct id)=2 from search_upkeep_enqueues
			where kind='issue' and id=any($1) and outcome='queued'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window) {
		t.Fatal("activation did not preserve the seed's waiting window and enqueue each cold edit once")
	}
	requireSeededUpkeepSnapshot(t, unedited, seededUpkeepSnapshot(t, db, first, second))
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	stop(t, p)
	env, _ := upkeepModel(t, "")
	p = startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{Env: env})
	p.waitHealthy(t)
	upkeepWaitFor(t, db, "the first vector for the seeded window", `select exists(select from embeddings where kind=$1 and id=$2 and embedding is not null)
		and not exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window)
	testwait.Until(t, "the model to finish the seed's other waiting items", func() (withOutput[int], bool) {
		var pending int
		upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select count(*) from embedding_queue where not dead`).Scan(&pending))
		return readWith(pending, p.Output), pending == 0
	})
	waitForNoUpkeepMarks(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	requireUpkeepItemsMatchSource(t, db, headShape)
	// The block index stays held, so the embedder's stores keep each seeded window: on the dropped
	// schema a queued window has no other row, and a store that dropped its queue row would leave
	// nothing that asks for it.
	requireUpkeepWindowsKept(t, seededWindows, upkeepWindows(t, db, headShape))
	requireNoUpkeepMarks(t, db)
}

func requireBothUpkeepRoutesNotFilled(t *testing.T, p *dispatchProcess) {
	t.Helper()
	for _, path := range upkeepCoveragePaths {
		answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusServiceUnavailable || !strings.Contains(string(answer.body), "SEARCH_COVERAGE_NOT_FILLED") {
			t.Fatalf("%s before activation: %s", path, answer)
		}
	}
}

func requireEarlierUpkeep(t *testing.T, db *store.Store) {
	t.Helper()
	if !upkeepSQLBool(t, db, `select exists (select from `+releaseBeforeProcesses+`)`) {
		t.Skip("this lane uses the head as both builds; the case needs the release before's queue protocol")
	}
}

func ageOutEarlierUpkeep(t *testing.T, db *store.Store) {
	t.Helper()
	if upkeepSQLBool(t, db, `select exists (select from `+releaseBeforeProcesses+`)`) {
		t.Fatal("the release before still has a process row after shutdown")
	}
	// Tests first observe a graceful exit. Then advance the grace period without
	// sleeping through two and a half minutes of wall time in every case.
	upkeepExec(t, db, `update search_upkeep_state set older_seen_at=clock_timestamp()-interval '3 minutes' where id`)
}

func waitForUpkeepGate(t *testing.T, db *store.Store, want bool) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the upkeep gate to be on=%t", want), func() bool {
		gate, err := upkeep.ReadGate(t.Context(), db.Pool)
		upkeepRequire(t, err)
		return gate.On == want
	})
}

// ownUpkeepMarks is the id of each mark of the worker's own sources, in order.
func ownUpkeepMarks(t *testing.T, db *store.Store) []int64 {
	t.Helper()
	var ids []int64
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}')
		from search_upkeep_marks where source = any($1)`, upkeep.OwnSources).Scan(&ids))
	return ids
}

func requireNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	if marks := standingUpkeepMarks(t, db); len(marks) != 0 {
		t.Fatalf("the worker left marks of its own sources:\n%s", strings.Join(marks, "\n"))
	}
}

// standingUpkeepMarks describes each standing mark of the worker's own sources, in id order: its
// source and kind, the owner and row its key names, its items, the transaction that wrote it and
// when, beside the read's own time and the queue and vector rows of that key, so a failure names
// the write that marked after a drain and what it marked. kepttriggers.DropSQL drops
// embeddings.dead, so on that schema the vector row's description names no dead.
func standingUpkeepMarks(t *testing.T, db *store.Store) []string {
	t.Helper()
	query := `select format(
		'id=%s source=%s kind=%s owner=%s row=%s items=%s xid=%s written_at=%s read_at=%s queue=%s vector=%s',
		m.id, m.source, coalesce(m.kind, ''), split_part(coalesce(m.key, ''), '#', 1), split_part(coalesce(m.key, ''), '#', 2),
		coalesce(m.items::text, ''), m.xid, m.written_at, clock_timestamp(),
		coalesce((select format('hash=%s dead=%s', q.content_hash, q.dead) from embedding_queue q
			where q.kind = m.kind and q.id = m.key), 'none'),
		coalesce((select format('hash=%s embedded=%s dead=%s', e.content_hash, e.embedded_hash, e.dead) from embeddings e
			where e.kind = m.kind and e.id = m.key), 'none'))
		from search_upkeep_marks m where m.source = any($1) order by m.id`
	if !upkeepSQLBool(t, db, `select exists(select from pg_attribute where attrelid = 'public.embeddings'::regclass and attname = 'dead' and not attisdropped)`) {
		query = strings.Replace(query, "e.embedded_hash, e.dead)", "e.embedded_hash, 'dropped')", 1)
	}
	rows, err := db.Pool.Query(t.Context(), query, upkeep.OwnSources)
	upkeepRequire(t, err)
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	upkeepRequire(t, err)
	return marks
}

func waitForNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	upkeepWaitFor(t, db, "the worker to drain its marks", `select not exists(select from search_upkeep_marks where source=any($1))`, upkeep.OwnSources)
	requireNoUpkeepMarks(t, db)
}

// waitForNoOwnerOwedWindows waits until the head's block index owes no owner blocks or windows. A
// head's first start on the lane's seeded database windows the seeded comments, asks and documents
// as well as the test's own owners, and each window it writes leaves a mark, so a drain read before
// that ends can see a mark written after it. A test that holds the block index cannot call it.
func waitForNoOwnerOwedWindows(t *testing.T, db *store.Store) {
	t.Helper()
	upkeepWaitFor(t, db, "the head's block index to owe no owner blocks or windows", `select
		not exists (select from document_block_versions where version is null or windows_owed_at is not null)
		and not exists (select from comment_block_state where owed_at is not null or windows_owed_at is not null)
		and not exists (select from message_block_state where owed_at is not null or windows_owed_at is not null)
		and not exists (select from ask_block_state where owed_at is not null or windows_owed_at is not null)`)
}

func requireQueueAgreesWithOldShape(t *testing.T, db *store.Store) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select coalesce(e.kind, q.kind), coalesce(e.id, q.id),
		coalesce(e.content_hash || ' ' || coalesce(e.project_key, '') || ' dead=' || e.dead::text, 'absent'),
		coalesce(q.content_hash || ' ' || coalesce(q.project_key, '') || ' dead=' || q.dead::text, 'absent')
	from (
		select kind,id,content_hash,project_key,dead from embeddings where embedded_hash is distinct from content_hash
	) e full join embedding_queue q using(kind,id)
	where e.id is null or q.id is null or (e.content_hash,e.project_key,e.dead) is distinct from (q.content_hash,q.project_key,q.dead)`)
	upkeepRequire(t, err)
	var differences []string
	var kind, id, earlier, queued string
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &earlier, &queued}, func() error {
		differences = append(differences, fmt.Sprintf("%s %s: the earlier scanner's pending row %s, the queue's row %s", kind, id, earlier, queued))
		return nil
	})
	upkeepRequire(t, err)
	if len(differences) != 0 {
		t.Fatalf("the reactivated queue differs from the earlier scanner's pending and dead items:\n%s", strings.Join(differences, "\n"))
	}
}

// upkeepShape names the rows that hold an item's effective state. releaseBeforeShape is the
// release before's: embeddings alone, each pending row owed or dead at its content_hash, which is
// what that release reads while a process of it serves and, beside the kept triggers, what the
// head's first activation reconciles from. headShape is the head's: a queue row first, owed or
// dead at its content_hash, else a stored vector at its embedded_hash.
type upkeepShape bool

const (
	releaseBeforeShape upkeepShape = false
	headShape          upkeepShape = true
)

// upkeepItem is an item of the embedding work, by its kind and id.
type upkeepItem struct{ kind, id string }

// upkeepItemState is what an item holds or waits for in a shape: the hash of that text, empty
// where it holds no vector and waits for nothing; its project; whether it holds a vector of that
// text; and whether it is dead.
type upkeepItemState struct {
	hash, project string
	stored, dead  bool
}

// upkeepShapeItems is the state of each item of embeddings and embedding_queue in a shape, a
// window item only where it has text to embed, beside whether the hash it holds or waits for is
// its text's.
var upkeepShapeItems = map[upkeepShape]string{
	releaseBeforeShape: `select e.kind, e.id,
			case when e.embedded_hash is distinct from e.content_hash or coalesce(e.dead, false)
				or (e.embedding is not null and e.embedded_hash = e.content_hash) then coalesce(e.content_hash, '') else '' end,
			coalesce(e.project_key, ''),
			coalesce(e.embedding is not null and e.embedded_hash = e.content_hash, false), coalesce(e.dead, false),
			e.content_hash = encode(sha256(convert_to(e.text_snapshot, 'UTF8')), 'hex')
		from embeddings e where e.kind = 'issue' or e.text_snapshot ~ '[^[:space:]]'`,
	headShape: `select kind, id, coalesce(hash, ''), project, stored, dead,
			hash = encode(sha256(convert_to(text, 'UTF8')), 'hex')
		from (select coalesce(e.kind, q.kind) as kind, coalesce(e.id, q.id) as id,
			case when q.id is not null then q.content_hash when e.embedding is not null then e.embedded_hash end as hash,
			coalesce(case when q.id is not null then q.project_key else e.project_key end, '') as project,
			q.id is null and e.embedding is not null as stored, coalesce(q.dead, false) as dead,
			case when q.id is not null then q.text_snapshot else e.text_snapshot end as text
			from embeddings e full join embedding_queue q using (kind, id)) i
		where kind = 'issue' or text ~ '[^[:space:]]'`,
}

// readUpkeepItems reads, in tx, upkeepShapeItems of shape: each item's state, and for each item
// whether the hash it holds or waits for is its text's.
func readUpkeepItems(t *testing.T, tx pgx.Tx, shape upkeepShape) (map[upkeepItem]upkeepItemState, map[upkeepItem]bool) {
	t.Helper()
	held, ofText := map[upkeepItem]upkeepItemState{}, map[upkeepItem]bool{}
	var item upkeepItem
	var state upkeepItemState
	var matches *bool
	rows, err := tx.Query(t.Context(), upkeepShapeItems[shape])
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&item.kind, &item.id, &state.hash, &state.project, &state.stored, &state.dead, &matches}, func() error {
		held[item] = state
		ofText[item] = matches != nil && *matches
		return nil
	})
	upkeepRequire(t, err)
	return held, ofText
}

// requireUpkeepItemsMatchSource compares every item's state in shape with the source, in one
// read-only snapshot, which the caller takes before any recount or repair could correct a loss:
// each issue with text is held at the hash of its current text in its project, each issue item
// has an issue with text, and each window item is stored, owed or dead at the hash of its text,
// in its owner's project as embeddings_owner_project_key resolves it from the source.
// It fails naming each item that differs, and returns the state it read.
func requireUpkeepItemsMatchSource(t *testing.T, db *store.Store, shape upkeepShape) map[upkeepItem]upkeepItemState {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	upkeepRequire(t, err)
	defer tx.Rollback(t.Context())
	held, ofText := readUpkeepItems(t, tx, shape)
	want := map[string]upkeepItemState{}
	var key string
	var issue upkeepItemState
	rows, err := tx.Query(t.Context(), `select i.key, `+upkeepIssueTextHash+`, i.project_key from issues i
		where issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]'`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&key, &issue.hash, &issue.project}, func() error {
		want[key] = issue
		return nil
	})
	upkeepRequire(t, err)
	ownerProject := map[upkeepItem]string{}
	var window upkeepItem
	var project string
	// The release before's shape is embeddings alone, and its schema may hold no embedding_queue.
	windowIDs := `select kind, id from embeddings where kind <> 'issue'`
	if shape == headShape {
		windowIDs += ` union select kind, id from embedding_queue where kind <> 'issue'`
	}
	rows, err = tx.Query(t.Context(), `select kind, id, coalesce(public.embeddings_owner_project_key(kind, id), '') from (`+windowIDs+`) w`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&window.kind, &window.id, &project}, func() error {
		ownerProject[window] = project
		return nil
	})
	upkeepRequire(t, err)
	var differences []string
	for key, w := range want {
		if got := held[upkeepItem{"issue", key}]; got.hash != w.hash || got.project != w.project {
			differences = append(differences, fmt.Sprintf("issue %s holds or waits for %+v; the source wants its current text %.12s in project %q", key, got, w.hash, w.project))
		}
	}
	for item, got := range held {
		switch {
		case item.kind == "issue":
			if _, ok := want[item.id]; !ok {
				differences = append(differences, fmt.Sprintf("issue item %s, %+v, has no issue with text", item.id, got))
			}
		case got.hash == "":
			differences = append(differences, fmt.Sprintf("%s %s holds no vector of its text and waits for nothing", item.kind, item.id))
		case !ofText[item]:
			differences = append(differences, fmt.Sprintf("%s %s holds or waits for %+v, which is not the hash of its text", item.kind, item.id, got))
		case got.project != ownerProject[item]:
			differences = append(differences, fmt.Sprintf("%s %s holds or waits for %+v; its owner's project in the source is %q", item.kind, item.id, got, ownerProject[item]))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("items that differ from the source:\n%s", strings.Join(differences, "\n"))
	}
	return held
}

// requireUpkeepItemsSame fails naming each item whose state after differs from its state before,
// but the issues of except, which the test wrote between the two reads.
func requireUpkeepItemsSame(t *testing.T, before, after map[upkeepItem]upkeepItemState, except ...string) {
	t.Helper()
	items := map[upkeepItem]bool{}
	for item := range before {
		items[item] = true
	}
	for item := range after {
		items[item] = true
	}
	var differences []string
	for item := range items {
		if item.kind == "issue" && slices.Contains(except, item.id) {
			continue
		}
		old, wasHeld := before[item]
		got, isHeld := after[item]
		if wasHeld != isHeld || old != got {
			differences = append(differences, fmt.Sprintf("%s %s holds %+v (present %t); before the operation it held %+v (present %t)", item.kind, item.id, got, isHeld, old, wasHeld))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("items the operation changed:\n%s", strings.Join(differences, "\n"))
	}
}

// requireUpkeepItemsKept fails naming each item of before that after lost or changed: each is
// held after at its hash, project and dead mark, and an item that waited for its vector before
// may hold it since. An item first held after holds no dead mark, since nothing the operation
// did should fail it; requireUpkeepItemsMatchSource judges its hash. The items of except, which
// the test wrote between the two reads, are left out: an issue by its key, a window by its owner
// (<kind>:<owner>).
func requireUpkeepItemsKept(t *testing.T, before, after map[upkeepItem]upkeepItemState, except ...string) {
	t.Helper()
	excepted := func(item upkeepItem) bool {
		owner, _, _ := strings.Cut(item.id, "#")
		return item.kind == "issue" && slices.Contains(except, item.id) || slices.Contains(except, item.kind+":"+owner)
	}
	var differences []string
	for item, old := range before {
		if excepted(item) {
			continue
		}
		got, isHeld := after[item]
		lostVector := old.stored && !got.stored
		if !isHeld || got.hash != old.hash || got.project != old.project || got.dead != old.dead || lostVector {
			differences = append(differences, fmt.Sprintf("%s %s holds %+v (present %t); before the operation it held %+v", item.kind, item.id, got, isHeld, old))
		}
	}
	for item, got := range after {
		if _, wasHeld := before[item]; !wasHeld && got.dead && !excepted(item) {
			differences = append(differences, fmt.Sprintf("%s %s, first held after the operation, is dead: %+v", item.kind, item.id, got))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("items the operation lost or changed:\n%s", strings.Join(differences, "\n"))
	}
}

// upkeepWindows is each owner's window items in shape, by `<kind>:<owner>`, each list in order.
func upkeepWindows(t *testing.T, db *store.Store, shape upkeepShape) map[string][]string {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	upkeepRequire(t, err)
	defer tx.Rollback(t.Context())
	held, _ := readUpkeepItems(t, tx, shape)
	windows := map[string][]string{}
	for item := range held {
		if item.kind != "issue" {
			owner, _, _ := strings.Cut(item.id, "#")
			windows[item.kind+":"+owner] = append(windows[item.kind+":"+owner], item.id)
		}
	}
	for _, ids := range windows {
		slices.Sort(ids)
	}
	return windows
}

// requireUpkeepWindowsKept fails naming each owner of before, but those of touched
// (`<kind>:<owner>`), which the test wrote after it read before, whose windows after differ from
// its windows before: an operation that dropped a window row outright leaves nothing that asks for
// it. An owner first written after before is the test's own write.
func requireUpkeepWindowsKept(t *testing.T, before, after map[string][]string, touched ...string) {
	t.Helper()
	var differences []string
	for owner, windows := range before {
		if !slices.Contains(touched, owner) && !slices.Equal(windows, after[owner]) {
			differences = append(differences, fmt.Sprintf("%s holds windows %v; before the operation it held %v", owner, after[owner], windows))
		}
	}
	if len(differences) != 0 {
		t.Fatalf("owners whose windows the operation changed:\n%s", strings.Join(differences, "\n"))
	}
}

func prepareUpkeepProject(t *testing.T, db *store.Store, p *dispatchProcess) {
	t.Helper()
	waitForUpkeepGate(t, db, true)
	prepareUpkeepProjectWithoutGate(t, p)
}

func prepareUpkeepProjectWithoutGate(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"UPKP","name":"Upkeep rollout"}`, http.StatusCreated)
}

func createUpkeepIssue(t *testing.T, p *dispatchProcess, title string) model.Issue {
	t.Helper()
	var issue model.Issue
	body, err := json.Marshal(map[string]any{"project": upkeepFixtureProject, "title": title, "spec": "The first specification.", "force": true})
	upkeepRequire(t, err)
	upkeepRequire(t, json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated), &issue))
	if issue.Key == "" {
		t.Fatal("create issue returned no issue key")
	}
	return issue
}

func upkeepTitle(t *testing.T, p *dispatchProcess, key, title string) {
	t.Helper()
	p.call(t, http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"title":%q}`, title), http.StatusOK)
}

func upkeepVersion(t *testing.T, p *dispatchProcess, key, body string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", fmt.Sprintf(`{"name":"spec.md","content":%q}`, body), http.StatusCreated)
}

func recordUpkeepHandoff(t *testing.T, p *dispatchProcess, key string) {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+key+"/handoffs/implement",
		`{"actor":{"kind":"session","id":"upkeep-fixture"},"body":"{\"what\":\"Completed work\"}"}`, upkeepAgent())
	if answer.status != http.StatusCreated {
		t.Fatalf("record rollback handoff: %s", answer)
	}
}

func upkeepExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	_, err := db.Pool.Exec(t.Context(), sql, args...)
	upkeepRequire(t, err)
}

func upkeepRequire(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func upkeepSQLBool(t *testing.T, db *store.Store, sql string, args ...any) bool {
	t.Helper()
	var yes bool
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), sql, args...).Scan(&yes))
	return yes
}

func upkeepWaitFor(t *testing.T, db *store.Store, what, sql string, args ...any) {
	t.Helper()
	testwait.Eventually(t, what, func() bool { return upkeepSQLBool(t, db, sql, args...) })
}

// upkeepBlockIndexWake is the environment of a head process whose block-index pass
// waitForBlockIndex wakes, so a window that pass writes does not wait out its 30-second reconcile
// interval (docs.BlockIndexReconcileInterval).
func upkeepBlockIndexWake() map[string]string {
	return map[string]string{blockIndexWakeSetting: "1"}
}

// waitForBlockIndex is upkeepWaitFor for a fact a block-index pass writes: after each read that
// finds sql false, it wakes the pass of every process started with upkeepBlockIndexWake.
func waitForBlockIndex(t *testing.T, db *store.Store, what, sql string, args ...any) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		if upkeepSQLBool(t, db, sql, args...) {
			return true
		}
		wakeTwoBuildBlockIndex(t, db)
		return false
	})
}

// Make a confirmed failure's retry due without sleeping through the production backoff.
// Both builds still have to call the model, confirm the failure and persist each attempt.
func waitForUpkeepDeath(t *testing.T, db *store.Store, table, key string) {
	t.Helper()
	testwait.Eventually(t, "the embedder to mark "+key+" dead", func() bool {
		if upkeepSQLBool(t, db, `select exists(select from `+table+` where kind='issue' and id=$1 and dead)`, key) {
			return true
		}
		upkeepExec(t, db, `with due as (
			update `+table+` set next_attempt_at=now()
			where kind='issue' and id=$1 and not dead and confirmed_failures>0 and next_attempt_at>now()
			returning 1
		) select pg_notify('dispatch_embeddings','') from due`, key)
		return false
	})
}

func readUpkeepCoverage(t *testing.T, p *dispatchProcess, path string) model.SearchCoverage {
	t.Helper()
	answer := p.send(t, http.MethodGet, path, "", upkeepAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("%s: %s", path, answer)
	}
	var report model.SearchCoverage
	upkeepRequire(t, json.Unmarshal(answer.body, &report))
	return report
}

func upkeepAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func assertUpkeepRoutes(t *testing.T, db *store.Store, source string, ps ...*dispatchProcess) {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	upkeepRequire(t, err)
	defer tx.Rollback(t.Context())
	for _, p := range ps {
		for _, path := range upkeepCoveragePaths {
			report := readUpkeepCoverage(t, p, path)
			identity := ""
			if report.Identity != nil {
				identity = *report.Identity
			}
			if difference := statementDifference(t, tx, "source", source, identity, report); len(difference) != 0 {
				t.Errorf("%s: %s", path, strings.Join(difference, "; "))
			}
		}
	}
}

// The earlier release and the head both use the real model client's HTTP path.
// Fail only the selected text, so the queue's health probe succeeds and both
// scanners can tell a terminal item failure from a service failure.
func upkeepModel(t *testing.T, reject string) (map[string]string, *atomic.Int64) {
	t.Helper()
	calls := new(atomic.Int64)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Texts []string `json:"texts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("model request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for _, text := range request.Texts {
			if reject != "" && strings.Contains(text, reject) {
				calls.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"message":"Rejected fixture text"}`)
				return
			}
		}
		writeUpkeepVectors(w, len(request.Texts))
	}))
	t.Cleanup(s.Close)
	return upkeepModelEnv(s.URL), calls
}

// writeUpkeepVectors answers a model call for n texts with one vector for each.
func writeUpkeepVectors(w http.ResponseWriter, n int) {
	vector := "[1" + strings.Repeat(",0", embed.Dimension-1) + "]"
	fmt.Fprintf(w, `{"embeddings":{"float":[%s]}}`, strings.TrimSuffix(strings.Repeat(vector+",", n), ","))
}

// upkeepModelEnv points a process's Bedrock client at the model url serves.
func upkeepModelEnv(url string) map[string]string {
	return map[string]string{
		"AWS_REGION": "us-west-2", "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture",
		"AWS_ENDPOINT_URL": url, "AWS_MAX_ATTEMPTS": "1",
	}
}

// heldUpkeepWord marks the texts whose model calls a heldModel holds: an issue whose title holds
// it has it in its text.
const heldUpkeepWord = "heldanswer"

// heldModel is the model upkeepModel stands in for, with its answers held back: a document call,
// a queue's, any of whose texts holds heldUpkeepWord waits until the test releases the model, so
// the test sets the order in which each process's batch returns. Every other call, the embedders'
// canary and a search's query among them, is answered at once, and so is every call once the
// model is released. Each process gets a model of its own, so a held call names the process that
// made it.
type heldModel struct {
	env      map[string]string
	released chan struct{}
	open     func()
	mu       sync.Mutex
	calls    []*heldCall
}

// heldCall is one call a heldModel held: its texts, and done, closed once the call was answered or
// its caller gave up on it, which abandoned records.
type heldCall struct {
	texts     []string
	done      chan struct{}
	abandoned bool
}

func heldUpkeepModel(t *testing.T) *heldModel {
	t.Helper()
	return heldUpkeepModelOf(t, func(texts []string) bool {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, heldUpkeepWord) })
	})
}

// heldUpkeepModelOf is heldUpkeepModel holding each document call whose texts held selects.
func heldUpkeepModelOf(t *testing.T, held func(texts []string) bool) *heldModel {
	t.Helper()
	m := &heldModel{released: make(chan struct{})}
	m.open = sync.OnceFunc(func() { close(m.released) })
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Texts     []string        `json:"texts"`
			InputType embed.InputType `json:"input_type"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("model request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if request.InputType == embed.InputDocument && held(request.Texts) {
			call := &heldCall{texts: request.Texts, done: make(chan struct{})}
			defer close(call.done)
			m.mu.Lock()
			m.calls = append(m.calls, call)
			m.mu.Unlock()
			select {
			case <-m.released:
			case <-r.Context().Done():
				m.mu.Lock()
				call.abandoned = true
				m.mu.Unlock()
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		writeUpkeepVectors(w, len(request.Texts))
	}))
	t.Cleanup(s.Close)
	// Before the server closes, which waits for every call it is answering.
	t.Cleanup(m.open)
	m.env = upkeepModelEnv(s.URL)
	return m
}

// holds reports whether the model holds, unanswered, a call one of whose texts holds text.
func (m *heldModel) holds(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, call := range m.calls {
		select {
		case <-call.done:
			continue
		default:
		}
		if slices.ContainsFunc(call.texts, func(held string) bool { return strings.Contains(held, text) }) {
			return true
		}
	}
	return false
}

// awaitHeld waits until the model holds a call one of whose texts holds text.
func (m *heldModel) awaitHeld(t *testing.T, what, text string) {
	t.Helper()
	testwait.Until(t, what, func() (*heldModel, bool) { return m, m.holds(text) })
}

// release answers each call the model holds, and every later call at once, and waits until each
// held call is answered. It fails the test for a call whose caller gave up on it first: that
// caller never saw its answer, so it tried no store of it.
func (m *heldModel) release(t *testing.T, whose string) {
	t.Helper()
	m.open()
	m.mu.Lock()
	calls := slices.Clone(m.calls)
	m.mu.Unlock()
	for _, call := range calls {
		testwait.Receive(t, whose+" to be answered", call.done)
		m.mu.Lock()
		abandoned := call.abandoned
		m.mu.Unlock()
		if abandoned {
			t.Fatalf("the caller of the held call for %q gave up on it before the test released %s", call.texts, whose)
		}
	}
}

// String lists the texts of each call the model has held, for a wait's failure.
func (m *heldModel) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	texts := make([]string, len(m.calls))
	for i, call := range m.calls {
		texts[i] = fmt.Sprintf("%q", call.texts)
	}
	return "held calls: [" + strings.Join(texts, ", ") + "]"
}

// upkeepProcessSetting is the session setting from which each database session of a process
// startTaggedCurrent starts reads that process's tag, so a trigger of the test can tell the
// process's writes from every other process's.
const upkeepProcessSetting = "dispatch_test.process"

// upkeepHead is one head process of the takeover test, with its model and the tag its database
// sessions carry.
type upkeepHead struct {
	tag     string
	model   *heldModel
	process *dispatchProcess
}

// startTaggedCurrent is startCurrent for a process each of whose database sessions reads tag
// from upkeepProcessSetting, a run-time parameter of the URL it connects with. It returns without
// waiting for the process's health, so the caller can start several before it waits for each.
func startTaggedCurrent(t *testing.T, b *twoBuilds, env map[string]string, tag string) *dispatchProcess {
	t.Helper()
	return b.executable.start(t, b.databaseURL(t)+"&"+upkeepProcessSetting+"="+tag, b.options(env))
}

// recordUpkeepStores records in test_upkeep_stores each store of a vector into embeddings, an
// insert or an update to a new embedded_at that leaves the row a vector of its own text, with the
// database's moment of the store.
func recordUpkeepStores(t *testing.T, db *store.Store) {
	t.Helper()
	upkeepExec(t, db, `create table test_upkeep_stores (kind text, id text, content_hash text,
			stored_at timestamptz not null default clock_timestamp());
		create function test_record_upkeep_store() returns trigger language plpgsql as $$ begin
			if new.embedding is not null and new.embedded_hash = new.content_hash
			and (tg_op='INSERT' or new.embedded_at is distinct from old.embedded_at) then
				insert into test_upkeep_stores (kind, id, content_hash) values (new.kind,new.id,new.embedded_hash);
			end if; return null; end $$;
		create trigger test_record_upkeep_store after insert or update on embeddings
		for each row execute function test_record_upkeep_store()`)
}

// upkeepRelease is a held answer the test released, and the database's moment just before it.
type upkeepRelease struct {
	whose string
	at    time.Time
}

// requireEachUpkeepItemStoredOnce fails the test for each item of embeddings with text to embed
// that is still queued, or holds no vector of its current text, or whose stores
// test_upkeep_stores recorded other than once. A failure names the item and each of its stores,
// with the last release before it.
func requireEachUpkeepItemStoredOnce(t *testing.T, db *store.Store, releases []upkeepRelease) {
	t.Helper()
	type item struct{ kind, id string }
	stores := map[item][]string{}
	var kind, id, hash string
	var at time.Time
	rows, err := db.Pool.Query(t.Context(), `select kind, id, content_hash, stored_at from test_upkeep_stores order by stored_at`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &hash, &at}, func() error {
		after := "before the test released any held answer"
		for _, r := range releases {
			if r.at.Before(at) {
				after = "after the test released " + r.whose
			}
		}
		stores[item{kind, id}] = append(stores[item{kind, id}], fmt.Sprintf("hash %.12s at %s, %s", hash, at.Format("15:04:05.000"), after))
		return nil
	})
	upkeepRequire(t, err)
	var current, queued bool
	rows, err = db.Pool.Query(t.Context(), `select e.kind, e.id,
			coalesce(e.embedding is not null and e.embedded_hash = e.content_hash and (e.kind <> 'issue'
				or e.content_hash = (select `+upkeepIssueTextHash+` from issues i where i.key = e.id)), false),
			exists (select from embedding_queue q where q.kind = e.kind and q.id = e.id)
		from embeddings e where e.text_snapshot ~ '[^[:space:]]' order by e.kind, e.id`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &current, &queued}, func() error {
		its := stores[item{kind, id}]
		switch {
		case queued || !current:
			t.Errorf("%s %s is queued (%t) or holds no vector of its current text once the work drained; its stores: [%s]", kind, id, queued, strings.Join(its, "; "))
		case len(its) != 1:
			t.Errorf("%s %s was stored %d times, want once: %s", kind, id, len(its), strings.Join(its, "; "))
		}
		return nil
	})
	upkeepRequire(t, err)
}

// readUpkeepState reads search_upkeep_state's marking, and whether its activated_at is set.
func readUpkeepState(t *testing.T, db *store.Store) (marking, activated bool) {
	t.Helper()
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select marking, activated_at is not null from search_upkeep_state where id`).Scan(&marking, &activated))
	return marking, activated
}

// Keep a recount from repairing the counts or age table under test.
func holdHeadUpkeepRecount(t *testing.T, db *store.Store) {
	t.Helper()
	holdUpkeepSessionLock(t, db, "hashtext($1)", "search-upkeep-recount")
}

func holdUpkeepSessionLock(t *testing.T, db *store.Store, keys string, args ...any) (uint32, func()) {
	t.Helper()
	conn, err := db.Pool.Acquire(t.Context())
	upkeepRequire(t, err)
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock(`+keys+`)`, args...); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock(`+keys+`)`, args...); err != nil {
			t.Errorf("release advisory lock %v: %v", args, err)
		}
	})
	t.Cleanup(release)
	return conn.Conn().PgConn().PID(), release
}

func seededUpkeepSnapshot(t *testing.T, db *store.Store, edited ...string) map[string]json.RawMessage {
	t.Helper()
	var result string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(kind || ':' || id, to_jsonb(i)), '{}')::text
	from (
		select coalesce(e.kind,q.kind) as kind, coalesce(e.id,q.id) as id,
			coalesce(q.content_hash,e.content_hash) as hash, coalesce(q.project_key,e.project_key) as project,
			q.id is not null as queued,
			coalesce(e.embedding is not null and e.embedded_hash=coalesce(q.content_hash,e.content_hash),false) as stored
		from embeddings e full join embedding_queue q using(kind,id)
		where coalesce(e.kind,q.kind)<>'issue' or not (coalesce(e.id,q.id)=any($1))
	) i`, edited).Scan(&result))
	var items map[string]json.RawMessage
	upkeepRequire(t, json.Unmarshal([]byte(result), &items))
	return items
}

func requireSeededUpkeepSnapshot(t *testing.T, before, after map[string]json.RawMessage) {
	t.Helper()
	for item, old := range before {
		if got := after[item]; string(got) != string(old) {
			t.Fatalf("first activation changed unedited item %s: seeded %s, now %s", item, old, got)
		}
	}
	for item, got := range after {
		if _, ok := before[item]; !ok {
			t.Fatalf("first activation added unedited item %s: %s", item, got)
		}
	}
}

// requireBooting fails t when the process has exited.
func requireBooting(t *testing.T, process *dispatchProcess) {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited during its boot. %s", process.exitCause())
	default:
	}
}
