//go:build upkeepbuild

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	switchIssueTitleA = "The switch keeps revision alpha"
	switchIssueTitleB = "The switch must not keep revision beta"
	switchIssueTitleC = "The switch keeps the final revision gamma"
	switchIssueSpec   = "The first specification.\n"
	switchWindowTitle = "The window switch fixture"
	switchWindowA     = "A fixed opening.\n\nThe returned passage."
	switchWindowB     = "A fixed opening.\n\nA changed passage.\n\nA newly indexed passage."
	switchWindowKept  = "# Untouched\n\nA separate section stays unchanged."
)

const upkeepSwitchPreparationVersion = 20261230225300

type upkeepSwitchBuilds struct {
	*twoBuilds
	earlier *dispatchProcess
	head    *dispatchProcess
	issue   model.Issue
	turnOn  func()
}

func newUpkeepSwitchBuilds(t *testing.T, title string, prepared bool) *upkeepSwitchBuilds {
	t.Helper()
	previous := openUpkeepBuild(t, upkeepExpandedBuildVariable, upkeepExpandedCommit, "the supported complete-A rollback build")
	database := storetest.OpenFrom(t, fmt.Sprintf("upkeep switch before activation %s prepared=%t", previous.dir, prepared), func(url string) error {
		migration := startLaneMigrate(t, previous.executable(), url, previous.path("web"))
		finishLaneMigrate(t, migration, 0)
		if prepared {
			database, err := store.Open(testwait.Context(t), url)
			if err != nil {
				return err
			}
			defer database.Pool.Close()
			return storetest.MigrateThrough(testwait.Context(t), database, upkeepSwitchPreparationVersion)
		}
		return nil
	})
	if got := upkeepSQLBool(t, database, `select to_regclass('public.search_upkeep_switched') is not null`); got != prepared {
		t.Fatalf("the earlier schema has preparation=%t, want %t", got, prepared)
	}
	if !upkeepSQLBool(t, database, `select to_regclass('public.embedding_queue') is not null
		and to_regclass('public.server_process_search_upkeep') is not null`) {
		t.Fatalf("the previous build %s lacks search upkeep; pin the complete preparatory A commit", previous.commit)
	}
	if !upkeepSQLBool(t, database, `select public.search_upkeep_kept_triggers_stand()`) {
		t.Fatalf("the previous build %s does not have the pre-B legacy functions; pin the complete preparatory A build", previous.commit)
	}
	if upkeepSQLBool(t, database, `select to_regclass('public.search_upkeep_switched') is not null`) &&
		upkeepSQLBool(t, database, `select exists (select from public.search_upkeep_switched) or public.search_upkeep_has_switched()`) {
		t.Fatalf("the previous build %s left a switch record on a database that has never activated", previous.commit)
	}
	database = storetest.WithCoverageClock(t, database)
	builds := twoBuildsOn(t, previous, twoBuildCurrentBeside(t, previous), database)
	holdHeadUpkeepRecount(t, database)
	activation := takeUpkeepLaneHold(t, database)
	earlier := builds.startPrevious(t, switchWithoutEmbedder())
	if !upkeepSQLBool(t, database, `select exists (select from server_processes p
		join server_process_search_upkeep s using (instance))`) {
		t.Fatalf("the previous build %s did not register search upkeep; pin the complete preparatory A commit", previous.commit)
	}
	prepareUpkeepProjectWithoutGate(t, earlier)
	run := &upkeepSwitchBuilds{
		twoBuilds: builds,
		earlier:   earlier,
		issue:     createUpkeepIssue(t, earlier, title),
		turnOn:    func() { upkeepRequire(t, activation.Release(testwait.Context(t))) },
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("earlier build %s:\n%s", previous.commit, run.earlier.Output.String())
			if run.head != nil {
				t.Logf("candidate build:\n%s", run.head.Output.String())
			}
		}
	})
	return run
}

func switchWithoutEmbedder() map[string]string {
	return map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}
}

func seedUpkeepSwitchVectors(t *testing.T, run *upkeepSwitchBuilds) {
	t.Helper()
	waitForNoOwnerOwedWindows(t, run.database)
	vector := make([]float32, embed.Dimension)
	vector[0] = 1
	upkeepExec(t, run.database, `update embeddings set embedding = $1::vector,
		embedded_hash = content_hash, model = $2, embedded_at = now();`, embed.Literal(vector), embed.BedrockModel)
	upkeepExec(t, run.database, `delete from embedding_queue q using embeddings e
		where (q.kind, q.id) = (e.kind, e.id) and e.embedding is not null and e.embedded_hash = q.content_hash`)
	if marking, activated := readUpkeepState(t, run.database); !marking || activated {
		t.Fatalf("the held first activation has marking=%t activated=%t, want true and false", marking, activated)
	}
}

