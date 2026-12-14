package record

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()
	t.Run("inventory", payloadRewriteInventory)
	t.Run("unreadable notices", unreadableNoticesOpenNewRows)
	t.Run("unreadable queued starts", unreadableQueuedStartsStayOpaque)
	t.Run("unreadable changes and setbacks", unreadableChangesAndSetBacksAreSkipped)
	t.Run("unreadable pause claim", unreadablePauseHeldClaimIsOpaque)
	ctx := context.Background()
	now := time.Now()
	for _, tc := range []struct {
		name string
		open func(pgx.Tx) (int64, error)
		rewrite func(pgx.Tx, int64) error
		check func(*testing.T, map[string]json.RawMessage)
	}{
		{
			name: "countIntakeGiveUp",
			open: func(tx pgx.Tx) (int64, error) {
				return NewStore().countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 1, Consumer: "consumer", Subject: "subject"}, now)
			},
			rewrite: func(tx pgx.Tx, _ int64) error {
				_, err := NewStore().countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
				return err
			},
			check: func(t *testing.T, payload map[string]json.RawMessage) {
				if string(payload["count"]) != "2" { t.Errorf("count = %s, want 2", payload["count"]) }
				var names []NoticeGiveUp
				if err := json.Unmarshal(payload["giveUps"], &names); err != nil || len(names) != 2 || names[1].ID != 2 { t.Errorf("giveUps = %s", payload["giveUps"]) }
			},
		},
		{
			name: "NameUndeliveredHookPrompt",
			open: func(tx pgx.Tx) (int64, error) {
				row, err := NewOutboxRow("LEGION-1", UndeliveredHookPrompts{Role: claim.RoleArchitect, Paragraphs: []string{"first"}}.Message("LEGION-1"), now.Add(time.Hour))
				if err != nil { return 0, err }
				row.CreatedAt = now
				return NewStore().EnqueueID(ctx, tx, row)
			},
			rewrite: func(tx pgx.Tx, _ int64) error {
				_, _, err := NewStore().NameUndeliveredHookPrompt(ctx, tx, "LEGION-1", claim.RoleArchitect, "second", now, time.Hour)
				return err
			},
			check: func(t *testing.T, payload map[string]json.RawMessage) {
				var msg MessagePost
				data, err := json.Marshal(payload); if err != nil { t.Fatal(err) }
				if err := json.Unmarshal(data, &msg); err != nil || msg.HookPrompts == nil || len(msg.HookPrompts.Paragraphs) != 2 || msg.HookPrompts.Paragraphs[1] != "second" { t.Errorf("message = %s", data) }
				if !strings.Contains(msg.Body, "\n\nfirst\n\nsecond\n\n") { t.Errorf("message body omitted the appended paragraph: %q", msg.Body) }
			},
		},
		{
			name: "clearSlotBindings",
			open: func(tx pgx.Tx) (int64, error) {
				issue := issueFixture("LEGION-1")
				if err := NewStore().PutIssue(ctx, tx, issue); err != nil { return 0, err }
				if err := NewStore().BindSlot(ctx, tx, issue.Key, SlotBinding{Tree: issue.Key, Generation: 1, Task: "task", PullRequest: 1, ReviewEntry: 1, Head: "head", ApprovedAt: now}); err != nil { return 0, err }
				return NewStore().EnqueueID(ctx, tx, OutboxRow{Issue: issue.Key, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","role":"tester","phase":"testing","task":"work","needsSlot":true}`), NextAt: now})
			},
			rewrite: func(tx pgx.Tx, _ int64) error { return NewStore().ClearSlotBinding(ctx, tx, "LEGION-1") },
			check: func(t *testing.T, payload map[string]json.RawMessage) {
				if _, present := payload["needsSlot"]; present { t.Errorf("needsSlot was not cleared: %s", payload["needsSlot"]) }
			},
		},
		{
			name: "ReleaseHeldCatchUp",
			open: func(tx pgx.Tx) (int64, error) {
				return NewStore().EnqueueID(ctx, tx, OutboxRow{Issue: "LEGION-1", Kind: OutboxKindNotice, Payload: json.RawMessage(`{"kind":"catch-up"}`), NextAt: CatchUpHeldAt})
			},
			rewrite: func(tx pgx.Tx, id int64) error {
				ok, err := ReleaseHeldCatchUp(ctx, tx, id, CatchUpLetOut{At: now, Turns: 2})
				if err == nil && !ok { t.Error("held catch-up was not released") }
				return err
			},
			check: func(t *testing.T, payload map[string]json.RawMessage) {
				if string(payload["paced_turns"]) != "2" { t.Errorf("paced_turns = %s, want 2", payload["paced_turns"]) }
			},
		},
		{
			name: "RenameIssueRepository",
			open: func(tx pgx.Tx) (int64, error) {
				return NewStore().EnqueueID(ctx, tx, OutboxRow{Issue: "LEGION-1", Kind: OutboxKindMergeForward, Payload: json.RawMessage(`{"repo":"old/repo"}`), NextAt: now})
			},
			rewrite: func(tx pgx.Tx, _ int64) error { _, err := RenameIssueRepository(ctx, tx, "LEGION-1", "old/repo", "new/repo"); return err },
			check: func(t *testing.T, payload map[string]json.RawMessage) {
				if string(payload["repo"]) != `"new/repo"` { t.Errorf("repo = %s, want new/repo", payload["repo"]) }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			var id int64
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				id, err = tc.open(tx); must(t, err)
				crit := `[]`
				if tc.name == "RenameIssueRepository" { crit = `["why"]` }
				_, err = tx.Exec(ctx, `update outbox set payload = payload || jsonb_build_object('crit', $2::jsonb, 'probeKey', 'kept') where id = $1`, id, crit); must(t, err)
				must(t, tc.rewrite(tx, id))
				var raw []byte
				must(t, tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&raw))
				var payload map[string]json.RawMessage
				must(t, json.Unmarshal(raw, &payload))
				if string(payload["crit"]) != crit || string(payload["probeKey"]) != `"kept"` { t.Errorf("unknown fields lost: %s", raw) }
				tc.check(t, payload)
			})
		})
	}
}

func unreadableNoticesOpenNewRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	for _, kind := range []string{"intake", "hook"} {
		t.Run(kind, func(t *testing.T) {
			st := migratedStore(t)
			inTx(t, st, func(tx pgx.Tx) {
				records := NewStore()
				var id int64
				var err error
				if kind == "intake" {
					id, err = records.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 1, Consumer: "consumer", Subject: "subject"}, now)
				} else {
					row, e := NewOutboxRow("LEGION-1", UndeliveredHookPrompts{Role: claim.RoleArchitect, Paragraphs: []string{"first"}}.Message("LEGION-1"), now.Add(time.Hour))
					must(t, e)
					id, err = records.EnqueueID(ctx, tx, row)
				}
				must(t, err)
				_, err = tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id)
				must(t, err)
				var before, after []byte
				must(t, tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&before))
				if kind == "intake" {
					var opened int64
					opened, err = records.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
					if err == nil && opened == id { t.Error("joined the unreadable notice") }
				} else {
					var opened bool
					_, opened, err = records.NameUndeliveredHookPrompt(ctx, tx, "LEGION-1", claim.RoleArchitect, "second", now, time.Hour)
					if err == nil && !opened { t.Error("joined the unreadable message") }
				}
				must(t, err)
				must(t, tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&after))
				if string(before) != string(after) { t.Errorf("unreadable row changed: %s -> %s", before, after) }
			})
		})
	}
}

func payloadRewriteInventory(t *testing.T) {
	covered := map[string]bool{
		"record/intake_failures.go:countIntakeGiveUp": false,
		"record/slot_binding.go:clearSlotBindings": false,
		"record/store.go:ReleaseHeldCatchUp": false,
		"record/store.go:NameUndeliveredHookPrompt": false,
		"record/rename.go:RenameIssueRepository": false,
		"store/merge_read_slot.go:CheckpointMergeRead": false,
		"store/release_records.go:retellStarts": false,
		"record/store.go:EnqueueGatedSteps": false,
		"record/store.go:EnqueueDesignGates": false,
	}
	root := ".."
	writes := regexp.MustCompile(`(?s)(update\s+outbox\s+set|insert\s+into\s+outbox).*?\bpayload\s*=`)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil { return walkErr }
		if entry.IsDir() {
			if path != root && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) { return filepath.SkipDir }
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") { return nil }
		set := token.NewFileSet()
		tree, err := parser.ParseFile(set, path, nil, 0)
		if err != nil { return err }
		rel, err := filepath.Rel(root, path)
		if err != nil { return err }
		for _, decl := range tree.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil { continue }
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				expr, ok := node.(ast.Expr)
				if !ok { return true }
				switch expr.(type) {
				case *ast.BasicLit, *ast.BinaryExpr:
				default:
					return true
				}
				text := rewriteSQLText(expr)
				if writes.MatchString(strings.ToLower(text)) {
					key := filepath.ToSlash(rel) + ":" + fn.Name.Name
					if _, ok := covered[key]; !ok {
						t.Errorf("payload writer %s:%s has no rewrite case", set.Position(expr.Pos()), fn.Name.Name)
					} else {
						covered[key] = true
					}
				}
				if binary, ok := expr.(*ast.BinaryExpr); ok && binary.Op == token.ADD { return false }
				return true
			})
		}
		return nil
	})
	if err != nil { t.Fatal(err) }
	for site, found := range covered {
		if !found { t.Errorf("payload rewrite case %s has no writer", site) }
	}
}

