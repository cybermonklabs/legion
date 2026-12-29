package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // one real Dispatch drains the fixture before this test stops its consumers.
func TestFreezeWarmWaitsForBlockIndexAndWindowDebt(t *testing.T) {
	ctx := testwait.Context(t)
	if !t.Run("coverage_deltas_after_the_switch", func(t *testing.T) {
		database := storetest.Open(t)
		p := freezeWarmEmptyHandler(t, ctx, database)
		repairFreezeWarmMembership(t, ctx, database)
		if _, err := database.Pool.Exec(ctx, `update search_upkeep_state set marking = true, activated_at = now() where id;
			update search_upkeep_state set activated_at = null where id`); err != nil {
			t.Fatalf("record the switch and reset activation without retiring legacy objects: %v", err)
		}
		var switchedWithDeltas bool
		if err := database.Pool.QueryRow(ctx, `select public.search_upkeep_has_switched()
			and not public.search_upkeep_kept_triggers_stand()
			and to_regclass('public.search_coverage_deltas') is not null`).Scan(&switchedWithDeltas); err != nil || !switchedWithDeltas {
			t.Fatalf("the switched fixture must retain legacy deltas: %t (%v)", switchedWithDeltas, err)
		}
		h := freezetest.Harness{DB: database, Record: func(label string, value any) error {
			t.Logf("%s: %+v", label, value)
			return nil
		}}
		requireFreezeWarmDebt(t, ctx, h, p, freezeWarmDebt{
			name:      "coverage_deltas_after_the_switch",
			id:        "retained",
			probe:     "refs_and_search_queues_empty",
			owe:       oweCoverageDelta,
			clear:     clearCoverageDelta,
			wantReady: true,
		})
	}) {
		return
	}
	database := storetest.Open(t)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(nil)))
	if err != nil {
		t.Fatal(err)
	}
	seed := routerFor(t, boot, routes.AppContextOptions{
		Store: database, People: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
	})
	post := func(path, body string) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
		req.Header = asUser(dispatchTestLogin)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		seed.ServeHTTP(out, req)
		if out.Code != http.StatusCreated {
			t.Fatalf("seed %s: status %d, want 201: %s", path, out.Code, out.Body.String())
		}
		return out.Body.Bytes()
	}
	post("/api/v1/projects", `{"key":"STOP","name":"Shutdown"}`)
	var created struct {
		Key      string `json:"key"`
		Document string `json:"primary_artifact_id"`
	}
	answer := post("/api/v1/issues", `{"project":"STOP","title":"Settle at shutdown","spec":"before"}`)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" || created.Document == "" {
		t.Fatalf("create fixture issue and spec: %v: %s", err, answer)
	}
	issue, document := created.Key, created.Document
	items := make(map[refs.ItemKind]string)
	for _, item := range []struct {
		kind   refs.ItemKind
		insert string
	}{
		{refs.ItemComment, `insert into comments (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}', 'A comment.') returning id::text`},
		{refs.ItemMessage, `insert into messages (issue_key, author, body)
			values ($1, '{"kind":"user","id":"alice"}', 'A message.') returning id::text`},
		{refs.ItemAsk, `insert into asks (issue_key, author, question, options)
			values ($1, '{"kind":"user","id":"alice"}', 'Which transport?', '[{"label":"REST"}]') returning id::text`},
	} {
		var id string
		if err := database.Pool.QueryRow(ctx, item.insert, issue).Scan(&id); err != nil {
			t.Fatalf("create the %s: %v", item.kind, err)
		}
		items[item.kind] = id
	}

	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)

	testwait.Until(t, "the server to index and window every fixture owner", func() (bool, bool) {
		var done bool
		if err := database.Pool.QueryRow(ctx, `select
			exists(select from document_block_versions where artifact_id = $1::uuid
				and version > 0 and store_version = version and store_owed_at is null and windows_owed_at is null)
			and exists(select from comment_block_state where comment_id = $2::uuid
				and body_sha256 is not null and owed_at is null and windows_owed_at is null)
			and exists(select from message_block_state where message_id = $3::uuid
				and body_sha256 is not null and owed_at is null and windows_owed_at is null)
			and exists(select from ask_block_state where ask_id = $4::uuid
				and body_sha256 is not null and owed_at is null and windows_owed_at is null)
			and not exists(select from block_grammar_owed)
			and not exists(select from refs_grammar_owed)
			and not exists(select from doc_settlements_pending)`, document,
			items[refs.ItemComment], items[refs.ItemMessage], items[refs.ItemAsk]).Scan(&done); err != nil {
			t.Fatalf("read the fixture's indexing and windows: %v", err)
		}
		return done, done
	})
	upkeepWaitFor(t, database, "the server to switch to search upkeep", `select public.search_upkeep_has_switched()`)
	record := func(label string, value any) error {
		t.Logf("%s: %+v", label, value)
		return nil
	}
	h := freezetest.Harness{DB: database, Record: record}
	if _, err := h.Warm(ctx, freezetest.Process{URL: process.url(""), Logs: process.Output.String}, "live-baseline"); err != nil {
		t.Fatalf("warm the real server's fills and queues: %v", err)
	}
	process.Terminate(t)
	process.WaitExit(t, "the barrier test stopped its own server")

	if _, err := database.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatalf("finish physical removal after the real server stopped: %v", err)
	}
	if standing, err := store.RetiredUpkeepStanding(ctx, database.Pool); err != nil || len(standing) != 0 {
		t.Fatalf("the retired inventory still stands before the retained-debt proofs: %q (%v)", standing, err)
	}
	step := docs.NewDecisionStep(database, "c0ffee", slog.New(slog.DiscardHandler))
	if err := step.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p, unstampedIdentity, _ := registerFreezeWarmHandler(t, ctx, database, step, "")
	if _, err := h.Warm(ctx, p, "handler-baseline"); err != nil {
		t.Fatalf("warm against the real health handler: %v", err)
	}

	if !t.Run("window_membership_repair", func(t *testing.T) {
		changed, err := database.Pool.Exec(ctx, `update embedding_window_membership_repair
			set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default
			where id and completed_at is not null`)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("return the server's completed membership repair to its start: changed %d rows: %v", changed.RowsAffected(), err)
		}
		requireFreezeWarmUnrepaired(t, ctx, h, p, "window-membership-unseeded")

		var barrier store.WindowMembershipBarrier
		testwait.Eventually(t, "the membership repair to see every earlier writer end", func() bool {
			drained, err := store.DrainWindowMembershipWriters(ctx, database.Pool, &barrier)
			if err != nil {
				t.Fatalf("drain the earlier window writers: %v", err)
			}
			return drained
		})
		for seeded := false; !seeded; {
			batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, 10)
			if err != nil {
				t.Fatalf("seed the membership debt: %v", err)
			}
			seeded = batch.Seeded
		}
		owners := []string{document, items[refs.ItemComment], items[refs.ItemMessage], items[refs.ItemAsk]}
		var owed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_window_membership_owed
			where id = any($1::uuid[])`, owners).Scan(&owed); err != nil || owed != len(owners) {
			t.Fatalf("the seeded repair owes %d of the fixture's %d owners: %v", owed, len(owners), err)
		}
		requireFreezeWarmUnrepaired(t, ctx, h, p, "window-membership-owed")

		repairFreezeWarmMembership(t, ctx, database)
		if _, err := h.Warm(ctx, p, "window-membership-repaired"); err != nil {
			t.Fatalf("Warm did not become ready after the real consumer completed the membership repair: %v", err)
		}
	}) {
		return
	}

	clearMark := fmt.Sprintf(`update document_block_versions
		set store_version = version, store_owed_at = null, store_owed_rule = %d where artifact_id = $1::uuid`, refs.BlockIndexMarkingRule)
	for _, row := range []freezeWarmDebt{
		{
			name:  "document_missing_index",
			id:    document,
			probe: "block_index_documents_empty",
			owe:   `update document_block_versions set version = null where artifact_id = $1::uuid`,
			clear: `update document_block_versions set version = store_version where artifact_id = $1::uuid`,
		},
		{
			name:  "document_current_rule_mark",
			id:    document,
			probe: "block_index_documents_empty",
			owe:   `update document_block_versions set store_owed_at = now() where artifact_id = $1::uuid`,
			clear: clearMark,
		},
		{
			name:  "document_higher_rule_with_older_store_stand",
			id:    document,
			probe: "block_index_documents_empty",
			owe: fmt.Sprintf(`update document_block_versions set store_owed_at = now(), store_owed_rule = %d,
				store_version = version - 1 where artifact_id = $1::uuid`, refs.BlockIndexMarkingRule+1),
			clear: clearMark,
		},
		{
			name:      "document_higher_rule_with_current_store_stand",
			id:        document,
			probe:     "block_index_documents_empty",
			owe:       fmt.Sprintf(`update document_block_versions set store_owed_at = now(), store_owed_rule = %d where artifact_id = $1::uuid`, refs.BlockIndexMarkingRule+1),
			clear:     clearMark,
			wantReady: true,
		},
		{
			name:  "retired_document_missing_index",
			id:    document,
			probe: "block_index_documents_empty",
			owe: `with retired as (insert into artifact_retirements (artifact_id) values ($1::uuid))
				update document_block_versions set version = null where artifact_id = $1::uuid`,
			clear: `with restored as (delete from artifact_retirements where artifact_id = $1::uuid)
				update document_block_versions set version = store_version where artifact_id = $1::uuid`,
			wantReady: true,
		},
		{
			name:  "block_grammar",
			id:    items[refs.ItemComment],
			probe: "block_grammar_owed_empty",
			owe:   `insert into block_grammar_owed (kind, id) values ('comment', $1::uuid)`,
			clear: `delete from block_grammar_owed where kind = 'comment' and id = $1::uuid`,
		},
		{
			name:  "whole_grammar",
			id:    items[refs.ItemComment],
			probe: "refs_grammar_owed_empty",
			owe:   `insert into refs_grammar_owed (kind, id) values ('comment', $1::uuid)`,
			clear: `delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid`,
		},
		{
			name:  "comment_block_index",
			id:    items[refs.ItemComment],
			probe: "item_block_index_owed_empty",
			owe:   `update comment_block_state set owed_at = now() where comment_id = $1::uuid`,
			clear: `update comment_block_state set owed_at = null where comment_id = $1::uuid`,
		},
		{
			name:  "message_block_index",
			id:    items[refs.ItemMessage],
			probe: "item_block_index_owed_empty",
			owe:   `update message_block_state set owed_at = now() where message_id = $1::uuid`,
			clear: `update message_block_state set owed_at = null where message_id = $1::uuid`,
		},
		{
			name:  "ask_block_index",
			id:    items[refs.ItemAsk],
			probe: "item_block_index_owed_empty",
			owe:   `update ask_block_state set owed_at = now() where ask_id = $1::uuid`,
			clear: `update ask_block_state set owed_at = null where ask_id = $1::uuid`,
		},
		{
			name:  "document_settlement",
			id:    document,
			probe: "doc_settlements_pending_empty",
			owe:   `insert into doc_settlements_pending (artifact_id) values ($1::uuid)`,
			clear: `delete from doc_settlements_pending where artifact_id = $1::uuid`,
		},
		{
			name:  "document_windows",
			id:    document,
			probe: "document_windows_empty",
			owe:   `update document_block_versions set windows_owed_at = now() where artifact_id = $1::uuid`,
			clear: `update document_block_versions set windows_owed_at = null where artifact_id = $1::uuid`,
		},
		{
			name:  "comment_windows",
			id:    items[refs.ItemComment],
			probe: "comment_windows_empty",
			owe:   `update comment_block_state set windows_owed_at = now() where comment_id = $1::uuid`,
			clear: `update comment_block_state set windows_owed_at = null where comment_id = $1::uuid`,
		},
		{
			name:  "message_windows",
			id:    items[refs.ItemMessage],
			probe: "message_windows_empty",
			owe:   `update message_block_state set windows_owed_at = now() where message_id = $1::uuid`,
			clear: `update message_block_state set windows_owed_at = null where message_id = $1::uuid`,
		},
		{
			name:  "ask_windows",
			id:    items[refs.ItemAsk],
			probe: "ask_windows_empty",
			owe:   `update ask_block_state set windows_owed_at = now() where ask_id = $1::uuid`,
			clear: `update ask_block_state set windows_owed_at = null where ask_id = $1::uuid`,
		},
	} {
		if !t.Run(row.name, func(t *testing.T) { requireFreezeWarmDebt(t, ctx, h, p, row) }) {
			return
		}
	}

	t.Run("missing_search_index", func(t *testing.T) {
		index := store.SearchIndexes()[0]
		if _, err := database.Pool.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatalf("drop the search index %s: %v", index.Name, err)
		}
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var sample map[string]any
		h.Record = func(label string, value any) error {
			sample = value.(map[string]any)
			t.Logf("%s: %+v", label, sample)
			cancel()
			return nil
		}
		if _, err := h.Warm(probeCtx, p, "missing-search-index"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Warm returned %v with search index %s missing; want cancellation after observing not-ready", err, index.Name)
		}
		for _, key := range freezeWarmProbes {
			want := key != "search_indexes"
			if sample[key] != want {
				t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
			}
		}
		decisions, ok := sample["decisions_step_owed"].(*int64)
		if !ok || decisions == nil || *decisions != 0 {
			t.Errorf("decisions_step_owed = %#v, want non-null zero", sample["decisions_step_owed"])
		}
		built, err := database.BuildSearchIndexes(ctx)
		if err != nil {
			t.Fatalf("build the missing search index: %v", err)
		}
		if len(built) != 1 || built[0] != index.Name {
			t.Fatalf("BuildSearchIndexes built %q, want only %s", built, index.Name)
		}
		h.Record = record
		if _, err := h.Warm(ctx, p, "rebuilt-search-index"); err != nil {
			t.Fatalf("Warm did not become ready after building the missing search index: %v", err)
		}
	})

	t.Run("missing_meaning_vector_graph", func(t *testing.T) {
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("make every project's meaning-vector partition: %v", err)
		}
		if _, err := database.BuildMeaningVectorIndexes(ctx); err != nil {
			t.Fatalf("build every partition's graph: %v", err)
		}
		var partition string
		if err := database.Pool.QueryRow(ctx, `select c.relname from pg_inherits h
			join pg_class c on c.oid = h.inhrelid join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
			where h.inhparent = 'public.meaning_vectors'::regclass order by c.relname limit 1`).Scan(&partition); err != nil {
			t.Fatalf("find a project's meaning-vector partition: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, "drop index "+partition+"_hnsw"); err != nil {
			t.Fatalf("drop the graph of %s: %v", partition, err)
		}
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var sample map[string]any
		h.Record = func(label string, value any) error {
			sample = value.(map[string]any)
			t.Logf("%s: %+v", label, sample)
			cancel()
			return nil
		}
		if _, err := h.Warm(probeCtx, p, "missing-meaning-vector-graph"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Warm returned %v with %s's graph missing; want cancellation after observing not-ready", err, partition)
		}
		for _, key := range freezeWarmProbes {
			want := key != "meaning_vector_graphs"
			if sample[key] != want {
				t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
			}
		}
		built, err := database.BuildMeaningVectorIndexes(ctx)
		if err != nil || len(built) != 1 || built[0] != partition+"_hnsw" {
			t.Fatalf("BuildMeaningVectorIndexes built %q (%v), want only %s_hnsw", built, err, partition)
		}
		h.Record = record
		if _, err := h.Warm(ctx, p, "rebuilt-meaning-vector-graph"); err != nil {
			t.Fatalf("Warm did not become ready after building the missing graph: %v", err)
		}
	})

	t.Run("legion_facts_eligible_project", func(t *testing.T) {
		const commit = "3333333333333333333333333333333333333333"
		stamped, identity, _ := registerFreezeWarmHandler(t, ctx, database, step, commit)
		h.Record = record
		if observed, err := h.Warm(ctx, stamped, "facts-stamped-baseline"); err != nil || observed != identity {
			t.Fatalf("Warm returned identity %+v (%v), want the actual registered fixture %+v", observed, err, identity)
		}
		var project string
		if err := database.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project); err != nil {
			t.Fatal(err)
		}
		changed, err := database.Pool.Exec(ctx, `insert into legion_settings (project, state_url, created_by)
			values ($1, 'http://legion-fixture.internal.example', '{"kind":"user","id":"alice"}')`, project)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("make the existing project eligible for Legion facts: %d rows (%v)", changed.RowsAffected(), err)
		}
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var sample map[string]any
		h.Record = func(label string, value any) error {
			sample = value.(map[string]any)
			t.Logf("%s: %+v", label, sample)
			cancel()
			return nil
		}
		observed, err := h.Warm(probeCtx, stamped, "legion-facts-owed")
		if !errors.Is(err, context.Canceled) || observed != identity {
			t.Fatalf("Warm returned identity %+v (%v) with an uncomputed eligible project; want %+v and cancellation after observing debt", observed, err, identity)
		}
		debt, ok := sample["legion_facts_owed"].([]string)
		if sample["legion_facts_quiet"] != false || !ok || !slices.Contains(debt, "project_whole:"+project) {
			t.Errorf("Warm did not report the project's whole-read debt: %+v", sample)
		}
		for _, key := range freezeWarmProbes {
			if sample[key] != true {
				t.Errorf("unrelated completion probe %s = %#v, want true", key, sample[key])
			}
		}
		decisions, ok := sample["decisions_step_owed"].(*int64)
		if !ok || decisions == nil || *decisions != 0 {
			t.Errorf("decisions_step_owed = %#v, want non-null zero", sample["decisions_step_owed"])
		}
		var untouched bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from legion_settings where project = $1)
			and not exists(select from issue_facts_computed where project_key = $1)
			and not exists(select from issue_facts where project_key = $1)`, project).Scan(&untouched); err != nil || !untouched {
			t.Fatalf("the passive barrier consumed or completed the injected facts work: unchanged %t (%v)", untouched, err)
		}
		changed, err = database.Pool.Exec(ctx, `delete from legion_settings where project = $1`, project)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("remove only the injected eligibility: %d rows (%v)", changed.RowsAffected(), err)
		}
		h.Record = record
		if observed, err := h.Warm(ctx, stamped, "cleared-legion-facts"); err != nil || observed != identity {
			t.Fatalf("Warm returned identity %+v (%v) after clearing only eligibility, want %+v and ready", observed, err, identity)
		}
	})

	t.Run("legion_facts_unstamped_project", func(t *testing.T) {
		var project string
		if err := database.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project); err != nil {
			t.Fatal(err)
		}
		changed, err := database.Pool.Exec(ctx, `insert into legion_settings (project, state_url, created_by)
			values ($1, 'http://legion-fixture.internal.example', '{"kind":"user","id":"alice"}')`, project)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("make the project eligible without stamping the health handler: %d rows (%v)", changed.RowsAffected(), err)
		}
		h.Record = record
		if observed, err := h.Warm(ctx, p, "unstamped-legion-facts"); observed != unstampedIdentity || err == nil {
			t.Fatalf("Warm returned identity %+v (%v), want the actual unstamped identity %+v and an error", observed, err, unstampedIdentity)
		}
		changed, err = database.Pool.Exec(ctx, `delete from legion_settings where project = $1`, project)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("remove only the unstamped project's injected eligibility: %d rows (%v)", changed.RowsAffected(), err)
		}
		if observed, err := h.Warm(ctx, p, "cleared-unstamped-legion-facts"); err != nil || observed != unstampedIdentity {
			t.Fatalf("Warm returned identity %+v (%v) with no eligible project, want %+v and ready", observed, err, unstampedIdentity)
		}
	})

	const factsCommit = "3333333333333333333333333333333333333333"
	stamped, identity, stopStamped := registerFreezeWarmHandler(t, ctx, database, step, factsCommit)
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into legion_settings (project, state_url, created_by)
		values ($1, 'http://legion-fixture.internal.example', '{"kind":"user","id":"alice"}')`, project); err != nil {
		t.Fatalf("make the fixture eligible for the real facts consumer: %v", err)
	}

	consumeFacts := func(t *testing.T, wantBuild string) {
		t.Helper()
		running, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		wake := make(chan struct{}, 1)
		deps := legionfacts.Deps{
			Pool: database.Pool, Build: factsCommit, Horizon: events.NewHorizon(database.Pool),
			Leases: storetest.Leases(t, database.Pool), Deliveries: wake,
		}
		go func() {
			defer close(done)
			legionfacts.Run(running, deps)
		}()
		var stopOnce sync.Once
		stop := func() {
			stopOnce.Do(func() {
				cancel()
				testwait.Receive(t, "the actual facts consumer to stop", done)
			})
		}
		t.Cleanup(stop)
		defer stop()
		testwait.Until(t, "the actual facts consumer to commit its mark, drain and read through every feed", func() (bool, bool) {
			select {
			case wake <- struct{}{}:
			default:
			}
			var cleared bool
			if err := database.Pool.QueryRow(ctx, `select
				exists(select from issue_facts_computed where project_key = $1 and computed_build = $2)
				and not exists(select from delivery_changes_pending)
				and exists(select from issue_facts_cursor where name = 'events'
					and position >= (select coalesce(max(id), 0) from events))
				and exists(select from issue_facts_cursor where name = 'legion_observations'
					and position >= (select coalesce(max(id), 0) from legion_observations))
				and exists(select from issue_facts_cursor where name = 'delivery_changes'
					and position >= (select coalesce(max(seq), 0) from delivery_changes))`, project, wantBuild).Scan(&cleared); err != nil {
				t.Fatalf("read the real consumer's committed progress: %v", err)
			}
			return cleared, cleared
		})
	}
	consumeFacts(t, factsCommit)

	observeFacts := func(t *testing.T, label string, quiet bool) legionfacts.Observation {
		t.Helper()
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var sample map[string]any
		h.Record = func(label string, value any) error {
			sample = value.(map[string]any)
			t.Logf("%s: %+v", label, sample)
			cancel()
			return nil
		}
		observed, err := h.Warm(probeCtx, stamped, label)
		if observed != identity {
			t.Fatalf("Warm returned identity %+v, want the actual registered server %+v", observed, identity)
		}
		if quiet && err != nil {
			t.Fatalf("Warm rejected a quiet facts snapshot: %v", err)
		}
		if !quiet && !errors.Is(err, context.Canceled) {
			t.Fatalf("Warm returned %v with facts debt; want cancellation after observing not-ready", err)
		}
		for _, key := range freezeWarmProbes {
			if sample[key] != true {
				t.Errorf("unrelated completion probe %s = %#v, want true", key, sample[key])
			}
		}
		decisions, ok := sample["decisions_step_owed"].(*int64)
		if !ok || decisions == nil || *decisions != 0 {
			t.Errorf("decisions_step_owed = %#v, want non-null zero", sample["decisions_step_owed"])
		}
		facts, ok := sample["legion_facts"].(legionfacts.Observation)
		if !ok || facts.Process != identity || facts.Debt == nil || sample["legion_facts_quiet"] != quiet || (len(facts.Debt) == 0) != quiet {
			t.Fatalf("Warm did not record the actual identity and debt snapshot: %+v", sample)
		}
		standing, ok := facts.Projects[project]
		if !ok || standing.Mark == nil {
			t.Fatalf("Warm did not record the eligible project's mark and standing: %+v", facts)
		}
		var mark legionfacts.ComputedMark
		if err := database.Pool.QueryRow(ctx, `select computed_build, computed_at, computed_rows
			from issue_facts_computed where project_key = $1`, project).Scan(&mark.Build, &mark.At, &mark.Rows); err != nil {
			t.Fatal(err)
		}
		if mark.Build == nil || standing.Mark.Build == nil || *standing.Mark.Build != *mark.Build ||
			!standing.Mark.At.Equal(mark.At) || standing.Mark.Rows != mark.Rows {
			t.Fatalf("Warm recorded mark %+v, want the actual stored mark %+v", standing.Mark, mark)
		}
		return facts
	}

	future := identity.FactsLoopStartUpperBound.AddDate(1, 0, 0)
	if !t.Run("legion facts yield without debt", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `update issue_facts_computed
			set computed_build = 'dispatch-seed', computed_at = $2 where project_key = $1`, project, future); err != nil {
			t.Fatal(err)
		}
		facts := observeFacts(t, "legion-facts-yield-without-debt", true)
		standing := facts.Projects[project]
		if standing.Whole || !standing.Yielded || *standing.Mark.Build != "dispatch-seed" || !standing.Mark.At.Equal(future) {
			t.Fatalf("the future fixture mark did not yield quietly: %+v", facts)
		}
	}) {
		return
	}

	if !t.Run("legion facts yield with owed work", func(t *testing.T) {
		var before int64
		if err := database.Pool.QueryRow(ctx, `select position from issue_facts_cursor
			where name = 'delivery_changes'`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		ref := issue
		if _, err := database.Pool.Exec(ctx, `insert into delivery_changes_pending (kind, repo, ref)
			values ('issue_facts', $2, $1)`, ref, project); err != nil {
			t.Fatal(err)
		}
		facts := observeFacts(t, "legion-facts-yield-owed", false)
		standing := facts.Projects[project]
		if standing.Whole || !standing.Yielded || !slices.Contains(facts.Debt, "delivery_changes_pending") {
			t.Fatalf("the yield excused its outbox obligation: %+v", facts)
		}
		var untouched bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from delivery_changes_pending
			where kind = 'issue_facts' and ref = $1) and (select position from issue_facts_cursor
			where name = 'delivery_changes') = $2`, ref, before).Scan(&untouched); err != nil || !untouched {
			t.Fatalf("the observer drained or advanced the injected work: unchanged %t (%v)", untouched, err)
		}
		consumeFacts(t, "dispatch-seed")
		var consumed bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from delivery_changes
			where kind = 'issue_facts' and ref = $1 and seq > $2
			and seq <= (select position from issue_facts_cursor where name = 'delivery_changes'))`,
			ref, before).Scan(&consumed); err != nil || !consumed {
			t.Fatalf("the real consumer did not drain and read the injected change: consumed %t (%v)", consumed, err)
		}
		facts = observeFacts(t, "legion-facts-yield-cleared", true)
		standing = facts.Projects[project]
		if standing.Whole || !standing.Yielded || *standing.Mark.Build != "dispatch-seed" || !standing.Mark.At.Equal(future) {
			t.Fatalf("clearing the actual outbox work changed the yielded mark: %+v", facts)
		}
	}) {
		return
	}

	foreignMark := func(t *testing.T, at time.Time) {
		t.Helper()
		var build *string
		var before time.Time
		if err := database.Pool.QueryRow(ctx, `select computed_build, computed_at
			from issue_facts_computed where project_key = $1`, project).Scan(&build, &before); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := database.Pool.Exec(ctx, `update issue_facts_computed
				set computed_build = $2, computed_at = $3 where project_key = $1`, project, build, before); err != nil {
				t.Errorf("restore the row's injected mark: %v", err)
			}
		})
		if _, err := database.Pool.Exec(ctx, `update issue_facts_computed
			set computed_build = 'dispatch-seed', computed_at = $2 where project_key = $1`, project, at); err != nil {
			t.Fatal(err)
		}
	}

	if !t.Run("registry start cannot hide whole debt", func(t *testing.T) {
		previousProcess, previousIdentity := stamped, identity
		defer func() { stamped, identity = previousProcess, previousIdentity }()
		privateStart := identity.StartedAt.Add(time.Second)
		markAt := identity.StartedAt.Add(500 * time.Millisecond)
		freezeWarmPass(t, &stamped, &identity, privateStart)
		foreignMark(t, markAt)
		inward := identity
		inward.FactsLoopStartUpperBound = identity.StartedAt
		unsafe, err := legionfacts.Owed(ctx, database.Pool, inward, time.Now().UTC())
		if err != nil || len(unsafe.Debt) != 0 || !unsafe.Projects[project].Yielded || unsafe.Projects[project].Whole {
			t.Fatalf("the skew fixture does not distinguish the unsafe registry-only comparison: %+v (%v)", unsafe, err)
		}
		facts := observeFacts(t, "registry-start-whole-debt", false)
		if standing := facts.Projects[project]; !standing.Whole || standing.Yielded ||
			!slices.Contains(facts.Debt, "project_whole:"+project) || !markAt.Before(privateStart) {
			t.Fatalf("the earlier registry clock hid the whole-read obligation: %+v", facts)
		}
	}) {
		return
	}

	if !t.Run("pass timestamp truncation rounds outward", func(t *testing.T) {
		previousProcess, previousIdentity := stamped, identity
		defer func() { stamped, identity = previousProcess, previousIdentity }()
		truncated := time.Now().UTC().Truncate(time.Millisecond)
		privateStart := truncated.Add(750 * time.Microsecond)
		markAt := truncated.Add(250 * time.Microsecond)
		freezeWarmPass(t, &stamped, &identity, privateStart)
		if identity.FactsPassStartedRaw != truncated.Format("2006-01-02T15:04:05.000Z07:00") {
			t.Fatalf("the real text handler did not floor the sub-millisecond fixture: %q", identity.FactsPassStartedRaw)
		}
		foreignMark(t, markAt)
		inward := identity
		inward.FactsLoopStartUpperBound = truncated
		unsafe, err := legionfacts.Owed(ctx, database.Pool, inward, time.Now().UTC())
		if err != nil || len(unsafe.Debt) != 0 || !unsafe.Projects[project].Yielded || unsafe.Projects[project].Whole {
			t.Fatalf("the precision fixture does not distinguish an inward bound: %+v (%v)", unsafe, err)
		}
		facts := observeFacts(t, "pass-truncation-outward", false)
		if !facts.Process.FactsLoopStartUpperBound.Equal(truncated.Add(time.Millisecond)) ||
			!facts.Projects[project].Whole || facts.Projects[project].Yielded ||
			!slices.Contains(facts.Debt, "project_whole:"+project) {
			t.Fatalf("the sub-millisecond foreign mark escaped the outward bound: %+v", facts)
		}
		if !markAt.Before(privateStart) || !markAt.Before(facts.Process.FactsLoopStartUpperBound) {
			t.Fatalf("the mark %s must precede private start %s and outward bound %s", markAt, privateStart, facts.Process.FactsLoopStartUpperBound)
		}
	}) {
		return
	}

	if !t.Run("missing pass bound is not quiet", func(t *testing.T) {
		defer func() { h.Record = record }()
		noLog := stamped
		noLog.Logs = nil
		missingCtx, cancelMissing := context.WithCancel(ctx)
		defer cancelMissing()
		h.Record = func(label string, value any) error {
			t.Logf("%s: %+v", label, value)
			cancelMissing()
			return nil
		}
		missing, err := h.Warm(missingCtx, noLog, "no-pass-log-callback")
		if !errors.Is(err, context.Canceled) || missing.ID != identity.ID ||
			missing.FactsPassStartedRaw != "" || !missing.FactsLoopStartUpperBound.IsZero() {
			t.Fatalf("absent logs did not remain not quiet without a substitute bound: %+v (%v)", missing, err)
		}
		var malformed bytes.Buffer
		slog.New(slog.NewTextHandler(&malformed, nil)).Info("dispatch: Legion facts pass started", "started", "not-a-time")
		badLog := malformed.String() + stamped.Logs()
		bad := stamped
		bad.Logs = func() string { return badLog }
		h.Record = record
		invalid, err := h.Warm(ctx, bad, "malformed-first-pass")
		if err == nil || invalid.ID != identity.ID || invalid.FactsPassStartedRaw != "not-a-time" ||
			!invalid.FactsLoopStartUpperBound.IsZero() {
			t.Fatalf("malformed first-pass evidence fell back to another start: %+v (%v)", invalid, err)
		}

		if _, err := database.Pool.Exec(ctx, `insert into block_grammar_owed (kind, id)
			values ('comment', $1::uuid)`, items[refs.ItemComment]); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := database.Pool.Exec(ctx, `delete from block_grammar_owed
				where kind = 'comment' and id = $1::uuid`, items[refs.ItemComment]); err != nil {
				t.Errorf("clear the missing-pass fixture's grammar debt: %v", err)
			}
		})
		first := stamped.Logs()
		visible := ""
		reads, samples := 0, 0
		delayed := stamped
		delayed.Logs = func() string {
			reads++
			return visible
		}
		h.Record = func(label string, value any) error {
			samples++
			sample := value.(map[string]any)
			t.Logf("%s: %+v", label, sample)
			for _, key := range freezeWarmProbes {
				want := key != "block_grammar_owed_empty" || samples == 4
				if sample[key] != want {
					t.Errorf("completion probe %s = %#v, want %t on sample %d", key, sample[key], want, samples)
				}
			}
			if samples <= 2 {
				debt, ok := sample["legion_facts_owed"].([]string)
				if sample["legion_facts_quiet"] != false || sample["legion_facts"] != nil ||
					!ok || !slices.Contains(debt, "facts_loop_start_missing") {
					t.Fatalf("missing or partial pass evidence became a quiet snapshot: %+v", sample)
				}
				if samples == 1 {
					visible = strings.TrimSuffix(first, "\n")
				} else {
					visible = first
				}
			} else {
				facts, ok := sample["legion_facts"].(legionfacts.Observation)
				if !ok || facts.Process != identity || sample["legion_facts_quiet"] != true || len(facts.Debt) != 0 {
					t.Fatalf("the complete canonical first pass did not produce a quiet facts snapshot: %+v", sample)
				}
				if samples == 3 {
					if _, err := database.Pool.Exec(ctx, `delete from block_grammar_owed
						where kind = 'comment' and id = $1::uuid`, items[refs.ItemComment]); err != nil {
						t.Fatal(err)
					}
					visible = "not a pass line\n"
				}
			}
			return nil
		}
		observed, err := h.Warm(ctx, delayed, "missing-then-complete-pass")
		if err != nil || observed != identity || samples != 4 || reads != 3 {
			t.Fatalf("Warm did not poll for complete evidence and cache it: identity %+v (%v), samples %d, log reads %d", observed, err, samples, reads)
		}
	}) {
		return
	}

	if !t.Run("stopped process retains its pass bound", func(t *testing.T) {
		facts := observeFacts(t, "facts-before-stop", true)
		retained := facts.Process
		stopStamped()
		var registered bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from server_processes
			where instance = $1::uuid)`, retained.ID).Scan(&registered); err != nil || registered {
			t.Fatalf("the stopped fixture is still registered: %t (%v)", registered, err)
		}
		markAt := retained.FactsLoopStartUpperBound.Add(time.Millisecond)
		if !markAt.After(facts.At) {
			markAt = facts.At.Add(time.Millisecond)
		}
		foreignMark(t, markAt)
		if _, err := database.Pool.Exec(ctx, `insert into delivery_changes_pending (kind, repo, ref)
			values ('issue_facts', $1, $2)`, project, issue); err != nil {
			t.Fatal(err)
		}
		afterStop, err := legionfacts.Owed(ctx, database.Pool, retained, markAt.Add(time.Millisecond))
		if err != nil || afterStop.Process != retained || !afterStop.At.After(facts.At) ||
			retained.FactsPassStartedRaw == "" || retained.FactsLoopStartUpperBound.IsZero() ||
			afterStop.Projects[project].Whole || !afterStop.Projects[project].Yielded ||
			!slices.Contains(afterStop.Debt, "delivery_changes_pending") {
			t.Fatalf("the fresh post-stop snapshot lost retained pass evidence or missed later committed debt: %+v (%v)", afterStop, err)
		}
	}) {
		return
	}

	if !t.Run("legion facts restart with whole work owed", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `update issue_facts_computed
			set computed_at = now() where project_key = $1`, project); err != nil {
			t.Fatal(err)
		}
		previous := identity
		stopStamped()
		stamped, identity, stopStamped = registerFreezeWarmHandler(t, ctx, database, step, factsCommit)
		if identity.ID == previous.ID || !identity.StartedAt.After(previous.StartedAt) {
			t.Fatalf("the restarted fixture has not acquired its own later registry identity: before %+v, after %+v", previous, identity)
		}
		facts := observeFacts(t, "legion-facts-restart-owed", false)
		standing := facts.Projects[project]
		if !standing.Whole || standing.Yielded || !standing.Mark.At.Before(identity.FactsLoopStartUpperBound) ||
			*standing.Mark.Build != "dispatch-seed" || !slices.Contains(facts.Debt, "project_whole:"+project) {
			t.Fatalf("the restarted server did not owe the other build's older mark whole: %+v", facts)
		}
		consumeFacts(t, factsCommit)
		facts = observeFacts(t, "legion-facts-restart-cleared", true)
		standing = facts.Projects[project]
		if standing.Whole || standing.Yielded || *standing.Mark.Build != factsCommit || !standing.Mark.At.After(identity.StartedAt) {
			t.Fatalf("the real consumer did not complete and record its whole-project read: %+v", facts)
		}
	}) {
		return
	}
}