func migrateUpkeepSwitchBesideEarlier(t *testing.T, run *upkeepSwitchBuilds) {
	t.Helper()
	_, activated := readUpkeepState(t, run.database)
	migration := startLaneMigrate(t, run.executable, run.databaseURL(t), lanePage(t))
	finishLaneMigrate(t, migration, 0)
	run.head = run.startCurrent(t, switchWithoutEmbedder())
	requireUpkeepSwitchState(t, run.database, activated)
}

func requireUpkeepSwitchState(t *testing.T, database *store.Store, switched bool) {
	t.Helper()
	var recorded, reported, legacy bool
	upkeepRequire(t, database.Pool.QueryRow(testwait.Context(t), `select
		exists (select from public.search_upkeep_switched where id),
		public.search_upkeep_has_switched(), public.search_upkeep_kept_triggers_stand()`).
		Scan(&recorded, &reported, &legacy))
	if recorded != switched || reported != switched || legacy == switched {
		t.Fatalf("switch record=%t helper=%t legacy probe=%t, want %t, %t, %t",
			recorded, reported, legacy, switched, switched, !switched)
	}
}

func switchTextHash(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

func requireSwitchVector(t *testing.T, database *store.Store, kind, id, text, identity string, covers []string) {
	t.Helper()
	var snapshot, contentHash, embeddedHash, storedModel, project string
	var storedCovers []string
	var vector, queued bool
	upkeepRequire(t, database.Pool.QueryRow(testwait.Context(t), `select e.text_snapshot, e.content_hash,
		coalesce(e.embedded_hash, ''), coalesce(e.model, ''), coalesce(e.project_key, ''), e.covers,
		e.embedding is not null, exists (select from embedding_queue q where (q.kind,q.id) = (e.kind,e.id))
		from embeddings e where e.kind = $1 and e.id = $2`, kind, id).
		Scan(&snapshot, &contentHash, &embeddedHash, &storedModel, &project, &storedCovers, &vector, &queued))
	wantHash := switchTextHash(text)
	if snapshot != text || contentHash != wantHash || embeddedHash != wantHash || storedModel != identity ||
		project != upkeepFixtureProject || !slices.Equal(storedCovers, covers) || !vector || queued {
		t.Fatalf("%s %s: snapshot=%q hash=%s embedded_hash=%s model=%q project=%q covers=%v vector=%t queued=%t; want text %q hash %s model %q covers %v and no queue row",
			kind, id, snapshot, contentHash, embeddedHash, storedModel, project, storedCovers, vector, queued,
			text, wantHash, identity, covers)
	}
}

func requireSwitchPending(t *testing.T, database *store.Store, kind, id, before, text string, covers []string, queued bool) {
	t.Helper()
	if !upkeepSQLBool(t, database, `select exists (select from embeddings e left join embedding_queue q using (kind,id)
		where e.kind = $1 and e.id = $2 and e.text_snapshot = $3 and e.content_hash = $4
		  and e.covers is not distinct from $5::text[] and e.project_key = $9
		  and e.embedding is not null and e.embedded_hash = $6 and e.model = $7
		  and (q.id is not null) = $8 and (q.id is null or (q.text_snapshot = $3 and q.content_hash = $4
		    and q.covers is not distinct from $5::text[] and q.project_key = $9)))`,
		kind, id, text, switchTextHash(text), covers, switchTextHash(before), embed.BedrockModel, queued, upkeepFixtureProject) {
		t.Fatalf("%s %s did not keep its vector beside the current snapshot, hash, covers and project (queued=%t)", kind, id, queued)
	}
}

func requireSwitchIssueTitle(t *testing.T, p *dispatchProcess, key, title string) {
	t.Helper()
	var issue model.Issue
	getJSON(t, p, "/api/v1/issues/"+key, &issue)
	if issue.Title != title {
		t.Fatalf("the earlier issue route returned title %q, want %q", issue.Title, title)
	}
}

func TestTheUpkeepSwitchKeepsTheEarlierBuildsReturnedIssueText(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepSwitchBuilds(t, switchIssueTitleA, false)
	seedUpkeepSwitchVectors(t, run)
	textA := switchIssueTitleA + "\n\n" + switchIssueSpec
	textB := switchIssueTitleB + "\n\n" + switchIssueSpec
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	migrateUpkeepSwitchBesideEarlier(t, run)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleB)
	requireSwitchPending(t, run.database, "issue", run.issue.Key, textA, textB, nil, false)
	for _, p := range []*dispatchProcess{run.earlier, run.head} {
		requireSwitchIssueTitle(t, p, run.issue.Key, switchIssueTitleB)
	}
	activateScratchByEarlier(t, run)
	requireSwitchPending(t, run.database, "issue", run.issue.Key, textA, textB, nil, true)
	upkeepTitle(t, run.head, run.issue.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleB)
	requireScratchQueued(t, run, textA, textB, "the earlier build's write beside the head")
	upkeepTitle(t, run.head, run.issue.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	upkeepTitle(t, run.head, run.issue.Key, switchIssueTitleB)
	requireScratchQueued(t, run, textA, textB, "the head's write beside the earlier build")
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier, run.head)
	t.Log("both builds wrote after the first activation while both ran")
	stop(t, run.head)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	requireUpkeepSwitchState(t, run.database, true)
	requireSwitchIssueTitle(t, run.earlier, run.issue.Key, switchIssueTitleA)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)

	textC := switchIssueTitleC + "\n\n" + switchIssueSpec
	stop(t, run.earlier)
	hold := takeUpkeepLaneHold(t, run.database)
	run.earlier = run.startPrevious(t, switchWithoutEmbedder())
	upkeepExec(t, run.database, `delete from search_upkeep_enqueues`)
	for _, title := range []string{switchIssueTitleB, switchIssueTitleA, switchIssueTitleC} {
		upkeepTitle(t, run.earlier, run.issue.Key, title)
	}
	var queuedAt string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select m.written_at::text from search_upkeep_marks m
		where m.source = 'issue_text' and m.key = $1 order by m.id desc limit 1`, run.issue.Key).Scan(&queuedAt))
	upkeepRequire(t, hold.Release(testwait.Context(t)))
	requireScratchQueued(t, run, textA, textC, "beta, alpha, gamma in one drain on the contracted schema")
	if !upkeepSQLBool(t, run.database, `select pending_since = $2::text::timestamptz from embedding_queue where kind = 'issue' and id = $1`, run.issue.Key, queuedAt) {
		t.Fatal("the final gamma edit lost its pending time")
	}
	var outcomes []string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select array_agg(outcome order by written_at)
		from search_upkeep_enqueues where kind = 'issue' and id = $1`, run.issue.Key).Scan(&outcomes))
	if !slices.Equal(outcomes, []string{"queued", "satisfied", "queued"}) {
		t.Fatalf("beta, alpha, gamma gave the outcomes %v", outcomes)
	}
	identity := changeEarlierSwitchModel(t, run)
	waitForSwitchModelVector(t, run, "issue", run.issue.Key, textC, identity, nil)
	t.Log("gamma after a satisfied alpha was queued with its own time and embedded by the earlier build")
	requireSwitchIssueTitle(t, run.earlier, run.issue.Key, switchIssueTitleC)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
}

