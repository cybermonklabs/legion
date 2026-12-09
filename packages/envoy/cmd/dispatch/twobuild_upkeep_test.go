//go:build twobuild

package main

//ci:reads packages/envoy/cmd/dispatch-seed/** the two cold-start tests build and run dispatch-seed
//ci:reads packages/envoy/internal/dispatch/embedqueue/testdata/head_coverage_query.sql the two-build tests compare the head route with the source

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const upkeepFixtureProject = "UPKP"
const rejectedUpkeepText = "upkeep fixture rejected text"

func TestTheReleaseBeforeWritesBesideTheHeadAndBothRoutesAnswerTheSource(t *testing.T) {
	previous := openPreviousBuild(t)
	binary := cmdtest.Build(t, "envoy-dispatch")
	db := storetest.OpenFrom(t, "upkeep previous schema "+previous.dir, func(url string) error {
		migrateInOrder(t, url, previous.path("envoy-dispatch"))
		return nil
	})
	if upkeepSQLBool(t, db, `select to_regclass('embedding_queue') is not null`) {
		t.Skip("this lane uses the head as both builds; the case requires the schema from before upkeep")
	}
	pair := &twoBuilds{dispatchPair: newPairOn(t, db), build: previous, binary: binary}
	older := pair.startPrevious(t, nil)
	source := readCoverageOracles(t).before
	older.call(t, http.MethodPost, "/api/v1/projects", `{"key":"UPKP","name":"Upkeep rollout"}`, http.StatusCreated)
	before := createUpkeepIssue(t, older, "Written before the migration")
	testwait.Eventually(t, "the earlier build to finish its boot count pass", func() bool {
		return older.logged(coverageFilledLine) || older.logged(coverageRecountedLine)
	})
	migration := coverageHold(t, db, "handoffs")
	options := pair.options(nil)
	options.Binary = binary
	current := startDispatchProcessWith(t, pair.databaseURL(t), options)
	requireHeld(t, migration, "migration on handoffs")
	upkeepTitle(t, older, before.Key, "Written while the migration waits")
	endHold(t, migration)
	current.waitHealthy(t)
	requireEarlierUpkeep(t, db)
	upkeepVersion(t, older, before.Key, "An old write on the expanded schema.")
	upkeepTitle(t, current, before.Key, "A head write beside the earlier build")
	assertUpkeepRoutes(t, db, source, older, current)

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
	endHold(t, recount)
	older.waitForLog(t, 30*time.Second, coverageRecountedLine)
	assertUpkeepRoutes(t, db, source, older, current)
	holdHeadUpkeepRecount(t, db)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	upkeepWaitFor(t, db, "the head to take the insert after the earlier recount", `select exists (select from
		embedding_queue q join issues i on q.kind='issue' and q.id=i.key
		where i.key=$1 and q.project_key=i.project_key and q.content_hash =
			encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex'))`, before.Key)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), current)
	waitForNoUpkeepMarks(t, db)
}

