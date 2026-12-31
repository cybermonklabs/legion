//go:build testhooks

package codegraphbases

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Not parallel: the retirement entry hook is a package global.
func TestRetirementDiscoverySkipsASiblingRemovedWhileObserved(t *testing.T) {
	for _, scenario := range []string{"directory-removed", "token-removed", "token-invalid", "unreadable"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "unreadable" && os.Geteuid() == 0 {
				t.Skip("a privileged process can open the unreadable sibling")
			}
			c, checkout, index, _ := retireFixture(t)
			sibling := filepath.Join(filepath.Dir(checkout), "sibling-checkout")
			if err := os.Mkdir(sibling, 0755); err != nil {
				t.Fatal(err)
			}
			token := filepath.Join(sibling, ".codegraph-directory-id")
			switch scenario {
			case "token-removed":
				lifecycleWrite(t, token, "00112233445566778899aabbccddeeff")
			case "token-invalid":
				lifecycleWrite(t, token, "short")
			case "unreadable":
				if err := os.Chmod(sibling, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(sibling, 0755) })
			}
			removed := ""
			retirementEntryOpened = func(fd int) {
				path, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
				if err != nil || removed != "" {
					return
				}
				if scenario == "directory-removed" && path == sibling || scenario == "token-removed" && path == token {
					if err := os.Remove(path); err != nil {
						t.Error(err)
					}
					removed = path
				}
			}
			t.Cleanup(func() { retirementEntryOpened = nil })
			err := c.RetireIndex(t.Context(), checkout)
			pending := retirePendingFile(c, checkout)
			if scenario == "token-invalid" || scenario == "unreadable" {
				if err == nil || !strings.Contains(err.Error(), "UNKNOWN legacy index retirement: inspect possible directory alias") {
					t.Fatalf("a sibling that stays uninspectable did not keep retirement UNKNOWN: %v", err)
				}
				assertLegacyIndex(t, index, true)
				lifecycleExists(t, pending, false)
				return
			}
			if err != nil {
				_, receipt := os.Lstat(pending)
				t.Fatalf("a sibling removed while observed made the first enqueue fail: %v (receipt: %v)", err, receipt)
			}
			if removed == "" {
				t.Fatal("retirement discovery never opened the sibling entry")
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, pending, false)
		})
	}
}
