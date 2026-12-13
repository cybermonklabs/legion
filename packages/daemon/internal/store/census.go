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
}

// writeCensusLine appends, only in a test binary and only while CensusEnv names a directory, one
// census line for a committed fact: its type, whether its first attempt asked for a shared scope
// or the exclusive one, and the reason of each fallback it took, comma-separated ("-" for none).
// Each test binary writes its own file, census-<pid>.tsv, so binaries of several packages that run
// at once never interleave their lines.
func writeCensusLine(name string, began treelock.Kind, fallbacks []treelock.Fallback) {
	if !testing.Testing() {
		return
	}
	census.Lock()
	defer census.Unlock()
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
	if _, err := fmt.Fprintf(census.file, "%s\t%s\t%s\n", name, mode, joined); err != nil {
		panic(fmt.Sprintf("fallback census: write: %v", err))
	}
}
