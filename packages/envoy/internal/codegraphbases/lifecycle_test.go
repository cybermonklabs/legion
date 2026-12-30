package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const lifecycleRepo = "forge.example/team/project"
const lifecycleGeneration = "00000000-0000-4000-8000-000000000001"
const lifecycleOtherGeneration = "00000000-0000-4000-8000-000000000002"

func lifecycleWrite(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func lifecycleExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if (want && err != nil) || (!want && !errors.Is(err, os.ErrNotExist)) {
		t.Fatalf("%s exists = %t, want %t (stat: %v)", path, err == nil, want, err)
	}
}

func lifecycleFlock(t *testing.T, path string, operation int) *os.File {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	if err := unix.Flock(int(file.Fd()), operation|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return file
}

func lifecycleRelease(t *testing.T, file *os.File) {
	t.Helper()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
}

func lifecycleCLI(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codegraph")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStoreGCUsesEngineCommandAndRespectsLeases(t *testing.T) {
	root := t.TempDir()
	engine, old := strings.Repeat("a", 64), strings.Repeat("b", 64)
	active := filepath.Join(root, engine, lifecycleRepo)
	older := filepath.Join(root, old, lifecycleRepo)
	untouched := filepath.Join(root, strings.Repeat("x", 64), lifecycleRepo, "staging", lifecycleGeneration, "staging.lock")
	activeStage := filepath.Join(active, "staging", lifecycleGeneration)
	oldStage := filepath.Join(older, "staging", lifecycleGeneration)
	oldAbandoned := filepath.Join(older, "staging", lifecycleOtherGeneration)
	oldBase := filepath.Join(older, "bases", lifecycleGeneration)
	oldFree := filepath.Join(older, "bases", lifecycleOtherGeneration)
	installed := filepath.Join(older, "bases", "00000000-0000-4000-8000-000000000003")
	lifecycleWrite(t, filepath.Join(installed, "lease"), "")
	lifecycleWrite(t, filepath.Join(installed, "staging.lock"), "")
	for _, file := range []string{untouched, filepath.Join(activeStage, "staging.lock"), filepath.Join(oldStage, "staging.lock"), filepath.Join(oldAbandoned, "staging.lock"), filepath.Join(oldBase, "lease"), filepath.Join(oldFree, "lease")} {
		lifecycleWrite(t, file, "")
	}
	linkedEngine := filepath.Join(root, strings.Repeat("c", 64))
	if err := os.Mkdir(linkedEngine, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, strings.Repeat("x", 64), "forge.example"), filepath.Join(linkedEngine, "forge.example")); err != nil {
		t.Fatal(err)
	}
	stageLock := lifecycleFlock(t, filepath.Join(oldStage, "staging.lock"), unix.LOCK_EX)
	baseLease := lifecycleFlock(t, filepath.Join(oldBase, "lease"), unix.LOCK_SH)
	installLock := lifecycleFlock(t, filepath.Join(installed, "staging.lock"), unix.LOCK_EX)
	reservation := filepath.Join(root, lifecycleRepo, "fetch.lock")
	invocation := filepath.Join(root, "invocation")
	t.Setenv("CODEGRAPH_SHARED_DIR", "/wrong-engine")
	t.Setenv("CODEGRAPH_SHARED_CONFIG", "/wrong-config")
	t.Setenv("LIFECYCLE_EXPECT_ENGINE", filepath.Join(root, engine))
	t.Setenv("LIFECYCLE_EXPECT_CONFIG", filepath.Join(root, "shared.json"))
	t.Setenv("LIFECYCLE_REPO_LOCK", reservation)
	t.Setenv("LIFECYCLE_GC_CALLED", invocation)
	c := Consumer{Root: root, CodeGraph: lifecycleCLI(t, `
[ "$#" -eq 4 ] && [ "$1" = base ] && [ "$2" = gc ] && [ "$3" = --repo ] && [ "$4" = forge.example/team/project ] || exit 10
[ "$CODEGRAPH_SHARED_DIR" = "$LIFECYCLE_EXPECT_ENGINE" ] || exit 11
[ "$CODEGRAPH_SHARED_CONFIG" = "$LIFECYCLE_EXPECT_CONFIG" ] || exit 12
result=0
flock -n -E 77 "$LIFECYCLE_REPO_LOCK" true || result=$?
[ "$result" -eq 77 ] || exit 13
[ "${CODEGRAPH_FETCH_LOCK_FD:-}" = 3 ] && [ /proc/self/fd/3 -ef "$LIFECYCLE_REPO_LOCK" ] || exit 14
flock -n 3 || exit 15
printf 'gc\n' >> "$LIFECYCLE_GC_CALLED"
`)}
	if err := c.GC(context.Background(), engine); !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), linkedEngine) {
		t.Fatalf("GC with opaque retired engine namespace = %v, want a scoped integrity error", err)
	}
	if data, err := os.ReadFile(invocation); err != nil || string(data) != "gc\n" {
		t.Fatalf("active engine command record = %q, %v", data, err)
	}
	lifecycleExists(t, untouched, true)
	lifecycleExists(t, activeStage, false)
	lifecycleExists(t, oldAbandoned, false)
	lifecycleExists(t, oldFree, false)
	lifecycleExists(t, oldStage, true)
	lifecycleExists(t, oldBase, true)
	lifecycleExists(t, installed, true)
	linkedHost := filepath.Join(linkedEngine, "forge.example")
	lifecycleExists(t, linkedHost, true)
	if err := os.Remove(linkedHost); err != nil {
		t.Fatal(err)
	}

	lifecycleRelease(t, stageLock)
	lifecycleRelease(t, baseLease)
	lifecycleRelease(t, installLock)
	if err := c.GC(context.Background(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, oldStage, false)
	lifecycleExists(t, oldBase, false)
	lifecycleExists(t, installed, false)
}

