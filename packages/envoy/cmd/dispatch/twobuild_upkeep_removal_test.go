//go:build upkeepbuild

package main

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	removalIssueSpecB    = "The second specification.\n"
	removalDocumentName  = "removal.md"
	removalQueuedSection = "Queued"
)

var olderUpkeepObjects = []string{
	"relation embedding_issue_sources",
	"relation search_coverage_counts",
	"relation search_coverage_deltas",
	"relation search_coverage_issues",
	"relation embeddings_dead_model",
	"relation embeddings_pending",
	"relation embeddings_window_embedded_since",
	"relation embeddings_window_unembedded_since",
	"column embeddings.attempt_count",
	"column embeddings.confirmed_failures",
	"column embeddings.dead",
	"column embeddings.dead_model",
	"column embeddings.next_attempt_at",
	"trigger artifact_versions.artifact_versions_issue_embeddings_enqueue",
	"trigger artifact_versions.search_coverage_artifact_versions_delete",
	"trigger artifact_versions.search_coverage_artifact_versions_insert",
	"trigger artifact_versions.search_coverage_artifact_versions_rows",
	"trigger artifact_versions.search_coverage_artifact_versions_truncate",
	"trigger artifacts.search_coverage_artifacts_rows",
	"trigger artifacts.search_coverage_artifacts_truncate",
	"trigger check_results.search_coverage_check_results_delete",
	"trigger check_results.search_coverage_check_results_insert",
	"trigger check_results.search_coverage_check_results_truncate",
	"trigger components.search_coverage_components_delete",
	"trigger components.search_coverage_components_insert",
	"trigger components.search_coverage_components_truncate",
	"trigger embeddings.search_coverage_embeddings_delete",
	"trigger embeddings.search_coverage_embeddings_insert",
	"trigger embeddings.search_coverage_embeddings_truncate",
	"trigger embeddings.search_coverage_embeddings_update",
	"trigger handoffs.search_coverage_handoffs_delete",
	"trigger handoffs.search_coverage_handoffs_insert",
	"trigger handoffs.search_coverage_handoffs_truncate",
	"trigger issues.issues_embeddings_enqueue",
	"trigger issues.search_coverage_issues_rows",
	"trigger issues.search_coverage_issues_truncate",
	"trigger search_coverage_issues.search_coverage_issue_classes",
	"trigger server_processes.server_processes_search_upkeep_off",
	"function embeddings_enqueue",
	"function embeddings_enqueue_issue",
	"function embeddings_enqueue_issue_spec",
	"function embeddings_enqueue_window",
	"function embedding_issue_sources_row_security_stamp",
	"function search_coverage_artifact_versions_refresh",
	"function search_coverage_artifacts_refresh",
	"function search_coverage_count_embeddings",
	"function search_coverage_count_rows",
	"function search_coverage_issue_classes",
	"function search_coverage_issue_inputs",
	"function search_coverage_issue_refresh",
	"function search_coverage_issues_refresh",
	"function search_coverage_issues_row_security_stamp",
	"function search_coverage_truncated",
	"function search_upkeep_off",
}

type olderUpkeepReading struct {
	standing []string
	err      error
}

