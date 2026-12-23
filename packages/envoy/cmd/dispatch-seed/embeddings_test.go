package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type seededEmbedding struct {
	kind, id, hash, project string
	stored                  bool
}

type seededEmbeddingKey struct{ table, kind, id string }

// embeddingStateScale is the smallest scale, to two figures, at which the seed writes this Legion
// history, which minScale leaves out because sizes.fitLegionHistory caps the Legion issues at one
// less than the big project's: a closed issue beyond the page, the large tree, a second page tree,
// two open rows, a stray filing and an admission block over both roots. At 0.00073 the Legion
// issues round to two, and the issue beyond the page goes.
const embeddingStateScale = 0.00074

func TestTheSeedLeavesEveryItemsEmbeddingState(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped=%t", dropped), func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			ctx := t.Context()
			if dropped {
				_, err := db.Pool.Exec(ctx, kepttriggers.DropSQL)
				seedRequire(t, err)
			}
			_, err := db.Pool.Exec(ctx, `insert into search_upkeep_marks (source, key) values ('keyword', 'untouched')`)
			seedRequire(t, err)
			var output bytes.Buffer
			run, err := seed(ctx, db, newSizes(embeddingStateScale), &output)
			seedRequire(t, err)
			checkSeedMarks(t, db)
			requireUpkeepTriggersEnabled(t, db)
			// The batches turned off the triggers that keep the window ages, so the seed
			// rebuilt them: before any activation they stand as the source names them.
			if windows, _ := upkeepDrift(t, db); len(windows) != 0 {
				t.Fatalf("before activation %d windows' ages stand apart from their source, first %+v", len(windows), windows[0])
			}
			var notDue int
			seedRequire(t, db.Pool.QueryRow(ctx, `select count(*) from embedding_queue where next_attempt_at > now()`).Scan(&notDue))
			if notDue != 0 {
				t.Fatalf("the seed left %d waiting embeddings not due yet", notDue)
			}

			source := seededSource(t, db, run.plan)
			want := make(map[seededEmbeddingKey]seededEmbedding, len(source))
			counts := map[string]model.SearchCoverageCounts{}
			for _, item := range source {
				if !item.stored {
					want[seededEmbeddingKey{"embedding_queue", item.kind, item.id}] = item
				}
				if item.stored || !dropped {
					want[seededEmbeddingKey{"embeddings", item.kind, item.id}] = item
				}
				count := counts[item.kind]
				count.Items++
				if item.stored {
					count.Current++
				} else {
					count.Lacking++
				}
				counts[item.kind] = count
			}
			checkSeedEmbeddingReport(t, output.String(), source, counts)
			got := seededRows(t, db)
			if !maps.Equal(got, want) {
				for key, row := range got {
					if expected, ok := want[key]; !ok || row != expected {
						t.Fatalf("%+v: got %+v, want %+v (exists: %t)", key, row, expected, ok)
					}
				}
				for key := range want {
					if _, ok := got[key]; !ok {
						t.Fatalf("missing %+v", key)
					}
				}
			}
			for _, row := range []struct{ kind, query string }{
				{"component", `select count(*) from components`},
				{"session", `select coalesce((select jsonb_array_length(sessions) from route_roster), 0)`},
				{"document_version", `select count(*) from artifact_versions`},
				{"result", `select count(*) from check_results`},
				{"handoff", `select count(*) from handoffs`},
			} {
				var n int64
				seedRequire(t, db.Pool.QueryRow(ctx, row.query).Scan(&n))
				counts[row.kind] = model.SearchCoverageCounts{Items: n}
			}

			// Run only upkeep, not the coverage recount or embedder. Activation must
			// count the seed, not replace its queue or replay the seed's old writes.
			callers, err := db.Pool.Leases()
			seedRequire(t, err)
			leases, err := upkeep.ReserveLeases(callers)
			seedRequire(t, err)
			done := make(chan struct{})
			go func() {
				defer close(done)
				upkeep.Run(ctx, upkeep.Config{Leases: leases})
			}()
			t.Cleanup(func() { testwait.Receive(t, "seed activation worker to stop", done) })
			testwait.Eventually(t, "the seeded database to activate", func() bool {
				gate, err := upkeep.ReadGate(ctx, db.Pool)
				seedRequire(t, err)
				return gate.On
			})
			if after := seededRows(t, db); !maps.Equal(got, after) {
				t.Fatal("activation changed the seed's stored and waiting texts")
			}
			report, err := embedqueue.Coverage(ctx, db, embeddingModel)
			seedRequire(t, err)
			actual := map[string]model.SearchCoverageCounts{
				"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock,
				"ask_part": report.Kinds.AskPart, "comment_block": report.Kinds.CommentBlock,
				"message_block": report.Kinds.MessageBlock,
			}
			var total model.SearchCoverageCounts
			for kind := range actual {
				n := counts[kind]
				total.Items += n.Items
				total.Current += n.Current
				total.Lacking += n.Lacking
			}
			report.Total.OldestLackingSeconds = nil
			if report.Total != total {
				t.Errorf("total coverage %+v, source %+v", report.Total, total)
			}
			for _, count := range report.NotIndexed {
				actual[count.Kind] = model.SearchCoverageCounts{Items: count.Items}
			}
			for kind, count := range actual {
				count.OldestLackingSeconds = nil // The seed chooses texts, not the test's wall clock.
				if want, ok := counts[kind]; !ok || count != want {
					t.Errorf("%s: coverage %+v, source %+v", kind, count, want)
				}
			}
			if len(actual) != len(counts) {
				t.Errorf("coverage returned %d kinds, source has %d", len(actual), len(counts))
			}
			if windows, deltas := upkeepDrift(t, db); len(windows) != 0 || len(deltas) != 0 {
				t.Errorf("after activation the upkeep base stands apart from its source: windows %v, counts %v", windows, deltas)
			}
			checkSeedMarks(t, db)
		})
	}
}

