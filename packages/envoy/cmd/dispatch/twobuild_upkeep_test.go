//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const upkeepFixtureProject = "UPKP"
const rejectedUpkeepText = "upkeep fixture rejected text"

const upkeepIssueTextHash = `encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')`

const releaseBeforeProcesses = `server_processes
	where not exists (select from server_process_search_upkeep s where s.instance = server_processes.instance)`

func holdInTransaction(t *testing.T, database *store.Store, statement string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction for %q: %v", statement, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return holder
}

func release(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end the transaction that holds the lock: %v", err)
	}
}

func openReleaseBeforeBuild(t *testing.T) previousBuild {
	t.Helper()
	build := openPreviousBuild(t)
	if _, current := twoBuildCurrentSource(t); build.commit == current {
		t.Skip("this lane uses the head as both builds; the case needs the release before")
	}
	return build
}

func newUpkeepCoverageBuilds(t *testing.T) *twoBuilds {
	t.Helper()
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	b.database = storetest.WithCoverageClock(t, b.database)
	return b
}

func TestTheReleaseBeforeWritesBesideTheHeadAndBothRoutesAnswerTheSource(t *testing.T) {
	previous := openReleaseBeforeBuild(t)
	db := storetest.OpenFrom(t, "upkeep previous schema "+previous.dir, func(url string) error {
		migrateInOrder(t, url, laneStep{previous.executable(), "boot"})
		return nil
	})
	db = storetest.WithCoverageClock(t, db)
	if upkeepSQLBool(t, db, `select to_regclass('embedding_queue') is not null`) {
		t.Skip("this lane uses the head as both builds; the case requires the schema from before upkeep")
	}
	pair := &twoBuilds{dispatchPair: newPairOn(t, db), build: previous, executable: currentTwoBuildExecutable(t)}
	older := pair.startPrevious(t, upkeepBlockIndexWake())
	source := readCoverageOracles(t).before
	older.call(t, http.MethodPost, "/api/v1/projects", `{"key":"UPKP","name":"Upkeep rollout"}`, http.StatusCreated)
	before := createUpkeepIssue(t, older, "Written before the migration")
	untouched := createUpkeepIssue(t, older, "An issue the test never writes again")
	testwait.Until(t, "the earlier build to window the untouched issue's document", func() (withOutput[bool], bool) {
		windowed := upkeepSQLBool(t, db, `select exists (select from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1)`,
			untouched.PrimaryArtifactID)
		if !windowed {
			wakeTwoBuildBlockIndex(t, db)
		}
		return readWith(windowed, older.Output), windowed
	})
	testwait.Eventually(t, "the earlier build to finish its boot count pass", func() bool {
		return older.logged(`msg="dispatch embedqueue: coverage counts filled"`) || older.loggedLine(coverageRecountedLine)
	})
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

	stop(t, older)
	recount := holdInTransaction(t, db, holdEarlierRecount)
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
	older.waitForLoggedLine(t, 30*time.Second, coverageRecountedLine)
	assertUpkeepRoutes(t, db, source, older, current)
	holdHeadUpkeepRecount(t, db)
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
	b := newUpkeepCoverageBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, upkeepBlockIndexWake())
	head.awaitLoggedLine(t, coverageRecountedLine)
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
	upkeepExec(t, db, `update embeddings e set next_attempt_at='infinity'
		from unnest($1::text[],$2::text[]) k(kind,id) where (e.kind,e.id)=(k.kind,k.id)`, kinds, ids)
	upkeepExec(t, db, `delete from search_upkeep_marks where source = any($1)`, upkeep.OwnSources)
	windows := upkeepWindows(t, db, releaseBeforeShape)
	written := "document_block:" + issue.PrimaryArtifactID
	model := heldUpkeepModelOf(t, func([]string) bool { return true })
	const countedWindowMark = `select exists (select from search_upkeep_marks
		where source = 'window' and kind in ('comment_block', 'ask_part'))`
	upkeepExec(t, db, `delete from duty_passes where lease = $1 or starts_with(lease, $1 || '/')`, docs.BlockIndexLease)
	registration := holdInTransaction(t, db, "lock table server_processes in share mode")
	olderEnv := upkeepBlockIndexWake()
	for name, value := range model.env {
		olderEnv[name] = value
	}
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireKeptCountsMatchSource(t, db)
	recount := holdInTransaction(t, db, holdEarlierRecount)
	older := b.launchPrevious(t, olderEnv)
	testwait.Until(t, "the release before's boot block index to leave a comment or ask window mark before it registers", func() (withOutput[bool], bool) {
		requireBooting(t, older)
		if upkeepSQLBool(t, db, `select not marking from search_upkeep_state where id`) {
			t.Fatalf("the release before registered while the test held server_processes. %s", older.Output)
		}
		marked := upkeepSQLBool(t, db, countedWindowMark)
		return readWith(marked, older.Output), marked
	})
	release(t, registration)
	waitTwoBuildHealthy(t, older)
	requireEarlierUpkeep(t, db)
	leftover := ownUpkeepMarks(t, db)
	if !upkeepSQLBool(t, db, countedWindowMark) {
		t.Fatalf("the boot pass's comment or ask window marks were gone once the release before registered: marks %v", leftover)
	}
	source := readCoverageOracles(t).before
	assertUpkeepRoutes(t, db, source, older)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape), written)
	requireHeld(t, recount, "the release before's recount")
	endHold(t, recount)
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
	for n := range 2 {
		upkeepTitle(t, older, issue.Key, fmt.Sprintf("A title written after rollback %d", n))
		upkeepVersion(t, older, issue.Key, fmt.Sprintf("A version written after rollback %d.", n))
	}
	var lastComment string
	for n := range 2 {
		var comment struct {
			ID string `json:"id"`
		}
		upkeepRequire(t, json.Unmarshal(older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			`{"body":"A window the older index must write."}`, http.StatusCreated), &comment))
		lastComment = comment.ID
		older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", fmt.Sprintf(`{"check":"upkeep","verdict":"pass","commit":"%040x","surface":"cli","negative_control":"Dropped the stored result's write and saw the run fail."}`, n+1), http.StatusCreated)
		recordUpkeepHandoff(t, older, issue.Key)
	}
	waitForBlockIndex(t, db, "the release before's block index to write the last comment's window and owe no owner blocks or windows",
		`select exists (select from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1) and `+noOwnerOwedWindows,
		"comment/"+lastComment)
	if !upkeepSQLBool(t, db, `select not marking and activated_at is null from search_upkeep_state where id`) {
		t.Fatal("search upkeep stayed on while only the release before ran")
	}
	if !upkeepSQLBool(t, db, `select not exists (select from search_upkeep_marks
		where source = any($1) and id <> all($2::bigint[]))`, upkeep.OwnSources, leftover) {
		t.Fatal("the release before's writes after it registered left marks of the worker's own sources")
	}
	beforeActivation := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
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

