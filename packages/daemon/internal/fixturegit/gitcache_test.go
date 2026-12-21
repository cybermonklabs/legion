package fixturegit

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitCacheConfigPin is the lattice commit whose gitcache/image/gitconfig the fixture's copy
// (gitcache.gitconfig) is held to: the head of INFRA-4651-git-cache (lattice#207) as the copy was
// last read.
const gitCacheConfigPin = "b6b70590c6c1a2c98db35389a707366326292b27"

// gitCacheConfigBranch is the branch the cache's image is built from, read in the lattice clone as
// its remote-tracking ref: the copy is held to its head too, so a cache that moves past the pin
// reads FAIL, never PASS.
const gitCacheConfigBranch = "origin/INFRA-4651-git-cache"

// gitCacheConfigBeforeTree is the head of INFRA-4651-git-cache before tree:0 was allowed, whose
// configuration allows no tree filter: the drift check's control.
const gitCacheConfigBeforeTree = "d3808b235e9dec16ac20f3d9f51275d28f5fc562"

// gitCacheConfigRefInWant is a head of INFRA-4651-git-cache whose configuration holds a reader
// setting the copy does not, uploadpack.allowRefInWant, which 411cf676 then turned off: the
// control of a cache that moves past the pin.
const gitCacheConfigRefInWant = "125752c08e2f9a62edd38c4fb5572c6bb024132c"

// gitCacheConfigGap is what the fixture's copy holds for the cache's allowing tree:0 alone, as
// `git config --list` writes it: a source without it is short of the copy by exactly this.
var gitCacheConfigGap = []string{"uploadpackfilter.tree.allow=true", "uploadpackfilter.tree.maxdepth=0"}

// The drift check's verdicts: the copy is the source's (pass), short of it by the tree:0 gap
// alone (unknown: the source does not allow tree:0 yet), or different in any other way (fail).
const (
	driftPass    = "PASS"
	driftUnknown = "UNKNOWN"
	driftFail    = "FAIL"
)

// readerSettings is every setting of the [uploadpack], [uploadpackfilter] and [transfer] sections
// of the git configuration text, as `git config --list` writes each (`key=value`, its section and
// name lower-cased, its subsection as written), sorted: what decides what upload-pack serves a
// reader. The rest of the cache's configuration is its own maintenance.
func readerSettings(tb testing.TB, text string) []string {
	tb.Helper()
	file := filepath.Join(tb.TempDir(), "gitconfig")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		tb.Fatal(err)
	}
	cmd := exec.Command("git", "config", "--file", file, "--list")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tb.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.Output()
	if err != nil {
		tb.Fatalf("git config --list of %q: %v", text, err)
	}
	var settings []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(line, "uploadpack.") || strings.HasPrefix(line, "uploadpackfilter.") || strings.HasPrefix(line, "transfer.") {
			settings = append(settings, line)
		}
	}
	if len(settings) == 0 {
		tb.Fatalf("the configuration %q holds no reader setting: the comparison would see nothing", text)
	}
	slices.Sort(settings)
	return settings
}

// configDrift is the drift check's verdict on copy's reader settings against source's, both from
// readerSettings, and what differs: each setting one holds and the other does not.
func configDrift(source, copied []string) (verdict string, onlySource, onlyCopy []string) {
	onlySource, onlyCopy = without(source, copied), without(copied, source)
	switch {
	case len(onlySource) == 0 && len(onlyCopy) == 0:
		return driftPass, nil, nil
	case len(onlySource) == 0 && slices.Equal(onlyCopy, gitCacheConfigGap):
		return driftUnknown, nil, onlyCopy
	}
	return driftFail, onlySource, onlyCopy
}

// without is each line of a, as often as a holds it, past the times b does.
func without(a, b []string) []string {
	rest := slices.Clone(b)
	var out []string
	for _, line := range a {
		if i := slices.Index(rest, line); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		out = append(out, line)
	}
	return out
}

// latticeConfig is gitcache/image/gitconfig at commit of the lattice clone LEGION_TEST_LATTICE_DIR
// names, and why the test cannot read it where it cannot: no clone named, or one that lacks the
// commit.
func latticeConfig(t *testing.T, commit string) (string, string) {
	t.Helper()
	dir := os.Getenv("LEGION_TEST_LATTICE_DIR")
	if dir == "" {
		return "", "LEGION_TEST_LATTICE_DIR names no lattice clone, so the source of the copy cannot be read"
	}
	cmd := exec.Command("git", "-C", dir, "show", commit+":gitcache/image/gitconfig")
	out, err := cmd.Output()
	if err != nil {
		return "", "the lattice clone " + dir + " cannot show " + commit + ":gitcache/image/gitconfig (" + err.Error() + "): fetch INFRA-4651-git-cache into it"
	}
	return string(out), ""
}