func TestTheEarlierBuildKeepsTheFinalIssueTextBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	run := newUpkeepSwitchBuilds(t, switchIssueTitleA, false)
	seedUpkeepSwitchVectors(t, run)
	run.turnOn()
	waitForUpkeepGate(t, run.database, true)
	waitForNoUpkeepMarks(t, run.database)
	stop(t, run.earlier)
	hold := takeUpkeepLaneHold(t, run.database)
	run.earlier = run.startPrevious(t, switchWithoutEmbedder())
	upkeepExec(t, run.database, `delete from search_upkeep_enqueues`)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleB)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleA)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleC)
	var storedAt, queuedAt string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select
		e.pending_since::text, (select m.written_at::text from search_upkeep_marks m
		  where m.source = 'issue_text' and m.key = e.id order by m.id desc limit 1)
		from embeddings e where e.kind = 'issue' and e.id = $1`, run.issue.Key).Scan(&storedAt, &queuedAt))
	upkeepRequire(t, hold.Release(testwait.Context(t)))
	waitForNoUpkeepMarks(t, run.database)
	textA := switchIssueTitleA + "\n\n" + switchIssueSpec
	textC := switchIssueTitleC + "\n\n" + switchIssueSpec
	requireSwitchPending(t, run.database, "issue", run.issue.Key, textA, textC, nil, true)
	if !upkeepSQLBool(t, run.database, `select e.pending_since = $2::text::timestamptz
		and q.pending_since = $3::text::timestamptz from embeddings e join embedding_queue q using (kind, id)
		where e.kind = 'issue' and e.id = $1`, run.issue.Key, storedAt, queuedAt) {
		t.Fatal("the final gamma edit lost the legacy row or queue pending time")
	}
	var hashes, outcomes []string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select
		array_agg(content_hash order by written_at), array_agg(outcome order by written_at)
		from search_upkeep_enqueues where kind = 'issue' and id = $1`, run.issue.Key).Scan(&hashes, &outcomes))
	if want := []string{switchTextHash(switchIssueTitleB + "\n\n" + switchIssueSpec), switchTextHash(textA),
		switchTextHash(textC)}; !slices.Equal(hashes, want) ||
		!slices.Equal(outcomes, []string{"queued", "satisfied", "queued"}) {
		t.Fatalf("the earlier build's beta, alpha, gamma actions = %v %v", hashes, outcomes)
	}
	if !upkeepSQLBool(t, run.database, `select public.search_upkeep_kept_triggers_stand()`) {
		t.Fatal("the final-text prerequisite ran with B's functions instead of the preparatory build")
	}
	requireSwitchIssueTitle(t, run.earlier, run.issue.Key, switchIssueTitleC)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
}

