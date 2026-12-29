package fixturegit

import (
	"os"
	"path/filepath"
	"testing"
)

func PackTwoWeakRefs(tb testing.TB, repo, source, first, second string) {
	tb.Helper()
	packed := filepath.Join(repo, ".git", "packed-refs")
	if _, err := os.Stat(packed); err == nil {
		tb.Fatalf("%s packs refs of its own, which this file would drop", repo)
	}
	body := "# pack-refs with: peeled fully-peeled sorted \n" + first + " refs/remotes/" + source + "\n" + second + " refs/remotes/" + source + "/HEAD\n"
	if err := os.WriteFile(packed+".new", []byte(body), 0o600); err != nil {
		tb.Fatal(err)
	}
	if err := os.Rename(packed+".new", packed); err != nil {
		tb.Fatal(err)
	}
}