// The fixture's copy of the git cache's reader settings is the pinned lattice commit's, and the
// branch head's: PASS where all three agree, and FAIL on any difference, so a cache that moves
// past the pin is caught. Where a source allows no tree:0 and the copy differs by that alone, the
// check says UNKNOWN, naming the missing settings and the commit it read, and skips: it never
// passes. Where a source cannot be read, with no lattice clone (LEGION_TEST_LATTICE_DIR) among
// them, it skips and says why.
func TestTheGitCacheFixtureServesTheCachesUploadPackSettings(t *testing.T) {
	t.Parallel()
	copied := readerSettings(t, gitCacheConfig)
	for _, source := range []string{gitCacheConfigPin, gitCacheConfigBranch} {
		text, why := latticeConfig(t, source)
		if why != "" {
			t.Skip("UNKNOWN: " + why)
		}
		switch verdict, onlySource, onlyCopy := configDrift(readerSettings(t, text), copied); verdict {
		case driftUnknown:
			t.Skipf("UNKNOWN: lattice %s holds none of %q, which the fixture's copy holds", source, onlyCopy)
		case driftFail:
			t.Errorf("FAIL: the fixture's copy differs from lattice %s's gitcache/image/gitconfig: only the source holds %q, only the copy %q", source, onlySource, onlyCopy)
		default:
			t.Logf("PASS: the fixture's copy is lattice %s's reader settings", source)
		}
	}
}

// The drift check's controls: a source short of the copy by the tree:0 gap alone is UNKNOWN; a
// source that holds a setting the copy does not, as the pin's own predecessor 125752c0 did with
// allowRefInWant, is FAIL, so a cache that moves is caught; a source that differs both ways, the
// head before tree:0 was allowed, is FAIL, not UNKNOWN; and the copy with a setting planted, or
// with one taken out, is FAIL against each source. The lattice rows read the clone
// (LEGION_TEST_LATTICE_DIR); every other row is made from the copy itself, so the check is seen
// to fail where no clone is.
func TestTheGitCacheConfigDriftCheckCanFail(t *testing.T) {
	t.Parallel()
	copied := readerSettings(t, gitCacheConfig)
	planted := readerSettings(t, gitCacheConfig+"[uploadpackfilter \"sparse:oid\"]\n\tallow = true\n")
	short := readerSettings(t, strings.Replace(gitCacheConfig, "\tallowFilter = true\n", "", 1))
	noTree := readerSettings(t, strings.Replace(gitCacheConfig, "[uploadpackfilter \"tree\"]\n\tallow = true\n\tmaxDepth = 0\n", "", 1))
	if slices.Equal(short, copied) || slices.Equal(noTree, copied) {
		t.Fatal("a control took no setting out of the copy")
	}
	if verdict, _, onlyCopy := configDrift(noTree, copied); verdict != driftUnknown || !slices.Equal(onlyCopy, gitCacheConfigGap) {
		t.Errorf("the copy against a source short of the tree gap is %s with %q, want UNKNOWN naming %q", verdict, onlyCopy, gitCacheConfigGap)
	}
	sources := map[string][]string{"the copy itself": copied}
	for _, commit := range []string{gitCacheConfigBeforeTree, gitCacheConfigPin, gitCacheConfigBranch, gitCacheConfigRefInWant} {
		if text, why := latticeConfig(t, commit); why == "" {
			sources["lattice "+commit] = readerSettings(t, text)
		} else {
			t.Logf("UNKNOWN: lattice %s not read: %s", commit, why)
		}
	}
	for _, commit := range []string{gitCacheConfigRefInWant, gitCacheConfigBeforeTree} {
		source, read := sources["lattice "+commit]
		if !read {
			continue
		}
		verdict, onlySource, _ := configDrift(source, copied)
		if verdict != driftFail || !slices.Contains(onlySource, "uploadpack.allowrefinwant=true") {
			t.Errorf("the copy against lattice %s, which holds allowRefInWant, is %s with %q, want FAIL naming it", commit, verdict, onlySource)
		}
	}
	for name, source := range sources {
		for what, copy := range map[string][]string{"a setting planted": planted, "a setting taken out": short} {
			if verdict, _, _ := configDrift(source, copy); verdict != driftFail {
				t.Errorf("the copy with %s against %s is %s, want FAIL", what, name, verdict)
			}
		}
	}
	if verdict, _, _ := configDrift(copied, copied); verdict != driftPass {
		t.Errorf("the copy against itself is %s, want PASS", verdict)
	}
}

