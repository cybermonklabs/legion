package codegraphbases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChooseBaseUsesAncestorWithinThreshold(t *testing.T) {
	local := candidate{id: "local-ancestor", local: true, ancestor: true, difference: 180}
	newest := candidate{id: "remote-ancestor", ancestor: true, entry: Entry{PublishedAt: time.Unix(2, 0)}, difference: 10}
	unrelated := candidate{id: "unrelated", entry: Entry{PublishedAt: time.Unix(3, 0)}, difference: 0}
	if got := chooseBase([]candidate{local, newest, unrelated}); got.id != local.id {
		t.Fatalf("picked %s instead of the local ancestor within 200 paths", got.id)
	}
}

func TestChooseBaseMovesOnlyForEnoughPaths(t *testing.T) {
	local := candidate{id: "local", local: true, difference: 2100}
	remote := candidate{id: "remote", entry: Entry{PublishedAt: time.Unix(1, 0)}, difference: 100}
	if got := chooseBase([]candidate{local, remote}); got.id != remote.id {
		t.Fatalf("a 2000-path improvement picked %s", got.id)
	}
	remote.difference++
	if got := chooseBase([]candidate{local, remote}); got.id != local.id {
		t.Fatalf("a 1999-path improvement picked %s", got.id)
	}
}

func TestChooseBaseWithoutAnAncestorUsesEstimate(t *testing.T) {
	older := candidate{id: "older", entry: Entry{PublishedAt: time.Unix(1, 0)}, difference: 12}
	newer := candidate{id: "newer", entry: Entry{PublishedAt: time.Unix(2, 0)}, difference: 13}
	if got := chooseBase([]candidate{newer, older}); got.id != older.id {
		t.Fatalf("lowest estimate belongs to %s, picked %s", older.id, got.id)
	}
	older.local, older.difference = true, newer.difference
	if got := chooseBase([]candidate{newer, older}); got.id != older.id {
		t.Fatalf("equal estimates should reuse the local candidate, picked %s", got.id)
	}
}

func TestRepoReservationCountsOtherEnginesAndWaitsOnRecovery(t *testing.T) {
	root := t.TempDir()
	repo := "github.com/example/widget"
	older, current := strings.Repeat("a", 64), strings.Repeat("b", 64)
	genA, genB, genC := "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	base := filepath.Join(root, older, repo, "bases", genA)
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "codegraph.db"), make([]byte, 100), 0400); err != nil {
		t.Fatal(err)
	}
	lifecycleWrite(t, filepath.Join(base, "lease"), "")
	stageB, err := reserve(filepath.Join(root, current, repo), Entry{RepositoryID: objectTestRepositoryID, Generation: genB, Raw: Digest{Size: 10}}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer stageB.close()
	used, err := inspectUsage(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if used.fits(10) {
		t.Fatal("third slot was admitted while another engine already owned a base")
	}
	stageC, err := reserve(filepath.Join(root, current, repo), Entry{RepositoryID: objectTestRepositoryID, Generation: genC, Raw: Digest{Size: 80}}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stageC.close()
	used, err = inspectUsage(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if used.recovery == nil || used.recovery.dir != stageC.dir {
		t.Fatalf("live recovery reservation is invisible: %+v", used)
	}
}