func TestTheUpkeepSwitchKeepsAnActivatedEarlierBuildRunningWithoutADowngrade(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepSwitchBuilds(t, switchIssueTitleA, true)
	seedUpkeepSwitchVectors(t, run)
	run.turnOn()
	waitForUpkeepGate(t, run.database, true)
	waitForNoUpkeepMarks(t, run.database)
	if !upkeepSQLBool(t, run.database, `select public.search_upkeep_kept_triggers_stand()`) {
		t.Fatal("the previous build already silences the legacy functions after activation; pin A, not B")
	}
	if !upkeepSQLBool(t, run.database, `select exists (select from public.search_upkeep_switched where id)
		and public.search_upkeep_has_switched()`) {
		t.Fatal("the preparation did not record the earlier build's completed activation")
	}
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleB)
	waitForNoUpkeepMarks(t, run.database)
	textA := switchIssueTitleA + "\n\n" + switchIssueSpec
	textB := switchIssueTitleB + "\n\n" + switchIssueSpec
	requireSwitchPending(t, run.database, "issue", run.issue.Key, textA, textB, nil, true)
	migrateUpkeepSwitchBesideEarlier(t, run)
	requireSwitchPending(t, run.database, "issue", run.issue.Key, textA, textB, nil, true)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier, run.head)
	upkeepTitle(t, run.head, run.issue.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	for _, process := range []*dispatchProcess{run.earlier, run.head} {
		requireSwitchIssueTitle(t, process, run.issue.Key, switchIssueTitleA)
	}
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier, run.head)
	stop(t, run.head)
	stop(t, run.earlier)
	run.earlier = run.startPrevious(t, switchWithoutEmbedder())
	waitForUpkeepGate(t, run.database, true)
	requireUpkeepSwitchState(t, run.database, true)
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleB)
	upkeepWaitFor(t, run.database, "the rollback build to queue beta without rewriting the stored alpha", `select
		exists (select from embedding_queue where kind = 'issue' and id = $1 and text_snapshot = $2 and content_hash = $3)
		and exists (select from embeddings where kind = 'issue' and id = $1 and text_snapshot = $4 and content_hash = $5)`,
		run.issue.Key, textB, switchTextHash(textB), textA, switchTextHash(textA))
	upkeepTitle(t, run.earlier, run.issue.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, textA, embed.BedrockModel, nil)
	requireUpkeepSwitchState(t, run.database, true)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
	requireRefusedTextAcrossRollback(t, run)
}

const switchRefusedText = "The switch fixture's refused text"