func standingOlderUpkeep(ctx context.Context, database *store.Store) ([]string, error) {
	var standing []string
	err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(o.name), '{}') from (
		select 'relation ' || c.relname from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace
		union all
		select 'column embeddings.' || a.attname from pg_catalog.pg_attribute a
			where a.attrelid = 'public.embeddings'::regclass and a.attnum > 0 and not a.attisdropped
		union all
		select 'trigger ' || c.relname || '.' || g.tgname from pg_catalog.pg_trigger g
			join pg_catalog.pg_class c on c.oid = g.tgrelid
			where c.relnamespace = 'public'::regnamespace and not g.tgisinternal
		union all
		select 'function ' || p.proname from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace
	) o(name) where o.name = any($1)`, olderUpkeepObjects).Scan(&standing)
	slices.Sort(standing)
	return standing, err
}

func requireOlderUpkeepGone(t *testing.T, database *store.Store) {
	t.Helper()
	standing, err := standingOlderUpkeep(t.Context(), database)
	upkeepRequire(t, err)
	if len(standing) != 0 {
		t.Fatalf("after the removal these objects of the older search upkeep stand:\n%s", strings.Join(standing, "\n"))
	}
}

type upkeepRemovalBuilds struct {
	*twoBuilds
	earlier, head *dispatchProcess
	issue, beside model.Issue
	seen          []removalProcess
	allowRemoval  func()
}

type removalProcess struct {
	build   string
	process *dispatchProcess
}

func (run *upkeepRemovalBuilds) startEarlier(t *testing.T, env map[string]string) {
	t.Helper()
	run.earlier = run.startPrevious(t, env)
	run.seen = append(run.seen, removalProcess{run.previousName(), run.earlier})
}

func (run *upkeepRemovalBuilds) startHead(t *testing.T, env map[string]string) {
	t.Helper()
	run.head = run.startCurrent(t, env)
	run.seen = append(run.seen, removalProcess{run.currentName(), run.head})
}

func newUpkeepRemovalBuilds(t *testing.T, title string) *upkeepRemovalBuilds {
	t.Helper()
	previous := openRollbackFloorBuild(t)
	database := storetest.OpenFrom(t, "upkeep removal beside "+previous.dir, func(url string) error {
		migration := startLaneMigrate(t, previous.executable(), url, previous.path("web"), nil)
		finishLaneMigrate(t, migration, 0)
		database, err := store.Open(testwait.Context(t), url)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		replacement, err := fs.ReadFile(store.Migrations(), "migrations/20261231003000_graph_tuples_repeat_key.up.sql")
		if err != nil {
			return err
		}
		if _, err := database.Pool.Exec(testwait.Context(t), string(replacement)); err != nil {
			return fmt.Errorf("build the index that two retired ones wait for: %w", err)
		}
		_, err = database.RetireIndexes(testwait.Context(t))
		return err
	})
	if !upkeepSQLBool(t, database, `select to_regclass('public.search_upkeep_switched') is not null
		and to_regclass('public.embedding_queue') is not null`) {
		t.Fatalf("the rollback floor %s has no search upkeep switch, so the older upkeep may not be removed beside it: raise ROLLBACK_FLOOR_COMMIT and rollbackFloorRelease to a release that has switched and holds a removal off",
			previous.commit)
	}
	database = storetest.WithCoverageClock(t, database)
	run := &upkeepRemovalBuilds{twoBuilds: twoBuildsOn(t, previous, twoBuildCurrentBeside(t, previous), database)}
	t.Cleanup(func() {
		if t.Failed() {
			for i, p := range run.seen {
				t.Logf("process %d, %s:\n%s", i, p.build, p.process.Output.String())
			}
		}
	})
	holdHeadUpkeepRecount(t, database)
	_, run.allowRemoval = holdUpkeepSessionLock(t, database, "$1", store.IndexRetirementLockKey)
	run.startEarlier(t, switchWithoutEmbedder())
	waitForUpkeepGate(t, database, true)
	requireUpkeepSwitchState(t, database, true)
	prepareUpkeepProjectWithoutGate(t, run.earlier)
	requireEarlierWaitsForARemoval(t, run)
	run.issue = createUpkeepIssue(t, run.earlier, title)
	run.beside = createUpkeepIssue(t, run.earlier, switchIssueTitleA)
	return run
}

func requireEarlierWaitsForARemoval(t *testing.T, run *upkeepRemovalBuilds) {
	t.Helper()
	removal := holdInTransaction(t, run.database, `lock table public.search_upkeep_switched in exclusive mode`)
	answered := make(chan error, 1)
	earlier := run.earlier
	go func() { answered <- readRemovalCoverage(earlier) }()
	testwait.UntilBeforeAnswer(t, "the coverage read of the rollback floor "+run.build.commit+" to wait for a removal's lock",
		"the coverage read", answered, func() (bool, bool) {
			waits := upkeepSQLBool(t, run.database, `select exists (select from pg_catalog.pg_locks
				where database = (select oid from pg_catalog.pg_database where datname = current_database())
				  and relation = 'public.search_upkeep_switched'::regclass and mode = 'RowShareLock' and not granted)`)
			return waits, waits
		})
	release(t, removal)
	if err := testwait.Receive(t, "the coverage read once the removal's lock is free", answered); err != nil {
		t.Fatalf("the rollback floor %s: %v", run.build.commit, err)
	}
}

func readRemovalCoverage(p *dispatchProcess) error {
	answer, err := p.trySend(http.MethodGet, upkeepCoveragePath, "", upkeepAgent())
	if err == nil && answer.status != http.StatusOK {
		err = fmt.Errorf("GET %s = %s, want 200", upkeepCoveragePath, answer)
	}
	return err
}

func storeQueuedRemovalVectors(t *testing.T, run *upkeepRemovalBuilds) {
	t.Helper()
	waitForNoOwnerOwedWindows(t, run.database)
	waitForNoUpkeepMarks(t, run.database)
	vector := make([]float32, embed.Dimension)
	vector[0] = 1
	upkeepExec(t, run.database, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash,
		covers, project_key, model, embedding, embedded_at, pending_since)
		select kind, id, text_snapshot, content_hash, content_hash, covers, project_key, $2, $1::vector, now(), pending_since
		from embedding_queue`, embed.Literal(vector), embed.BedrockModel)
	upkeepExec(t, run.database, `delete from embedding_queue q using embeddings e
		where (q.kind, q.id) = (e.kind, e.id) and e.embedding is not null and e.embedded_hash = q.content_hash`)
	waitForNoUpkeepMarks(t, run.database)
	if upkeepSQLBool(t, run.database, `select exists (select from embedding_queue)`) {
		t.Fatal("the fixture left items in the queue, so a later queue row proves nothing")
	}
}

