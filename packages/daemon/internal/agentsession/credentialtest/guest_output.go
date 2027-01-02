package credentialtest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Reserve the host report before launching Docker. A launch that never returns
// a guest result leaves an empty report, not a fallback to the outer test log.
func openGuestReport(t *testing.T) *os.File {
	t.Helper()
	path := os.Getenv("LEGION_GO_CONTROL_GUEST_LOG")
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("reserve credential guest report: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("close credential guest report: %v", err)
		}
	})
	return f
}

func reportGuest(t *testing.T, report *os.File, code int, out []byte, leaves []string) {
	t.Helper()
	if report != nil {
		if err := writeGuestReport(report, t.Name(), code, out); err != nil {
			t.Fatalf("write credential guest report: %v", err)
		}
	}
	// Guest frames would duplicate the outer test name in Go case and JUnit
	// reports if written directly to stdout. Display them as ordinary test logs.
	t.Logf("credential scenario output:\n%s", strings.NewReplacer("\x16", "", "\x0e", "", "\x0f", "", "\x1b", "").Replace(string(out)))
	if !guestPassed(t.Name(), code, out, leaves) {
		t.Fatalf("credential scenario %s failed, skipped or did not pass every required case %q in the container (exit %d)", t.Name(), leaves, code)
	}
}

func writeGuestReport(f *os.File, parent string, code int, out []byte) error {
	invocation := filepath.Base(filepath.Dir(f.Name()))
	if _, err := fmt.Fprintf(f, "legion-control-guest\t%s\t%s\t%d\n", invocation, parent, code); err != nil {
		return err
	}
	if _, err := f.Write(out); err != nil {
		return err
	}
	_, err := f.WriteString("\nlegion-control-guest-end\n")
	return err
}

// ParentOnly is the leaf list entry for a guest test that has no subtests: only the top-level
// case must start and pass. A guest test with subtests names each of them instead, so a guest
// that runs its parent with no cases cannot pass for it.
const ParentOnly = "."

func guestPassed(parent string, code int, out []byte, leaves []string) bool {
	if code != 0 || len(leaves) == 0 {
		return false
	}
	const (
		pending = iota
		running
		passed
	)
	cases := make(map[string]int, 1+len(leaves))
	cases[parent] = pending
	for _, leaf := range leaves {
		if leaf != ParentOnly {
			cases[parent+"/"+leaf] = pending
		}
	}
	var packagePassed bool
	for line := range bytes.Lines(out) {
		frame, ok := bytes.CutPrefix(line, []byte{0x16})
		if !ok {
			continue
		}
		frame = bytes.TrimLeft(bytes.TrimSuffix(frame, []byte{'\n'}), " ")
		if name, ok := bytes.CutPrefix(frame, []byte("=== RUN   ")); ok {
			if state, required := cases[string(name)]; required {
				if state != pending {
					return false
				}
				cases[string(name)] = running
			}
			continue
		}
		if result, ok := bytes.CutPrefix(frame, []byte("--- PASS: ")); ok {
			name, elapsed, ok := bytes.Cut(result, []byte(" ("))
			if !ok || !bytes.HasSuffix(elapsed, []byte("s)")) {
				return false
			}
			if state, required := cases[string(name)]; required {
				if state != running {
					return false
				}
				cases[string(name)] = passed
			}
			continue
		}
		switch {
		case bytes.HasPrefix(frame, []byte("--- SKIP: ")), bytes.HasPrefix(frame, []byte("--- FAIL: ")), bytes.Equal(frame, []byte("FAIL")):
			return false
		case bytes.Equal(frame, []byte("PASS")):
			packagePassed = true
		}
	}
	for _, state := range cases {
		if state != passed {
			return false
		}
	}
	return packagePassed
}