func requireRefusedTextAcrossRollback(t *testing.T, run *upkeepSwitchBuilds) {
	t.Helper()
	env, refusals := upkeepModel(t, switchRefusedText)
	env[blockIndexWakeSetting] = "1"
	run.head = run.startCurrent(t, env)
	refused := createUpkeepIssue(t, run.head, switchRefusedText)
	waitForNoOwnerOwedWindows(t, run.database)
	waitForNoUpkeepMarks(t, run.database)
	testwait.Eventually(t, "the head to refuse the text for good and store every other text", func() bool {
		if upkeepSQLBool(t, run.database, `select coalesce(bool_and(dead and dead_model = $2 and (kind, id) = ('issue', $1)), false)
			from embedding_queue`, refused.Key, embed.BedrockModel) {
			return true
		}
		upkeepExec(t, run.database, `with due as (
				update embedding_queue set next_attempt_at = now(), confirmed_failures = case
					when (kind, id) = ('issue', $1) and confirmed_failures > 0 then greatest(confirmed_failures, $2)
					else confirmed_failures end
				where not dead and next_attempt_at > now() returning 1)
			select pg_notify('dispatch_embeddings', '') from due`, refused.Key, retry.DeadLetterAttempts-1)
		return false
	})
	stop(t, run.head)
	stop(t, run.earlier)
	upkeepExec(t, run.database, `update embedding_queue set next_attempt_at = now()`)
	before := refusals.Load()
	run.earlier = run.startPrevious(t, env)
	waitForUpkeepGate(t, run.database, true)
	taken := createUpkeepIssue(t, run.earlier, "A later text that the embedder takes")
	upkeepWaitFor(t, run.database, "the rollback build to store the later text", `select exists (
		select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, taken.Key)
	if n := refusals.Load() - before; n != 0 {
		t.Errorf("the rollback build called the model %d times for the text that the head gave up", n)
	}
	if !upkeepSQLBool(t, run.database, `select exists (select from embedding_queue
		where kind = 'issue' and id = $1 and dead and dead_model = $2)`, refused.Key, embed.BedrockModel) {
		t.Errorf("the rollback build did not keep the refusal of %s", refused.Key)
	}
	if failed := readUpkeepCoverage(t, run.earlier, upkeepCoveragePaths[0]).Kinds.Issue.Failed; failed != 1 {
		t.Errorf("the rollback build reports %d failed issues, want 1", failed)
	}
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
}

func createSwitchComment(t *testing.T, p *dispatchProcess, key, body string) model.Comment {
	t.Helper()
	var comment model.Comment
	upkeepRequire(t, json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments",
		jsonBody(t, map[string]string{"body": body}), http.StatusCreated), &comment))
	if comment.ID == "" {
		t.Fatal("the comment write returned no id")
	}
	return comment
}

func readSwitchBlocks(t *testing.T, p *dispatchProcess, comment string) displaymodel.ItemBlocks {
	t.Helper()
	var blocks displaymodel.ItemBlocks
	getJSON(t, p, "/api/v1/comments/"+comment+"/blocks", &blocks)
	if !blocks.Indexed || blocks.Revision == nil {
		t.Fatalf("comment %s has indexed=%t revision=%v, want a current block index", comment, blocks.Indexed, blocks.Revision)
	}
	return blocks
}

func requireSwitchBlockStates(t *testing.T, database *store.Store, comment string, want map[string]string, processes ...*dispatchProcess) {
	t.Helper()
	states, err := refs.BlockEmbeddingStates(testwait.Context(t), database.Pool, refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(comment))
	upkeepRequire(t, err)
	if len(states) != len(want) {
		t.Fatalf("BlockEmbeddingStates of %s = %v, want %v", comment, states, want)
	}
	for block, state := range want {
		if states[block] != state {
			t.Fatalf("BlockEmbeddingStates of %s block %s = %q, want %q: %v", comment, block, states[block], state, states)
		}
	}
	for _, p := range processes {
		blocks := readSwitchBlocks(t, p, comment)
		if len(blocks.Blocks) != len(want) {
			t.Fatalf("the blocks route of %s returned %d blocks, want %d", comment, len(blocks.Blocks), len(want))
		}
		for _, block := range blocks.Blocks {
			if state, found := want[block.ID]; !found || block.Embedding != state {
				t.Fatalf("the blocks route of %s returned block %s embedding=%q, want %v", comment, block.ID, block.Embedding, want)
			}
		}
	}
}

func waitForSwitchCommentWindows(t *testing.T, run *upkeepSwitchBuilds, comment string) {
	t.Helper()
	waitForBlockIndex(t, run.database, "the earlier block worker to write the comment's windows", `select
		exists (select from comment_block_state where comment_id = $1::uuid and owed_at is null and windows_owed_at is null)
		and exists (select from embedding_window_states where kind = 'comment_block' and owner_key = $2)`,
		comment, refs.ItemComment.WindowOwnerKey(comment))
}

type switchRowVersion struct{ ctid, xmin string }

func switchVectorVersion(t *testing.T, database *store.Store, id string) switchRowVersion {
	t.Helper()
	var version switchRowVersion
	upkeepRequire(t, database.Pool.QueryRow(testwait.Context(t), `select ctid::text, xmin::text
		from embeddings where kind = 'comment_block' and id = $1`, id).Scan(&version.ctid, &version.xmin))
	return version
}

func requireSwitchVersion(t *testing.T, database *store.Store, id string, want switchRowVersion) {
	t.Helper()
	if got := switchVectorVersion(t, database, id); got != want {
		t.Fatalf("unchanged window %s was rewritten: ctid/xmin %+v, want %+v", id, got, want)
	}
}

func TestTheUpkeepSwitchKeepsTheEarlierBuildsReturnedWindowTextAndCovers(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepSwitchBuilds(t, switchWindowTitle, true)
	bodyA := switchWindowA + "\n\n" + switchWindowKept
	bodyB := switchWindowB + "\n\n" + switchWindowKept
	comment := createSwitchComment(t, run.earlier, run.issue.Key, bodyA)
	waitForSwitchCommentWindows(t, run, comment.ID)
	original := readSwitchBlocks(t, run.earlier, comment.ID)
	if len(original.Blocks) != 4 {
		t.Fatalf("the alpha comment has %d blocks, want four: %+v", len(original.Blocks), original.Blocks)
	}
	first, replaced, heading, kept := original.Blocks[0].ID, original.Blocks[1].ID, original.Blocks[2].ID, original.Blocks[3].ID
	owner := refs.ItemComment.WindowOwnerKey(comment.ID)
	window, unchanged := owner+"#"+first, owner+"#"+heading
	textA, textB := switchWindowTitle+"\n\n"+switchWindowA, switchWindowTitle+"\n\n"+switchWindowB
	seedUpkeepSwitchVectors(t, run)
	requireSwitchVector(t, run.database, "comment_block", window, textA, embed.BedrockModel, []string{first, replaced})
	unchangedVersion := switchVectorVersion(t, run.database, unchanged)
	migrateUpkeepSwitchBesideEarlier(t, run)
	run.earlier.call(t, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		jsonBody(t, map[string]string{"body": bodyB}), http.StatusOK)
	waitForSwitchCommentWindows(t, run, comment.ID)
	beta := readSwitchBlocks(t, run.earlier, comment.ID)
	if len(beta.Blocks) != 5 || beta.Blocks[0].ID != first || beta.Blocks[1].ID != replaced ||
		beta.Blocks[3].ID != heading || beta.Blocks[4].ID != kept {
		t.Fatalf("the beta edit did not keep the original blocks beside its new one: %+v", beta.Blocks)
	}
	incoming := beta.Blocks[2].ID
	if incoming == "" || slices.Contains([]string{first, replaced, heading, kept}, incoming) {
		t.Fatalf("the inserted beta passage did not get a new block id: %q", incoming)
	}
	requireSwitchPending(t, run.database, "comment_block", window, textA, textB, []string{first, replaced, incoming}, true)
	requireSwitchVersion(t, run.database, unchanged, unchangedVersion)
	requireSwitchBlockStates(t, run.database, comment.ID, map[string]string{
		first: model.BlockEmbeddingPending, replaced: model.BlockEmbeddingPending, incoming: model.BlockEmbeddingPending,
		heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, run.earlier, run.head)
	activateScratchByEarlier(t, run)
	requireSwitchBlockStates(t, run.database, comment.ID, map[string]string{
		first: model.BlockEmbeddingPending, replaced: model.BlockEmbeddingPending, incoming: model.BlockEmbeddingPending,
		heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, run.earlier, run.head)

	apart := createUpkeepIssue(t, run.earlier, switchWindowTitle)
	pending := createSwitchComment(t, run.head, apart.Key, "A newly queued window on the switched schema.")
	waitForSwitchCommentWindows(t, run, pending.ID)
	pendingBlocks := readSwitchBlocks(t, run.earlier, pending.ID)
	if len(pendingBlocks.Blocks) != 1 {
		t.Fatalf("the new switched comment has %d blocks, want one", len(pendingBlocks.Blocks))
	}
	pendingBlock := pendingBlocks.Blocks[0].ID
	pendingWindow := refs.ItemComment.WindowOwnerKey(pending.ID) + "#" + pendingBlock
	if !upkeepSQLBool(t, run.database, `select exists (select from embedding_queue where kind = 'comment_block' and id = $1)
		and not exists (select from embeddings where kind = 'comment_block' and id = $1)`, pendingWindow) {
		t.Fatal("the switched comment did not leave a queue-only window")
	}
	requireSwitchBlockStates(t, run.database, pending.ID, map[string]string{pendingBlock: model.BlockEmbeddingPending}, run.earlier, run.head)
	stop(t, run.head)
	upkeepExec(t, run.database, `create table test_upkeep_switch_versions (id text);
		create function test_record_upkeep_switch_version() returns trigger language plpgsql as $$ begin
			insert into test_upkeep_switch_versions values (new.id); return null;
		end $$;
		create trigger test_record_upkeep_switch_version after update on embeddings for each row
		when (new.kind = 'comment_block') execute function test_record_upkeep_switch_version()`)
	carried := []map[string]any{
		{"id": first, "from": original.Blocks[0].From},
		{"id": incoming, "from": original.Blocks[1].From},
		{"id": heading, "from": original.Blocks[2].From},
		{"id": kept, "from": original.Blocks[3].From},
	}
	run.earlier.call(t, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		jsonBody(t, map[string]any{"body": bodyA, "base_revision": *beta.Revision, "blocks": carried}), http.StatusOK)
	waitForSwitchCommentWindows(t, run, comment.ID)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "comment_block", window, textA, embed.BedrockModel, []string{first, incoming})
	requireUpkeepSwitchState(t, run.database, true)
	requireSwitchVersion(t, run.database, unchanged, unchangedVersion)
	returnedVersion := switchVectorVersion(t, run.database, window)
	requireSwitchBlockStates(t, run.database, comment.ID, map[string]string{
		first: model.BlockEmbedded, incoming: model.BlockEmbedded, heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, run.earlier)
	requireSwitchBlockStates(t, run.database, pending.ID, map[string]string{pendingBlock: model.BlockEmbeddingPending}, run.earlier)
	upkeepExec(t, run.database, `update comment_block_state set windows_owed_at = now() where comment_id = $1::uuid`, comment.ID)
	waitForSwitchCommentWindows(t, run, comment.ID)
	requireSwitchVersion(t, run.database, window, returnedVersion)
	requireSwitchVersion(t, run.database, unchanged, unchangedVersion)
	if !upkeepSQLBool(t, run.database, `select count(*) = 1 from test_upkeep_switch_versions where id = $1`, window) {
		t.Fatal("returning the window to alpha did not make exactly one vector row version")
	}
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)

	const windowC = "A fixed opening.\n\nThe absolute passage."
	textC := switchWindowTitle + "\n\n" + windowC
	returned := readSwitchBlocks(t, run.earlier, comment.ID)
	var again []map[string]any
	for _, block := range returned.Blocks {
		again = append(again, map[string]any{"id": block.ID, "from": block.From})
	}
	var beforeC string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()::text`).Scan(&beforeC))
	run.earlier.call(t, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		jsonBody(t, map[string]any{"body": windowC + "\n\n" + switchWindowKept, "base_revision": *returned.Revision, "blocks": again}), http.StatusOK)
	waitForSwitchCommentWindows(t, run, comment.ID)
	var state string
	upkeepRequire(t, run.database.Pool.QueryRow(testwait.Context(t), `select format('queue text=%s hash=%s covers=%s own time=%s; stored text hash=%s vector=%s',
		q.text_snapshot = $2, q.content_hash = $3, q.covers = $4::text[], q.pending_since > $5::text::timestamptz, e.embedded_hash = $6, e.embedding is not null)
		from embedding_queue q join embeddings e using (kind, id) where kind = 'comment_block' and id = $1`,
		window, textC, switchTextHash(textC), []string{first, incoming}, beforeC, switchTextHash(textA)).Scan(&state))
	if want := "queue text=t hash=t covers=t own time=t; stored text hash=t vector=t"; state != want {
		t.Fatalf("the window's gamma after a returned alpha: %s, want %s", state, want)
	}
	requireSwitchBlockStates(t, run.database, comment.ID, map[string]string{
		first: model.BlockEmbeddingPending, incoming: model.BlockEmbeddingPending, heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, run.earlier)
	requireSwitchVersion(t, run.database, unchanged, unchangedVersion)
	recordUpkeepSwitchModelWrites(t, run.database)
	identity := changeEarlierSwitchModel(t, run)
	waitForSwitchModelVector(t, run, "comment_block", window, textC, identity, []string{first, incoming})
	t.Log("the window's gamma after a returned alpha was queued with its own time and embedded by the earlier build")
	pendingText := switchWindowTitle + "\n\nA newly queued window on the switched schema."
	waitForSwitchModelVector(t, run, "comment_block", pendingWindow, pendingText, identity, []string{pendingBlock})
	upkeepWaitFor(t, run.database, "the earlier build to embed the unchanged window under its new model", `select exists (
		select from embeddings where kind = 'comment_block' and id = $1 and embedding is not null and model = $2)
		and not exists (select from embedding_queue where kind = 'comment_block' and id = $1)`, unchanged, identity)
	requireSwitchBlockStates(t, run.database, comment.ID, map[string]string{
		first: model.BlockEmbedded, incoming: model.BlockEmbedded, heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, run.earlier)
	requireSwitchBlockStates(t, run.database, pending.ID, map[string]string{pendingBlock: model.BlockEmbedded}, run.earlier)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
}

func recordUpkeepSwitchModelWrites(t *testing.T, database *store.Store) {
	t.Helper()
	upkeepExec(t, database, `create table test_upkeep_switch_model_writes (
		phase text, kind text, id text, text_snapshot text, content_hash text, model text
	);
	create function test_record_upkeep_switch_queue() returns trigger language plpgsql as $$ begin
		insert into test_upkeep_switch_model_writes values ('queued', new.kind, new.id, new.text_snapshot, new.content_hash, null);
		return null;
	end $$;
	create trigger test_record_upkeep_switch_queue after insert or update on embedding_queue
	for each row execute function test_record_upkeep_switch_queue();
	create function test_record_upkeep_switch_store() returns trigger language plpgsql as $$ begin
		if new.embedding is not null and (tg_op = 'INSERT' or new.embedded_at is distinct from old.embedded_at) then
			insert into test_upkeep_switch_model_writes values ('stored', new.kind, new.id, new.text_snapshot, new.embedded_hash, new.model);
		end if;
		return null;
	end $$;
	create trigger test_record_upkeep_switch_store after insert or update on embeddings
	for each row execute function test_record_upkeep_switch_store()`)
}

func changeEarlierSwitchModel(t *testing.T, run *upkeepSwitchBuilds) string {
	t.Helper()
	stop(t, run.earlier)
	fake := startAzureEmbeddingsFake(t)
	const deployment = "upkeep-returned-alpha"
	settings := fake.settings(deployment)
	settings[blockIndexWakeSetting] = "1"
	run.earlier = run.startPrevious(t, settings)
	waitForUpkeepGate(t, run.database, true)
	requireUpkeepSwitchState(t, run.database, true)
	return fake.identity(t, deployment)
}

func waitForSwitchModelVector(t *testing.T, run *upkeepSwitchBuilds, kind, id, text, identity string, covers []string) {
	t.Helper()
	upkeepWaitFor(t, run.database, "the earlier build to store only the returned alpha text under its new model", `select
		exists (select from embeddings where kind = $1 and id = $2 and embedding is not null and model = $3
		  and text_snapshot = $4 and content_hash = $5 and embedded_hash = $5)
		and not exists (select from embedding_queue where kind = $1 and id = $2)`, kind, id, identity, text, switchTextHash(text))
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, kind, id, text, identity, covers)
}