func TestStoreGCPreservesLeasedBaseUnderReservedHost(t *testing.T) {
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	base := filepath.Join(root, retired, "list", "team", "project", "bases", lifecycleGeneration)
	lifecycleWrite(t, filepath.Join(base, "codegraph.db"), "leased database")
	lifecycleWrite(t, filepath.Join(base, "lease"), "")
	lease := lifecycleFlock(t, filepath.Join(base, "lease"), unix.LOCK_SH)
	defer lifecycleRelease(t, lease)
	empty := filepath.Join(root, strings.Repeat("c", 64))
	if err := os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	c := Consumer{Root: root}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(base, "codegraph.db"), true)
	lifecycleExists(t, empty, false)
}

func TestStoreGCKeepsTombstoneUntilRetiredEngineStoreIsRemoved(t *testing.T) {
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	retiredStore := filepath.Join(root, retired)
	tombstone := filepath.Join(retiredStore, lifecycleRepo, "withdrawn", lifecycleGeneration)
	siblingBase := filepath.Join(retiredStore, "forge.example/team/sibling", "bases", lifecycleOtherGeneration)
	siblingDB := filepath.Join(siblingBase, "codegraph.db")
	leasePath := filepath.Join(siblingBase, "lease")
	lifecycleWrite(t, tombstone, "")
	lifecycleWrite(t, siblingDB, "leased database")
	lifecycleWrite(t, leasePath, "")
	lease := lifecycleFlock(t, leasePath, unix.LOCK_SH)

	c := Consumer{Root: root}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, retiredStore, true)
	lifecycleExists(t, siblingDB, true)
	lifecycleExists(t, tombstone, true)

	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, retiredStore, false)
}

func TestStoreGCCollectsRegisteredOtherEngineBaseAfterLeaseRelease(t *testing.T) {
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	activeStore, retiredStore := filepath.Join(root, engine), filepath.Join(root, retired)
	activeRepo, retiredRepo := filepath.Join(activeStore, lifecycleRepo), filepath.Join(retiredStore, lifecycleRepo)
	activeBase := filepath.Join(activeRepo, "bases", lifecycleGeneration)
	registeredBase := filepath.Join(retiredRepo, "bases", lifecycleGeneration)
	leasedBase := filepath.Join(retiredRepo, "bases", lifecycleOtherGeneration)
	unheldBase := filepath.Join(retiredRepo, "bases", "00000000-0000-4000-8000-000000000003")
	for _, base := range []string{activeBase, registeredBase, leasedBase, unheldBase} {
		lifecycleWrite(t, filepath.Join(base, "codegraph.db"), "base bytes")
		lifecycleWrite(t, filepath.Join(base, "lease"), "")
	}
	registeredLease := lifecycleFlock(t, filepath.Join(registeredBase, "lease"), unix.LOCK_SH)
	lease := lifecycleFlock(t, filepath.Join(leasedBase, "lease"), unix.LOCK_SH)

	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registrationName := prepareRegistrationName(checkout, lifecycleGeneration)
	activeRegistration := filepath.Join(activeRepo, "overlays", registrationName)
	retiredRegistration := filepath.Join(retiredRepo, "overlays", registrationName)
	invocation := filepath.Join(root, "invocation")
	t.Setenv("LIFECYCLE_EXPECT_ENGINE", activeStore)
	t.Setenv("LIFECYCLE_EXPECT_REGISTRATION", activeRegistration)
	t.Setenv("LIFECYCLE_GC_CALLED", invocation)
	c := Consumer{Root: root, CodeGraph: lifecycleCLI(t, `
test "$*" = "base gc --repo forge.example/team/project"
test "$CODEGRAPH_SHARED_DIR" = "$LIFECYCLE_EXPECT_ENGINE"
test -f "$LIFECYCLE_EXPECT_REGISTRATION"
printf 'gc\n' >> "$LIFECYCLE_GC_CALLED"
`)}
	for _, hash := range []string{engine, retired} {
		if err := c.register(checkout, lifecycleRepo, hash, lifecycleGeneration); err != nil {
			t.Fatal(err)
		}
	}

	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(activeBase, "codegraph.db"), true)
	lifecycleExists(t, filepath.Join(registeredBase, "codegraph.db"), true)
	lifecycleExists(t, retiredRegistration, true)
	lifecycleExists(t, filepath.Join(leasedBase, "codegraph.db"), true)
	lifecycleExists(t, unheldBase, false)

	lifecycleRelease(t, registeredLease)
	lifecycleRelease(t, lease)
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, filepath.Join(activeBase, "codegraph.db"), true)
	lifecycleExists(t, activeRegistration, true)
	if data, err := os.ReadFile(invocation); err != nil || string(data) != "gc\ngc\n" {
		t.Fatalf("active engine command record = %q, %v", data, err)
	}
	lifecycleExists(t, leasedBase, false)
	lifecycleExists(t, registeredBase, false)
	lifecycleExists(t, retiredStore, false)
}

