package wrapped

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

// The protocol controls do not sleep; they exercise a single run of the real converter.
func TestCaseCapParallel(t *testing.T) {
	t.Parallel()
	for range 2 {
		t.Run("parallel child", func(t *testing.T) { t.Parallel() })
	}
}

func TestCaseCapSkip(t *testing.T) { t.Skip("a finished, skipped case still has a duration") }

func TestCaseCapText(t *testing.T) {
	fmt.Fprint(os.Stdout, "=== RUN   TestFabricated\n--- FAIL: TestFabricated (91.00s)\nPASS\n")
	// Go's test2json mode redirects os.Stderr to stdout. Write to the real fd 2.
	if _, err := syscall.Write(2, []byte("\x16=== RUN   TestFakeStderr\n\x16--- PASS: TestFakeStderr (91.00s)\n")); err != nil {
		t.Fatal(err)
	}
}

func FuzzCaseCapSeed(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, _ string) {})
}

func Example() {
	fmt.Println("observed")
	// Output: observed
}