func removeOlderUpkeepBesideEarlier(t *testing.T, run *upkeepRemovalBuilds) {
	t.Helper()
	migration := startLaneMigrate(t, run.executable, run.databaseURL(t), lanePage(t), nil)
	finishLaneMigrate(t, migration, 0)
	got, err := standingOlderUpkeep(t.Context(), run.database)
	upkeepRequire(t, err)
	if want := slices.Sorted(slices.Values(olderUpkeepObjects)); !slices.Equal(got, want) {
		t.Fatalf("before this build serves, the older search upkeep is\n%s\nwant all of\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	run.allowRemoval()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "this build's search indexes, whose build in its server would hold the removal off for a minute", func() (string, bool) {
		_, err := run.database.BuildSearchIndexes(reading)
		return fmt.Sprint(err), err == nil
	})
	done := make(chan struct{})
	finish := sync.OnceFunc(func() { close(done) })
	defer finish()
	failed := make(chan error, 1)
	earlier := run.earlier
	go func() { failed <- writeThroughTheRemoval(earlier, run.beside.Key, done) }()
	run.startHead(t, switchWithoutEmbedder())
	testwait.Until(t, "the removal of the older search upkeep while both builds serve", func() (olderUpkeepReading, bool) {
		standing, err := standingOlderUpkeep(reading, run.database)
		return olderUpkeepReading{standing, err}, err == nil && len(standing) == 0
	})
	finish()
	if err := testwait.Receive(t, "the earlier build's last request beside the removal", failed); err != nil {
		t.Fatalf("the earlier build %s beside the removal: %v", run.build.commit, err)
	}
	upkeepTitle(t, run.earlier, run.beside.Key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", run.beside.Key, removalIssueText(switchIssueTitleA, switchIssueSpec), embed.BedrockModel, nil)
	requireRemovalSettled(t, run, run.earlier, run.head)
}

func writeThroughTheRemoval(p *dispatchProcess, issue string, done <-chan struct{}) error {
	titles := []string{switchIssueTitleB, switchIssueTitleA}
	for round := 0; ; round++ {
		answer, err := p.trySend(http.MethodPatch, "/api/v1/issues/"+issue, fmt.Sprintf(`{"title":%q}`, titles[round%2]), asUser(dispatchTestLogin))
		if err != nil {
			return err
		}
		if answer.status != http.StatusOK {
			return fmt.Errorf("title write %d = %s, want 200", round, answer)
		}
		if err := readRemovalCoverage(p); err != nil {
			return err
		}
		select {
		case <-done:
			return nil
		default:
		}
	}
}

func rollBackRemoval(t *testing.T, run *upkeepRemovalBuilds) {
	t.Helper()
	stop(t, run.head)
	stop(t, run.earlier)
	run.startEarlier(t, switchWithoutEmbedder())
	waitForUpkeepGate(t, run.database, true)
	requireUpkeepSwitchState(t, run.database, true)
	requireOlderUpkeepGone(t, run.database)
}

var missingObjectLine = regexp.MustCompile(`(?m)^.*SQLSTATE (?:42703|42704|42883|42P01).*$`)

// missingObjectLines leaves out the failed build of an index that is none of this removal's: once a later migration drops a
// table, the previous build still owes that table's index.
func missingObjectLines(output string) []string {
	return slices.DeleteFunc(missingObjectLine.FindAllString(output, -1), func(line string) bool {
		return strings.Contains(line, indexBuildFailedLine) && !slices.ContainsFunc(olderUpkeepObjects, func(object string) bool {
			relation, found := strings.CutPrefix(object, "relation ")
			return found && strings.Contains(line, "public."+relation)
		})
	})
}

func requireRemovalSettled(t *testing.T, run *upkeepRemovalBuilds, serving ...*dispatchProcess) {
	t.Helper()
	waitForNoOwnerOwedWindows(t, run.database)
	waitForNoUpkeepMarks(t, run.database)
	requireOlderUpkeepGone(t, run.database)
	requireUpkeepSwitchState(t, run.database, true)
	requireUpkeepItemsMatchSource(t, run.database, headShape)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), serving...)
	for _, p := range run.seen {
		if lines := missingObjectLines(p.process.Output.String()); len(lines) != 0 {
			t.Errorf("the %s used an object the removal dropped:\n%s", p.build, strings.Join(lines, "\n"))
		}
	}
}