func TestStoreGCRefusesUnreadablePrepareRegistration(t *testing.T) {
	for _, state := range []string{"valid", "malformed", "wrong type", "missing timestamp", "symlinked overlays"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			current, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
			repo := filepath.Join(c.Root, retired, lifecycleRepo)
			base := filepath.Join(repo, "bases", lifecycleGeneration)
			db := filepath.Join(base, "codegraph.db")
			lifecycleWrite(t, db, "prepared database")
			lifecycleWrite(t, filepath.Join(base, "lease"), "")
			checkout := t.TempDir()
			if err := c.register(checkout, lifecycleRepo, retired, lifecycleGeneration); err != nil {
				t.Fatal(err)
			}
			registration := filepath.Join(repo, "overlays", prepareRegistrationName(checkout, lifecycleGeneration))
			wantPath := filepath.Base(registration)
			switch state {
			case "malformed":
				lifecycleWrite(t, registration, "{")
			case "wrong type":
				if err := os.Rename(registration, registration+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(registration+".original", registration); err != nil {
					t.Fatal(err)
				}
			case "missing timestamp":
				lifecycleWrite(t, registration, fmt.Sprintf(`{"checkout":%q,"generation":%q,"engine":%q}`, checkout, lifecycleGeneration, retired))
			case "symlinked overlays":
				dir := filepath.Dir(registration)
				wantPath = filepath.Base(dir)
				if err := os.Rename(dir, dir+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".original", dir); err != nil {
					t.Fatal(err)
				}
			}
			err := c.GC(t.Context(), current)
			if state == "valid" {
				if err != nil {
					t.Errorf("GC with valid registration: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), wantPath) {
				t.Errorf("GC accepted unreadable registration %s: %v", state, err)
			}
			lifecycleExists(t, db, state != "valid")
		})
	}
}

func TestStoreGCResumesInterruptedGenerationDeletion(t *testing.T) {
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	repoDir := filepath.Join(root, retired, lifecycleRepo)
	partialBase := filepath.Join(repoDir, "bases", lifecycleGeneration)
	detachedBase := filepath.Join(repoDir, "bases", ".deleting-"+lifecycleOtherGeneration)
	detachedStage := filepath.Join(repoDir, "staging", ".deleting-"+lifecycleGeneration)
	unrecognized := filepath.Join(repoDir, "bases", "unrecognized")
	for _, dir := range []string{partialBase, detachedBase, detachedStage, unrecognized} {
		lifecycleWrite(t, filepath.Join(dir, "codegraph.db"), "remaining bytes")
	}
	c := Consumer{Root: root}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{partialBase, detachedBase, detachedStage} {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("interrupted deletion left %s: %v", dir, err)
		}
	}
	lifecycleExists(t, unrecognized, true)
}

