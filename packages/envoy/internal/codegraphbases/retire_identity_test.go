package codegraphbases

import (
	"bytes"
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

func writeRestartTokens(t *testing.T, checkout, index string) {
	t.Helper()
	for _, path := range []string{checkout, index} {
		if err := os.WriteFile(filepath.Join(path, retirementDirectoryToken), []byte(checkoutHash(path)[:32]), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestR135RetirementRefusesVisibleDirectoryTokenCopy(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	writeRestartTokens(t, checkout, index)
	copyPath := filepath.Join(checkout, ".visible-copied-index")
	if output, err := exec.CommandContext(t.Context(), "cp", "-a", index, copyPath).CombinedOutput(); err != nil {
		t.Fatalf("copy index: %v: %s", err, output)
	}
	original, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := os.Stat(copyPath)
	if err != nil || os.SameFile(original, copied) {
		t.Fatalf("copy fixture did not produce a distinct visible directory: %v", err)
	}
	var diagnostic bytes.Buffer
	c.Log = &diagnostic
	err = c.RetireIndex(t.Context(), checkout)
	if err != nil && !errors.Is(err, errRetirementUnknown) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(index, legacyDatabase)); errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired original despite the visible copy sharing its directory token: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, true)
	assertLegacyIndex(t, copyPath, true)
	message := diagnostic.String() + fmt.Sprint(err)
	digest := sha256.Sum256([]byte(index + "\x00" + copyPath + "\x00"))
	if !strings.Contains(message, fmt.Sprintf("duplicate directory token at two directories (count=2 sha256=%x)", digest)) ||
		strings.Contains(message, copyPath) {
		t.Fatalf("copy refusal did not summarize the two directories: %s", message)
	}
}

func TestR135PendingReceiptFollowsCheckoutRelocation(t *testing.T) {
	for _, mode := range []string{"git worktree move", "copy with original present", "copy with original removed", "symlink alias"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "repo")
			if err := os.Mkdir(repo, 0755); err != nil {
				t.Fatal(err)
			}
			initConsumerGitFixture(t, repo)
			git := func(args ...string) {
				t.Helper()
				out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %q: %v: %s", args, err, out)
				}
			}
			git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", "base")
			from := filepath.Join(root, "before")
			if mode == "git worktree move" {
				git("worktree", "add", "--detach", from)
			} else {
				if err := os.Mkdir(from, 0755); err != nil {
					t.Fatal(err)
				}
				initConsumerGitFixture(t, from)
			}
			index := filepath.Join(from, ".codegraph")
			for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
				lifecycleWrite(t, filepath.Join(index, legacyDatabase+suffix), "legacy")
			}
			writeRestartTokens(t, from, index)
			var diagnostic bytes.Buffer
			c := Consumer{Root: filepath.Join(root, "store"), Log: &diagnostic, CodeGraph: retirementStatusCLI(t, `
case "$*" in
  'status --json'|'retirement-verifier --native-root-fd 3') ;;
  *) exit 15 ;;
esac
printf '{"indexPath":"%s/.codegraph","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)}
			reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
			if err := c.RetireIndex(t.Context(), from); err != nil {
				t.Fatal(err)
			}
			lifecycleRelease(t, reader)
			pending := retirePendingFile(c, from)
			original, err := os.ReadFile(pending)
			if err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(root, "after")
			switch mode {
			case "git worktree move":
				git("worktree", "move", from, to)
			case "symlink alias":
				if err := os.Symlink(from, to); err != nil {
					t.Fatal(err)
				}
			default:
				if output, err := exec.CommandContext(t.Context(), "cp", "-a", from, to).CombinedOutput(); err != nil {
					t.Fatalf("cp -a checkout: %v: %s", err, output)
				}
				if mode == "copy with original removed" {
					if err := os.RemoveAll(from); err != nil {
						t.Fatal(err)
					}
				}
			}
			var retireErr error
			if mode == "git worktree move" {
				retireErr = c.retryPendingRetirements(t.Context())
			} else {
				retireErr = c.RetireIndex(t.Context(), to)
			}
			if retireErr != nil && !errors.Is(retireErr, errRetirementUnknown) {
				t.Fatal(retireErr)
			}
			if mode == "copy with original present" {
				if _, err := os.Stat(filepath.Join(to, ".codegraph", legacyDatabase)); errors.Is(err, os.ErrNotExist) {
					t.Fatal("retired the copy while the original with the same token was visible")
				}
				assertLegacyIndex(t, index, true)
				assertLegacyIndex(t, filepath.Join(to, ".codegraph"), true)
				body, err := os.ReadFile(pending)
				if err != nil || !bytes.Equal(body, original) {
					t.Fatalf("the copy changed the original receipt: %v", err)
				}
			} else {
				if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the original pending receipt did not finish after %s: %v", mode, err)
				}
				assertLegacyIndex(t, filepath.Join(to, ".codegraph"), false)
			}
			message := diagnostic.String() + fmt.Sprint(retireErr)
			if mode == "copy with original present" {
				digest := sha256.Sum256([]byte(to + "\x00" + from + "\x00"))
				if !strings.Contains(message, fmt.Sprintf("count=2 sha256=%x", digest)) {
					t.Fatalf("the duplicate checkout diagnostic did not summarize the pair: %s", message)
				}
			} else if mode != "symlink alias" && (!strings.Contains(message, from) || !strings.Contains(message, to)) {
				t.Fatalf("diagnostic for %s did not name both paths: %s", mode, message)
			}
		})
	}
}

func TestR135RetirementReopensCanonicalIndexAlias(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	writeRestartTokens(t, checkout, index)
	alias := filepath.Join(checkout, ".codegraph")
	if err := os.Symlink(filepath.Base(index), alias); err != nil {
		t.Fatal(err)
	}
	c.CodeGraph = retirementStatusCLI(t, `
printf '{"indexPath":"%s/.codegraph","mode":"shared","state":"ready","contentCheck":"match"}\n' "$PWD"
`)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	record, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil {
		t.Fatalf("did not record a witnessed aliased index: %v", err)
	}
	removal := record.Removals[filepath.Base(alias)]
	if removal.DirectoryPath != index || removal.DirectoryToken == "" {
		t.Fatalf("recorded directory %q instead of the canonical index path %q", removal.DirectoryPath, index)
	}
	lifecycleRelease(t, reader)
	if err := c.retryPendingRetirements(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertLegacyIndex(t, index, false)
	if target, err := os.Readlink(alias); err != nil || target != filepath.Base(index) {
		t.Fatalf("retirement changed its index directory alias: %q: %v", target, err)
	}
	lifecycleExists(t, pending, false)
}

func TestReaderHeldDirectoryTokenPublishersAdoptOneToken(t *testing.T) {
	path := t.TempDir()
	first := lifecycleFlock(t, path, unix.LOCK_SH)
	defer lifecycleRelease(t, first)
	second := lifecycleFlock(t, path, unix.LOCK_SH)
	defer lifecycleRelease(t, second)
	readerFDs := []int{int(first.Fd()), int(second.Fd())}
	staged := make([]string, 0, len(readerFDs))
	for _, dir := range readerFDs {
		stage, err := stageRetirementDirectoryToken(dir)
		if err != nil {
			t.Fatal(err)
		}
		staged = append(staged, stage)
	}
	if staged[0] == staged[1] {
		t.Fatal("bootstrappers did not stage separate tokens")
	}
	lifecycleExists(t, filepath.Join(path, retirementDirectoryToken), false)
	type publishResult struct {
		token string
		err   error
	}
	begin := make(chan struct{})
	results := make(chan publishResult, len(readerFDs))
	for i, dir := range readerFDs {
		go func() {
			<-begin
			token, err := publishReaderHeldDirectoryToken(dir, staged[i])
			if err == nil {
				err = syncRetirementDirectoryToken(dir, token)
			}
			results <- publishResult{token: token, err: err}
		}()
	}
	close(begin)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.token != b.token || !validRetirementDirectoryToken(a.token) {
		t.Fatalf("bootstrappers did not adopt one durable token: %+v, %+v", a, b)
	}
	body, err := os.ReadFile(filepath.Join(path, retirementDirectoryToken))
	if err != nil || string(body) != a.token {
		t.Fatalf("published token = %q, %v, want %s", body, err, a.token)
	}
	for _, stage := range staged {
		lifecycleExists(t, filepath.Join(path, stage), false)
	}
}
