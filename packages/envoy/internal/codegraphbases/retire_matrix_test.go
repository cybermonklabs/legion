package codegraphbases

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRetirementIdentityMatrix(t *testing.T) {
	t.Setenv("CODEGRAPH_DIR", "")
	template, seed, seedIndex, seedIndexed := retireFixture(t)
	for _, cell := range []struct {
		name, receipt, event string
		legacy, recovery     string
		removals, retries    int
		verdict              string
	}{
		{"R135_duplicate_same_directory_B9", "discovery", "second-name", "---", "----", 0, 0, "retired"},
		{"R135_directory_token_checkout_rename", "discovery", "move-checkout", "---", "----", 0, 0, "retired"},
		{"R135_relocation_index_rename", "discovery", "move-index", "---", "----", 0, 0, "retired"},
		{"R135_duplicate_visible_copy", "discovery", "visible-copy", "DBW", "----", 1, 0, "UNKNOWN"},
		{"R135_duplicate_saved_token", "discovery", "duplicate-receipt", "DBW", "----", 2, 0, "UNKNOWN"},
		{"R135_amendment_discovery_copied_token_changed_database_before_marker", "discovery", "replacement-copy", "---", "----", 0, 0, "retired"},
		{"R135_amendment_discovery_changed_wal_before_marker", "discovery", "change-wal", "---", "----", 0, 0, "retired"},
		{"R135_duplicate_through_late_alias", "discovery", "copy-during-verification", "DBW", "----", 1, 0, "UNKNOWN"},
		{"R135_discovery_retirement_replay", "discovery", "replay", "---", "----", 0, 0, "retired"},
		{"R194_1_diagnostics_do_not_invalidate_admission", "discovery", "single-owner-admission", "---", "----", 0, 0, "retired"},
		{"R194_1_converted_retry_new_inode_B10", "converted", "restart", "---", "----", 0, 0, "retired"},
		{"R194_1_converted_retry_checkout_rename", "converted", "move-checkout", "---", "----", 0, 0, "retired"},
		{"R194_2_converted_retry_renamed_index", "converted", "move-index", "---", "----", 0, 0, "retired"},
		{"R194_2_direct_retry_renamed_index", "converted-direct", "move-index", "---", "----", 0, 0, "retired"},
		{"R194_2_converted_retry_changed_db_before_marker", "converted", "change-db", "---", "----", 0, 0, "retired"},
		{"R194_2_converted_retry_changed_wal_before_marker", "converted", "change-wal", "---", "----", 0, 0, "retired"},
		{"R194_2_converted_retry_changed_token", "converted", "change-token", "DBW", "----", 1, 0, "UNKNOWN"},
		{"R194_2_converted_retry_copied_token_before_marker", "converted", "replacement-copy", "---", "----", 0, 0, "retired"},
		{"R135_required_alias_retargeted", "required-alias", "retarget-and-enqueue", "DBW", "----", 1, 0, "UNKNOWN"},
		{"R175_2_busy_retargeted_alias_cannot_create_retry", "discovery", "retarget-busy", "---", "----", 0, 0, "UNKNOWN"},
		{"R135_required_alias_same_directory_two_names", "required-alias", "requeue-second-name", "---", "----", 0, 0, "retired"},
		{"R175_3_tokenless_exclusive_holder_releases", "tokenless", "release", "---", "----", 0, 0, "retired"},
		{"R175_4_tokenless_restart_new_inode", "tokenless", "restart", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_tokenless_renamed_index", "tokenless", "move-index", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_tokenless_retargeted_alias", "tokenless", "retarget", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_single_enqueue_beside_expired_retry", "tokenless", "enqueue-sibling", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_renamed_retry_reenqueue", "tokenless", "enqueue-after-rename", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_retry_replaced_after_preflight", "tokenless", "enqueue-after-preflight", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R175_4_expired_retry_with_unavailable_status", "tokenless", "unavailable-status", "DBW", "----", 0, 0, "UNKNOWN"},
		{"R135_token_switch_after_marker", "discovery", "change-token-after-marker", "DBW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_marker_restart", "marker", "restart-mismatch", "DBW", "----", 0, 0, "MISMATCH"},
		{"R194_2_marker_changed_db", "marker", "change-db", "DBW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_marker_changed_wal", "marker", "change-wal", "DBW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_marker_copied_token", "marker", "replacement-copy", "DBW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_database_unlinked_restart", "main-unlinked", "restart-mismatch", "DBW", "----", 0, 0, "MISMATCH"},
		{"R194_2_wal_unlinked_restart", "wal-unlinked", "restart-mismatch", "DBW", "----", 0, 0, "MISMATCH"},
		{"R194_2_shm_unlinked_restart", "shm-unlinked", "restart", "---", "----", 0, 0, "retired"},
		{"R194_2_remaining_wal_changed", "main-unlinked", "change-wal", "-BW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_remaining_file_changed_token", "main-unlinked", "change-token", "-BW", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_marked_index_rename_with_stale_required_alias", "main-unlinked", "move-index-retarget", "DBW", "----", 1, 0, "rolled back"},
		{"R194_2_rollback_intent_restart", "restoring", "restart-mismatch", "DBW", "----", 0, 0, "MISMATCH"},
		{"R194_2_rollback_intent_changed_wal", "restoring", "change-wal-link", "D-W", "MDBW", 1, 0, "UNKNOWN"},
		{"R194_2_cancelled_release_restart", "released", "restart", "DBW", "----", 1, 0, "rolled back"},
		{"R194_2_cancelled_release_replay", "released", "replay-mismatch", "DBW", "----", 0, 0, "MISMATCH"},
	} {
		t.Run(cell.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			checkout := filepath.Join(parent, "checkout")
			matrixCopy(t, seed, checkout)
			index := filepath.Join(checkout, filepath.Base(seedIndex))
			indexed := filepath.Join(checkout, filepath.Base(seedIndexed))
			c := Consumer{Root: t.TempDir(), CodeGraph: template.CodeGraph}
			t.Setenv("LIFECYCLE_CHECKOUT", checkout)
			t.Setenv("LIFECYCLE_INDEX_PATH", index)
			t.Setenv("LIFECYCLE_GC_LOCK", filepath.Join(c.Root, "gc.lock"))
			pending := retirePendingFile(c, checkout)
			if cell.event == "enqueue-after-preflight" {
				early := filepath.Join(checkout, ".aaa-index")
				matrixRename(t, index, early)
				index = early
				t.Setenv("LIFECYCLE_INDEX_PATH", index)
			}
			selected := index
			alias := filepath.Join(checkout, ".codegraph")
			usesAlias := cell.receipt != "discovery" && cell.receipt != "converted-direct" && cell.event != "enqueue-after-preflight" || cell.event == "second-name"
			if usesAlias {
				matrixSymlink(t, filepath.Base(index), alias)
			} else if cell.event == "retarget-busy" {
				alias = filepath.Join(checkout, ".selected-index")
				matrixSymlink(t, filepath.Base(index), alias)
			}
			if cell.receipt != "discovery" {
				writer := lifecycleFlock(t, index, unix.LOCK_EX)
				defer writer.Close()
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				record := matrixReceipt(t, pending)
				if len(record.RetryTargets) != 1 || len(record.Removals) != 0 {
					t.Fatalf("expected one tokenless retry, got %d retries and %d removals", len(record.RetryTargets), len(record.Removals))
				}
				lifecycleRelease(t, writer)
			}
			if cell.receipt != "tokenless" {
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				record := matrixReceipt(t, pending)
				if len(record.Removals) != 1 || len(record.RetryTargets) != 0 {
					t.Fatalf("one directory has %d removals and %d retries, want one removal and no retries", len(record.Removals), len(record.RetryTargets))
				}
			}
			db := filepath.Join(index, "codegraph.db")
			marker := db + ".retirement"
			if cell.receipt == "marker" {
				matrixInterrupt(t, c, checkout, func() bool { return matrixExists(t, marker) })
			}
			cut := map[string]string{
				"main-unlinked": db, "wal-unlinked": db + "-wal", "shm-unlinked": db + "-shm",
				"restoring": db + "-wal", "released": db + "-wal",
			}[cell.receipt]
			if cut != "" {
				matrixInterrupt(t, c, checkout, func() bool { return !matrixExists(t, cut) })
			}
			if cell.receipt == "restoring" {
				matrixInterrupt(t, c, checkout, func() bool { return matrixExists(t, db) })
				if !matrixOnlyRemoval(t, pending).Restoring {
					t.Fatal("cut did not leave rollback intent")
				}
			}
			if cell.receipt == "released" {
				matrixInterrupt(t, c, checkout, func() bool { return matrixOnlyRemoval(t, pending).Released })
				if !matrixExists(t, marker) {
					t.Fatal("cut did not leave a released cancellation with its marker")
				}
			}
			var spare, copied string
			switch cell.event {
			case "move-checkout":
				moved := filepath.Join(filepath.Dir(checkout), "renamed-checkout")
				matrixRename(t, checkout, moved)
				checkout, index, indexed = moved, filepath.Join(moved, filepath.Base(index)), filepath.Join(moved, filepath.Base(indexed))
				selected = index
				t.Setenv("LIFECYCLE_CHECKOUT", checkout)
			case "move-index", "move-index-retarget", "enqueue-after-rename":
				moved := filepath.Join(checkout, ".renamed-index")
				matrixRename(t, index, moved)
				index, selected = moved, moved
				if usesAlias && cell.receipt != "tokenless" {
					matrixSymlink(t, filepath.Base(moved), alias)
				}
				if cell.event == "move-index-retarget" {
					spare = filepath.Join(checkout, ".unaltered-spare")
					matrixSpareIndex(t, spare)
					matrixSymlink(t, filepath.Base(spare), alias)
				}
			case "retarget", "retarget-and-enqueue", "retarget-busy":
				spare = filepath.Join(checkout, ".unaltered-spare")
				matrixSpareIndex(t, spare)
				matrixSymlink(t, filepath.Base(spare), alias)
			case "restart", "restart-mismatch", "replacement-copy", "enqueue-sibling", "unavailable-status":
				parked := filepath.Join(t.TempDir(), "before-restart")
				matrixRename(t, index, parked)
				matrixCopy(t, parked, index)
				if cell.event == "replacement-copy" {
					lifecycleWrite(t, db, "edited")
					assertLegacyIndex(t, parked, true)
				}
				if cell.event == "unavailable-status" {
					c.CodeGraph = retirementStatusCLI(t, "exit 42\n")
				}
			case "duplicate-receipt":
				record := matrixReceipt(t, pending)
				record.Removals[".second-receipt"] = matrixOnlyRemoval(t, pending)
				if err := writeJSONFile(pending, record); err != nil {
					t.Fatal(err)
				}
			case "requeue-second-name":
				selected = filepath.Join(checkout, ".second-alias")
				matrixSymlink(t, filepath.Base(index), selected)
			case "visible-copy":
				copied = filepath.Join(checkout, ".zzz-copy")
				matrixCopy(t, index, copied)
			case "copy-during-verification":
				copied = filepath.Join(checkout, ".copy")
				t.Setenv("MATRIX_COPY", copied)
				c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  cp -a "$LIFECYCLE_INDEX_PATH" "$MATRIX_COPY" || exit 21
fi
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
			case "change-db", "change-wal", "change-wal-link", "change-token":
				name, body := "codegraph.db", "edited"
				switch cell.event {
				case "change-wal":
					name = "codegraph.db-wal"
				case "change-wal-link":
					name = ".codegraph.db.retiring-wal"
				case "change-token":
					name, body = ".codegraph-directory-id", "11111111111111111111111111111111"
				}
				lifecycleWrite(t, filepath.Join(index, name), body)
			}
			if strings.HasSuffix(cell.event, "-mismatch") {
				lifecycleWrite(t, indexed, "changed\n")
			}
			var log bytes.Buffer
			unknownReturned := false
			owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &log}
			t.Setenv("LIFECYCLE_INDEX_PATH", selected)
			if cell.event == "requeue-second-name" {
				if err := owner.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				if got := matrixReceipt(t, pending); len(got.Removals) != 1 {
					t.Fatalf("second alias created %d removals, want one", len(got.Removals))
				}
			}
			if cell.event == "change-token-after-marker" {
				changed := false
				change := func() bool {
					if !changed && matrixExists(t, marker) {
						lifecycleWrite(t, filepath.Join(index, ".codegraph-directory-id"), "11111111111111111111111111111111")
						changed = true
					}
					return false
				}
				if err := owner.RetireIndex(cancelOnRetirementState{t.Context(), func() {}, change}, checkout); err != nil || !changed {
					t.Fatalf("marker-time token change did not run: %v", err)
				}
			}
			if cell.event == "retarget-busy" {
				t.Setenv("LIFECYCLE_INDEX_PATH", alias)
				writer := lifecycleFlock(t, spare, unix.LOCK_EX)
				defer writer.Close()
				err := owner.QueueRetirement(t.Context(), checkout)
				unknownReturned = err != nil && strings.Contains(err.Error(), "UNKNOWN")
				if !unknownReturned {
					t.Errorf("retargeted alias acquired a tokenless retry: %v", err)
				}
				lifecycleRelease(t, writer)
				got := matrixReceipt(t, pending)
				if len(got.RetryTargets) != 0 || len(got.Removals) != 1 {
					t.Fatalf("retargeted alias changed the saved authority: %+v", got)
				}
				t.Setenv("LIFECYCLE_INDEX_PATH", selected)
			}
			if cell.event == "retarget-and-enqueue" {
				if err := owner.QueueRetirement(t.Context(), checkout); err != nil && !errors.Is(err, errRetirementUnknown) {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(cell.event, "enqueue-") {
				if matrixExists(t, alias) {
					if err := os.Remove(alias); err != nil {
						t.Fatal(err)
					}
				}
				matrixSpareIndex(t, alias)
				enqueue := owner
				if cell.event == "enqueue-after-preflight" {
					t.Setenv("MATRIX_ORIGINAL", index)
					t.Setenv("MATRIX_PARKED", filepath.Join(t.TempDir(), "old-index"))
					replacement := filepath.Join(t.TempDir(), "replacement")
					matrixSpareIndex(t, replacement)
					t.Setenv("MATRIX_REPLACEMENT", replacement)
					t.Setenv("LIFECYCLE_INDEX_PATH", alias)
					enqueue.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'status --json' ]; then
  mv "$MATRIX_ORIGINAL" "$MATRIX_PARKED" && mv "$MATRIX_REPLACEMENT" "$MATRIX_ORIGINAL" || exit 31
fi
printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
`)
				}
				if err := enqueue.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRetirementRetryTargetChanged) {
					t.Errorf("single enqueue did not report the expired retry: %v", err)
				}
				record := matrixReceipt(t, pending)
				if len(record.RetryTargets) != 0 || len(record.Removals) != 1 || record.Removals[".codegraph"].DirectoryPath != alias {
					t.Errorf("single enqueue did not witness only the independent sibling: %+v", record)
				}
				t.Setenv("LIFECYCLE_INDEX_PATH", alias)
			}
			if cell.event == "single-owner-admission" {
				matrixOwnerAdmission(t, owner, checkout, pending)
			} else if cell.verdict == "rolled back" {
				collector := owner
				collector.CodeGraph = lifecycleCLI(t, `printf '{"indexPath":"%s","mode":"unknown","state":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"`)
				if err := collector.retryPendingRetirements(t.Context()); err != nil {
					t.Errorf("collect the interrupted retirement: %v\n%s", err, &log)
				}
			} else if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(cell.event, "replay") {
				if err := owner.retryPendingRetirements(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(cell.event, "enqueue-") {
				assertLegacyIndex(t, alias, false)
			}
			if spare != "" {
				if got, err := os.ReadFile(filepath.Join(spare, "codegraph.db")); err != nil || string(got) != "independent" {
					t.Errorf("unselected database changed: %q, %v", got, err)
				}
			}
			if copied != "" {
				assertLegacyIndex(t, copied, true)
			}
			matrixFiles(t, index, cell.legacy, []string{"codegraph.db", "codegraph.db-wal", "codegraph.db-shm"}, "DBW", &log)
			matrixFiles(t, index, cell.recovery, []string{"codegraph.db.retirement", ".codegraph.db.retiring", ".codegraph.db.retiring-wal", ".codegraph.db.retiring-shm"}, "MDBW", &log)
			if cell.removals+cell.retries == 0 {
				if matrixExists(t, pending) {
					t.Errorf("receipt survived %s:\n%s", cell.verdict, &log)
				}
			} else if got := matrixReceipt(t, pending); len(got.Removals) != cell.removals || len(got.RetryTargets) != cell.retries {
				t.Errorf("receipt has %d removals and %d retries, want %d and %d\n%s", len(got.Removals), len(got.RetryTargets), cell.removals, cell.retries, &log)
			}
			switch cell.verdict {
			case "UNKNOWN":
				if !unknownReturned && !strings.Contains(log.String(), "UNKNOWN") {
					t.Errorf("missing UNKNOWN verdict:\n%s", &log)
				}
			case "MISMATCH":
				if !strings.Contains(strings.ToLower(log.String()), "mismatch") {
					t.Errorf("missing MISMATCH verdict:\n%s", &log)
				}
			case "retired":
				if strings.Contains(log.String(), "UNKNOWN") {
					t.Errorf("retirement reported UNKNOWN:\n%s", &log)
				}
			}
		})
	}
}

func matrixOwnerAdmission(t *testing.T, owner Consumer, checkout, pending string) {
	t.Helper()
	queue, err := unix.Open(filepath.Dir(pending), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(queue)
	slot, err := lockRetirementWorkerSlot(queue, 0)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(slot)
	before, err := retirementQueueGeneration(queue)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := os.ReadFile(pending)
	if err != nil {
		t.Fatal(err)
	}
	admit := func() (int, error) {
		after, err := retirementQueueGeneration(queue)
		if err != nil {
			return -1, err
		}
		current, err := os.ReadFile(pending)
		if err != nil {
			return -1, err
		}
		if after != before {
			t.Error("the queue generation changed before verifier admission")
			return -1, errLegacyBusy
		}
		if !bytes.Equal(current, receipt) {
			t.Error("unchanged directory rewrote its receipt before verifier admission")
			return -1, errLegacyBusy
		}
		return lockRetirementWorkerSlot(queue, 0)
	}
	owner.retirementMode = retirementOwner
	if err := owner.retryRetirement(t.Context(), queue, checkout, pending, time.Now(), admit, nil); err != nil {
		t.Fatal(err)
	}
}

func matrixExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func matrixReceipt(t *testing.T, path string) pendingIndexDeletion {
	t.Helper()
	record, err := readJSONFile[pendingIndexDeletion](path)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func matrixOnlyRemoval(t *testing.T, path string) retirementRemoval {
	t.Helper()
	record := matrixReceipt(t, path)
	for _, removal := range record.Removals {
		return removal
	}
	t.Fatal("missing removal in receipt")
	return retirementRemoval{}
}

func matrixRename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func matrixSymlink(t *testing.T, target, name string) {
	t.Helper()
	stage := name + ".next"
	if err := os.Symlink(target, stage); err != nil {
		t.Fatal(err)
	}
	matrixRename(t, stage, name)
}

func matrixCopy(t *testing.T, from, to string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "cp", "-a", from, to).CombinedOutput()
	if err != nil {
		t.Fatalf("copy index fixture: %v: %s", err, output)
	}
	original, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := os.Stat(to)
	if err != nil || os.SameFile(original, copy) {
		t.Fatalf("copy did not change the directory inode: %v", err)
	}
}

func matrixInterrupt(t *testing.T, c Consumer, checkout string, cut func() bool) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	request := cancelOnRetirementState{ctx, stop, cut}
	if err := c.RetireIndex(request, checkout); !errors.Is(err, context.Canceled) || !cut() {
		t.Fatalf("retirement did not stop at the filesystem cut: %v", err)
	}
}

func matrixSpareIndex(t *testing.T, index string) {
	t.Helper()
	for _, name := range []string{"codegraph.db", "codegraph.db-wal", "codegraph.db-shm", "codegraph.db.flock"} {
		lifecycleWrite(t, filepath.Join(index, name), "independent")
	}
}

func matrixFiles(t *testing.T, dir, want string, names []string, labels string, log *bytes.Buffer) {
	t.Helper()
	got := []byte(strings.Repeat("-", len(names)))
	for i, name := range names {
		if matrixExists(t, filepath.Join(dir, name)) {
			got[i] = labels[i]
		}
	}
	if string(got) != want {
		t.Errorf("presence of %v = %s, want %s\n%s", names, got, want, log)
	}
}
