package store

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testoutbox"
)

func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()
	// Each case names the payload-writing statement it tests; the source inventory then requires
	// a passing case for every such statement of this package (testoutbox.RequireRewriteCases).
	var ran []string
	rewrite := func(site, name string, test func(t *testing.T)) {
		t.Helper()
		testoutbox.RunRewrite(t, &ran, site, name, test)
	}
	ctx := context.Background()
	st := migratedStore(t)
	rewrite("internal/store/merge_read_slot.go:CheckpointMergeRead", "CheckpointMergeRead", func(t *testing.T) {
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('merge_read', 'LEGION-208', '{"issue":"LEGION-208","generation":3,"requester":"person","request":"todo","crit":[],"probeKey":"kept","progress":{"stage":"links","cursor":"old","probeNested":"kept","refreshes":3}}', 0, now(), '', 'lease') returning id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) error {
			updated, err := CheckpointMergeRead(ctx, tx, id, "lease", json.RawMessage(`{"stage":"candidates","attempts":1}`))
			if err != nil {
				return err
			}
			if !updated {
				t.Fatal("checkpoint did not update its leased row")
			}
			return nil
		})
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id=$1`, id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Crit     []string `json:"crit"`
			Probe    string   `json:"probeKey"`
			Progress struct {
				Stage     string `json:"stage"`
				Probe     string `json:"probeNested"`
				Refreshes int    `json:"refreshes"`
				Attempts  int    `json:"attempts"`
			} `json:"progress"`
		}
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatal(err)
		}
		if got.Crit == nil || got.Probe != "kept" || got.Progress.Probe != "kept" || got.Progress.Stage != "candidates" || got.Progress.Attempts != 1 || got.Progress.Refreshes != 3 {
			t.Fatalf("checkpoint lost or miswrote data: %s", payload)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(payload, &raw); err != nil {
			t.Fatal(err)
		}
		var progress map[string]json.RawMessage
		if err := json.Unmarshal(raw["progress"], &progress); err != nil {
			t.Fatal(err)
		}
		if _, exists := progress["cursor"]; exists {
			t.Fatalf("checkpoint retained an omitted known cursor: %s", payload)
		}
	})
	rewrite("internal/store/release_records.go:retellStarts", "retellStarts", func(t *testing.T) {
		var start int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","task":"old","wakeKind":"checks","wakeDetail":"changed","crit":[],"probeKey":"kept"}', 0, now(), '') returning id`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) error {
			return retellStarts(ctx, tx, "LEGION-208", func(_, _, _ string) string { return "new" }, `outbox.id = $1`, start)
		})
		var result []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, start).Scan(&result); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(result, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["crit"]) != `[]` || string(fields["probeKey"]) != `"kept"` || string(fields["task"]) != `"new"` {
			t.Fatalf("retell lost or miswrote data: %s", result)
		}
	})
	rewrite("internal/store/task_branch_heads.go:CheckpointTaskBranch", "CheckpointTaskBranch", func(t *testing.T) {
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('task_branch', 'LEGION-209', '{"generation":2,"task":"b","crit":[],"probeKey":"kept"}', 0, now(), '', 'lease') returning id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) error {
			held, kept, err := CheckpointTaskBranch(ctx, tx, id, "lease", map[string]string{"a": "c0de"})
			if err != nil {
				return err
			}
			if !held || !kept {
				t.Fatalf("checkpoint held=%t kept=%t, want its leased row's heads written", held, kept)
			}
			return nil
		})
		var result []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&result); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(result, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["crit"]) != `[]` || string(fields["probeKey"]) != `"kept"` || string(fields["heads"]) != `{"a": "c0de"}` {
			t.Fatalf("checkpoint lost or miswrote data: %s", result)
		}
	})
	t.Run("source-inventory", func(t *testing.T) {
		testoutbox.RequireRewriteCases(t, "internal/store/", ran, nil)
	})
}

func TestMergeReadProgressKeysMatchRecord(t *testing.T) {
	t.Parallel()
	var tags []string
	for field := range reflect.TypeFor[record.MergeReadProgress]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		tags = append(tags, name)
	}
	keys := slices.Clone(mergeReadProgressKeys)
	slices.Sort(tags)
	slices.Sort(keys)
	if !slices.Equal(tags, keys) {
		t.Fatalf("progress keys = %v, record declares %v", keys, tags)
	}
}
