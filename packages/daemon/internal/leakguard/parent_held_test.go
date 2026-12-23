package leakguard

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

const (
	forkDestinationURL = "https://github.com/outside-author/sample-project.git"
	forkParentURL      = "https://github.com/acme/sample-project.git"
	forkLibraryURL     = "https://github.com/outside-org/sample-library.git"
	publicForkCapture  = "fork-of-a-served-repository.http"
	forkReadToken      = "invented-fork-read-token"
)

// forkHarness holds the real repositories and the local stand-ins that a fork push reads.
type forkHarness struct {
	fixture fixturegit.Runner
	git     string
	root    string
	bin     string
	tmp     string
	clone   string
	fork    string
	parent  string
	library string
	base    string
}

// newForkHarness starts the fork fixture in GitHub's object format.
func newForkHarness(t *testing.T) *forkHarness {
	t.Helper()
	return newForkHarnessFormat(t, "sha1")
}

// newForkHarnessFormat starts all three bare repositories and the clone at a clean shared commit.
// The parent's upload pack accepts filters and reachable object IDs as GitHub's does.
func newForkHarnessFormat(t *testing.T, format string) *forkHarness {
	t.Helper()
	root := t.TempDir()
	h := &forkHarness{
		fixture: fixturegit.Isolated(t, t.TempDir()).With("GIT_DEFAULT_HASH=" + format),
		git:     fixturegit.CompiledGit(t),
		root:    root,
		bin:     filepath.Join(root, "bin"),
		tmp:     filepath.Join(root, "scratch"),
		clone:   filepath.Join(root, "clone"),
		fork:    filepath.Join(root, "fork.git"),
		parent:  filepath.Join(root, "parent.git"),
		library: filepath.Join(root, "library.git"),
	}
	for _, dir := range []string{h.bin, h.tmp, filepath.Join(root, "git-calls"), filepath.Join(root, "curl-calls")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.run(root, fixturegit.InitWorkTree(h.clone, "main")[1:]...)
	// Each repository is pinned before the first commit in it or push into it: a test walks the
	// clone's .git/objects (cloneState), where an unpinned commit's detached maintenance makes and
	// removes objects/maintenance.lock under it (noAutoMaintenance).
	noAutoMaintenance(h.fixture, h.git, h.clone)
	h.base = h.commit(t, h.clone, "base.md", "the shared base\n")
	for _, bare := range []string{h.fork, h.parent, h.library} {
		h.run(root, fixturegit.InitBare(bare, "main")[1:]...)
		noAutoMaintenance(h.fixture, h.git, bare)
		h.run(h.clone, "push", "--quiet", bare, "main")
	}
	h.run(h.parent, "config", "uploadpack.allowFilter", "true")
	h.run(h.parent, "config", "uploadpack.allowReachableSHA1InWant", "true")
	h.stubGit(t, "", "")
	h.stubCurl(t, readForkCapture(t, publicForkCapture), "")
	return h
}

// run uses real Git to build or inspect the fixture without recording a call by the guard.
func (h *forkHarness) run(dir string, args ...string) string {
	return h.fixture.Run(dir, append([]string{h.git}, args...)...)
}

// commit adds one file so a refusal can distinguish this commit's added line from others.
func (h *forkHarness) commit(t *testing.T, repo, name, line string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	h.run(repo, "add", "--", name)
	h.run(repo, "commit", "--quiet", "-m", "add "+name)
	return h.run(repo, "rev-parse", "HEAD")
}

// advanceParent moves the parent's main in a separate worktree and proves the clone lacks the new tip.
func (h *forkHarness) advanceParent(t *testing.T, name, line string) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "parent-work")
	h.run(h.root, "clone", "--quiet", "--no-local", "--no-tags", h.parent, work)
	noAutoMaintenance(h.fixture, h.git, work)
	tip := h.commit(t, work, name, line)
	h.run(work, "push", "--quiet", "origin", "main")
	if out, err := h.fixture.Try(h.clone, h.git, "cat-file", "-t", tip); err == nil {
		t.Fatalf("the clone has the parent's new tip %s: %s", tip, out)
	}
	return tip
}

// options gives the guard only the fixture's rules, programs, public visibility and invented token.
// Callers may amend the options before making their guard.
func (h *forkHarness) options(t *testing.T) Options {
	t.Helper()
	return Options{
		Env:        withRules(t, h.fixture.With(pathWith(h.bin), "TMPDIR="+h.tmp, "GH_TOKEN="+forkReadToken).Env),
		Check:      leakguardtest.Write(t, t.TempDir(), passes),
		Visibility: answers(Public, nil),
		Curl:       filepath.Join(h.bin, "curl"),
	}
}