func checkSeedMarks(t *testing.T, db *store.Store) {
	t.Helper()
	var owned, keywords int
	seedRequire(t, db.Pool.QueryRow(t.Context(), `select
		(select count(*) from search_upkeep_marks where source = any($1)),
		(select count(*) from search_upkeep_marks where source = 'keyword' and key = 'untouched')`,
		upkeep.OwnSources).Scan(&owned, &keywords))
	if owned != 0 || keywords != 1 {
		t.Fatalf("seed left %d own marks and %d keyword marks; want 0 and 1", owned, keywords)
	}
}

// upkeepDrift reads where the upkeep base stands apart from the source (upkeep.MeasureDrift): the
// windows whose stored age is not the one their rows name, and each class whose count differs.
func upkeepDrift(t *testing.T, db *store.Store) ([]upkeep.WindowKey, map[upkeep.Class]int64) {
	t.Helper()
	deltas := map[upkeep.Class]int64{}
	var windows []upkeep.WindowKey
	seedRequire(t, pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		var err error
		windows, err = upkeep.MeasureDrift(t.Context(), tx, deltas)
		return err
	}))
	return windows, deltas
}

func checkSeedEmbeddingReport(t *testing.T, output string, source []seededEmbedding, counts map[string]model.SearchCoverageCounts) {
	t.Helper()
	owners := make(map[string]map[string]bool)
	for _, item := range source {
		if item.kind == "issue" {
			continue
		}
		if owners[item.kind] == nil {
			owners[item.kind] = make(map[string]bool)
		}
		owner, _, _ := strings.Cut(item.id, "#")
		owners[item.kind][owner] = owners[item.kind][owner] || item.stored
	}
	var rows, windowOwners []string
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		count := counts[kind]
		rows = append(rows, fmt.Sprintf("%s=%d/%d", kind, count.Current, count.Items))
		if group := owners[kind]; group != nil {
			stored := 0
			for _, hasVector := range group {
				if hasVector {
					stored++
				}
			}
			windowOwners = append(windowOwners, fmt.Sprintf("%s=%d/%d", kind, stored, len(group)))
		}
	}
	for _, line := range []struct {
		label string
		parts []string
	}{{"rows with an embedding", rows}, {"owners with an embedded window", windowOwners}} {
		want := fmt.Sprintf("  %-32s %s\n", line.label, strings.Join(line.parts, ", "))
		if !strings.Contains(output, want) {
			t.Errorf("seed report is missing %q", want)
		}
	}
}