func upkeepPhaseClock(t *testing.T) func(string) {
	start := time.Now()
	return func(phase string) {
		t.Helper()
		end := time.Now()
		t.Logf("upkeep test=%q phase=%q elapsed=%v at=%s", t.Name(), phase, end.Sub(start), end.UTC().Format(time.RFC3339Nano))
		start = end
	}
}

func TestADeadMarkOfTheHeadStaysFailedAfterARollback(t *testing.T) {
	phase := upkeepPhaseClock(t)
	b := newUpkeepCoverageBuilds(t)
	phase("database template")
	db := b.database
	holdHeadUpkeepRecount(t, db)
	const seededOwner = "dead-mark-seed"
	upkeepExec(t, db, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"S","text":"A window the head must keep","covers":["S"]}]')`, seededOwner)
	seeded := upkeepWindows(t, db, releaseBeforeShape)
	if len(seeded["document_block:"+seededOwner]) != 1 {
		t.Fatalf("the old shape holds no window of %s before the head runs: %v", seededOwner, seeded)
	}
	seededItems := requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	env, calls := upkeepModel(t, rejectedUpkeepText)
	env[blockIndexWakeSetting] = "1"
	phase("seed and model fixture")
	head := b.startCurrent(t, env)
	head.awaitLoggedLine(t, coverageRecountedLine)
	phase("head start and recount")
	prepareUpkeepProject(t, db, head)
	issue := createUpkeepIssue(t, head, rejectedUpkeepText)
	waitForUpkeepDeath(t, db, "embedding_queue", issue.Key)
	phase("issue creation and terminal failure")
	if !upkeepSQLBool(t, db, `select exists (select from embeddings where kind='issue' and id=$1 and dead and dead_model=$2)`, issue.Key, embed.BedrockModel) {
		t.Fatal("the head's terminal failure was not mirrored to the old queue")
	}
	waitForNoOwnerOwedWindows(t, db)
	waitForLiveQueueStored(t, db)
	waitForNoUpkeepMarks(t, db)
	phase("window, queue and mark drain")
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	headItems := requireUpkeepItemsMatchSource(t, db, headShape)
	requireUpkeepItemsKept(t, seededItems, headItems, issue.Key, "document_block:"+issue.PrimaryArtifactID)
	requireUpkeepWindowsKept(t, seeded, upkeepWindows(t, db, headShape))
	windows := upkeepWindows(t, db, releaseBeforeShape)
	phase("head assertions")
	stop(t, head)
	phase("head stop")
	failedCalls := calls.Load()
	requireUpkeepItemsKept(t, headItems, requireUpkeepItemsMatchSource(t, db, releaseBeforeShape))
	requireKeptCountsMatchSource(t, db)
	recount := holdInTransaction(t, db, holdEarlierRecount)
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	phase("rollback checks and previous start")
	first := readUpkeepCoverage(t, older, "/api/v1/search/coverage")
	if first.Kinds.Issue.Failed != 1 {
		t.Fatalf("the first rollback read counts %+v, want one failed issue", first.Kinds.Issue)
	}
	assertUpkeepRoutes(t, db, readCoverageOracles(t).before, older)
	requireHeld(t, recount, "the release before's recount")
	endHold(t, recount)
	requireUpkeepItemsKept(t, headItems, requireUpkeepItemsMatchSource(t, db, releaseBeforeShape))
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, releaseBeforeShape))
	phase("previous recount and preserved rows")
	probe := createUpkeepIssue(t, older, "A later healthy issue proves its scanner ran")
	upkeepWaitFor(t, db, "the earlier scanner to store the healthy probe", `select exists (select from embeddings where kind='issue' and id=$1 and embedding is not null)`, probe.Key)
	phase("previous scanner stores the healthy issue")
	if n := calls.Load(); n != failedCalls {
		t.Fatalf("the earlier scanner called the model for the dead issue %d times", n-failedCalls)
	}
	assertUpkeepRoutes(t, db, readCoverageOracles(t).before, older)
	requireUpkeepItemsMatchSource(t, db, releaseBeforeShape)
	requireNoUpkeepMarks(t, db)
	phase("final assertions")
}