func TestStoreGCCollectsAbandonedStagingBeforeAWaitForRetirement(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			c.retirementSlots = 1
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			receipt := retirePendingFile(c, checkout)
			if held {
				slot := filepath.Join(filepath.Dir(receipt), "collection-worker-0.lock")
				lifecycleWrite(t, slot, "")
				lock := lifecycleFlock(t, slot, unix.LOCK_EX)
				defer lifecycleRelease(t, lock)
			}
			engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
			stage := filepath.Join(c.Root, retired, lifecycleRepo, "staging", ".deleting-"+lifecycleGeneration)
			lifecycleWrite(t, filepath.Join(stage, "codegraph.db"), "remaining bytes")
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err := c.GC(ctx, engine)
			if held {
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "acquire retirement verifier slot") {
					t.Fatalf("fixture missed the retirement slot wait: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, stage, false)
			lifecycleExists(t, receipt, held)
			assertLegacyIndex(t, index, held)
		})
	}
}

func TestStoreGCResumesInterruptedBaseDeletionAfterEngineRollback(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	bases := filepath.Join(root, engine, lifecycleRepo, "bases")
	detached := filepath.Join(bases, ".deleting-"+lifecycleGeneration)
	live := filepath.Join(bases, lifecycleOtherGeneration)
	unrecognized := filepath.Join(bases, ".deleting-unrecognized")
	for _, dir := range []string{detached, live, unrecognized} {
		lifecycleWrite(t, filepath.Join(dir, "codegraph.db"), "remaining bytes")
	}
	lifecycleWrite(t, filepath.Join(live, "lease"), "")

	c := Consumer{Root: root, CodeGraph: lifecycleCLI(t, "exit 0\n")}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, detached, false)
	lifecycleExists(t, live, true)
	lifecycleExists(t, unrecognized, true)
}

