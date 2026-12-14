package store

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A rewrite that marshals the payload or replaces progress loses the unknown fields this test plants.
func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()

	t.Run("progress tags", func(t *testing.T) {
		typ := reflect.TypeOf(record.MergeReadProgress{})
		var tags []string
		for i := range typ.NumField() {
			tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
			if tag == "" || tag == "-" {
				t.Fatalf("MergeReadProgress.%s has no JSON name", typ.Field(i).Name)
			}
			tags = append(tags, tag)
		}
		got := slices.Clone(mergeReadProgressKeys)
		slices.Sort(tags)
		slices.Sort(got)
		if !slices.Equal(got, tags) {
			t.Fatalf("mergeReadProgressKeys = %q, want the progress JSON tags %q", got, tags)
		}
	})

	t.Run("payload statement inventory", func(t *testing.T) {
		checkPayloadRewriteInventory(t)
	})

	tests := []struct {
		name, kind, payload string
		run                 func(context.Context, pgx.Tx, int64) error
		want                map[string]string
	}{
		{
			name: "CheckpointMergeRead", kind: "merge_read",
			payload: `{"crit":[],"probeKey":"kept","progress":{"stage":"links","cursor":"old","refreshes":5,"future":{"nested":[1,2]}}}`,
			run: func(ctx context.Context, tx pgx.Tx, id int64) error {
				wrote, err := CheckpointMergeRead(ctx, tx, id, "wrong lease", json.RawMessage(`{"stage":"wrong"}`))
				if err != nil {
					return err
				}
				if wrote {
					return fmt.Errorf("checkpoint wrote a row under another lease")
				}
				ok, err := CheckpointMergeRead(ctx, tx, id, "lease", json.RawMessage(`{"stage":"results","attempts":2,"refreshes":1,"refreshesRead":3}`))
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("checkpoint did not write the leased row")
				}
				return nil
			},
			want: map[string]string{"progress.stage": `"results"`, "progress.attempts": `2`, "progress.refreshes": `5`, "progress.refreshesRead": `3`, "progress.future": `{"nested": [1, 2]}`},
		},
		{
			name: "CheckpointMergeRead without prior progress", kind: "merge_read",
			payload: `{"crit":[],"probeKey":"kept"}`,
			run: func(ctx context.Context, tx pgx.Tx, id int64) error {
				ok, err := CheckpointMergeRead(ctx, tx, id, "lease", json.RawMessage(`{"stage":"links","refreshes":4}`))
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("checkpoint did not write the leased row")
				}
				return nil
			},
			want: map[string]string{"progress.stage": `"links"`},
		},
		{
			name: "CheckpointMergeRead with null progress", kind: "merge_read",
			payload: `{"crit":[],"probeKey":"kept","progress":null}`,
			run: func(ctx context.Context, tx pgx.Tx, id int64) error {
				ok, err := CheckpointMergeRead(ctx, tx, id, "lease", json.RawMessage(`{"stage":"links"}`))
				if err != nil { return err }
				if !ok { return fmt.Errorf("checkpoint did not write the leased row") }
				return nil
			},
			want: map[string]string{"progress.stage": `"links"`},
		},
		{
			name: "retellStarts", kind: "supervise",
			payload: `{"crit":[],"probeKey":"kept","op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"old task","wakeKind":"checks","wakeDetail":"detail"}`,
			run: func(ctx context.Context, tx pgx.Tx, id int64) error {
				return retellStarts(ctx, tx, "LEGION-208", func(kind, detail, task string) string {
					return kind + ":" + detail + ":" + task
				}, `where outbox.id = $1`, id)
			},
			want: map[string]string{"task": `"checks:detail:old task"`, "wakeDetail": `"detail"`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			var id int64
			err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
				values ($1, 'LEGION-208', $2::jsonb, 0, now(), '', 'lease') returning id`, tc.kind, tc.payload).Scan(&id)
			if err != nil {
				t.Fatalf("insert row: %v", err)
			}
			read := func() map[string]json.RawMessage {
				t.Helper()
				var raw []byte
				if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var value map[string]json.RawMessage
				if err := json.Unmarshal(raw, &value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			before := read()
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error { return tc.run(ctx, tx, id) }); err != nil {
				t.Fatalf("rewrite: %v", err)
			}
			after := read()
			for _, key := range []string{"crit", "probeKey"} {
				if string(after[key]) != string(before[key]) {
					t.Errorf("%s changed from %s to %s", key, before[key], after[key])
				}
			}
			for path, want := range tc.want {
				parts := strings.Split(path, ".")
				got := after[parts[0]]
				if len(parts) == 2 {
					var nested map[string]json.RawMessage
					if err := json.Unmarshal(got, &nested); err != nil {
						t.Fatal(err)
					}
					got = nested[parts[1]]
				}
				var actual, expected any
				if err := json.Unmarshal(got, &actual); err != nil {
					t.Fatalf("%s = %s: %v", path, got, err)
				}
				if err := json.Unmarshal([]byte(want), &expected); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(actual, expected) {
					t.Errorf("%s = %s, want %s", path, got, want)
				}
			}
			if tc.name == "CheckpointMergeRead" {
				var oldProgress, progress map[string]json.RawMessage
				if err := json.Unmarshal(before["progress"], &oldProgress); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(after["progress"], &progress); err != nil {
					t.Fatal(err)
				}
				if _, ok := progress["cursor"]; ok {
					t.Errorf("old known cursor survived: %s", progress["cursor"])
				}
				if string(progress["future"]) != string(oldProgress["future"]) {
					t.Errorf("unknown progress changed from %s to %s", oldProgress["future"], progress["future"])
				}
			}
			if tc.name == "CheckpointMergeRead without prior progress" {
				var progress map[string]json.RawMessage
				if err := json.Unmarshal(after["progress"], &progress); err != nil {
					t.Fatal(err)
				}
				if _, ok := progress["refreshes"]; ok {
					t.Errorf("incoming refreshes replaced the absent stored count: %s", progress["refreshes"])
				}
			}
		})
	}
}

// The record test exercises its five rows; the two excluded upserts intentionally replace a row.
// Parsing production Go files makes a new SQL writer require a test or an explicit exception.
func checkPayloadRewriteInventory(t *testing.T) {
	t.Helper()
	sites := []string{
		"internal/record/intake_failures.go:countIntakeGiveUp",
		"internal/record/slot_binding.go:clearSlotBindings",
		"internal/record/store.go:ReleaseHeldCatchUp",
		"internal/record/store.go:NameUndeliveredHookPrompt",
		"internal/record/rename.go:RenameIssueRepository",
		"internal/store/merge_read_slot.go:CheckpointMergeRead",
		"internal/store/release_records.go:retellStarts",
		"internal/record/store.go:EnqueueGatedSteps",
		"internal/record/store.go:EnqueueDesignGates",
	}
	want := make(map[string]int, len(sites))
	for _, site := range sites {
		want[site]++
	}
	write := regexp.MustCompile(`(?is)\bupdate\s+outbox\b[^;]*?\bset\b[^;]*?\bpayload\s*=|\binsert\s+into\s+outbox\b[^;]*?\bdo\s+update\s+set\b[^;]*?\bpayload\s*=`)
	for _, control := range []struct {
		sql  string
		want bool
	}{
		{"update outbox set next_at = $1, payload = payload || $2", true},
		{"insert into outbox (payload) values ($1) on conflict (issue) do update set payload = excluded.payload", true},
		{"select payload from outbox where id = $1", false},
		{"update another_table set payload = $1", false},
	} {
		if got := write.MatchString(control.sql); got != control.want {
			t.Fatalf("payload inventory control %q = %t, want %t", control.sql, got, control.want)
		}
	}
	split, err := parser.ParseExpr("`update outbox set ` + `payload = ` + value")
	if err != nil || !write.MatchString(payloadSQLText(split)) {
		t.Fatalf("payload inventory cannot see a split SQL statement: %v", err)
	}
	got := make(map[string]int)
	root := filepath.Join("..", "..")
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			name := "<package>"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.BinaryExpr:
					if node.Op == token.ADD {
						matches := write.FindAllStringIndex(payloadSQLText(node), -1)
						if len(matches) != 0 {
							got[filepath.ToSlash(rel)+":"+name] += len(matches)
							return false
						}
					}
				case *ast.BasicLit:
					if node.Kind == token.STRING {
						value, _ := strconv.Unquote(node.Value)
						got[filepath.ToSlash(rel)+":"+name] += len(write.FindAllStringIndex(value, -1))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inventory production SQL: %v", err)
	}
	for site, count := range got {
		if count != 0 && want[site] != count {
			t.Errorf("payload writer %s: found %d statements, accounted for %d", site, count, want[site])
		}
	}
	for site, count := range want {
		if got[site] != count {
			t.Errorf("payload writer %s: found %d statements, want %d", site, got[site], count)
		}
	}
}

// payloadSQLText joins literal pieces of a SQL expression while leaving dynamic pieces opaque.
func payloadSQLText(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.BinaryExpr:
		if node.Op == token.ADD {
			return payloadSQLText(node.X) + payloadSQLText(node.Y)
		}
	case *ast.ParenExpr:
		return payloadSQLText(node.X)
	case *ast.BasicLit:
		if node.Kind == token.STRING {
			value, _ := strconv.Unquote(node.Value)
			return value
		}
	}
	return " "
}
