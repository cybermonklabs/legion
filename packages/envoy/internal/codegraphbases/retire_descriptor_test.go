package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func retirementDescriptorFixture(t *testing.T) (Consumer, string, string, string, string, string) {
	t.Helper()
	c, checkout, index, _ := retireFixture(t)
	evidence := t.TempDir()
	t.Setenv("RETIREMENT_FD_EVIDENCE", evidence)
	c.CodeGraph = lifecycleCLI(t, `
if [ "$*" = 'status --json' ] && [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]; then
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
	exit 0
fi
if [ "$*" != 'retirement-verifier --native-root-fd 3' ]; then
	printf '%s\n' "$*" > "$RETIREMENT_FD_EVIDENCE/wrong-argv"
	exit 12
fi
root=/proc/$$/fd/3
[ -d "$root" ] && [ "$root" -ef "$LIFECYCLE_CHECKOUT" ] || exit 13
while IFS= read -r request; do
	case "$request" in
		*"\"checkout\":\"$LIFECYCLE_CHECKOUT\""*) ;;
		*) exit 14 ;;
	esac
	stat -Lc '%d:%i' "$root" >> "$RETIREMENT_FD_EVIDENCE/identity"
	if [ "${RETIREMENT_FD_PAUSE:-}" = 1 ]; then
		while [ ! -e "$RETIREMENT_FD_EVIDENCE/release" ]; do sleep 0.02; done
		stat -Lc '%d:%i' "$root" > "$RETIREMENT_FD_EVIDENCE/after"
	fi
	printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
done
`)
	var live unix.Stat_t
	if err := unix.Stat(checkout, &live); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(evidence, "owner.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	c.Log = log
	return c, checkout, index, evidence, fmt.Sprintf("%d:%d\n", live.Dev, live.Ino), log.Name()
}

func waitForRetirementDescriptor(t *testing.T, ctx context.Context, evidence string, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if got, err := os.ReadFile(filepath.Join(evidence, "wrong-argv")); err == nil && len(got) != 0 {
			t.Fatalf("content check ran %q, want retirement-verifier --native-root-fd 3", strings.TrimSpace(string(got)))
		}
		if ready() {
			return
		}
		select {
		case <-ctx.Done():
			log, _ := os.ReadFile(filepath.Join(evidence, "owner.log"))
			t.Fatalf("retirement descriptor evidence did not arrive: %v\n%s", ctx.Err(), log)
		case <-ticker.C:
		}
	}
}

func TestRetirementDescriptorForDirectAndOrdinaryOwner(t *testing.T) {
	for _, route := range []string{"direct", "ordinary-owner"} {
		t.Run(route, func(t *testing.T) {
			c, checkout, index, evidence, identity, _ := retirementDescriptorFixture(t)
			ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
			defer stop()
			var db *os.File
			if route == "ordinary-owner" {
				if err := c.QueueRetirement(ctx, checkout); err != nil {
					t.Fatal(err)
				}
				db = lifecycleFlock(t, filepath.Join(index, legacyDatabase), unix.LOCK_SH)
				done := make(chan error, 1)
				go func() { done <- c.RunRetirementOwner(ctx, "descriptor-control", nil) }()
				defer func() {
					stop()
					if err := <-done; err != nil {
						t.Error(err)
					}
				}()
				waitForRetirementDescriptor(t, ctx, evidence, func() bool {
					body, _ := os.ReadFile(filepath.Join(evidence, "identity"))
					return string(body) == identity
				})
			} else {
				db = lifecycleFlock(t, filepath.Join(index, legacyDatabase), unix.LOCK_SH)
				if err := c.RetireIndex(ctx, checkout); err != nil {
					t.Fatal(err)
				}
				lifecycleExists(t, filepath.Join(evidence, "identity"), false)
				lifecycleExists(t, filepath.Join(evidence, "wrong-argv"), false)
			}
			assertLegacyIndex(t, index, true)
			pending := retirePendingFile(c, checkout)
			lifecycleExists(t, pending, true)
			lifecycleRelease(t, db)
			if route == "direct" {
				if err := c.RetireIndex(ctx, checkout); err != nil {
					waitForRetirementDescriptor(t, ctx, evidence, func() bool { return true })
					t.Fatal(err)
				}
			}
			waitForRetirementDescriptor(t, ctx, evidence, func() bool {
				_, err := os.Stat(pending)
				return errors.Is(err, os.ErrNotExist)
			})
			body, err := os.ReadFile(filepath.Join(evidence, "identity"))
			want := identity
			if route == "ordinary-owner" {
				want += identity
			}
			if err != nil || string(body) != want {
				t.Fatalf("verifier directory identities = %q, want %q: %v", body, want, err)
			}
			assertLegacyIndex(t, index, false)
		})
	}
}

func TestRetirementDescriptorRefusesCheckoutReplacedDuringVerification(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("RETIREMENT_FD_PAUSE", "1")
	c, checkout, index, evidence, identity, log := retirementDescriptorFixture(t)
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	done := make(chan struct{})
	var retireErr error
	go func() {
		defer close(done)
		retireErr = c.RetireIndex(ctx, checkout)
	}()
	defer func() { stop(); <-done }()
	waitForRetirementDescriptor(t, ctx, evidence, func() bool {
		body, _ := os.ReadFile(filepath.Join(evidence, "identity"))
		return string(body) == identity
	})
	parked := checkout + "-original"
	if err := os.Rename(checkout, parked); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
		lifecycleWrite(t, filepath.Join(index, legacyDatabase+suffix), "replacement")
	}
	lifecycleWrite(t, filepath.Join(evidence, "release"), "")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	body, err := os.ReadFile(filepath.Join(evidence, "after"))
	if err != nil || string(body) != identity {
		t.Fatalf("descriptor after substitution = %q, want %q: %v", body, identity, err)
	}
	diagnostic, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(diagnostic), "UNKNOWN") && !strings.Contains(fmt.Sprint(retireErr), "UNKNOWN") {
		t.Fatalf("substitution diagnostic = %q, return = %v, log read = %v", diagnostic, retireErr, err)
	}
	assertLegacyIndex(t, index, true)
	assertLegacyIndex(t, filepath.Join(parked, filepath.Base(index)), true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
}