func TestStoreGCDetachesGenerationBeforeRemovingItsFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a privileged process can remove the protected fixture file")
	}
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	bases := filepath.Join(root, retired, lifecycleRepo, "bases")
	base := filepath.Join(bases, lifecycleGeneration)
	lifecycleWrite(t, filepath.Join(base, "lease"), "")
	lifecycleWrite(t, filepath.Join(base, "protected", "witness"), "cannot unlink")
	protected := filepath.Join(base, "protected")
	if err := os.Chmod(protected, 0500); err != nil {
		t.Fatal(err)
	}
	var detached string
	t.Cleanup(func() {
		_ = os.Chmod(protected, 0700)
		if detached != "" {
			_ = os.Chmod(filepath.Join(detached, "protected"), 0700)
		}
	})

	c := Consumer{Root: root}
	if err := c.GC(t.Context(), engine); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("collector returned %v, want permission failure removing the file", err)
	}
	lifecycleExists(t, base, false)
	matches, err := filepath.Glob(filepath.Join(bases, ".deleting-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("want one detached generation, got %v (%v)", matches, err)
	}
	detached = matches[0]
	lifecycleExists(t, filepath.Join(detached, "protected", "witness"), true)
	if err := os.Chmod(filepath.Join(detached, "protected"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.GC(t.Context(), engine); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, detached, false)
}

func TestBaseReadLeaseDistinguishesDirectoryFromAbsence(t *testing.T) {
	t.Run("regular_lease", func(t *testing.T) {
		base := t.TempDir()
		path := filepath.Join(base, "lease")
		lifecycleWrite(t, path, "")
		lease, err := baseReadLease(t.Context(), base)
		if err != nil || lease == nil {
			t.Fatalf("baseReadLease for a regular file = %v, %v", lease, err)
		}
		defer lease.Close()

		contender, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer contender.Close()
		if err := unix.Flock(int(contender.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("exclusive lock against the shared base lease = %v, want contention", err)
		}
	})

	t.Run("missing_lease", func(t *testing.T) {
		base := t.TempDir()
		lifecycleExists(t, filepath.Join(base, "lease"), false)
		lease, err := baseReadLease(t.Context(), base)
		if lease != nil {
			lease.Close()
			t.Errorf("baseReadLease returned a file for an absent lease")
		}
		if !errors.Is(err, ErrBaseMissing) || errors.Is(err, ErrObjectIntegrity) {
			t.Errorf("baseReadLease for an absent lease = %v, want ErrBaseMissing", err)
		}
	})

	t.Run("directory_lease", func(t *testing.T) {
		base := t.TempDir()
		path := filepath.Join(base, "lease")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		lease, err := baseReadLease(t.Context(), base)
		if lease != nil {
			lease.Close()
			t.Errorf("baseReadLease returned a file for a lease directory")
		}
		if !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, ErrBaseMissing) || errors.Is(err, os.ErrNotExist) {
			t.Errorf("baseReadLease misclassified directory lease %s: %v, want non-absence ErrObjectIntegrity", path, err)
		}
	})
}

func TestInspectUsageCountsOnlyCompleteGenerationDirectories(t *testing.T) {
	root := t.TempDir()
	engine, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
	currentRepo := filepath.Join(root, engine, lifecycleRepo)
	retiredRepo := filepath.Join(root, retired, lifecycleRepo)
	lifecycleWrite(t, filepath.Join(currentRepo, "bases", lifecycleGeneration, "codegraph.db"), "base bytes")
	lifecycleWrite(t, filepath.Join(currentRepo, "bases", lifecycleGeneration, "lease"), "")
	lifecycleWrite(t, filepath.Join(currentRepo, "staging", lifecycleOtherGeneration, "raw-size"), "5")
	lifecycleWrite(t, filepath.Join(currentRepo, "staging", lifecycleOtherGeneration, "staging.lock"), "")
	lifecycleWrite(t, filepath.Join(retiredRepo, "bases", lifecycleGeneration, "lease"), "")
	lifecycleWrite(t, filepath.Join(retiredRepo, "bases", lifecycleOtherGeneration, "codegraph.db"), "unusable legacy base")
	lifecycleWrite(t, filepath.Join(retiredRepo, "bases", ".deleting-"+lifecycleGeneration, "codegraph.db"), "detached")
	lifecycleWrite(t, filepath.Join(retiredRepo, "staging", lifecycleOtherGeneration, "staging.lock"), "")
	lifecycleWrite(t, filepath.Join(retiredRepo, "staging", "unrecognized", "raw-size"), "500")

	usage, err := inspectUsage(root, lifecycleRepo)
	if err != nil {
		t.Fatal(err)
	}
	if usage.count != 2 || usage.total != 15 || usage.largest != 10 || usage.recovery != nil {
		t.Fatalf("usage = %+v, want only the complete base and reservation", usage)
	}
}

func TestInspectUsageRefusesMalformedReservationFiles(t *testing.T) {
	for _, leaf := range []string{
		"",
		"bases/" + lifecycleGeneration + "/lease",
		"bases/" + lifecycleGeneration + "/codegraph.db",
		"staging/" + lifecycleOtherGeneration + "/staging.lock",
		"staging/" + lifecycleOtherGeneration + "/raw-size",
		"staging/" + lifecycleOtherGeneration + "/recovery",
	} {
		t.Run(leaf, func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, strings.Repeat("a", 64), lifecycleRepo)
			base := filepath.Join("bases", lifecycleGeneration)
			stage := filepath.Join("staging", lifecycleOtherGeneration)
			for path, data := range map[string]string{
				filepath.Join(base, "lease"):         "",
				filepath.Join(base, "codegraph.db"):  "base bytes",
				filepath.Join(stage, "staging.lock"): "",
				filepath.Join(stage, "raw-size"):     "5",
				filepath.Join(stage, "recovery"):     "",
			} {
				lifecycleWrite(t, filepath.Join(repo, path), data)
			}
			if leaf != "" {
				path := filepath.Join(repo, leaf)
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Fatal(err)
				}
			}
			usage, err := inspectUsage(root, lifecycleRepo)
			if leaf == "" {
				if err != nil || usage.count != 2 || usage.total != 15 || usage.recovery == nil {
					t.Fatalf("usage for complete state = %+v, %v", usage, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), filepath.Base(leaf)) {
				t.Errorf("usage accepted malformed reservation file %s: %+v, %v", leaf, usage, err)
			}
		})
	}
}

func TestStoreGCSerializesPasses(t *testing.T) {
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	passLock := filepath.Join(root, "gc.lock")
	lifecycleWrite(t, passLock, "")
	lifecycleFlock(t, passLock, unix.LOCK_EX)
	stage := filepath.Join(root, engine, lifecycleRepo, "staging", lifecycleGeneration)
	lifecycleWrite(t, filepath.Join(stage, "staging.lock"), "")
	c := Consumer{Root: root, CodeGraph: lifecycleCLI(t, "exit 0\n")}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := c.GC(ctx, engine); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GC while another pass is locked = %v", err)
	}
	lifecycleExists(t, stage, true)
}

