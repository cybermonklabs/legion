package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// CensusEnv names the directory into which a test binary writes the fallback census
// (scripts/e2e/fallback-census.sh): one line for each fact that intake.ApplyFact commits.
const CensusEnv = "LEGION_FALLBACK_CENSUS"

var census struct {
	sync.Mutex
	file *os.File
	off  bool
	// lines is UseCensusLines' reader of each line, nil but in a test that set it.
	lines func(string)
}

// writeCensusLine appends, only in a test binary and only while CensusEnv names a directory, one
// census line for a committed fact: its type, whether its first attempt asked for a shared scope
// or the exclusive one, the reason of each fallback it took, comma-separated ("-" for none), and
// the reason it began exclusive where the spec gives a fact of its type one (treelock.SlotOwed,
// an approval that owes its issue's slot), else "-". Each test binary writes its own file,
// census-<pid>.tsv, so binaries of several packages that run at once never interleave their lines.
// A test's reader (UseCensusLines) gets each line too, whatever CensusEnv names.
func writeCensusLine(name string, began treelock.Kind, fallbacks []treelock.Fallback, start treelock.Fallback) {
	if !testing.Testing() {
		return
	}
	mode := "shared"
	if began == treelock.KindExclusive {
		mode = "exclusive"
	}
	reasons := make([]string, 0, len(fallbacks))
	for _, reason := range fallbacks {
		reasons = append(reasons, string(reason))
	}
	joined := strings.Join(reasons, ",")
	if joined == "" {
		joined = "-"
	}
	startReason := string(start)
	if startReason == "" {
		startReason = "-"
	}
	line := fmt.Sprintf("%s\t%s\t%s\t%s", name, mode, joined, startReason)
	census.Lock()
	defer census.Unlock()
	if census.lines != nil {
		census.lines(line)
	}
	if census.off {
		return
	}
	if census.file == nil {
		dir := os.Getenv(CensusEnv)
		if dir == "" {
			census.off = true
			return
		}
		file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("census-%d.tsv", os.Getpid())), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			panic(fmt.Sprintf("fallback census: open %s: %v", dir, err))
		}
		census.file = file
	}
	if _, err := fmt.Fprintln(census.file, line); err != nil {
		panic(fmt.Sprintf("fallback census: write: %v", err))
	}
}

// UseCensusLines hands read each census line the process writes (writeCensusLine), until the
// returned restore runs: a test reads the line of a fact it applied. It panics outside a test
// binary, so production can never set it.
func UseCensusLines(read func(line string)) (restore func()) {
	if !testing.Testing() {
		panic("store: UseCensusLines outside a test binary")
	}
	census.Lock()
	previous := census.lines
	census.lines = read
	census.Unlock()
	return func() {
		census.Lock()
		census.lines = previous
		census.Unlock()
	}
}