func seedRequire(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func seededRows(t *testing.T, db *store.Store) map[seededEmbeddingKey]seededEmbedding {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select 'embeddings', kind, id, text_snapshot, content_hash,
		coalesce(project_key, ''), embedding is not null, coalesce(embedded_hash, ''), coalesce(model, ''), false
		from embeddings union all select 'embedding_queue', kind, id, text_snapshot, content_hash,
		coalesce(project_key, ''), false, '', '', dead from embedding_queue`)
	seedRequire(t, err)
	defer rows.Close()
	got := map[seededEmbeddingKey]seededEmbedding{}
	for rows.Next() {
		var table, body, embedded, model string
		var dead bool
		var item seededEmbedding
		seedRequire(t, rows.Scan(&table, &item.kind, &item.id, &body, &item.hash, &item.project, &item.stored, &embedded, &model, &dead))
		if item.hash != seedHash(body) || dead || item.stored && (embedded != item.hash || model != embeddingModel) {
			t.Fatalf("%s %s/%s: invalid text hash, vector hash/model, or dead flag", table, item.kind, item.id)
		}
		got[seededEmbeddingKey{table, item.kind, item.id}] = item
	}
	seedRequire(t, rows.Err())
	return got
}

func seedHash(body string) string {
	hash := sha256.Sum256([]byte(body))
	return hex.EncodeToString(hash[:])
}

// Read only the source tables, not embeddings, the queue, or a coverage base.
// The windowing functions here only split the source text; block ids come from
// its index, not from whichever windows the seed happened to write.
func seededSource(t *testing.T, db *store.Store, plan *seedPlan) []seededEmbedding {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	seedRequire(t, err)
	defer tx.Rollback(ctx)
	var items []seededEmbedding
	for i, issue := range plan.issues {
		var body, project string
		seedRequire(t, tx.QueryRow(ctx, `select issue_embedding_text(title, issue_embedding_spec(key)), project_key from issues where key=$1`, issue.Key).Scan(&body, &project))
		items = append(items, seededEmbedding{"issue", issue.Key, seedHash(body), project, i%2 == 0})
	}
	add := func(kind, owner, project string, index int, windows []itemblocks.Window) {
		first := ""
		for _, w := range windows {
			if first == "" || w.IDSuffix < first {
				first = w.IDSuffix
			}
		}
		for _, w := range windows {
			items = append(items, seededEmbedding{kind, owner + "#" + w.IDSuffix, seedHash(w.Text), project, index%2 == 0 && w.IDSuffix == first})
		}
	}
	for i, document := range plan.documents {
		var name, project string
		seedRequire(t, tx.QueryRow(ctx, `select name, project_key from artifacts where id=$1`, document.ID).Scan(&name, &project))
		// The seeded document's numbered blocks are all top-level: its
		// table's rows and cells have ids but no indexed text of their own.
		rows, err := tx.Query(ctx, `select b.block_id, b.type, v.text
			from document_blocks b join document_block_texts v on
				(v.artifact_id, v.block_id, v.version) = (b.artifact_id, b.block_id, b.changed_version)
			where b.artifact_id=$1 order by substring(b.block_id from 2)::int`, document.ID)
		seedRequire(t, err)
		blocks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (itemblocks.WindowBlock, error) {
			var block itemblocks.WindowBlock
			err := row.Scan(&block.ID, &block.Type, &block.Text)
			return block, err
		})
		seedRequire(t, err)
		add(refs.DocumentWindowKind, document.ID, project, i, itemblocks.DocumentWindows(name, blocks))
	}
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment, refs.ItemMessage} {
		var ids []string
		switch kind {
		case refs.ItemAsk:
			for _, a := range plan.asks {
				ids = append(ids, a.ID)
			}
		case refs.ItemComment:
			for _, c := range plan.comments {
				ids = append(ids, c.ID)
			}
		case refs.ItemMessage:
			for _, m := range plan.messages {
				ids = append(ids, m.ID)
			}
		}
		for i, id := range ids {
			var label, project string
			var parts []itemblocks.Block
			if kind == refs.ItemAsk {
				var ask model.Ask
				seedRequire(t, tx.QueryRow(ctx, `select a.question, a.options, a.answer, coalesce(i.project_key, d.project_key, '')
					from asks a left join issues i on i.key=a.issue_key
					left join artifacts d on d.id=coalesce(a.artifact_id, a.block_artifact_id)
					where a.id=$1`, id).Scan(&ask.Question, &ask.Options, &ask.Answer, &project))
				label, parts = ask.Question, refs.AskParts(ask)
			} else {
				var body string
				seedRequire(t, tx.QueryRow(ctx, `select p.body, coalesce(i.title, ''), coalesce(i.project_key, a.project_key, '')
					from `+string(kind)+`s p left join issues i on i.key=p.issue_key left join artifacts a on a.id=`+seedPostArtifact(kind)+`
					where p.id=$1`, id).Scan(&body, &label, &project))
				parts = itemblocks.Split(body)
			}
			rows, err := tx.Query(ctx, `select block_id from `+string(kind)+`_blocks where `+string(kind)+`_id=$1 and position is not null order by position`, id)
			seedRequire(t, err)
			blockIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
			seedRequire(t, err)
			if len(blockIDs) != len(parts) {
				t.Fatalf("%s %s has %d indexed blocks for %d source parts", kind, id, len(blockIDs), len(parts))
			}
			blocks := make([]itemblocks.WindowBlock, len(parts))
			for j, part := range parts {
				blocks[j] = itemblocks.WindowBlock{ID: blockIDs[j], Type: part.Type, Text: part.Text}
			}
			add(kind.WindowKind(), kind.WindowOwnerKey(id), project, i, itemblocks.Windows(label, blocks))
		}
	}
	return items
}

func seedPostArtifact(kind refs.ItemKind) string {
	if kind == refs.ItemComment {
		return "p.artifact_id"
	}
	return "null::uuid"
}