func requireRemovalPending(t *testing.T, database *store.Store, kind, id, stored, queued string, storedCovers, queuedCovers []string) {
	t.Helper()
	if !upkeepSQLBool(t, database, `select exists (select from embeddings e join embedding_queue q using (kind, id)
		where e.kind = $1 and e.id = $2 and e.embedding is not null and e.model = $3 and e.project_key = $4
		  and e.text_snapshot = $5 and e.content_hash = $6 and e.embedded_hash = $6 and e.covers is not distinct from $7::text[]
		  and q.text_snapshot = $8 and q.content_hash = $9 and q.covers is not distinct from $10::text[]
		  and q.project_key = $4 and not q.dead)`,
		kind, id, embed.BedrockModel, upkeepFixtureProject, stored, switchTextHash(stored), storedCovers,
		queued, switchTextHash(queued), queuedCovers) {
		t.Fatalf("%s %s does not keep the vector of %q covering %v while %q covering %v waits in the queue",
			kind, id, stored, storedCovers, queued, queuedCovers)
	}
}

func requireRemovalStoredAndQueued(t *testing.T, database *store.Store, kind, stored, queued string) {
	t.Helper()
	if !upkeepSQLBool(t, database, `select exists (select from embeddings where kind = $1 and id = $2 and embedding is not null)
		and exists (select from embedding_queue where kind = $1 and id = $3)
		and not exists (select from embeddings where kind = $1 and id = $3)`, kind, stored, queued) {
		t.Fatalf("before the delete, want a vector of %s %s, and %s waiting in the queue alone", kind, stored, queued)
	}
}

func requireNoRemovalWindows(t *testing.T, database *store.Store, kind string, windows ...string) {
	t.Helper()
	if !upkeepSQLBool(t, database, `select not exists (select from embeddings where kind = $1 and id = any($2))
		and not exists (select from embedding_queue where kind = $1 and id = any($2))`, kind, windows) {
		t.Fatalf("a deleted %s among %v keeps a vector or a queue row", kind, windows)
	}
}

func writeRemovalSpec(t *testing.T, p *dispatchProcess, key, body string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + key + "/artifacts"
	p.call(t, http.MethodPost, artifacts, jsonBody(t, map[string]any{
		"name": "spec.md", "content": body, "precondition": p.uploadBase(t, artifacts, "spec.md"),
	}), http.StatusCreated)
}

func removalIssueText(title, spec string) string { return title + "\n\n" + spec }

func changeRemovalIssue(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, serving ...*dispatchProcess) {
	t.Helper()
	key, stored := run.issue.Key, removalIssueText(switchIssueTitleA, switchIssueSpec)
	upkeepTitle(t, writer, key, switchIssueTitleB)
	waitForNoUpkeepMarks(t, run.database)
	requireRemovalPending(t, run.database, "issue", key, stored, removalIssueText(switchIssueTitleB, switchIssueSpec), nil, nil)
	writeRemovalSpec(t, writer, key, removalIssueSpecB)
	waitForNoUpkeepMarks(t, run.database)
	requireRemovalPending(t, run.database, "issue", key, stored, removalIssueText(switchIssueTitleB, removalIssueSpecB), nil, nil)
	for _, status := range []string{"done", "todo"} {
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+key, jsonBody(t, map[string]string{"status": status}), http.StatusOK)
		waitForNoUpkeepMarks(t, run.database)
		requireRemovalPending(t, run.database, "issue", key, stored, removalIssueText(switchIssueTitleB, removalIssueSpecB), nil, nil)
	}
	for _, p := range serving {
		requireSwitchIssueTitle(t, p, key, switchIssueTitleB)
	}
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), serving...)
}

func returnRemovalIssue(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, serving ...*dispatchProcess) {
	t.Helper()
	key, stored := run.issue.Key, removalIssueText(switchIssueTitleA, switchIssueSpec)
	writeRemovalSpec(t, writer, key, switchIssueSpec)
	upkeepTitle(t, writer, key, switchIssueTitleA)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "issue", key, stored, embed.BedrockModel, nil)
	for _, status := range []string{"done", "todo"} {
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+key, jsonBody(t, map[string]string{"status": status}), http.StatusOK)
		waitForNoUpkeepMarks(t, run.database)
		requireSwitchVector(t, run.database, "issue", key, stored, embed.BedrockModel, nil)
	}
	for _, p := range serving {
		requireSwitchIssueTitle(t, p, key, switchIssueTitleA)
	}
	requireRemovalSettled(t, run, serving...)
}

