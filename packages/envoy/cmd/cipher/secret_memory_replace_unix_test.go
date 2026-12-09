//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestAMemoryWriteThatFailsAfterReplacingTheFileLeavesTheOutcomeOpen: a set, delete, restore or
// retag whose memory store write put the new file in place and then failed, at the sync of the
// file's directory or at the read of the file back, may have written, so the form says the outcome
// is open, names its next step, asks the broker to reread the secret once and exits 1. It claims
// neither that the write stands nor that the store refused it, and a fresh reader of the file reads
// the write's result. Each row makes the real call fail: AfterReplace moves the file's directory
// aside, so the sync's open of it finds nothing, or moves the file aside, so the read back finds
// nothing; the row moves it back once the form returns. The broker is asked while the file is
// still aside, so the reread it records shows that the form asked it, not that it read the new file.
func TestAMemoryWriteThatFailsAfterReplacingTheFileLeavesTheOutcomeOpen(t *testing.T) {
	// Not parallel: startSecretBrokerWith calls t.Setenv; useStdin replaces secretStdin, and runSecretOn can call runChild, which changes runningChildren and signal handling.
	const deletedNow = "Read whether it is deleted now with `agent-secrets secret show API_KEY`"
	const retagIfNot = "read the tags as they now stand with `agent-secrets secret show API_KEY`, and run this retag again if they do not hold its change"
	type held struct {
		value, tier string
		deleted     bool
	}
	forms := []struct {
		name  string
		args  []string
		stdin string
		// seeded is what the file holds of API_KEY before the form runs, want what it holds once
		// the write landed.
		seeded, want held
		// success is the line the form prints once its write stands, and next the step its open
		// outcome names.
		success, next string
		// retag is a form whose open outcome is retag's own (reportSetFailure): its store line ends
		// where it looked, and next follows on a line of its own.
		retag bool
	}{
		{
			name: "set", args: []string{"set", "API_KEY"}, stdin: "v2",
			seeded: held{value: "v1", tier: policy.TierAgent}, want: held{value: "v2", tier: policy.TierAgent},
			success: "set a new value of API_KEY",
			next:    "Run this set again to be sure the value is stored: `agent-secrets secret show API_KEY` does not read values",
		},
		{
			name: "delete", args: []string{"delete", "API_KEY"},
			seeded: held{value: "v1", tier: policy.TierAgent}, want: held{value: "v1", tier: policy.TierAgent, deleted: true},
			success: "deleted API_KEY in", next: deletedNow,
		},
		{
			name: "restore", args: []string{"restore", "API_KEY"},
			seeded: held{value: "v1", tier: policy.TierAgent, deleted: true}, want: held{value: "v1", tier: policy.TierAgent},
			success: "restored API_KEY in", next: deletedNow,
		},
		{
			name: "retag", args: []string{"retag", "API_KEY", "--tier", policy.TierAgent},
			seeded: held{value: "v1", tier: policy.TierHuman}, want: held{value: "v1", tier: policy.TierAgent},
			success: "retagged API_KEY", next: retagIfNot, retag: true,
		},
	}
	faults := []struct {
		name string
		// cause is how the failing call's error begins, before the file's path.
		cause string
		// aside is what AfterReplace moves out of the way, and where to.
		aside func(path string) (from, to string)
	}{
		{"the directory's sync", "sync the directory of ", func(path string) (string, string) {
			dir := filepath.Dir(path)
			return dir, dir + ".aside"
		}},
		{"the read back", "read ", func(path string) (string, string) {
			return path, path + ".aside"
		}},
	}
	for _, form := range forms {
		for _, fault := range faults {
			t.Run(form.name+", "+fault.name+" failing", func(t *testing.T) {
				store := newMemoryTypeStore(t)
				path := store.rig.path
				location := "memory file " + path
				var deletedAt *time.Time
				if form.seeded.deleted {
					when := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
					deletedAt = &when
				}
				writeMemoryFile(t, path, []memory.Secret{{
					Name: policytest.ID("API_KEY"), Tags: ownerTier("ada@example.com", form.seeded.tier),
					Value: form.seeded.value, DeletedAt: deletedAt,
				}})
				broker := startSecretBrokerWith(t, memorySettings(path), memoryServedBy(path))
				from, to := fault.aside(path)
				replaced, aside := 0, false
				moveBack := func() error {
					if !aside {
						return nil
					}
					if err := os.Rename(to, from); err != nil {
						return err
					}
					aside = false
					return nil
				}
				t.Cleanup(func() {
					if err := moveBack(); err != nil {
						t.Errorf("moving %s back: %v", from, err)
					}
				})
				store.st.memory.AfterReplace = func() {
					replaced++
					if replaced > 1 {
						return
					}
					if err := os.Rename(from, to); err != nil {
						t.Errorf("AfterReplace could not move %s aside: %v", from, err)
						return
					}
					aside = true
				}
				if form.stdin != "" {
					useStdin(t, form.stdin)
				}
				stdout, stderr, code := runSecretOn(t, store.st, form.args...)
				if err := moveBack(); err != nil {
					t.Fatalf("moving %s back: %v", from, err)
				}
				if replaced != 1 {
					t.Fatalf("AfterReplace ran %d times; want once, after the write's rename", replaced)
				}
				if form.retag {
					if code != 1 {
						t.Fatalf("%s: exit %d stderr %q; want 1", form.name, code, stderr)
					}
					for _, said := range []string{openOutcome, "; looked in " + location, form.next} {
						if !strings.Contains(stderr, said) {
							t.Fatalf("%s: stderr %q does not say %q", form.name, stderr, said)
						}
					}
					if strings.Contains(stdout, form.success) {
						t.Fatalf("%s: stdout %q says %q, though the outcome is open", form.name, stdout, form.success)
					}
					if !strings.Contains(stdout, "broker: ") {
						t.Fatalf("%s: stdout %q prints no broker answer to the reread", form.name, stdout)
					}
					assertNoClaim(t, form.name, stdout, stderr)
				} else {
					assertOpenOutcome(t, form.name, stdout, stderr, code, form.success, form.next, location)
					// secretFailIn's line for a refusal ends where it looked; failOpen's goes on to next.
					if bare := "; looked in " + location + "\n"; strings.Contains(stderr, bare) {
						t.Fatalf("%s: stderr %q holds the refusal line ending %q", form.name, stderr, bare)
					}
				}
				if strings.Contains(stderr, "refused") {
					t.Fatalf("%s: stderr %q says refused, though the store replaced the file", form.name, stderr)
				}
				if cause := fault.cause + path + ": "; !strings.Contains(stderr, cause) {
					t.Fatalf("%s: stderr %q does not name the failure of %s, %q", form.name, stderr, fault.name, cause)
				}
				if rereads, _ := broker.recorded(); len(rereads) != 1 || rereads[0] != "API_KEY" {
					t.Fatalf("rereads after %s = %v; want one of API_KEY, since the write may have changed the secret", form.name, rereads)
				}
				secret, ok := store.secret(t, "API_KEY")
				if !ok {
					t.Fatalf("a fresh reader of %s finds no API_KEY after %s", path, form.name)
				}
				got := held{value: secret.Value, tier: secret.Tags[policy.TagTier], deleted: secret.DeletedAt != nil}
				if got != form.want {
					t.Fatalf("a fresh reader of the file after %s reads %+v; want %+v, the write's result", form.name, got, form.want)
				}
			})
		}
	}
}
