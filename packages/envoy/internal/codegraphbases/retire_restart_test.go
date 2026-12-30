package codegraphbases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func convertedRetirementFixture(t *testing.T) (Consumer, string, string) {
	t.Helper()
	c, checkout, index, _ := retireFixture(t)
	if err := os.Symlink(filepath.Base(index), filepath.Join(checkout, ".codegraph")); err != nil {
		t.Fatal(err)
	}
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	return c, checkout, index
}

func replaceRetirementInodes(t *testing.T, index string) {
	t.Helper()
	parked := filepath.Join(t.TempDir(), "before-restart")
	if err := os.Rename(index, parked); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(t.Context(), "cp", "-a", parked, index).CombinedOutput(); err != nil {
		t.Fatalf("copy the index directory to emulate inode renumbering: %v: %s", err, output)
	}
	for _, name := range []string{"", "codegraph.db", "codegraph.db-wal", ".codegraph.db.retiring"} {
		before, err := os.Stat(filepath.Join(parked, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(filepath.Join(index, name))
		if err != nil || os.SameFile(before, after) {
			t.Fatalf("fixture did not renumber %q: %v", name, err)
		}
	}
}

func TestR194ConvertedRetirementAfterRestart(t *testing.T) {
	for _, scenario := range []struct {
		name, change, wantDiagnostic string
	}{
		{name: "equal-token-and-digests"},
		{name: "database-digest-mismatch", change: "codegraph.db", wantDiagnostic: "codegraph.db"},
		{name: "wal-digest-mismatch", change: "codegraph.db-wal", wantDiagnostic: "codegraph.db-wal"},
		{name: "token-mismatch", change: ".codegraph-directory-id", wantDiagnostic: "directory token"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			c, checkout, index := convertedRetirementFixture(t)
			pending := retirePendingFile(c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || len(record.RetryTargets) != 0 || len(record.Removals) != 1 {
				t.Fatalf("expected one converted retry: %+v, %v", record, err)
			}
			witness := record.Removals[filepath.Base(index)]
			if witness.RequiredAlias != ".codegraph" {
				t.Fatalf("retry was not converted through its alias: %+v", witness)
			}
			replaceRetirementInodes(t, index)
			if scenario.change != "" {
				contents := "edited"
				if scenario.change == ".codegraph-directory-id" {
					contents = "11111111111111111111111111111111"
					if witness.DirectoryToken == contents {
						contents = "22222222222222222222222222222222"
					}
				}
				lifecycleWrite(t, filepath.Join(index, scenario.change), contents)
			}
			var diagnostics bytes.Buffer
			owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph, Log: &diagnostics}
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if scenario.change == "" {
				if _, err := os.Stat(filepath.Join(index, "codegraph.db")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("equal token and file digests did not retire a renumbered database: %v\n%s", err, &diagnostics)
				}
				lifecycleExists(t, pending, false)
				assertLegacyIndex(t, index, false)
				return
			}
			if !strings.Contains(diagnostics.String(), "UNKNOWN") || !strings.Contains(diagnostics.String(), scenario.wantDiagnostic) ||
				(scenario.change != ".codegraph-directory-id" && !strings.Contains(diagnostics.String(), "digest")) {
				t.Errorf("refusal did not identify %q: %s", scenario.wantDiagnostic, &diagnostics)
			}
			assertLegacyIndex(t, index, true)
			lifecycleExists(t, filepath.Join(index, "codegraph.db.retirement"), false)
			lifecycleExists(t, filepath.Join(index, ".codegraph.db.retiring"), false)
			after, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || after.Removals[filepath.Base(index)].DirectoryToken != witness.DirectoryToken {
				t.Fatalf("refusal lost the saved token: %+v, %v", after, err)
			}
			for _, name := range []string{"codegraph.db", "codegraph.db-wal"} {
				found := false
				for _, file := range witness.Files {
					found = found || (file.Name == name && file.Size == 6 && file.Digest == fmt.Sprintf("%x", sha256.Sum256([]byte("legacy"))))
				}
				if !found {
					t.Errorf("the converted receipt did not save the size and digest of %q before replay", name)
				}
			}
		})
	}
}

func TestR194PartialRetirementAfterRestart(t *testing.T) {
	for _, tamper := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed WAL=%t", tamper), func(t *testing.T) {
			c, checkout, index := convertedRetirementFixture(t)
			pending := retirePendingFile(c, checkout)
			db := filepath.Join(index, "codegraph.db")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			interrupted := cancelAfterLegacyDatabaseUnlink{Context: ctx, cancel: cancel, database: db}
			if err := c.RetireIndex(interrupted, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupt after first unlink: %v", err)
			}
			lifecycleExists(t, db, false)
			lifecycleExists(t, db+"-wal", true)
			lifecycleExists(t, filepath.Join(index, ".codegraph.db.retiring"), true)
			marker := filepath.Join(index, "codegraph.db.retirement")
			lifecycleExists(t, marker, true)
			replaceRetirementInodes(t, index)
			if tamper {
				lifecycleWrite(t, db+"-wal", "edited")
			}
			proof := filepath.Join(t.TempDir(), "verified-restored-index")
			t.Setenv("R194_RESTORED_INDEX_PROOF", proof)
			verifier := retirementStatusCLI(t, `
if [ "$*" = 'retirement-verifier --native-root-fd 3' ]; then
  [ "$(cat "$LIFECYCLE_INDEX_PATH/codegraph.db")" = legacy ] || exit 21
  [ "$(cat "$LIFECYCLE_INDEX_PATH/codegraph.db-wal")" = legacy ] || exit 22
  [ "$(cat "$LIFECYCLE_INDEX_PATH/codegraph.db-shm")" = legacy ] || exit 23
  [ ! -e "$LIFECYCLE_INDEX_PATH/codegraph.db.retirement" ] || exit 24
  printf 'restored\n' > "$R194_RESTORED_INDEX_PROOF"
fi
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
			var diagnostics bytes.Buffer
			owner := Consumer{Root: c.Root, CodeGraph: verifier, Log: &diagnostics}
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tamper {
				if !strings.Contains(diagnostics.String(), "digest") || !strings.Contains(diagnostics.String(), "-wal") {
					t.Errorf("rollback did not report the changed WAL: %s", &diagnostics)
				}
				lifecycleExists(t, db, false)
				lifecycleExists(t, db+"-wal", true)
				lifecycleExists(t, proof, false)
				lifecycleExists(t, db+"-shm", true)
				for _, suffix := range []string{"", "-wal", "-shm"} {
					lifecycleExists(t, filepath.Join(index, ".codegraph.db.retiring"+suffix), true)
				}
				lifecycleExists(t, marker, true)
				lifecycleExists(t, pending, true)
				return
			}
			if body, err := os.ReadFile(proof); err != nil || string(body) != "restored\n" {
				t.Errorf("a fresh verifier did not see the complete rollback after renumbering: %q, %v\n%s", body, err, &diagnostics)
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, pending, false)
		})
	}
}

func TestR194EnqueueDiscoversIndependentIndexAfterDiscardedRetry(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	defer writer.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	lifecycleRelease(t, writer)
	replaceRetirementInodes(t, index)
	sibling := filepath.Join(checkout, ".codegraph")
	for _, name := range []string{"codegraph.db", "codegraph.db-wal", "codegraph.db-shm", "codegraph.db.flock"} {
		lifecycleWrite(t, filepath.Join(sibling, name), "independent")
	}
	t.Setenv("LIFECYCLE_INDEX_PATH", sibling)
	if err := c.QueueRetirement(t.Context(), checkout); !errors.Is(err, errRetirementRetryTargetChanged) {
		t.Fatalf("warm-up did not report the discarded tokenless retry: %v", err)
	}
	pending := retirePendingFile(c, checkout)
	record, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil || len(record.Removals) != 1 || len(record.RetryTargets) != 0 || record.Removals[".codegraph"].DirectoryPath != sibling {
		t.Fatalf("single warm-up did not queue the independent ready index: %+v, %v", record, err)
	}
	owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph}
	if err := owner.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	assertLegacyIndex(t, sibling, false)
	lifecycleExists(t, pending, false)
}

func TestRetireDiscoveryAliasesShareOneRemoval(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("symlink=%t", symlink), func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			if symlink {
				if err := os.Symlink(".fixture-index", filepath.Join(checkout, ".codegraph")); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || len(record.Removals) != 1 {
				t.Errorf("one directory has %d removals: %+v, %v", len(record.Removals), record.Removals, err)
			}
			owner := Consumer{Root: c.Root, CodeGraph: c.CodeGraph}
			if err := owner.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, pending, false)
		})
	}
}

func TestRetirementCheckoutTokenStaysOutOfVersionControl(t *testing.T) {
	for _, layout := range []string{"colocated", "linked-git-worktree"} {
		t.Run(layout, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
			t.Setenv("JJ_CONFIG", "")
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "configuration"))
			repo := filepath.Join(root, "repository")
			if err := os.Mkdir(repo, 0700); err != nil {
				t.Fatal(err)
			}
			initConsumerGitFixture(t, repo)
			run := func(dir, command string, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), command, args...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %q: %v: %s", command, args, err, out)
				}
				return string(out)
			}
			run(repo, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", "base")
			checkout := repo
			if layout == "colocated" {
				run(repo, "jj", "--config", `user.name="Fixture"`, "--config", `user.email="fixture@example.test"`, "git", "init", "--colocate")
			} else {
				checkout = filepath.Join(root, "worktree")
				run(repo, "git", "worktree", "add", "--detach", checkout)
			}
			localRule := filepath.Join(repo, ".git", "info", "exclude")
			lifecycleWrite(t, localRule, "/ignored-by-repository")
			lifecycleWrite(t, filepath.Join(checkout, "ignored-by-repository"), "existing exclude")
			lifecycleWrite(t, filepath.Join(checkout, "untracked-control"), "visible to Git and Jujutsu")
			c := Consumer{Root: filepath.Join(root, "store"), CodeGraph: retirementStatusCLI(t, `printf '{"mode":"local"}\n'`)}
			for range 2 {
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
			}
			lifecycleExists(t, filepath.Join(checkout, ".codegraph-directory-id"), true)
			lifecycleWrite(t, filepath.Join(checkout, ".codegraph-directory-id.0123456789abcdef0123456789abcdef.tmp"), "leftover token stage")
			git := run(checkout, "git", "-c", "core.excludesFile="+os.DevNull, "status", "--porcelain", "-uall")
			if git != "?? untracked-control\n" {
				t.Errorf("git status did not show only the untracked control:\n%s", git)
			}
			if layout == "colocated" {
				jj := run(checkout, "jj", "--config", `user.name="Fixture"`, "--config", `user.email="fixture@example.test"`, "file", "list", "-r", "@")
				if jj != "untracked-control\n" {
					t.Errorf("jj snapshot did not contain only the untracked control:\n%s", jj)
				}
			}
		})
	}
}