func TestTheUpkeepRemovalKeepsReturnedIssueTextBesideAndAfterARollback(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepRemovalBuilds(t, switchIssueTitleA)
	storeQueuedRemovalVectors(t, run)
	removeOlderUpkeepBesideEarlier(t, run)
	requireSwitchVector(t, run.database, "issue", run.issue.Key, removalIssueText(switchIssueTitleA, switchIssueSpec), embed.BedrockModel, nil)
	changeRemovalIssue(t, run, run.earlier, run.earlier, run.head)
	returnRemovalIssue(t, run, run.head, run.earlier, run.head)
	changeRemovalIssue(t, run, run.head, run.earlier, run.head)
	rollBackRemoval(t, run)
	returnRemovalIssue(t, run, run.earlier, run.earlier)
	changeRemovalIssue(t, run, run.earlier, run.earlier)
	returnRemovalIssue(t, run, run.earlier, run.earlier)
}

func removalCommentWindow(comment string, blocks displaymodel.ItemBlocks) string {
	return refs.ItemComment.WindowOwnerKey(comment) + "#" + blocks.Blocks[0].ID
}

func removalBlockIDs(blocks displaymodel.ItemBlocks) []string {
	ids := make([]string, len(blocks.Blocks))
	for i, block := range blocks.Blocks {
		ids[i] = block.ID
	}
	return ids
}

func removalIncomingBlock(t *testing.T, alpha, beta displaymodel.ItemBlocks) string {
	t.Helper()
	before, after := removalBlockIDs(alpha), removalBlockIDs(beta)
	incoming := slices.DeleteFunc(slices.Clone(after), func(id string) bool { return slices.Contains(before, id) })
	if len(after) != len(before)+1 || len(incoming) != 1 || incoming[0] == "" {
		t.Fatalf("the edit from %v to %v did not keep each block beside one incoming block", before, after)
	}
	return incoming[0]
}

func changeRemovalComment(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, comment string, alpha displaymodel.ItemBlocks, serving ...*dispatchProcess) displaymodel.ItemBlocks {
	t.Helper()
	writer.call(t, http.MethodPatch, "/api/v1/comments/"+comment,
		jsonBody(t, map[string]string{"body": switchWindowB + "\n\n" + switchWindowKept}), http.StatusOK)
	waitForSwitchCommentWindows(t, run, comment)
	waitForNoUpkeepMarks(t, run.database)
	beta := readSwitchBlocks(t, writer, comment)
	first, second, heading, kept := alpha.Blocks[0].ID, alpha.Blocks[1].ID, alpha.Blocks[2].ID, alpha.Blocks[3].ID
	incoming := removalIncomingBlock(t, alpha, beta)
	order := []string{first, second, incoming, heading, kept}
	if beta.Blocks[1].ID == incoming {
		order[1], order[2] = incoming, second
	}
	if got := removalBlockIDs(beta); !slices.Equal(got, order) {
		t.Fatalf("the beta edit's blocks are %v, want %v", got, order)
	}
	requireRemovalPending(t, run.database, "comment_block", removalCommentWindow(comment, alpha),
		switchWindowTitle+"\n\n"+switchWindowA, switchWindowTitle+"\n\n"+switchWindowB,
		[]string{first, second}, order[:3])
	requireSwitchBlockStates(t, run.database, comment, map[string]string{
		first: model.BlockEmbeddingPending, second: model.BlockEmbeddingPending, incoming: model.BlockEmbeddingPending,
		heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, serving...)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), serving...)
	return beta
}

func returnRemovalComment(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, comment string, alpha, beta displaymodel.ItemBlocks, serving ...*dispatchProcess) displaymodel.ItemBlocks {
	t.Helper()
	first, incoming, heading, kept := alpha.Blocks[0].ID, removalIncomingBlock(t, alpha, beta), alpha.Blocks[2].ID, alpha.Blocks[3].ID
	carried := []map[string]any{
		{"id": first, "from": alpha.Blocks[0].From},
		{"id": incoming, "from": alpha.Blocks[1].From},
		{"id": heading, "from": alpha.Blocks[2].From},
		{"id": kept, "from": alpha.Blocks[3].From},
	}
	writer.call(t, http.MethodPatch, "/api/v1/comments/"+comment, jsonBody(t, map[string]any{
		"body": switchWindowA + "\n\n" + switchWindowKept, "base_revision": *beta.Revision, "blocks": carried,
	}), http.StatusOK)
	waitForSwitchCommentWindows(t, run, comment)
	waitForNoUpkeepMarks(t, run.database)
	requireSwitchVector(t, run.database, "comment_block", removalCommentWindow(comment, alpha),
		switchWindowTitle+"\n\n"+switchWindowA, embed.BedrockModel, []string{first, incoming})
	requireSwitchBlockStates(t, run.database, comment, map[string]string{
		first: model.BlockEmbedded, incoming: model.BlockEmbedded, heading: model.BlockEmbedded, kept: model.BlockEmbedded,
	}, serving...)
	requireRemovalSettled(t, run, serving...)
	return readSwitchBlocks(t, writer, comment)
}