// request pushes the clone's current branch to a new ref at the fork, with no remote SHA to exclude.
func (h *forkHarness) request() PushRequest {
	head := h.run(h.clone, "rev-parse", "HEAD")
	return PushRequest{Dir: h.clone, Remote: "origin", URL: forkDestinationURL, Updates: []Update{{
		LocalRef: h.run(h.clone, "symbolic-ref", "HEAD"), LocalSHA: head,
		RemoteRef: "refs/heads/probe", RemoteSHA: strings.Repeat("0", len(head)),
	}}}
}

// forkFileURL names a bare repository for real Git's upload pack, with URL metacharacters escaped.
func forkFileURL(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// readForkCapture reads a response verbatim. The curl stand-in prints those bytes, including CRLF.
func readForkCapture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "fork-read", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// recordForkCall stores each invocation separately so another call cannot overwrite its argv,
// directory or environment. The HOME listing survives removal of the temporary HOME.
func recordForkCall(dir string) string {
	return `set -e
record=$(mktemp -d ` + shQuote(filepath.Join(dir, "call.XXXXXXXX")) + `)
printf '%s\0' "$0" "$@" > "$record/argv"
pwd -P > "$record/dir"
env -0 > "$record/env"
if [[ -n $HOME && -d $HOME ]]; then printf 'yes'; fi > "$record/home-exists"
(
    shopt -s nullglob dotglob
    entries=("${HOME:-/dev/null}/"*)
    if ((${#entries[@]})); then printf '%s\0' "${entries[@]}"; fi
) > "$record/home-entries"
`
}

// stubGit replaces the git stand-in. before runs after recording, with the original arguments,
// the subcommand in $verb and the scratch path in $git_dir. afterFetch runs after recording the
// scratch's object types and whether it has an alternates file. A row can exit, exec a sleeper,
// or inspect the paths in either fragment.
func (h *forkHarness) stubGit(t *testing.T, before, afterFetch string) {
	t.Helper()
	script := "#!/usr/bin/env bash\n" + recordForkCall(filepath.Join(h.root, "git-calls")) + `
verb= git_dir= skip= next_git_dir=
for arg; do
    if [[ $skip ]]; then skip=; continue; fi
    if [[ $next_git_dir ]]; then git_dir=$arg; next_git_dir=; continue; fi
    case "$arg" in
        -c|-C) skip=1 ;;
        --git-dir=*) git_dir=${arg#--git-dir=} ;;
        --git-dir) next_git_dir=1 ;;
        -*) ;;
        *) verb=$arg; break ;;
    esac
done
has_arg() {
    local want=$1 arg
    shift
    for arg; do
        if [[ $arg == "$want" ]]; then return 0; fi
    done
    return 1
}
input=/dev/null
: > "$record/stdin"
if [[ $verb == fetch || $verb == rev-list || $verb == cat-file ]]; then
    for arg; do
        if [[ $arg == --stdin || ($verb == cat-file && $arg == --batch-check*) ]]; then
            input=$record/stdin
            cat > "$input"
            break
        fi
    done
fi
` + before + "\n" +
		"real_git=" + shQuote(h.git) + "\n" +
		"destination=" + shQuote(forkDestinationURL) + "\n" +
		"parent=" + shQuote(forkParentURL) + "\n" +
		"library=" + shQuote(forkLibraryURL) + "\n" +
		"fork_file=" + shQuote(forkFileURL(h.fork)) + "\n" +
		"parent_file=" + shQuote(forkFileURL(h.parent)) + "\n" +
		"library_file=" + shQuote(forkFileURL(h.library)) + `
args=()
for arg; do
    arg=${arg//"$destination"/"$fork_file"}
    arg=${arg//"$parent"/"$parent_file"}
    arg=${arg//"$library"/"$library_file"}
    args+=("$arg")
done
export GIT_ALLOW_PROTOCOL=file
if [[ $verb != fetch ]]; then
    if [[ $input == /dev/null ]]; then exec "$real_git" "${args[@]}"; fi
    exec "$real_git" "${args[@]}" < "$input"
fi
status=0
if [[ $input == /dev/null ]]; then
    "$real_git" "${args[@]}" || status=$?
else
    "$real_git" "${args[@]}" < "$input" || status=$?
fi
if [[ $git_dir && -e $git_dir/objects/info/alternates ]]; then printf 'yes'; fi > "$record/alternates-exists"
if [[ $git_dir && -d $git_dir/objects ]]; then
    shopt -s nullglob
    for idx in "$git_dir"/objects/pack/*.idx; do
        "$real_git" verify-pack -v "$idx" > "$record/pack"
        while read -r oid type rest; do
            if [[ ${#oid} == 40 && $oid != *[!0-9a-f]* ]]; then printf '%s\n' "$type"; fi
        done < "$record/pack"
    done > "$record/object-types"
    for obj in "$git_dir"/objects/??/*; do
        dir=${obj%/*}
        GIT_NO_LAZY_FETCH=1 "$real_git" --git-dir="$git_dir" cat-file -t "${dir##*/}${obj##*/}"
    done >> "$record/object-types"
fi
` + afterFetch + "\nexit \"$status\"\n"
	if err := testexec.WriteFile(filepath.Join(h.bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// stubCurl replaces the curl stand-in. The optional hook runs after capturing stdin and before
// printing answer, so a case can return its own status or stop at the guard's deadline.
func (h *forkHarness) stubCurl(t *testing.T, answer []byte, hook string) {
	t.Helper()
	body := filepath.Join(h.root, "curl-answer.http")
	if err := os.WriteFile(body, answer, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/usr/bin/env bash\n" + recordForkCall(filepath.Join(h.root, "curl-calls")) +
		"cat > \"$record/stdin\"\n" + hook + "\nexec cat " + shQuote(body) + "\n"
	if err := testexec.WriteFile(filepath.Join(h.bin, "curl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// forkCall is a stand-in invocation before URL rewriting. Argv includes argv[0].
// Stdin is recorded for curl, fetch and rev-list with --stdin, and cat-file with --batch-check.
type forkCall struct {
	Argv        []string
	Dir         string
	Env         map[string]string
	HomeExists  bool
	HomeEntries []string
	Stdin       string
	record      string
}

// calls reads either stand-in's records ("git" or "curl"). The records have no order guarantee.
func (h *forkHarness) calls(t *testing.T, program string) []forkCall {
	t.Helper()
	dir := filepath.Join(h.root, program+"-calls")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	calls := make([]forkCall, 0, len(entries))
	for _, entry := range entries {
		record := filepath.Join(dir, entry.Name())
		read := func(name string) string {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(record, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		env := map[string]string{}
		for _, e := range forkNULFields(read("env")) {
			key, value, _ := strings.Cut(e, "=")
			env[key] = value
		}
		calls = append(calls, forkCall{
			Argv: forkNULFields(read("argv")), Dir: strings.TrimSuffix(read("dir"), "\n"), Env: env,
			HomeExists:  read("home-exists") == "yes",
			HomeEntries: forkNULFields(read("home-entries")), Stdin: read("stdin"), record: record,
		})
	}
	return calls
}

// forkNULFields removes the closing delimiter without losing empty arguments in a recorded argv.
func forkNULFields(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00")
}

// objectTypes reads the inventory of objects the fetch wrote to the scratch's packs and loose files.
// The inventory verifies what the scratch stores, even if it is ever configured with an alternate.
func (call forkCall) objectTypes(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(call.record, "object-types"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// hasAlternates reports whether the scratch had an alternates file after the fetch.
func (call forkCall) hasAlternates(t *testing.T) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(call.record, "alternates-exists"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data) == "yes"
}

// publishParentMain makes the clone's current history public through the parent's main alone.
// It returns the next parent commit, which the clone cannot use without a fetch.
func (h *forkHarness) publishParentMain(t *testing.T) string {
	t.Helper()
	h.run(h.clone, "push", "--quiet", h.parent, "HEAD:refs/heads/main")
	return h.advanceParent(t, "parent-tip.md", "the parent's new tip names "+leakguardtest.RulesHost+"\n")
}

// TestAPushToAForkCountsWhatItsPublicParentsTipsReachAsHeld checks an annotated tag, a missing
// main tip, and the union of destination and parent history. A line in the push itself still refuses it.
func TestAPushToAForkCountsWhatItsPublicParentsTipsReachAsHeld(t *testing.T) {
	t.Parallel()
	const host = leakguardtest.RulesHost
	t.Run("a tag of the parent that the clone has", func(t *testing.T) {
		t.Parallel()
		h := newForkHarness(t)
		h.commit(t, h.clone, "parent-tag.md", "the parent's tag names "+host+"\n")
		h.run(h.clone, "tag", "--annotate", "--message", "a parent release", "v1")
		h.run(h.clone, "push", "--quiet", h.parent, "refs/tags/v1")
		h.commit(t, h.clone, "push.md", "a clean line\n")
		wantReport(t, New(h.options(t)).Push(bound(t), h.request()))
	})
	t.Run("the parent's main that the clone lacks", func(t *testing.T) {
		t.Parallel()
		h := newForkHarness(t)
		h.commit(t, h.clone, "parent-ancestor.md", "the parent's earlier commit names "+host+"\n")
		h.commit(t, h.clone, "parent-base.md", "the parent's push base names "+host+"\n")
		h.publishParentMain(t)
		h.commit(t, h.clone, "push.md", "a clean line\n")
		wantReport(t, New(h.options(t)).Push(bound(t), h.request()))
	})
	t.Run("a commit the destination holds and one the parent holds", func(t *testing.T) {
		t.Parallel()
		h := newForkHarness(t)
		destination := h.commit(t, h.clone, "destination.md", "the destination's main names "+host+"\n")
		h.run(h.clone, "push", "--quiet", h.fork, "main")
		h.run(h.clone, "switch", "--quiet", "-c", "parent-side", h.base)
		parent := h.commit(t, h.clone, "parent-side.md", "the parent's main names "+host+"\n")
		h.run(h.clone, "push", "--quiet", h.parent, "HEAD:refs/heads/main")
		h.run(h.clone, "switch", "--quiet", "main")
		h.run(h.clone, "merge", "--quiet", "--no-ff", "--message", "merge the two public histories", "parent-side")
		req := h.request()
		if err := New(h.options(t)).Push(bound(t), req); err != nil {
			t.Fatalf("got %v, want the push to pass", err)
		}
		var walks []forkCall
		for _, call := range h.calls(t, "git") {
			if slices.Contains(call.Argv, "rev-list") {
				walks = append(walks, call)
			}
		}
		if len(walks) != 1 {
			t.Fatalf("got %d rev-list calls, want one walk", len(walks))
		}
		for _, revision := range []string{req.Updates[0].LocalSHA, "^" + destination, "^" + parent} {
			if !slices.Contains(strings.Fields(walks[0].Stdin), revision) {
				t.Errorf("the walk got stdin %q, want revision %s", walks[0].Stdin, revision)
			}
		}
	})
	t.Run("the push's own commit with a refused line", func(t *testing.T) {
		t.Parallel()
		h := newForkHarness(t)
		h.commit(t, h.clone, "parent-side.md", "the parent's main names "+host+"\n")
		h.run(h.clone, "push", "--quiet", h.parent, "main")
		h.run(h.clone, "switch", "--quiet", "-c", "push-side", h.base)
		line := "the push's own commit names " + host
		h.commit(t, h.clone, "push.md", line+"\n")
		refused := refusal(t, New(h.options(t)).Push(bound(t), h.request()))
		want := leakguardtest.ReportLine("push.md", leakguardtest.RulesHostClass, host, 1, line)
		if !slices.Equal(refused.Lines, []string{want}) {
			t.Errorf("the report is %q, want only %q", refused.Lines, want)
		}
	})
}

// TestTheParentsMissingTipsAreFetchedAsCommitsOnly checks that the fetch requests commits only
// and uses neither an alternate nor negotiation tips. The scratch stores commits, not trees or blobs.
func TestTheParentsMissingTipsAreFetchedAsCommitsOnly(t *testing.T) {
	t.Parallel()
	h := newForkHarness(t)
	h.commit(t, h.clone, "parent-base.md", "the parent's push base names "+leakguardtest.RulesHost+"\n")
	tip := h.publishParentMain(t)
	h.commit(t, h.clone, "push.md", "a clean line\n")
	err := New(h.options(t)).Push(bound(t), h.request())
	var fetches []forkCall
	for _, call := range h.calls(t, "git") {
		if slices.Contains(call.Argv, "fetch") {
			fetches = append(fetches, call)
		}
	}
	if len(fetches) != 1 {
		t.Fatalf("got %d fetches of the missing parent tip %s, want one; push: %v", len(fetches), tip, err)
	}
	fetch := fetches[0]
	if !slices.Contains(fetch.Argv, "--filter=tree:0") {
		t.Errorf("fetch argv %q lacks --filter=tree:0", fetch.Argv)
	}
	if fetch.hasAlternates(t) {
		t.Error("the scratch has objects/info/alternates after the fetch")
	}
	for _, arg := range fetch.Argv {
		if strings.HasPrefix(arg, "--negotiation-tip") {
			t.Errorf("fetch argv includes %q, want no --negotiation-tip argument", arg)
		}
	}
	if _, ok := fetch.Env["GIT_ALTERNATE_OBJECT_DIRECTORIES"]; ok {
		t.Error("the fetch environment includes GIT_ALTERNATE_OBJECT_DIRECTORIES")
	}
	kinds := fetch.objectTypes(t)
	if len(kinds) == 0 || slices.ContainsFunc(kinds, func(kind string) bool { return kind != "commit" }) {
		t.Errorf("the scratch stores object types %q, want at least one commit and no other object types", kinds)
	}
	wantReport(t, err)
}