// This tree's server would migrate the database past the schema under test, so none runs here. Its
// passes over stored text would find none, and are recorded as finished.
//
// The removal locks the deltas as well as the switch before Warm reads, so a read that does not wait
// for the switch waits for the deltas instead, and fails once the commit has taken their table away.
func TestFreezeWarmWaitsForCoverageDeltasBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openBeforeUpkeepSwitch(t)
	p := freezeWarmEmptyHandler(t, ctx, database)
	var keptWithDeltas bool
	if err := database.Pool.QueryRow(ctx, `select not public.search_upkeep_has_switched()
		and public.search_upkeep_kept_triggers_stand()
		and to_regclass('public.search_coverage_deltas') is not null`).Scan(&keptWithDeltas); err != nil || !keptWithDeltas {
		t.Fatalf("the pre-switch fixture must keep its required legacy deltas: %t (%v)", keptWithDeltas, err)
	}
	h := freezetest.Harness{DB: database, Record: func(label string, value any) error {
		t.Logf("%s: %+v", label, value)
		return nil
	}}
	requireFreezeWarmUnrepaired(t, ctx, h, p, "membership-seed-unfinished")
	if _, err := database.Pool.Exec(ctx, `insert into embedding_window_membership_owed (kind, id)
		values ('document', '00000000-0000-4000-8000-000000000001')`); err != nil {
		t.Fatalf("owe membership for an absent owner: %v", err)
	}
	requireFreezeWarmUnrepaired(t, ctx, h, p, "membership-owner-owed")
	repairFreezeWarmMembership(t, ctx, database)
	if _, err := h.Warm(ctx, p, "before-switch-baseline"); err != nil {
		t.Fatalf("warm the database from before the switch: %v", err)
	}
	requireFreezeWarmDebt(t, ctx, h, p, freezeWarmDebt{
		name:  "coverage_deltas_before_the_switch",
		id:    "waiting",
		probe: "refs_and_search_queues_empty",
		owe:   oweCoverageDelta,
		clear: clearCoverageDelta,
	})

	single := h
	single.DB = storetest.SingleConnection(t, database)
	var backend uint32
	if err := single.DB.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read the backend of Warm's one connection: %v", err)
	}
	warm := func(label string) <-chan error {
		ended := make(chan error, 1)
		go func() {
			_, err := single.Warm(ctx, p, label)
			ended <- err
		}()
		return ended
	}

	deltas := coverageHold(t, database, "search_coverage_deltas")
	reading := warm("read-ahead-of-the-removal")
	if err, early := storetest.WaitForQueuedBehind(t, deltas, backend, reading); early {
		t.Fatalf("Warm answered %v without reading the deltas of the older upkeep, which stands", err)
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(removal pgx.Tx) error {
		_, err := removal.Exec(ctx, `lock table search_upkeep_switched in exclusive mode nowait`)
		return err
	})
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("a removal's lock of the switch answered %v while Warm was reading the deltas, want it refused until that read ends", err)
	}
	endHold(t, deltas)
	if err := testwait.Receive(t, "Warm to end once it could read the deltas", reading); err != nil {
		t.Fatalf("Warm ahead of the removal: %v", err)
	}

	removal, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	t.Cleanup(func() { _ = removal.Rollback(context.Background()) })
	remove := func(sql string) {
		t.Helper()
		if _, err := removal.Exec(ctx, sql); err != nil {
			t.Fatalf("remove the older upkeep: %v", err)
		}
	}
	remove(`lock table search_upkeep_switched in exclusive mode`)
	remove(`lock table search_coverage_deltas in access exclusive mode`)
	waiting := warm("read-behind-the-removal")
	if err, early := storetest.WaitForQueuedBehind(t, removal, backend, waiting); early {
		t.Fatalf("Warm answered %v without waiting for the removal", err)
	}
	remove(`update search_upkeep_state set marking = true, activated_at = now() where id`)
	remove(kepttriggers.DropSQL)
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	if err := testwait.Receive(t, "Warm to end once the removal it waited for committed", waiting); err != nil {
		t.Fatalf("Warm behind the removal: %v", err)
	}
	if _, err := h.Warm(ctx, p, "after-the-removal"); err != nil {
		t.Fatalf("Warm after the removal: %v", err)
	}
}