func TestTheActivationReconcilesTheQueueWithTheOldShape(t *testing.T) {
	b := newUpkeepCoverageBuilds(t)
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
	upkeepExec(t, db, `update embeddings set next_attempt_at='infinity' where id=any($1)`, []string{x.Key, w})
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
	b := newUpkeepCoverageBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	stop(t, head)
	upkeepExec(t, db, `create function test_postpone_old_comment() returns trigger language plpgsql as $$
		begin new.next_attempt_at := 'infinity'; return new; end $$;
		create trigger test_postpone_old_comment before insert on embeddings for each row
		when (new.kind='comment_block') execute function test_postpone_old_comment()`)
	env, _ := upkeepModel(t, "")
	env[blockIndexWakeSetting] = "1"
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, false)
	prepareUpkeepProjectWithoutGate(t, older)
	issue := createUpkeepIssue(t, older, "An older issue's comment window")
	var comment model.Comment
	upkeepRequire(t, json.Unmarshal(older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		`{"body":"The earlier build indexes this window and stores it under model A."}`, http.StatusCreated), &comment))
	owner := "comment/" + comment.ID
	stop(t, older)
	upkeepExec(t, db, `delete from duty_passes where lease = $1 or starts_with(lease, $1 || '/')`, docs.BlockIndexLease)
	older = b.startPrevious(t, env)
	waitForBlockIndex(t, db, "the earlier block index to write the window", `select exists(select from embeddings where kind='comment_block' and split_part(id,'#',1)=$1)`, owner)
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
	b := newUpkeepCoverageBuilds(t)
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