func TestPrepareRegistrationSurvivesAnOrdinaryCheckoutRefresh(t *testing.T) {
	root := t.TempDir()
	c := Consumer{Root: root}
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := strings.Repeat("a", 64)
	before := time.Now().UnixMilli()
	if err := c.register(checkout, lifecycleRepo, engine, lifecycleGeneration); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, engine, lifecycleRepo, "overlays")
	ordinary := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
	lifecycleWrite(t, ordinary, fmt.Sprintf(`{"checkout":%q,"generation":%q,"engine":%q,"lastCommand":%d}`, checkout, lifecycleOtherGeneration, engine, time.Now().UnixMilli()))
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("preparing one generation and refreshing the previous overlay should leave two registrations, got %v: %v", entries, err)
	}
	filename := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte("prepare\x00"+checkout+"\x00"+lifecycleGeneration))))
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"checkout": checkout, "engine": engine, "generation": lifecycleGeneration} {
		var got string
		if err := json.Unmarshal(fields[key], &got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", key, got, err, want)
		}
	}
	var lastCommand int64
	if err := json.Unmarshal(fields["lastCommand"], &lastCommand); err != nil || lastCommand < before || lastCommand > time.Now().UnixMilli() || len(fields) != 4 {
		t.Fatalf("invalid registration %s", data)
	}
	if err := c.register(checkout, lifecycleRepo, engine, lifecycleOtherGeneration); err != nil {
		t.Fatal(err)
	}
	lifecycleExists(t, ordinary, true)
	lifecycleExists(t, filename, false)
}

func TestStoreGCAcceptsEngineRootLocks(t *testing.T) {
	for _, name := range []string{"rebuild.lock", "build.lock"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			active := strings.Repeat("a", 64)
			retired := strings.Repeat("b", 64)
			activeLock := filepath.Join(root, active, name)
			retiredLock := filepath.Join(root, retired, name)
			lifecycleWrite(t, activeLock, "")
			lifecycleWrite(t, retiredLock, "")

			c := Consumer{Root: root}
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(root, "absent-image-list.json"))
			if err := c.Marks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := c.GC(t.Context(), active); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, activeLock, true)
			lifecycleExists(t, filepath.Dir(retiredLock), false)
		})
	}
}

func TestStoreGCRejectsADirectoryAtAnEngineRootLockName(t *testing.T) {
	for _, useActiveEngine := range []bool{true, false} {
		t.Run(fmt.Sprintf("active=%t", useActiveEngine), func(t *testing.T) {
			active := strings.Repeat("a", 64)
			engine := strings.Repeat("b", 64)
			if useActiveEngine {
				engine = active
			}
			for _, name := range []string{"build.lock", "BUILD.LOCK"} {
				root := t.TempDir()
				reserved := filepath.Join(root, engine, name)
				note := filepath.Join(reserved, "owner", "repo", "note")
				lifecycleWrite(t, note, "preserve this data")
				c := Consumer{Root: root}
				err := c.CollectBases(t.Context(), active)
				if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), reserved) {
					t.Errorf("collection with a directory at %q returned %v, want integrity failure", reserved, err)
				}
				if data, err := os.ReadFile(note); err != nil || string(data) != "preserve this data" {
					t.Errorf("collector changed data under a reserved name: %q, %v", data, err)
				}
			}
		})
	}
}

func TestListDirsDistinguishesMissingFromEmpty(t *testing.T) {
	dir := t.TempDir()
	if _, err := listDirs(dir); err != nil {
		t.Fatalf("readable empty directory was rejected: %v", err)
	}
	if _, err := listDirs(filepath.Join(dir, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("absent directory was reported as an empty listing: %v", err)
	}
	lifecycleWrite(t, filepath.Join(dir, "entry"), "not a directory")
	listing, err := listDirs(dir)
	if err != nil || len(listing.names) != 0 || len(listing.skipped) != 1 || listing.skipped[0].Name() != "entry" {
		t.Fatalf("non-directory entries were lost: %+v, %v", listing, err)
	}
}

func TestRemoveRetiredStoreRefusesOpaqueRepositoryWalk(t *testing.T) {
	for _, state := range []string{"empty", "opaque host", "permission denied"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			engine := strings.Repeat("b", 64)
			dir := filepath.Join(c.Root, engine)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			host := filepath.Join(dir, "forge.example")
			var external string
			switch state {
			case "opaque host":
				target := t.TempDir()
				external = filepath.Join(target, "team", "project", "bases", lifecycleGeneration, "codegraph.db")
				lifecycleWrite(t, external, "base behind opaque host")
				if err := os.Symlink(target, host); err != nil {
					t.Fatal(err)
				}
			case "permission denied":
				if err := os.Mkdir(host, 0000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(host, 0700) })
				if _, err := os.ReadDir(host); !errors.Is(err, os.ErrPermission) {
					t.Fatal("fixture did not deny the repository walk")
				}
			}
			err := c.removeRetiredStore(t.Context(), engine)
			switch state {
			case "empty":
				if err != nil {
					t.Errorf("confirmed empty store removal failed: %v", err)
				}
				lifecycleExists(t, dir, false)
			case "opaque host":
				if err == nil || !strings.Contains(err.Error(), host) {
					t.Errorf("opaque host reported as an empty retired store: %v", err)
				}
				lifecycleExists(t, host, true)
				lifecycleExists(t, external, true)
			case "permission denied":
				if !errors.Is(err, os.ErrPermission) {
					t.Errorf("refused repository walk returned %v", err)
				}
				lifecycleExists(t, host, true)
			}
		})
	}
}

