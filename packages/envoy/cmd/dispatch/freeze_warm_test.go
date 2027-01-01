//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // one real Dispatch drains the fixture before this test stops its consumers.
func TestFreezeWarmWaitsForBlockIndexAndWindowDebt(t *testing.T) {
	ctx := testwait.Context(t)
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

	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "1s"},
	})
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
	if err := h.Warm(ctx, freezetest.Process{URL: process.url("")}, "live-baseline"); err != nil {
		t.Fatalf("warm the real server's fills and queues: %v", err)
	}
	process.Terminate(t)
	process.WaitExit(t, "the barrier test stopped its own server")

	step := docs.NewDecisionStep(database, "c0ffee", slog.New(slog.DiscardHandler))
	if err := step.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p := freezeWarmProcess(t, database, step)
	if err := h.Warm(ctx, p, "handler-baseline"); err != nil {
		t.Fatalf("warm against the real health handler: %v", err)
	}

	if !t.Run("window_membership_repair", func(t *testing.T) {
		observeUnrepaired := func(label string) {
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
			if err := h.Warm(probeCtx, p, label); !errors.Is(err, context.Canceled) {
				t.Fatalf("Warm returned %v before the membership repair completed; want cancellation after observing not-ready", err)
			}
			for _, key := range freezeWarmProbes {
				want := key != "window_membership_repaired"
				if sample[key] != want {
					t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
				}
			}
		}
		restartWindowMembershipRepair(ctx, t, database)
		observeUnrepaired("window-membership-unseeded")

		var barrier refs.WindowMembershipBarrier
		testwait.Eventually(t, "the membership repair to see every earlier writer end", func() bool {
			drained, err := refs.DrainWindowMembershipWriters(ctx, database.Pool, &barrier, slog.New(slog.DiscardHandler))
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
		observeUnrepaired("window-membership-owed")

		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		defer func() { _ = documents.Shutdown(context.Background()) }()
		var repair docs.WindowMembershipRepair
		storetest.CompleteWindowMembership(t, database, func(ctx context.Context) error {
			_, err := documents.ReconcileWindowMembership(ctx, &repair)
			return err
		})
		h.Record = record
		if err := h.Warm(ctx, p, "window-membership-repaired"); err != nil {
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
		{
			name:      "coverage_deltas_after_the_switch",
			id:        issue,
			probe:     "refs_and_search_queues_empty",
			owe:       oweCoverageDelta,
			clear:     clearCoverageDelta,
			wantReady: true,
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
		if err := h.Warm(probeCtx, p, "missing-search-index"); !errors.Is(err, context.Canceled) {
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
		if len(built) != 1 || built[0] != (store.SearchIndexBuildResult{Name: index.Name, Outcome: store.SearchIndexBuilt}) {
			t.Fatalf("BuildSearchIndexes returned %+v, want only %s built", built, index.Name)
		}
		h.Record = record
		if err := h.Warm(ctx, p, "rebuilt-search-index"); err != nil {
			t.Fatalf("Warm did not become ready after building the missing search index: %v", err)
		}
	})

	t.Run("missing_meaning_vector_graph", func(t *testing.T) {
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("make every project's meaning-vector partition: %v", err)
		}
		if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
			t.Fatalf("build every partition's graph: %v", err)
		}
		var partition string
		if err := database.Pool.QueryRow(ctx, `select c.relname from pg_inherits h
			join pg_class c on c.oid = h.inhrelid join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
			where h.inhparent = 'public.meaning_vectors'::regclass order by c.relname limit 1`).Scan(&partition); err != nil {
			t.Fatalf("find a project's meaning-vector partition: %v", err)
		}
		graph := store.MeaningGraphName(partition, "issue")
		if _, err := database.Pool.Exec(ctx, "drop index "+graph); err != nil {
			t.Fatalf("drop the issue graph of %s: %v", partition, err)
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
		if err := h.Warm(probeCtx, p, "missing-meaning-vector-graph"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Warm returned %v with %s's graph missing; want cancellation after observing not-ready", err, partition)
		}
		for _, key := range freezeWarmProbes {
			want := key != "meaning_vector_graphs"
			if sample[key] != want {
				t.Errorf("probe %s = %#v, want %t: %+v", key, sample[key], want, sample)
			}
		}
		built, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
		if err != nil || len(built) != 1 || built[0] != graph {
			t.Fatalf("BuildMeaningVectorIndexes built %q (%v), want only %s", built, err, graph)
		}
		h.Record = record
		if err := h.Warm(ctx, p, "rebuilt-meaning-vector-graph"); err != nil {
			t.Fatalf("Warm did not become ready after building the missing graph: %v", err)
		}
	})
}

func TestFreezeWarmWaitsForCoverageDeltasBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `with seeded as (update refs_one_source_seed_cursor set done_at = now()),
			repaired as (update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4, completed_at = now())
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
	p := freezeWarmProcess(t, database, step)
	h := freezetest.Harness{DB: database, Record: func(label string, value any) error {
		t.Logf("%s: %+v", label, value)
		return nil
	}}
	if err := h.Warm(ctx, p, "before-switch-baseline"); err != nil {
		t.Fatalf("warm the database from before the switch: %v", err)
	}
	requireFreezeWarmDebt(t, ctx, h, p, freezeWarmDebt{
		name:  "coverage_deltas_before_the_switch",
		id:    "waiting",
		probe: "refs_and_search_queues_empty",
		owe:   oweCoverageDelta,
		clear: clearCoverageDelta,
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
	err = observed.Warm(probeCtx, p, row.name)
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
	if err := h.Warm(ctx, p, "cleared-"+row.name); err != nil {
		t.Fatalf("Warm did not become ready after clearing the debt: %v", err)
	}
}

func freezeWarmProcess(t *testing.T, database *store.Store, step *docs.DecisionStep) freezetest.Process {
	t.Helper()
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, step, issuers{}, nil)
	return freezetest.Process{URL: serviceDescServer(t, handler)}
}