func TestATakeoverWhileTheReleaseBeforesScannerRunsStoresEachResultOnce(t *testing.T) {
	phase := upkeepPhaseClock(t)
	b := newUpkeepCoverageBuilds(t)
	phase("database template")
	db := b.database
	holdHeadUpkeepRecount(t, db)
	recordUpkeepStores(t, db)
	olderModel := heldUpkeepModel(t)
	older := startTaggedPrevious(t, b, olderModel.env, releaseBeforeTag)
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
	phase("three process starts")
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
	phase("previous scanner reaches the model")
	upkeepExec(t, db, `create function test_skip_older_claims() returns trigger language plpgsql as $$
		begin return null; end $$;
		create trigger test_skip_older_claims before update on embeddings for each row
		when (current_setting('`+upkeepProcessSetting+`', true) = `+store.QuoteLiteral(releaseBeforeTag)+` and new.id <> `+store.QuoteLiteral(x.Key)+`
			and new.next_attempt_at > old.next_attempt_at + interval '1 minute')
		execute function test_skip_older_claims()`)

	var instance string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select instance::text from `+releaseBeforeProcesses).Scan(&instance))
	upkeepExec(t, db, `create function test_refuse_older_heartbeat() returns trigger language plpgsql as $$
		begin raise exception 'the test keeps this process of the release before out of the registry'; end $$;
		create trigger test_refuse_older_heartbeat before insert or update on server_processes for each row
		when (new.instance = `+store.QuoteLiteral(instance)+`::uuid) execute function test_refuse_older_heartbeat();
		delete from server_processes where instance = `+store.QuoteLiteral(instance)+`::uuid`)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	phase("previous process ages out and gate opens")

	y := createUpkeepIssue(t, heads[0].process, "Y, the head's own batch, "+heldUpkeepWord)
	var first, second *upkeepHead
	testwait.Until(t, "a head process to take the hold and call the model for "+y.Key, func() (string, bool) {
		for i := range heads {
			if heads[i].model.holds(x.Title) && olderModel.holds(x.Title) {
				t.Fatalf("%s called the model for %s while the release before's call for it was outstanding", heads[i].tag, x.Key)
			}
			if heads[i].model.holds(y.Title) {
				first, second = &heads[i], &heads[1-i]
				return "", true
			}
		}
		return heads[0].model.String() + "; " + heads[1].model.String(), false
	})
	phase("first head takes the hold and reaches the model")
	var former string
	var expires time.Time
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select holder::text, expires_at from duty_holds
		where name = $1 and expires_at > clock_timestamp()`, embedqueue.HoldName).Scan(&former, &expires))
	upkeepWaitFor(t, db, "the first head process to renew its hold", `select expires_at > $3 from duty_holds
		where name = $1 and holder = $2::uuid`, embedqueue.HoldName, former, expires)
	phase("first head renews the hold")
	upkeepExec(t, db, `create function test_refuse_former_holder() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses this head process''s writes of duty_holds'; end $$;
		create trigger test_refuse_former_holder before insert or update or delete on duty_holds for each statement
		when (current_setting('`+upkeepProcessSetting+`', true) = `+store.QuoteLiteral(first.tag)+`)
		execute function test_refuse_former_holder();
		update duty_holds set expires_at = clock_timestamp() where name = `+store.QuoteLiteral(embedqueue.HoldName))
	upkeepWaitFor(t, db, "the second head process to take the hold over", `select exists (select from duty_holds
		where name = $1 and holder <> $2::uuid and expires_at > clock_timestamp())`, embedqueue.HoldName, former)
	second.model.awaitHeld(t, "the second head process's batch to call the model for "+y.Key, y.Title)
	phase("second head takes the hold and reaches the model")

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
	phase("three answers reach their store checks")

	upkeepExec(t, db, `update embedding_queue set next_attempt_at = now() where not dead and next_attempt_at > now()`)
	upkeepExec(t, db, `select pg_notify('dispatch_embeddings', '')`)
	upkeepWaitFor(t, db, "the queue to drain", `select not exists (select from embedding_queue where not dead)`)
	waitForNoUpkeepMarks(t, db)
	requireEachUpkeepItemStoredOnce(t, db, releases)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), first.process, second.process)
	phase("queue drains and final assertions")
}