func freezeWarmEmptyHandler(t *testing.T, ctx context.Context, database *store.Store) freezetest.Process {
	t.Helper()
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `with seeded as (update refs_one_source_seed_cursor set done_at = now())
		insert into text_tree_rebuild (version, through, done) values ($1, now(), true)`, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("record the passes over the empty database: %v", err)
	}
	step := docs.NewDecisionStep(database, "c0ffee", slog.New(slog.DiscardHandler))
	if err := step.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p, _, _ := registerFreezeWarmHandler(t, ctx, database, step, "")
	return p
}

func requireFreezeWarmUnrepaired(t *testing.T, ctx context.Context, h freezetest.Harness, p freezetest.Process, label string) {
	t.Helper()
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var sample map[string]any
	h.Record = func(label string, value any) error {
		sample = value.(map[string]any)
		t.Logf("%s: %+v", label, sample)
		cancel()
		return nil
	}
	if _, err := h.Warm(probeCtx, p, label); !errors.Is(err, context.Canceled) {
		t.Fatalf("Warm returned %v before the membership repair completed; want cancellation after observing not-ready", err)
	}
	for _, key := range freezeWarmProbes {
		want := key != "window_membership_repaired"
		if sample[key] != want {
			t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
		}
	}
}

func repairFreezeWarmMembership(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	membership := docs.New(docs.Deps{Store: database, Settle: time.Hour})
	defer membership.Shutdown(ctx)
	testwait.Eventually(t, "the actual consumer to complete the fixture's membership repair", func() bool {
		if _, err := membership.ReconcileWindowMembership(ctx); err != nil {
			t.Fatalf("reconcile the fixture's membership: %v", err)
		}
		var repaired bool
		if err := database.Pool.QueryRow(ctx, `select writers_drained_at is not null and seed_kind = 4
			and completed_at is not null and not exists (select from embedding_window_membership_owed)
			from embedding_window_membership_repair where id`).Scan(&repaired); err != nil {
			t.Fatalf("read the actual consumer's committed membership completion: %v", err)
		}
		return repaired
	})
}