func TestRemoveEmptyRepoRefusesOpaqueBases(t *testing.T) {
	for _, opaque := range []bool{false, true} {
		t.Run(fmt.Sprintf("opaque=%t", opaque), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "repo")
			record := filepath.Join(dir, "overlays", "registration")
			lifecycleWrite(t, record, "verified registration")
			bases := filepath.Join(dir, "bases")
			if opaque {
				if err := os.Symlink(filepath.Join(t.TempDir(), "unavailable"), bases); err != nil {
					t.Fatal(err)
				}
			}
			err := removeEmptyRepo(dir)
			if opaque {
				if err == nil || !strings.Contains(err.Error(), bases) {
					t.Errorf("opaque bases returned a clean empty-repository result: %v", err)
				}
			} else if err != nil {
				t.Errorf("verified absent bases refused empty-repository cleanup: %v", err)
			}
			lifecycleExists(t, record, opaque)
		})
	}
}

func TestCollectGenerationsRefusesOpaqueCanonicalEntry(t *testing.T) {
	for _, opaque := range []bool{false, true} {
		t.Run(fmt.Sprintf("opaque=%t", opaque), func(t *testing.T) {
			dir := t.TempDir()
			if opaque {
				path := filepath.Join(dir, lifecycleGeneration)
				if err := os.Symlink(filepath.Join(t.TempDir(), "unavailable"), path); err != nil {
					t.Fatal(err)
				}
			}
			err := collectGenerations(dir, retiredGenerations)
			if opaque {
				if err == nil || !strings.Contains(err.Error(), lifecycleGeneration) {
					t.Errorf("opaque generation scored a clean collection: %v", err)
				}
				lifecycleExists(t, filepath.Join(dir, lifecycleGeneration), true)
			} else if err != nil {
				t.Errorf("readable empty collection failed: %v", err)
			}
		})
	}
}

func TestRegisterRepairsUnreadablePriorOwnedRecord(t *testing.T) {
	for _, state := range []string{"valid", "malformed", "symlink"} {
		t.Run(state, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout := t.TempDir()
			engine := strings.Repeat("b", 64)
			repo := filepath.Join(c.Root, engine, lifecycleRepo)
			for _, generation := range []string{lifecycleGeneration, lifecycleOtherGeneration} {
				lifecycleWrite(t, filepath.Join(repo, "bases", generation, "lease"), "")
			}
			if err := c.register(checkout, lifecycleRepo, engine, lifecycleGeneration); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(repo, "overlays")
			prior := filepath.Join(dir, prepareRegistrationName(checkout, lifecycleGeneration))
			if state == "malformed" {
				lifecycleWrite(t, prior, "{")
			}
			if state == "symlink" {
				if err := os.Remove(prior); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "unavailable"), prior); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.register(checkout, lifecycleRepo, engine, lifecycleOtherGeneration); err != nil {
				t.Fatal(err)
			}
			retained, err := checkoutRegistrations(repo, engine)
			if err != nil || retained[lifecycleGeneration] || !retained[lifecycleOtherGeneration] {
				t.Errorf("owned unreadable registration still wedges GC: %v, %v", retained, err)
			}
			lifecycleExists(t, prior, false)
		})
	}
}