func TestTheRegistrationTriggerReadsBothBuildsRegistrations(t *testing.T) {
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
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
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	testSeededColdStart(t, false)
}

func TestAColdStartOnTheDroppedSchemaEmbedsASeededQueueOnlyItem(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	testSeededColdStart(t, true)
}

func testSeededColdStart(t *testing.T, dropped bool) {
	t.Helper()
	phase := upkeepPhaseClock(t)
	db := storetest.WithCoverageClock(t, storetest.Open(t))
	if dropped {
		upkeepExec(t, db, kepttriggers.DropSQL)
	}
	holdHeadUpkeepRecount(t, db)
	phase("database template and held recount")
	seed := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../dispatch-seed"})
	cmd := exec.CommandContext(t.Context(), seed, "--no-migrate", "--scale", "0.0002", "--database-url", db.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed the cold start: %v\n%s", err, output)
	}
	phase("seed binary and data")
	var kind, window, first, second string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select kind,id from embedding_queue where kind='document_block' order by id limit 1`).Scan(&kind, &window))
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select min(id),max(id) from embeddings where kind='issue' and embedding is not null`).Scan(&first, &second))
	if first == second || upkeepSQLBool(t, db, `select exists(select from embeddings where kind=$1 and id=$2 and text_snapshot <> '')`, kind, window) == dropped {
		t.Fatal("the seed did not leave two embedded issues and a window in the expected old shape")
	}
	requireNoUpkeepMarks(t, db)
	unedited := seededUpkeepSnapshot(t, db, first, second)
	seededShape := releaseBeforeShape
	if dropped {
		seededShape = headShape
	}
	seeded := requireUpkeepItemsMatchSource(t, db, seededShape)
	seededWindows := upkeepWindows(t, db, seededShape)
	const loopLeaseNamespace int32 = 0x4C4F4F50
	holdUpkeepSessionLock(t, db, "$1, hashtext($2)", loopLeaseNamespace, docs.BlockIndexLease)
	gateHold := takeUpkeepLaneHold(t, db)
	upkeepExec(t, db, `create function test_hold_upkeep_fill() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(hashtext('test-upkeep-fill')); return null; end $$;
		create trigger test_hold_upkeep_fill before delete on search_upkeep_counts
		for each statement execute function test_hold_upkeep_fill()`)
	fillPID, releaseFill := holdUpkeepSessionLock(t, db, "hashtext($1)", "test-upkeep-fill")
	phase("seed assertions and held setup")
	p := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, db), dispatchOptions{Env: map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}})
	defer func() {
		if t.Failed() {
			t.Logf("Dispatch output:\n%s", p.Output.String())
		}
	}()
	p.waitHealthy(t)
	if !dropped {
		p.awaitLoggedLine(t, coverageRecountedLine)
	}
	phase("first server start and recount")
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
	phase("first cold edit and first fill reaches its lock")
	upkeepTitle(t, p, second, "A cold edit after marking begins")
	if dropped {
		requireBothUpkeepRoutesNotFilled(t, p)
	} else {
		assertUpkeepRoutes(t, db, readCoverageOracles(t).before, p)
	}
	releaseFill()
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	phase("second cold edit and activation")
	requireUpkeepItemsSame(t, seeded, requireUpkeepItemsMatchSource(t, db, headShape), first, second)
	if !upkeepSQLBool(t, db, `select count(*)=2 from embedding_queue where kind='issue' and id=any($1) and text_snapshot like 'A cold edit%'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select count(*)=2 and count(distinct id)=2 from search_upkeep_enqueues
			where kind='issue' and id=any($1) and outcome='queued'`, []string{first, second}) ||
		!upkeepSQLBool(t, db, `select exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window) {
		t.Fatal("activation did not preserve the seed's waiting window and enqueue each cold edit once")
	}
	requireSeededUpkeepSnapshot(t, unedited, seededUpkeepSnapshot(t, db, first, second))
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	phase("activation assertions")
	stop(t, p)
	phase("first server stop")
	env, _ := upkeepModel(t, "")
	env["DISPATCH_PROBE_EMBED_DRAIN"] = "1"
	p = startDispatchProcessWith(t, storetest.CoverageClockDSN(t, db), dispatchOptions{Env: env})
	p.waitHealthy(t)
	phase("second server start")
	upkeepWaitFor(t, db, "the first vector for the seeded window", `select exists(select from embeddings where kind=$1 and id=$2 and embedding is not null)
		and not exists(select from embedding_queue where kind=$1 and id=$2)`, kind, window)
	phase("first seeded vector")
	lastPending, lastDue := -1, -1
	var longestRead time.Duration
	testwait.Until(t, "the model to finish the seed's other waiting items", func() (withOutput[int], bool) {
		readStart := time.Now()
		var pending, due, distant int
		var nextSeconds float64
		upkeepRequire(t, db.Pool.QueryRow(t.Context(), `
			select count(*),
			       count(*) filter (where next_attempt_at <= now()),
			       count(*) filter (where next_attempt_at > now() + interval '1 minute'),
			       coalesce(extract(epoch from min(next_attempt_at) - now()), 0)::double precision
			from embedding_queue where not dead`).Scan(&pending, &due, &distant, &nextSeconds))
		longestRead = max(longestRead, time.Since(readStart))
		if pending != lastPending || due != lastDue {
			t.Logf("upkeep queue test=%q at=%s pending=%d due=%d distant=%d next_s=%.3f read=%v",
				t.Name(), time.Now().UTC().Format(time.RFC3339Nano), pending, due, distant, nextSeconds, time.Since(readStart))
			lastPending, lastDue = pending, due
		}
		return readWith(pending, p.Output), pending == 0
	})
	phase("remaining seeded vectors")
	t.Logf("upkeep queue test=%q longest_read=%v", t.Name(), longestRead)
	for _, line := range p.logLines("dispatch embedqueue:") {
		t.Logf("upkeep worker test=%q %s", t.Name(), line)
	}
	waitForNoUpkeepMarks(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), p)
	requireUpkeepItemsMatchSource(t, db, headShape)
	requireUpkeepWindowsKept(t, seededWindows, upkeepWindows(t, db, headShape))
	requireNoUpkeepMarks(t, db)
	phase("final assertions")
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

const noOwnerOwedWindows = `not exists (select from document_block_versions where version is null or windows_owed_at is not null)
	and not exists (select from comment_block_state where owed_at is not null or windows_owed_at is not null)
	and not exists (select from message_block_state where owed_at is not null or windows_owed_at is not null)
	and not exists (select from ask_block_state where owed_at is not null or windows_owed_at is not null)`

func waitForNoOwnerOwedWindows(t *testing.T, db *store.Store) {
	t.Helper()
	waitForBlockIndex(t, db, "the head's block index to owe no owner blocks or windows", `select `+noOwnerOwedWindows)
}

func waitForLiveQueueStored(t *testing.T, db *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the head's embedder to store every item that is not dead", func() bool {
		if upkeepSQLBool(t, db, `select not exists (select from embedding_queue where not dead)`) {
			return true
		}
		upkeepExec(t, db, `with due as (
			update embedding_queue set next_attempt_at=now() where not dead and next_attempt_at>now()
			returning 1
		) select pg_notify('dispatch_embeddings','') from due limit 1`)
		return false
	})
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

type upkeepShape bool

const (
	releaseBeforeShape upkeepShape = false
	headShape          upkeepShape = true
)

type upkeepItem struct{ kind, id string }

type upkeepItemState struct {
	hash, project string
	stored, dead  bool
}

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

func upkeepBlockIndexWake() map[string]string {
	return map[string]string{blockIndexWakeSetting: "1"}
}

func waitForUpkeepDeath(t *testing.T, db *store.Store, table, key string) {
	t.Helper()
	testwait.Eventually(t, "the embedder to mark "+key+" dead", func() bool {
		if upkeepSQLBool(t, db, `select exists(select from `+table+` where kind='issue' and id=$1 and dead)`, key) {
			return true
		}
		upkeepExec(t, db, `with due as (
			update `+table+` set next_attempt_at=now(), confirmed_failures=greatest(confirmed_failures, $2)
			where kind='issue' and id=$1 and not dead and confirmed_failures>0 and (next_attempt_at>now() or confirmed_failures<$2)
			returning 1
		) select pg_notify('dispatch_embeddings','') from due`, key, retry.DeadLetterAttempts-1)
		return false
	})
}

func readModelRequest(t *testing.T, w http.ResponseWriter, r *http.Request, request any) bool {
	t.Helper()
	body, cutOff := io.ReadAll(r.Body)
	if cutOff != nil {
		return false
	}
	if err := json.Unmarshal(body, request); err != nil {
		t.Errorf("model request: %v", err)
		http.Error(w, "invalid request", http.StatusBadRequest)
		return false
	}
	return true
}

func upkeepModel(t *testing.T, reject string) (map[string]string, *atomic.Int64) {
	t.Helper()
	calls := new(atomic.Int64)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received := time.Now()
		var request struct {
			Texts []string `json:"texts"`
		}
		if !readModelRequest(t, w, r, &request) {
			return
		}
		defer func() {
			t.Logf("upkeep model test=%q at=%s texts=%d serve=%v",
				t.Name(), received.UTC().Format(time.RFC3339Nano), len(request.Texts), time.Since(received))
		}()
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

func writeUpkeepVectors(w http.ResponseWriter, n int) {
	vector := "[1" + strings.Repeat(",0", embed.Dimension-1) + "]"
	fmt.Fprintf(w, `{"embeddings":{"float":[%s]}}`, strings.TrimSuffix(strings.Repeat(vector+",", n), ","))
}

func upkeepModelEnv(url string) map[string]string {
	return map[string]string{
		"AWS_REGION": "us-west-2", "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture",
		"AWS_ENDPOINT_URL": url, "AWS_MAX_ATTEMPTS": "1",
	}
}

const heldUpkeepWord = "heldanswer"

type heldModel struct {
	env      map[string]string
	released chan struct{}
	open     func()
	mu       sync.Mutex
	calls    []*heldCall
}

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

func heldUpkeepModelOf(t *testing.T, held func(texts []string) bool) *heldModel {
	t.Helper()
	m := &heldModel{released: make(chan struct{})}
	m.open = sync.OnceFunc(func() { close(m.released) })
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Texts     []string        `json:"texts"`
			InputType embed.InputType `json:"input_type"`
		}
		if !readModelRequest(t, w, r, &request) {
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
	t.Cleanup(m.open)
	m.env = upkeepModelEnv(s.URL)
	return m
}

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

func (m *heldModel) awaitHeld(t *testing.T, what, text string) {
	t.Helper()
	testwait.Until(t, what, func() (*heldModel, bool) { return m, m.holds(text) })
}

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

func (m *heldModel) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	texts := make([]string, len(m.calls))
	for i, call := range m.calls {
		texts[i] = fmt.Sprintf("%q", call.texts)
	}
	return "held calls: [" + strings.Join(texts, ", ") + "]"
}

const upkeepProcessSetting = "dispatch_test.process"

type upkeepHead struct {
	tag     string
	model   *heldModel
	process *dispatchProcess
}

func startTaggedCurrent(t *testing.T, b *twoBuilds, env map[string]string, tag string) *dispatchProcess {
	t.Helper()
	return b.executable.start(t, b.databaseURL(t)+"&"+upkeepProcessSetting+"="+tag, b.options(env))
}

const releaseBeforeTag = "release-before"

func startTaggedPrevious(t *testing.T, b *twoBuilds, env map[string]string, tag string) *dispatchProcess {
	t.Helper()
	options := b.options(env)
	options.WebDist = b.build.path("web")
	b.a = b.build.executable().start(t, b.databaseURL(t)+"&"+upkeepProcessSetting+"="+tag, options)
	waitTwoBuildHealthy(t, b.a)
	return b.a
}

func recordUpkeepStores(t *testing.T, db *store.Store) {
	t.Helper()
	upkeepExec(t, db, `create table test_upkeep_stores (kind text, id text, content_hash text,
			stored_at timestamptz not null default clock_timestamp(),
			stored_by text not null default coalesce(nullif(current_setting('`+upkeepProcessSetting+`', true), ''), 'an untagged session'));
		create function test_record_upkeep_store() returns trigger language plpgsql as $$ begin
			if new.embedding is not null and new.embedded_hash = new.content_hash
			and (tg_op='INSERT' or new.embedded_at is distinct from old.embedded_at) then
				insert into test_upkeep_stores (kind, id, content_hash) values (new.kind,new.id,new.embedded_hash);
			end if; return null; end $$;
		create trigger test_record_upkeep_store after insert or update on embeddings
		for each row execute function test_record_upkeep_store()`)
}

type upkeepRelease struct {
	whose string
	at    time.Time
}

func requireEachUpkeepItemStoredOnce(t *testing.T, db *store.Store, releases []upkeepRelease) {
	t.Helper()
	type item struct{ kind, id string }
	stores := map[item][]string{}
	var kind, id, hash, by string
	var at time.Time
	rows, err := db.Pool.Query(t.Context(), `select kind, id, content_hash, stored_at, stored_by from test_upkeep_stores order by stored_at`)
	upkeepRequire(t, err)
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &hash, &at, &by}, func() error {
		after := "before the test released any held answer"
		for _, r := range releases {
			if r.at.Before(at) {
				after = "after the test released " + r.whose
			}
		}
		stores[item{kind, id}] = append(stores[item{kind, id}], fmt.Sprintf("hash %.12s by %s at %s, %s", hash, by, at.Format("15:04:05.000"), after))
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

func readUpkeepState(t *testing.T, db *store.Store) (marking, activated bool) {
	t.Helper()
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select marking, activated_at is not null from search_upkeep_state where id`).Scan(&marking, &activated))
	return marking, activated
}