func openBeforeUpkeepSwitch(t *testing.T) *store.Store {
	t.Helper()
	const beforeSwitch = 20261229174720
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openBeforeUpkeepSwitch)", beforeSwitch), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, beforeSwitch)
	})
}

const (
	oweCoverageDelta   = `insert into search_coverage_deltas (kind, model, matched, dead, items) values ('issue', $1, false, false, 1)`
	clearCoverageDelta = `delete from search_coverage_deltas where model = $1`
)

var freezeWarmProbes = []string{
	"search_indexes", "boot_cursors_empty", "refs_and_search_queues_empty", "current_display_tree_done",
	"block_index_documents_empty", "block_grammar_owed_empty", "refs_grammar_owed_empty",
	"item_block_index_owed_empty", "doc_settlements_pending_empty", "document_windows_empty",
	"comment_windows_empty", "message_windows_empty", "ask_windows_empty", "meaning_vector_graphs",
	"window_membership_repaired",
}

type freezeWarmDebt struct {
	name      string
	id        string
	probe     string
	owe       string
	clear     string
	wantReady bool
}

func requireFreezeWarmDebt(t *testing.T, ctx context.Context, h freezetest.Harness, p freezetest.Process, row freezeWarmDebt) {
	t.Helper()
	changed, err := h.DB.Pool.Exec(ctx, row.owe, row.id)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("owe the fixture's work: changed %d rows: %v", changed.RowsAffected(), err)
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var sample map[string]any
	observed := h
	observed.Record = func(label string, value any) error {
		sample = value.(map[string]any)
		t.Logf("%s: %+v", label, sample)
		cancel()
		return nil
	}
	_, err = observed.Warm(probeCtx, p, row.name)
	if row.wantReady {
		if err != nil {
			t.Fatalf("Warm blocked on debt this build does not owe: %v", err)
		}
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("Warm returned %v with persisted debt; want cancellation after observing not-ready", err)
	}
	for _, key := range freezeWarmProbes {
		want := key != row.probe || row.wantReady
		if sample[key] != want {
			t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
		}
	}
	decisions, ok := sample["decisions_step_owed"].(*int64)
	if !ok || decisions == nil || *decisions != 0 {
		t.Errorf("decisions_step_owed = %#v, want non-null zero", sample["decisions_step_owed"])
	}
	changed, err = h.DB.Pool.Exec(ctx, row.clear, row.id)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("clear only the fixture's debt: changed %d rows: %v", changed.RowsAffected(), err)
	}
	if _, err := h.Warm(ctx, p, "cleared-"+row.name); err != nil {
		t.Fatalf("Warm did not become ready after clearing the debt: %v", err)
	}
}