func deleteRemovalComments(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, stored string, serving ...*dispatchProcess) {
	t.Helper()
	queued := createSwitchComment(t, writer, run.issue.Key, "A comment deleted while its window waits.").ID
	waitForSwitchCommentWindows(t, run, queued)
	waitForNoUpkeepMarks(t, run.database)
	windows := []string{
		removalCommentWindow(stored, readSwitchBlocks(t, writer, stored)),
		removalCommentWindow(queued, readSwitchBlocks(t, writer, queued)),
	}
	requireRemovalStoredAndQueued(t, run.database, "comment_block", windows[0], windows[1])
	for _, comment := range []string{stored, queued} {
		writer.call(t, http.MethodDelete, "/api/v1/comments/"+comment, "", http.StatusOK)
	}
	waitForNoUpkeepMarks(t, run.database)
	requireNoRemovalWindows(t, run.database, "comment_block", windows...)
	requireRemovalSettled(t, run, serving...)
}

func TestTheUpkeepRemovalKeepsReturnedCommentWindowsBesideAndAfterARollback(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepRemovalBuilds(t, switchWindowTitle)
	var comments []string
	for _, body := range []string{
		switchWindowA + "\n\n" + switchWindowKept,
		"A comment deleted beside the removal.",
		"A comment deleted after the rollback.",
	} {
		comment := createSwitchComment(t, run.earlier, run.issue.Key, body)
		waitForSwitchCommentWindows(t, run, comment.ID)
		comments = append(comments, comment.ID)
	}
	comment := comments[0]
	alpha := readSwitchBlocks(t, run.earlier, comment)
	if len(alpha.Blocks) != 4 {
		t.Fatalf("the alpha comment has %d blocks, want four: %+v", len(alpha.Blocks), alpha.Blocks)
	}
	untouched := refs.ItemComment.WindowOwnerKey(comment) + "#" + alpha.Blocks[2].ID
	storeQueuedRemovalVectors(t, run)
	requireSwitchVector(t, run.database, "comment_block", removalCommentWindow(comment, alpha),
		switchWindowTitle+"\n\n"+switchWindowA, embed.BedrockModel, []string{alpha.Blocks[0].ID, alpha.Blocks[1].ID})
	untouchedVersion := switchVectorVersion(t, run.database, untouched)

	removeOlderUpkeepBesideEarlier(t, run)
	beta := changeRemovalComment(t, run, run.earlier, comment, alpha, run.earlier, run.head)
	alpha = returnRemovalComment(t, run, run.head, comment, alpha, beta, run.earlier, run.head)
	deleteRemovalComments(t, run, run.earlier, comments[1], run.earlier, run.head)

	beta = changeRemovalComment(t, run, run.head, comment, alpha, run.earlier, run.head)
	rollBackRemoval(t, run)
	alpha = returnRemovalComment(t, run, run.earlier, comment, alpha, beta, run.earlier)
	deleteRemovalComments(t, run, run.earlier, comments[2], run.earlier)
	beta = changeRemovalComment(t, run, run.earlier, comment, alpha, run.earlier)
	returnRemovalComment(t, run, run.earlier, comment, alpha, beta, run.earlier)
	requireSwitchVersion(t, run.database, untouched, untouchedVersion)
}

func removalPassage(section string) string { return "The passage of the section " + section + "." }

func removalSection(section string) string { return "# " + section + "\n\n" + removalPassage(section) }

func waitForRemovalDocument(t *testing.T, database *store.Store, document string, version int) {
	t.Helper()
	waitForBlockIndex(t, database, fmt.Sprintf("the windows of version %d of document %s", version, document), `select
		exists (select from document_block_versions where artifact_id = $1::uuid and version >= $3 and windows_owed_at is null)
		and exists (select from embedding_window_states where kind = 'document_block' and owner_key = $2)`,
		document, document, version)
	waitForNoUpkeepMarks(t, database)
}

func requireRemovalDocumentStates(t *testing.T, run *upkeepRemovalBuilds, document string, pending []string, serving ...*dispatchProcess) {
	t.Helper()
	states, err := refs.BlockEmbeddingStates(testwait.Context(t), run.database.Pool, refs.DocumentWindowKind, document)
	upkeepRequire(t, err)
	for _, p := range serving {
		var read struct {
			Blocks []model.ArtifactBlock `json:"blocks"`
		}
		getJSON(t, p, "/api/v2/artifacts/"+document+"?include=blocks", &read)
		if len(read.Blocks) == 0 || len(read.Blocks) != len(states) {
			t.Fatalf("the %s returned %d blocks of document %s, whose windows cover %d", run.buildName(p), len(read.Blocks), document, len(states))
		}
		for _, block := range read.Blocks {
			want := model.BlockEmbedded
			if slices.Contains(pending, block.ID) {
				want = model.BlockEmbeddingPending
			}
			if block.Embedding != want || states[block.ID] != want {
				t.Fatalf("the %s returned block %s of document %s as %q and its windows say %q, want %q",
					run.buildName(p), block.ID, document, block.Embedding, states[block.ID], want)
			}
		}
	}
}