const keptCountsDifferences = `
with text as (
	select i.key, i.created_at, issue_embedding_text(i.title, issue_embedding_spec(i.key)) as body from issues i
), issue as (
	select x.key, x.body ~ '[^[:space:]]' as has_text, coalesce(e.dead, false) as dead, greatest(e.pending_since, x.created_at) as waited_since,
		coalesce(e.embedding is not null and e.embedded_hash = encode(sha256(convert_to(x.body, 'UTF8')), 'hex'), false) as matched, e.model
	from text x left join embeddings e on e.kind = 'issue' and e.id = x.key
), state as (
	select key, has_text, matched, case when matched then coalesce(model, '') else '' end as model, dead, waited_since from issue
), source as (
	select 'issue' as kind, model, matched, dead, count(*) as items from state where has_text group by 2, 3, 4
	union all
	select kind, case when matched then coalesce(model, '') else '' end, matched, dead, count(*) from (
		select kind, model, dead, coalesce(embedding is not null and embedded_hash = content_hash, false) as matched
		from embeddings where kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and text_snapshot ~ '[^[:space:]]'
	) w group by 1, 2, 3, 4
	union all select 'document_version', '', false, false, count(*) from artifact_versions
	union all select 'result', '', false, false, count(*) from check_results
	union all select 'handoff', '', false, false, count(*) from handoffs
	union all select 'component', '', false, false, count(*) from components
), kept as (
	select kind, model, matched, dead, sum(items) as items from (
		select kind, model, matched, dead, items from search_coverage_counts
		union all select kind, model, matched, dead, items from search_coverage_deltas
	) c group by 1, 2, 3, 4
)
select format('the state of issue %s is %s, the source says %s', key, to_jsonb(k) - 'inputs', to_jsonb(s))
from search_coverage_issues k full join state s using (key)
where (k.has_text, k.matched, k.model, k.dead, k.waited_since) is distinct from (s.has_text, s.matched, s.model, s.dead, s.waited_since)
union all
select format('%s of model %L, matched %s, dead %s: %s kept, %s in the source', kind, model, matched, dead, coalesce(k.items, 0), coalesce(s.items, 0))
from kept k full join source s using (kind, model, matched, dead)
where coalesce(k.items, 0) <> coalesce(s.items, 0)`

func requireKeptCountsMatchSource(t *testing.T, db *store.Store) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), keptCountsDifferences)
	upkeepRequire(t, err)
	differences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	upkeepRequire(t, err)
	if len(differences) != 0 {
		t.Fatalf("with no build running, the counts the release before reads differ from their source:\n%s", strings.Join(differences, "\n"))
	}
}

const holdEarlierRecount = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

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

func requireBooting(t *testing.T, process *dispatchProcess) {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited during its boot. %s", process.exitCause(testwait.ReadingContext(t)))
	default:
	}
}