func freezeWarmPass(t *testing.T, p *freezetest.Process, identity *legionfacts.ProcessIdentity, started time.Time) {
	t.Helper()
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("dispatch: Legion facts pass started", "started", started)
	raw, ok := horizontest.Field(strings.TrimSuffix(log.String(), "\n"), "started")
	if !ok {
		t.Fatal("the canonical fixture pass line has no started field")
	}
	identity.FactsPassStartedRaw = raw
	identity.FactsLoopStartUpperBound = started.Truncate(time.Millisecond).Add(time.Millisecond)
	p.Logs = func() string { return log.String() }
}

func registerFreezeWarmHandler(t *testing.T, ctx context.Context, database *store.Store, step *docs.DecisionStep, commit string) (freezetest.Process, legionfacts.ProcessIdentity, func()) {
	t.Helper()
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit: commit, SigningKeys: []string{"freeze-warm-fixture-key"},
	}, nil)
	if err != nil {
		t.Fatalf("register the health fixture: %v", err)
	}
	stop := sync.OnceFunc(func() {
		if err := registration.Deregister(context.Background()); err != nil {
			t.Errorf("deregister the health fixture: %v", err)
		}
	})
	t.Cleanup(stop)
	var identity legionfacts.ProcessIdentity
	if err := database.Pool.QueryRow(ctx, `select instance::text, commit, started_at
		from server_processes where instance = $1::uuid`, registration.ID).
		Scan(&identity.ID, &identity.Commit, &identity.StartedAt); err != nil {
		t.Fatalf("read the registered health fixture's actual identity: %v", err)
	}
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, commit, nil, step, issuers{}, nil)
	p := freezetest.Process{URL: serviceDescServer(t, handler)}
	freezeWarmPass(t, &p, &identity, time.Now().UTC())
	return p, identity, stop
}
