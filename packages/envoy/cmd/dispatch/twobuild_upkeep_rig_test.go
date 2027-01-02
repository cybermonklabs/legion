//go:build upkeepbuild

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	switchIssueTitleA = "The switch keeps revision alpha"
	switchIssueTitleB = "The switch must not keep revision beta"
	switchIssueSpec   = "The first specification.\n"
	switchWindowTitle = "The window switch fixture"
	switchWindowA     = "A fixed opening.\n\nThe returned passage."
	switchWindowB     = "A fixed opening.\n\nA changed passage.\n\nA newly indexed passage."
	switchWindowKept  = "# Untouched\n\nA separate section stays unchanged."
)

func switchWithoutEmbedder() map[string]string {
	return map[string]string{blockIndexWakeSetting: "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}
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

func requireSwitchIssueTitle(t *testing.T, p *dispatchProcess, key, title string) {
	t.Helper()
	var issue model.Issue
	getJSON(t, p, "/api/v1/issues/"+key, &issue)
	if issue.Title != title {
		t.Fatalf("the earlier issue route returned title %q, want %q", issue.Title, title)
	}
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

func waitForSwitchCommentWindows(t *testing.T, run *upkeepRemovalBuilds, comment string) {
	t.Helper()
	waitForBlockIndex(t, run.database, "the earlier block worker to write the comment's windows", `select
		exists (select from comment_block_state where comment_id = $1::uuid and owed_at is null and windows_owed_at is null)
		and exists (select from (select kind, id from embeddings union all select kind, id from embedding_queue) window_row
			where kind = 'comment_block' and split_part(id, '#', 1) = $2)`,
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

func changeEarlierSwitchModel(t *testing.T, run *upkeepRemovalBuilds) string {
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

func waitForSwitchModelVector(t *testing.T, run *upkeepRemovalBuilds, kind, id, text, identity string, covers []string) {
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