func changeRemovalDocument(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, document, first, second string, serving ...*dispatchProcess) string {
	t.Helper()
	waitForRemovalDocument(t, run.database, document, editDoc(t, writer, document, []map[string]any{
		{"op": "insert", "after": "block:" + second, "markdown": "A newly indexed passage.\n"},
		{"op": "replace", "find": "The returned passage.", "with": "A changed passage."},
	}, "Change the passage"))
	_, blocks := readDocumentBlocks(t, writer, document)
	incoming := blocks["A newly indexed passage."].ID
	if incoming == "" || incoming == first || incoming == second ||
		blocks["A fixed opening."].ID != first || blocks["A changed passage."].ID != second {
		t.Fatalf("the beta edit did not keep blocks %s and %s beside one new block: %+v", first, second, blocks)
	}
	requireRemovalPending(t, run.database, "document_block", document+"#"+first,
		removalDocumentName+"\n\n"+switchWindowA, removalDocumentName+"\n\n"+switchWindowB,
		[]string{first, second}, []string{first, second, incoming})
	requireRemovalDocumentStates(t, run, document, []string{first, second, incoming}, serving...)
	assertUpkeepRoutes(t, run.database, upkeepCoverageSource(t), serving...)
	return incoming
}

func returnRemovalDocument(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, document, first, second, incoming string, serving ...*dispatchProcess) {
	t.Helper()
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	waitForRemovalDocument(t, run.database, document, deleteFromExcerptDoc(t, writer, document, []map[string]any{
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	waitForRemovalDocument(t, run.database, document, editExcerptDoc(t, writer, document, []map[string]any{
=======
	waitForRemovalDocument(t, run.database, document, editDoc(t, writer, document, []map[string]any{
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		{"op": "delete", "block": second},
		{"op": "replace", "find": "A newly indexed passage.", "with": "The returned passage."},
	}, "Return the passage"))
	requireSwitchVector(t, run.database, "document_block", document+"#"+first,
		removalDocumentName+"\n\n"+switchWindowA, embed.BedrockModel, []string{first, incoming})
	requireRemovalDocumentStates(t, run, document, nil, serving...)
	requireRemovalSettled(t, run, serving...)
}

func deleteRemovalSections(t *testing.T, run *upkeepRemovalBuilds, writer *dispatchProcess, document, stored string, serving ...*dispatchProcess) {
	t.Helper()
	waitForRemovalDocument(t, run.database, document, editDoc(t, writer, document, []map[string]any{
		{"op": "insert", "after": "end", "markdown": removalSection(removalQueuedSection) + "\n"},
	}, "Add a section"))
	_, blocks := readDocumentBlocks(t, writer, document)
	var windows []string
	var deletes []map[string]any
	for _, section := range []string{stored, removalQueuedSection} {
		heading, passage := blocks["# "+section].ID, blocks[removalPassage(section)].ID
		if heading == "" || passage == "" {
			t.Fatalf("document %s lacks the section %s: %+v", document, section, blocks)
		}
		windows = append(windows, document+"#"+heading)
		deletes = append(deletes, map[string]any{"op": "delete", "block": passage}, map[string]any{"op": "delete", "block": heading})
	}
	requireRemovalStoredAndQueued(t, run.database, "document_block", windows[0], windows[1])
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	waitForRemovalDocument(t, run.database, document, deleteFromExcerptDoc(t, writer, document, deletes, "Delete both sections"))
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	waitForRemovalDocument(t, run.database, document, editExcerptDoc(t, writer, document, deletes, "Delete both sections"))
=======
	waitForRemovalDocument(t, run.database, document, editDoc(t, writer, document, deletes, "Delete both sections"))
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	requireNoRemovalWindows(t, run.database, "document_block", windows...)
	requireRemovalDocumentStates(t, run, document, nil, serving...)

	empty := makeTypedDocument(t, writer, run.buildName(writer), run.issue.Key, "Deleted with section "+stored+".md")
	writer.call(t, http.MethodDelete, "/api/v2/artifacts/"+empty.id, "", http.StatusNoContent)
	requireRemovalSettled(t, run, serving...)
}

func TestTheUpkeepRemovalKeepsReturnedDocumentWindowsBesideAndAfterARollback(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newUpkeepRemovalBuilds(t, switchIssueTitleA)
	document, version := uploadVersionedDocument(t, run.earlier, run.issue.Key, removalDocumentName, strings.Join([]string{
		switchWindowA, switchWindowKept, removalSection("Beside"), removalSection("Rollback"),
	}, "\n\n")+"\n")
	waitForRemovalDocument(t, run.database, document, version)
	_, blocks := readDocumentBlocks(t, run.earlier, document)
	first, second := blocks["A fixed opening."].ID, blocks["The returned passage."].ID
	if first == "" || second == "" {
		t.Fatalf("the alpha document lacks its first two passages: %+v", blocks)
	}
	storeQueuedRemovalVectors(t, run)
	requireSwitchVector(t, run.database, "document_block", document+"#"+first,
		removalDocumentName+"\n\n"+switchWindowA, embed.BedrockModel, []string{first, second})

	removeOlderUpkeepBesideEarlier(t, run)
	incoming := changeRemovalDocument(t, run, run.earlier, document, first, second, run.earlier, run.head)
	returnRemovalDocument(t, run, run.head, document, first, second, incoming, run.earlier, run.head)
	deleteRemovalSections(t, run, run.earlier, document, "Beside", run.earlier, run.head)

	second, incoming = incoming, changeRemovalDocument(t, run, run.head, document, first, incoming, run.earlier, run.head)
	rollBackRemoval(t, run)
	returnRemovalDocument(t, run, run.earlier, document, first, second, incoming, run.earlier)
	deleteRemovalSections(t, run, run.earlier, document, "Rollback", run.earlier)
	second, incoming = incoming, changeRemovalDocument(t, run, run.earlier, document, first, incoming, run.earlier)
	returnRemovalDocument(t, run, run.earlier, document, first, second, incoming, run.earlier)
}

func requireRemovalModel(t *testing.T, run *upkeepRemovalBuilds, identity, window string, covers []string, serving ...*dispatchProcess) {
	t.Helper()
	for _, item := range []struct {
		kind, id, text string
		covers         []string
	}{
		{"issue", run.issue.Key, removalIssueText(switchWindowTitle, switchIssueSpec), nil},
		{"comment_block", window, switchWindowTitle + "\n\n" + switchWindowA, covers},
	} {
		waitForSwitchModelVector(t, run, item.kind, item.id, item.text, identity, item.covers)
		requireSwitchModelWrites(t, run.database, item.kind, item.id, item.text, identity)
	}
	upkeepWaitFor(t, run.database, "every item to have a vector of "+identity, `select not exists (select from embedding_queue)
		and not exists (select from embeddings where embedding is null or model is distinct from $1)`, identity)
	requireRemovalSettled(t, run, serving...)
}

func removeOlderUpkeepBeforeAModelChange(t *testing.T) (run *upkeepRemovalBuilds, window string, covers []string) {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	run = newUpkeepRemovalBuilds(t, switchWindowTitle)
	comment := createSwitchComment(t, run.earlier, run.issue.Key, switchWindowA).ID
	waitForSwitchCommentWindows(t, run, comment)
	blocks := readSwitchBlocks(t, run.earlier, comment)
	if len(blocks.Blocks) != 2 {
		t.Fatalf("the comment has %d blocks, want two: %+v", len(blocks.Blocks), blocks.Blocks)
	}
	storeQueuedRemovalVectors(t, run)
	removeOlderUpkeepBesideEarlier(t, run)
	recordUpkeepSwitchModelWrites(t, run.database)
	stop(t, run.head)
	return run, removalCommentWindow(comment, blocks), []string{blocks.Blocks[0].ID, blocks.Blocks[1].ID}
}

func TestTheUpkeepRemovalStoresTheSameTextUnderThisBuildsModel(t *testing.T) {
	t.Parallel()
	run, window, covers := removeOlderUpkeepBeforeAModelChange(t)
	fake := startAzureEmbeddingsFake(t)
	const deployment = "upkeep-removal-head"
	settings := fake.settings(deployment)
	settings[blockIndexWakeSetting] = "1"
	run.startHead(t, settings)
	requireRemovalModel(t, run, fake.identity(t, deployment), window, covers, run.earlier, run.head)
}

func TestTheUpkeepRemovalStoresTheSameTextUnderTheEarlierBuildsModel(t *testing.T) {
	t.Parallel()
	run, window, covers := removeOlderUpkeepBeforeAModelChange(t)
	identity := changeEarlierSwitchModel(t, run)
	run.seen = append(run.seen, removalProcess{run.previousName(), run.earlier})
	requireRemovalModel(t, run, identity, window, covers, run.earlier)
}