func TestARollbackToTheReleaseBeforeKeepsEveryItem(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, nil)
	prepareUpkeepProject(t, db, head)
	issue := createUpkeepIssue(t, head, "The head queues this issue")
	upkeepVersion(t, head, issue.Key, "The head already applied this version.")
	upkeepWaitFor(t, db, "the head to queue the pending issue", `select exists (select from embedding_queue where kind='issue' and id=$1)`, issue.Key)
	upkeepWaitFor(t, db, "the head's block index to queue its pending window", `select exists (
		select from embedding_queue where kind='document_block' and split_part(id,'#',1)=$1)`, issue.PrimaryArtifactID)
	waitForNoUpkeepMarks(t, db)
	stop(t, head)

	var kinds, ids, hashes, projects []string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select array_agg(kind order by kind,id), array_agg(id order by kind,id),
		array_agg(content_hash order by kind,id), array_agg(coalesce(project_key,'') order by kind,id)
		from embedding_queue where not dead`).Scan(&kinds, &ids, &hashes, &projects))
	// Hold only the scanner's due time until the first route read, so that
	// the read actually covers pending text rather than a completed store.
	upkeepExec(t, db, `update embeddings e set next_attempt_at='infinity'
		from unnest($1::text[],$2::text[]) k(kind,id) where (e.kind,e.id)=(k.kind,k.id)`, kinds, ids)
	modelEnv, _ := upkeepModel(t, "")
	older := b.startPrevious(t, modelEnv)
	requireEarlierUpkeep(t, db)
	source := readCoverageOracles(t).before
	assertUpkeepRoutes(t, db, source, older)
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
		older.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", fmt.Sprintf(`{"check":"upkeep","verdict":"pass","commit":"%040x","surface":"cli"}`, n+1), http.StatusCreated)
		recordUpkeepHandoff(t, older, issue.Key)
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(2 * time.Second):
		}
	}
	upkeepWaitFor(t, db, "the older index to write a comment window", `select exists (select from embeddings where kind='comment_block')`)
	requireNoUpkeepMarks(t, db)
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	head = b.startCurrent(t, nil)
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
	requireQueueAgreesWithOldShape(t, db)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	requireNoUpkeepMarks(t, db)
}

func TestADeadMarkOfTheHeadStaysFailedAfterARollback(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	env, calls := upkeepModel(t, rejectedUpkeepText)
	head := b.startCurrent(t, env)
	prepareUpkeepProject(t, db, head)
	issue := createUpkeepIssue(t, head, rejectedUpkeepText)
	waitForUpkeepDeath(t, db, "embedding_queue", issue.Key)
	if !upkeepSQLBool(t, db, `select exists (select from embeddings where kind='issue' and id=$1 and dead and dead_model=$2)`, issue.Key, embed.BedrockModel) {
		t.Fatal("the head's terminal failure was not mirrored to the old queue")
	}
	waitForNoUpkeepMarks(t, db)
	stop(t, head)
	failedCalls := calls.Load()
	older := b.startPrevious(t, env)
	requireEarlierUpkeep(t, db)
	first := readUpkeepCoverage(t, older, "/api/v1/search/coverage")
	if first.Kinds.Issue.Failed != 1 {
		t.Fatalf("the first rollback read counts %+v, want one failed issue", first.Kinds.Issue)
	}
	probe := createUpkeepIssue(t, older, "A later healthy issue proves its scanner ran")
	upkeepWaitFor(t, db, "the earlier scanner to store the healthy probe", `select exists (select from embeddings where kind='issue' and id=$1 and embedding is not null)`, probe.Key)
	if n := calls.Load(); n != failedCalls {
		t.Fatalf("the earlier scanner called the model for the dead issue %d times", n-failedCalls)
	}
	assertUpkeepRoutes(t, db, readCoverageOracles(t).before, older)
	requireNoUpkeepMarks(t, db)
}

func TestTheActivationReconcilesTheQueueWithTheOldShape(t *testing.T) {
	b := newTwoBuilds(t)
	db := b.database
	holdHeadUpkeepRecount(t, db)
	head := b.startCurrent(t, nil)
	prepareUpkeepProject(t, db, head)
	x := createUpkeepIssue(t, head, "Issue X at B")
	z := createUpkeepIssue(t, head, rejectedUpkeepText)
	witness := createUpkeepIssue(t, head, "A separate issue that stays searchable")
	const yOwner, y = "older-shape", "older-shape#Y"
	upkeepExec(t, db, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"Y","text":"Revision Y","covers":["Y"]}]')`, yOwner)
	var post model.Comment
	upkeepRequire(t, json.Unmarshal(head.call(t, http.MethodPost, "/api/v1/issues/"+x.Key+"/comments", `{"body":"Window W will be removed."}`, http.StatusCreated), &post))
	owner := "comment/" + post.ID
	upkeepWaitFor(t, db, "the block index to queue window W", `select exists(select from embedding_queue where kind='comment_block' and split_part(id,'#',1)=$1)`, owner)
	var w string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select id from embedding_queue where kind='comment_block' and split_part(id,'#',1)=$1`, owner).Scan(&w))
	upkeepWaitFor(t, db, "X, Y, Z and W to enter the head queue", `select count(*)=4 from embedding_queue where id=any($1)`, []string{x.Key, y, z.Key, w})
	waitForNoUpkeepMarks(t, db)
	// Do not let the earlier scanner win a race with the edit or the delete.
	upkeepExec(t, db, `update embeddings set next_attempt_at='infinity' where id=any($1)`, []string{x.Key, w})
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
	stop(t, older)
	ageOutEarlierUpkeep(t, db)
	waitForUpkeepGate(t, db, true)
	waitForNoUpkeepMarks(t, db)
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
	var search model.SearchResponse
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
	upkeepExec(t, db, `create table test_upkeep_stores (kind text, id text, content_hash text);
		create function test_record_upkeep_store() returns trigger language plpgsql as $$ begin
			if new.embedding is not null and new.embedded_hash = new.content_hash
			and (tg_op='INSERT' or new.embedded_at is distinct from old.embedded_at) then
				insert into test_upkeep_stores values (new.kind,new.id,new.embedded_hash);
			end if; return null; end $$;
		create trigger test_record_upkeep_store after insert or update on embeddings
		for each row execute function test_record_upkeep_store()`)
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
	if !upkeepSQLBool(t, db, `select exists (select from server_processes where not exists (select from server_process_search_upkeep s where s.instance = server_processes.instance))`) {
		t.Skip("this lane uses the head as both builds; the case needs the release before's queue protocol")
	}
}

func ageOutEarlierUpkeep(t *testing.T, db *store.Store) {
	t.Helper()
	if upkeepSQLBool(t, db, `select exists (select from server_processes where not exists (select from server_process_search_upkeep s where s.instance = server_processes.instance))`) {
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

func requireNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	if !upkeepSQLBool(t, db, `select not exists(select from search_upkeep_marks where source=any($1))`, upkeep.OwnSources) {
		t.Fatal("the worker left marks of its own sources")
	}
}

func waitForNoUpkeepMarks(t *testing.T, db *store.Store) {
	t.Helper()
	upkeepWaitFor(t, db, "the worker to drain its marks", `select not exists(select from search_upkeep_marks where source=any($1))`, upkeep.OwnSources)
	requireNoUpkeepMarks(t, db)
}

func requireQueueAgreesWithOldShape(t *testing.T, db *store.Store) {
	t.Helper()
	if !upkeepSQLBool(t, db, `select not exists(select from (
		select kind,id,content_hash,project_key,dead from embeddings where embedded_hash is distinct from content_hash
	) e full join embedding_queue q using(kind,id)
	where e.id is null or q.id is null or (e.content_hash,e.project_key,e.dead) is distinct from (q.content_hash,q.project_key,q.dead))`) {
		t.Fatal("the reactivated queue differs from the earlier scanner's pending and dead items")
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
		vector := "[1" + strings.Repeat(",0", embed.Dimension-1) + "]"
		fmt.Fprintf(w, `{"embeddings":{"float":[%s]}}`, strings.TrimSuffix(strings.Repeat(vector+",", len(request.Texts)), ","))
	}))
	t.Cleanup(s.Close)
	return map[string]string{
		"AWS_REGION": "us-west-2", "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture",
		"AWS_ENDPOINT_URL": s.URL, "AWS_MAX_ATTEMPTS": "1",
	}, calls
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