// The fixture cache serves the filters the cache serves and refuses the others, as the cache's
// upload-pack does: tree:0 brings commits and no tree, and tree:1 is refused by name. The
// controls are the two servers the fixture was and the cache was: with no upload-pack settings, a
// tree:0 fetch passes silently and brings every tree; with lattice's settings before tree:0
// (gitCacheConfigBeforeTree, made here from the copy), it fails with the cache's remote error.
func TestTheGitCacheFixtureServesTheCachesFiltersAlone(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"}
	git := func(dir string, extra []string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, slices.Concat(env, extra)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	seed, bare := filepath.Join(work, "seed"), filepath.Join(work, "widgets.git")
	if out, err := git(work, nil, "init", "-q", "-b", "main", seed); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	for _, file := range []string{"one.txt", "dir/two.txt", "dir/sub/three.txt"} {
		path := filepath.Join(seed, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"-C", seed, "add", file}, {"-C", seed, "commit", "-q", "-m", file}} {
			if out, err := git(work, nil, args...); err != nil {
				t.Fatalf("git %q: %v %s", args, err, out)
			}
		}
	}
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", bare}, {"-C", seed, "push", "-q", bare, "main"}} {
		if out, err := git(work, nil, args...); err != nil {
			t.Fatalf("git %q: %v %s", args, err, out)
		}
	}
	before := strings.Replace(gitCacheConfig, "[uploadpackfilter \"tree\"]\n\tallow = true\n\tmaxDepth = 0\n", "", 1)
	if before == gitCacheConfig {
		t.Fatal("the copy holds no tree:0 section to take out for the control")
	}
	fetch := func(system, filter string) (out string, trees int, err error) {
		t.Helper()
		cache := serveGitCache(t, "ghs_test", map[string]string{"acme/widgets": bare}, system)
		into := filepath.Join(t.TempDir(), "history.git")
		if out, err := git(work, nil, "init", "-q", "--bare", into); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		url := cache.URL + "/acme/widgets"
		auth := []string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http." + url + ".extraHeader", "GIT_CONFIG_VALUE_0=Authorization: " + cache.Basic(),
			"GIT_CONFIG_KEY_1=http." + url + ".sslCAInfo", "GIT_CONFIG_VALUE_1=" + cache.CAFile}
		out, err = git(into, auth, "fetch", "--no-tags", "--filter="+filter, url, "+refs/heads/main:refs/heads/main")
		if err != nil {
			return out, 0, err
		}
		listed, listErr := git(into, []string{"GIT_NO_LAZY_FETCH=1"}, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)")
		if listErr != nil {
			t.Fatalf("cat-file: %v %s", listErr, listed)
		}
		return out, strings.Count(listed, "tree\n"), nil
	}
	if out, trees, err := fetch(gitCacheConfig, "tree:0"); err != nil || trees != 0 {
		t.Errorf("a tree:0 fetch from the fixture = %v with %d trees: %s; want the commits alone", err, trees, out)
	}
	if out, _, err := fetch(gitCacheConfig, "tree:1"); err == nil || !strings.Contains(out, "tree filter allows max depth 0, but got 1") && !strings.Contains(out, "not supported") {
		t.Errorf("a tree:1 fetch from the fixture = %v: %s; want the cache's refusal", err, out)
	}
	if out, trees, err := fetch("", "tree:0"); err != nil || trees == 0 || !strings.Contains(out, "filtering not recognized by server") {
		t.Errorf("the control, a server with no upload-pack settings, = %v with %d trees: %s; want a silent pass that brings the trees", err, trees, out)
	}
	if out, _, err := fetch(before, "tree:0"); err == nil || !strings.Contains(out, "filter 'tree' not supported") {
		t.Errorf("the control, the cache's settings before tree:0, = %v: %s; want the remote error", err, out)
	}
}
