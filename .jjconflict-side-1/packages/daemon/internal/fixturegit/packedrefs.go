package fixturegit

import (
	"os"
	"path/filepath"
	"testing"
)

// PackTwoWeakRefs makes git's push's two weak matches of source, refs/remotes/<source> at first
// and refs/remotes/<source>/HEAD at second, as the packed-refs file of the repository whose
// working tree is repo, which packs no ref of its own. No ref update makes both, since the name
// of the one is a directory of the other's, but git reads both from that file, and its push then
// refuses source as matching more than one ref. A repository that already packs refs fails the
// test, since this file would drop them. The file is written beside its place and renamed there,
// so a git that reads the refs meanwhile never reads half of it. Only git's files ref store reads
// it: a repository whose refs are a reftable has neither ref, so a test that uses it reads the
// refusal's cause, not only that the push was refused.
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