func requireSwitchModelWrites(t *testing.T, database *store.Store, kind, id, text, identity string) {
	t.Helper()
	var writes []string
	var valid bool
	upkeepRequire(t, database.Pool.QueryRow(testwait.Context(t), `select
		coalesce(array_agg(format('%s: text=%L hash=%s model=%L', phase, text_snapshot, content_hash, model)), '{}'),
		count(*) filter (where phase = 'queued') > 0 and count(*) filter (where phase = 'stored') > 0
		and coalesce(bool_and(text_snapshot = $3 and content_hash = $4 and (phase = 'queued' or model = $5)), false)
		from test_upkeep_switch_model_writes where kind = $1 and id = $2`, kind, id, text, switchTextHash(text), identity).
		Scan(&writes, &valid))
	if !valid {
		t.Fatalf("the model change did not queue and store only alpha for %s %s: %v", kind, id, writes)
	}
}

func activateScratchByEarlier(t *testing.T, run *upkeepSwitchBuilds) {
	t.Helper()
	other := createUpkeepIssue(t, run.earlier, "The issue before the open write")
	waitForNoOwnerOwedWindows(t, run.database)
	stop(t, run.head)
	const openTitle = "The write open across the first activation"
	ctx := testwait.Context(t)
	open, err := run.database.Pool.Begin(ctx)
	upkeepRequire(t, err)
	defer func() { _ = open.Rollback(context.Background()) }()
	_, err = open.Exec(ctx, `update issues set title = $2 where key = $1`, other.Key, openTitle)
	upkeepRequire(t, err)
	run.turnOn()
	testwait.Eventually(t, "the earlier build's activation to wait for the open write", func() bool {
		return strings.Contains(run.earlier.Output.String(), "activation waits for the transactions open when marking began")
	})
	time.Sleep(time.Second)
	if _, activated := readUpkeepState(t, run.database); activated {
		t.Fatal("the first activation did not wait for the open write")
	}
	upkeepRequire(t, open.Commit(ctx))
	waitForUpkeepGate(t, run.database, true)
	waitForNoUpkeepMarks(t, run.database)
	openText := openTitle + "\n\n" + switchIssueSpec
	if !upkeepSQLBool(t, run.database, `select exists (select from embedding_queue
		where kind = 'issue' and id = $1 and text_snapshot = $2 and content_hash = $3)`, other.Key, openText, switchTextHash(openText)) {
		t.Fatal("the text written across the first activation does not wait in the queue")
	}
	t.Log("the write open across the earlier build's first activation waits in the queue")
	requireUpkeepSwitchState(t, run.database, true)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier)
	t.Log("the earlier build alone did the first activation on the contracted schema")
	run.head = run.startCurrent(t, switchWithoutEmbedder())
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), run.earlier, run.head)
}

func requireScratchQueued(t *testing.T, run *upkeepSwitchBuilds, before, text, what string) {
	t.Helper()
	waitForNoUpkeepMarks(t, run.database)
	if !upkeepSQLBool(t, run.database, `select
		exists (select from embedding_queue where kind = 'issue' and id = $1 and text_snapshot = $2 and content_hash = $3)
		and exists (select from embeddings where kind = 'issue' and id = $1 and text_snapshot = $4 and content_hash = $5 and embedded_hash = $5)`,
		run.issue.Key, text, switchTextHash(text), before, switchTextHash(before)) {
		t.Fatalf("%s: the queue does not hold %q beside the stored %q", what, text, before)
	}
}