func rewriteSQLText(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.BasicLit:
		if value.Kind == token.STRING {
			text, _ := strconv.Unquote(value.Value)
			return text
		}
	case *ast.BinaryExpr:
		if value.Op == token.ADD { return rewriteSQLText(value.X) + rewriteSQLText(value.Y) }
	case *ast.ParenExpr:
		return rewriteSQLText(value.X)
	}
	return " "
}

func unreadableQueuedStartsStayOpaque(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 1}
	key := RunKey("legion-legion-legion-208-tester", issue, claim.RoleTester)
	leaseUntil := time.Now().Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		id, err := records.EnqueueID(ctx, tx, OutboxRow{
			Issue: issue.Key, Kind: OutboxKindSupervise, NextAt: time.Now(), Attempts: 3, LeaseToken: "lease", LeaseUntil: &leaseUntil,
			Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"checkLook":1,"crit":["future"]}`),
		})
		must(t, err)
		runs, err := records.RoleRuns(ctx, tx, []RoleRunKey{key})
		must(t, err)
		rows := runs[key.Token()].Queued
		if len(rows) != 1 || rows[0].ID != id || rows[0].Attempts != 3 || !rows[0].Running || rows[0].Age < 0 || rows[0].Unreadable == nil || rows[0].Request != (SuperviseRequest{}) {
			t.Fatalf("queued run = %+v, want the opaque leased row %d with its attempts and age", rows, id)
		}
		starts, unreadable, err := records.QueuedLookStarts(ctx, tx, issue.Key, claim.RoleTester)
		if err != nil || !unreadable || len(starts) != 0 {
			t.Fatalf("queued look starts = %+v, unreadable %t, error %v", starts, unreadable, err)
		}
	})
}

func unreadableChangesAndSetBacksAreSkipped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now()
	inTx(t, st, func(tx pgx.Tx) {
		for _, payload := range []OutboxPayload{
			Notice{Kind: "design-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-208/spec", Reason: "change it"},
			ReassertStatusWrite("in_progress", "done", 7),
		} {
			for _, unreadable := range []bool{false, true} {
				row, err := NewOutboxRow("LEGION-208", payload, now)
				must(t, err)
				id, err := records.EnqueueID(ctx, tx, row)
				must(t, err)
				if unreadable {
					_, err = tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id)
					must(t, err)
				}
			}
		}
		changes, err := queuedChanges(ctx, tx, clearedIssue, "LEGION-208")
		must(t, err)
		if len(changes) != 1 { t.Errorf("queued changes = %+v, want only the readable row", changes) }
		count := 0
		err = eachSetBack(ctx, records, tx, "LEGION-208", func(_ int64, _ StatusWrite) { count++ })
		must(t, err)
		if count != 1 { t.Errorf("set-backs = %d, want only the readable row", count) }
	})
}

func unreadablePauseHeldClaimIsOpaque(t *testing.T) {
	t.Parallel()
	row, err := NewOutboxRow("LEGION-208", CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", Body: "review"}, time.Now())
	if err != nil { t.Fatal(err) }
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil { t.Fatal(err) }
	fields["crit"] = json.RawMessage(`["future"]`)
	row.Payload, err = json.Marshal(fields)
	if err != nil { t.Fatal(err) }
	if got := pauseHeldClaim("legion", row, "reviewer", ""); got != "" { t.Fatalf("unreadable claim = %q, want empty", got) }
}