func TestRegisterDoesNotPublishBeforeDeletingPriorPrepareRegistration(t *testing.T) {
	for _, name := range []string{"ordinary_replacement", "prior_deletion_fails"} {
		t.Run(name, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			engine := strings.Repeat("a", 64)
			repo := filepath.Join(c.Root, engine, lifecycleRepo)
			lock, err := lockRepo(t.Context(), c.Root, lifecycleRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			lifecycleWrite(t, filepath.Join(repo, "bases", lifecycleGeneration, "lease"), "")
			if err := c.register(checkout, lifecycleRepo, engine, lifecycleGeneration); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(repo, "overlays")
			prior := filepath.Join(dir, prepareRegistrationName(checkout, lifecycleGeneration))
			next := filepath.Join(dir, prepareRegistrationName(checkout, lifecycleOtherGeneration))
			lifecycleExists(t, next, false)

			if name == "prior_deletion_fails" {
				if err := os.Remove(prior); err != nil {
					t.Fatal(err)
				}
				blocker := filepath.Join(prior, "keep")
				lifecycleWrite(t, blocker, "")
				err := c.register(checkout, lifecycleRepo, engine, lifecycleOtherGeneration)
				var removal *os.PathError
				if !errors.As(err, &removal) || removal.Path != prior || !errors.Is(err, unix.ENOTEMPTY) {
					t.Fatalf("register returned %v, want ENOTEMPTY removing %s", err, prior)
				}
				lifecycleExists(t, blocker, true)
				if _, err := os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("new prepare registration %s after old registration deletion failed: stat = %v", next, err)
				}
				return
			}

			if err := c.register(checkout, lifecycleRepo, engine, lifecycleOtherGeneration); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, prior, false)
			lifecycleExists(t, next, true)
			retained, err := checkoutRegistrations(repo, engine)
			if err != nil || len(retained) != 1 || !retained[lifecycleOtherGeneration] {
				t.Fatalf("holds after ordinary replacement = %v, %v, want only %s", retained, err, lifecycleOtherGeneration)
			}
		})
	}
}

func TestRegisterRefusesOpaqueOverlayDirectory(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout := t.TempDir()
			engine := strings.Repeat("b", 64)
			repo := filepath.Join(c.Root, engine, lifecycleRepo)
			if err := os.MkdirAll(repo, 0700); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(repo, "overlays")
			target := dir
			if linked {
				target = t.TempDir()
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
			}
			err := c.register(checkout, lifecycleRepo, engine, lifecycleGeneration)
			if linked {
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("register followed an opaque overlays directory: %v", err)
				}
			} else if err != nil {
				t.Errorf("register refused to create an ordinary overlays directory: %v", err)
			}
			lifecycleExists(t, filepath.Join(target, prepareRegistrationName(checkout, lifecycleGeneration)), !linked)
		})
	}
}

func TestTryRemoteDoesNotWaitOnOpaqueStagingGeneration(t *testing.T) {
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprintf("linked=%t", linked), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			engine := strings.Repeat("b", 64)
			stage := filepath.Join(c.Root, engine, lifecycleRepo, "staging", lifecycleGeneration)
			target := stage
			if linked {
				target = t.TempDir()
				if err := os.MkdirAll(filepath.Dir(stage), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, stage); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(target, "staging.lock")
			lifecycleWrite(t, path, "")
			lifecycleFlock(t, path, unix.LOCK_EX)
			repoLock, err := lockRepo(t.Context(), c.Root, lifecycleRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer repoLock.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			got, _, err := c.tryRemote(ctx, t.TempDir(), lifecycleRepo, objectTestRepositoryID, engine, "", candidate{id: lifecycleGeneration}, candidate{}, repoLock)
			if linked {
				if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), stage) || got != (Prepared{}) {
					t.Errorf("tryRemote waited on a staging symlink: %+v, %v", got, err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) || got != (Prepared{}) {
				t.Errorf("valid held staging lock did not end at the deadline: %+v, %v", got, err)
			}
		})
	}
}

func TestStoreGCIgnoresOrdinaryRegistrationsForOtherEngines(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired=%t", expired), func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout := t.TempDir()
			active, retired := strings.Repeat("a", 64), strings.Repeat("b", 64)
			repo := filepath.Join(c.Root, retired, lifecycleRepo)
			retained := filepath.Join(repo, "bases", lifecycleGeneration)
			unregistered := filepath.Join(repo, "bases", lifecycleOtherGeneration)
			for _, generation := range []string{retained, unregistered} {
				lifecycleWrite(t, filepath.Join(generation, "codegraph.db"), "base bytes")
				lifecycleWrite(t, filepath.Join(generation, "lease"), "")
			}
			lastCommand := time.Now()
			if expired {
				lastCommand = lastCommand.Add(-8 * 24 * time.Hour)
			}
			ordinary := filepath.Join(repo, "overlays", fmt.Sprintf("%x.json", sha256.Sum256([]byte(checkout))))
			lifecycleWrite(t, ordinary, fmt.Sprintf(`{"checkout":%q,"generation":%q,"engine":%q,"lastCommand":%d}`,
				checkout, lifecycleGeneration, retired, lastCommand.UnixMilli()))
			if err := c.GC(t.Context(), active); err != nil {
				t.Errorf("ordinary checkout registration blocked retired GC: %v", err)
			}
			lifecycleExists(t, unregistered, false)
			lifecycleExists(t, retained, false)
			lifecycleExists(t, filepath.Join(c.Root, retired), false)
		})
	}
}
