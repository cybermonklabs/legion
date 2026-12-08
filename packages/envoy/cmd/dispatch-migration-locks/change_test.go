package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func addedNames(migrations []pgmigrate.Migration) []string {
	names := make([]string, len(migrations))
	for i, m := range migrations {
		names[i] = m.Name
	}
	return names
}

// A head that adds no forward migration, only a rollback script and Go, makes the built check
// print the commits it compared and say that no forward migration was added, and pass, without
// resolving a release or opening a database: the database URL it is given names a port that
// refuses every connection, so any open of it would fail the run.
func TestAChangeThatAddsNoForwardMigrationSaysSoAndPasses(t *testing.T) {
	t.Parallel()
	r, commits := releaseFixture(t, files(
		migration("9_things.down.sql"), "drop table things;\n",
		"packages/envoy/internal/dispatch/api/later.go", "package api\n\nconst later = \"select * from things\"\n",
	))
	refused := "postgres://nobody@" + testport.Refused(t) + "/postgres?sslmode=disable&connect_timeout=5"
	code, output := runCheckCommand(t, r.dir, refused)
	if code != 0 {
		t.Fatalf("the check of a head that adds no forward migration exited %d, want 0:\n%s", code, output)
	}
	for _, want := range []string{
		"dispatch-migration-locks: head " + commits["HEAD"],
		"dispatch-migration-locks: base " + commits["base"],
		"no forward migration added",
		"dispatch-migration-locks: ok",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("the check's output lacks %q:\n%s", want, output)
		}
	}
	for _, absent := range []string{"newest release", "PostgreSQL", "setup ", "judge "} {
		if strings.Contains(output, absent) {
			t.Errorf("the check of a head that adds no forward migration went on to %q:\n%s", absent, output)
		}
	}
}

// A relative --repository names a directory below the command's working directory, resolved
// once: the built check, started in the fixture's parent directory with the fixture's own name,
// reads the fixture, prints its head, main and base, says that no forward migration was added, and
// passes without opening the database a refused port names.
func TestTheCommandAcceptsARelativeRepository(t *testing.T) {
	t.Parallel()
	r, commits := releaseFixture(t, files(migration("9_things.down.sql"), "drop table things;\n"))
	refused := "postgres://nobody@" + testport.Refused(t) + "/postgres?sslmode=disable&connect_timeout=5"
	relative := filepath.Base(r.dir)
	cmd := exec.Command(applyBinary(t), "check", "--database-url", refused, "--repository", relative)
	cmd.Dir = filepath.Dir(r.dir)
	process := cmdtest.Start(t, "dispatch-migration-locks check", cmd)
	process.WaitExit(t, "its check of the fixture repository by a relative path")
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the check of --repository %s in %s exited %d, want 0:\n%s", relative, cmd.Dir, code, output)
	}
	for _, want := range []string{
		"dispatch-migration-locks: head " + commits["HEAD"],
		"dispatch-migration-locks: origin/main " + commits["main"],
		"dispatch-migration-locks: base " + commits["base"],
		"no forward migration added",
		"dispatch-migration-locks: ok",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("the check of --repository %s lacks %q:\n%s", relative, want, output)
		}
	}
}

// The base is the merge base of HEAD and origin/main. On a pull request whose main moved on, it is
// the commit the branch left main at, not main's head, so a migration main added after it is not
// the change's. In a merge group built on the group ahead, it is still the merge base with main,
// not the group ahead (merge_group.base_sha), so the group judges every entry's added migration;
// either way the added migrations come back in version order, not in the order they were added.
func TestTheBaseIsTheMergeBaseWithMain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("pull request", func(t *testing.T) {
		t.Parallel()
		r, commits := releaseFixture(t, twoAddedMigrations...)
		ch, err := readChange(ctx, r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if ch.Base != commits["base"] || ch.Main != commits["main"] || ch.Head != commits["HEAD"] {
			t.Errorf("readChange = base %s, main %s, head %s; want base %s (the merge base), main %s, head %s",
				ch.Base, ch.Main, ch.Head, commits["base"], commits["main"], commits["HEAD"])
		}
		if want := []string{"20261207110000_gadgets.up.sql", "20261207120000_gadget_widgets.up.sql"}; !slices.Equal(addedNames(ch.Added), want) {
			t.Errorf("added = %v, want %v: in version order, and none of main's after the base", addedNames(ch.Added), want)
		}
	})

	t.Run("merge group", func(t *testing.T) {
		t.Parallel()
		r, commits := releaseFixture(t)
		r.git("checkout", "--quiet", "-b", "gh-readonly-queue/main/pr-2", commits["main"])
		ahead := r.change("the group ahead", map[string]string{migration("20261207100000_ahead.up.sql"): "create table ahead (id bigint);\n"})
		own := r.change("this group's entry", map[string]string{migration("20261207095000_own.up.sql"): "create table own (id bigint);\n"})
		ch, err := readChange(ctx, r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if ch.Base != commits["main"] || ch.Base == ahead || ch.Head != own {
			t.Errorf("readChange = base %s, head %s; want base %s, main's head, not the group ahead %s (merge_group.base_sha), and head %s",
				ch.Base, ch.Head, commits["main"], ahead, own)
		}
		if want := []string{"20261207095000_own.up.sql", "20261207100000_ahead.up.sql"}; !slices.Equal(addedNames(ch.Added), want) {
			t.Errorf("added = %v, want %v: every entry of the group, in version order", addedNames(ch.Added), want)
		}
	})
}

// The newest release is the commit scripts/build-dispatch-build.sh --previous-release --resolve
// prints: the newest legion-envoy-v* tag in the merge base's history, here the tag below the base,
// not the newer tag after the base on the head's branch, nor the newest tag on main after the base.
func TestTheNewestReleaseIsTheTagTheBuildScriptResolves(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r, commits := releaseFixture(t, twoAddedMigrations...)
	release, note, err := resolveRelease(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if tagged := r.git("rev-parse", "legion-envoy-v30.12.0^{commit}"); release != tagged || release != commits["release"] {
		t.Errorf("the release is %s, want %s, the commit of legion-envoy-v30.12.0, the newest tag below the base", release, tagged)
	}
	if !strings.Contains(note, "legion-envoy-v30.12.0") {
		t.Errorf("the script's note %q does not name the tag it chose", note)
	}
	// Both newer tags are real and newer, and neither is in the base's history.
	headTag, mainTag := r.git("rev-parse", "legion-envoy-v30.13.0^{commit}"), r.git("rev-parse", "legion-envoy-v30.14.0^{commit}")
	if headTag != commits["head1"] || mainTag != commits["main"] || release == headTag || release == mainTag {
		t.Errorf("tags after the base: v30.13.0 %s (want the head's first commit %s), v30.14.0 %s (want main %s); the release %s must be neither",
			headTag, commits["head1"], mainTag, commits["main"], release)
	}
}

// A real blobless clone fetches its missing blobs in one request, without changing bytes for
// export attributes, binary contents or repeated and out-of-order paths. A complete repository
// without any remote uses the same reader. A missing path still fails instead of shifting later
// contents into its place, and an unrelated promised blob stays missing.
func TestRepositoryReadsBlobsFromPartialClone(t *testing.T) {
	ctx := testwait.Context(t)
	origin := newFixtureRepo(t)
	fixture := files(
		".gitattributes", "ignored.sql export-ignore\nexported.sql export-subst\n",
		"present.sql", "already local\n",
		"first.sql", "select 1;\n",
		"ignored.sql", "export-ignore must not omit this\n",
		"exported.sql", "$Format:%H$\n",
		"dir/with space.sql", "line one\nline two\n",
		"dir/with[brackets].sql", "select 'literal path';\n",
		"binary.sql", "\x00\xff\r\nno final newline",
		"unrequested.sql", "leave this blob promised\n",
	)
	commit := origin.change("blob fixture", fixture)
	paths := []string{"binary.sql", "exported.sql", "present.sql", "first.sql", "ignored.sql", "first.sql", "dir/with[brackets].sql", "dir/with space.sql"}
	requireBytes := func(r repository) {
		t.Helper()
		got, err := r.blobs(ctx, commit, paths)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(paths) {
			t.Fatalf("read %d blobs, want %d", len(got), len(paths))
		}
		for i, p := range paths {
			if !bytes.Equal(got[i], []byte(fixture[p])) {
				t.Errorf("blob %d (%s) = %q, want %q", i, p, got[i], fixture[p])
			}
		}
	}
	requireBytes(repository{origin.dir})
	origin.git("config", "uploadpack.allowFilter", "true")
	origin.git("config", "uploadpack.allowAnySHA1InWant", "true")
	partial := &fixtureRepo{t: t, dir: t.TempDir()}
	remoteURL := (&url.URL{Scheme: "file", Path: origin.dir}).String()
	partial.git("clone", "--quiet", "--depth=1", "--filter=blob:none", "--no-checkout", remoteURL, ".")
	if got := partial.git("config", "--bool", "remote.origin.promisor"); got != "true" {
		t.Fatalf("clone's promisor setting = %q, want true", got)
	}
	oids := make(map[string]string, len(fixture))
	var allOIDs []string
	for p := range fixture {
		oids[p] = origin.git("rev-parse", commit+":"+p)
		allOIDs = append(allOIDs, oids[p])
	}
	// One requested blob is already present before the batched reader starts.
	partial.git("cat-file", "blob", oids["present.sql"])
	localTypes := func() map[string]string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", "cat-file", "--batch-check=%(objectname) %(objecttype)")
		cmd.Dir = partial.dir
		cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		cmd.Stdin = strings.NewReader(strings.Join(allOIDs, "\n") + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("read local object presence: %v: %s", err, out)
		}
		types := make(map[string]string, len(allOIDs))
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			oid, kind, ok := strings.Cut(line, " ")
			if !ok {
				t.Fatalf("local object presence answered %q", line)
			}
			types[oid] = kind
		}
		return types
	}
	before := localTypes()
	for p, oid := range oids {
		want := "missing"
		if p == "present.sql" {
			want = "blob"
		}
		if before[oid] != want {
			t.Fatalf("before the read, %s is %q, want %s", p, before[oid], want)
		}
	}
	trace := filepath.Join(t.TempDir(), "git-trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	requireBytes(repository{partial.dir})
	after := localTypes()
	for _, p := range paths {
		if after[oids[p]] != "blob" {
			t.Errorf("requested %s is still %q after the read", p, after[oids[p]])
		}
	}
	for _, p := range []string{".gitattributes", "unrequested.sql"} {
		if after[oids[p]] != "missing" {
			t.Errorf("unrequested %s is %q after the read, want missing", p, after[oids[p]])
		}
	}
	missing := "absent.sql"
	got, err := (repository{partial.dir}).blobs(ctx, commit, []string{paths[0], missing, paths[1]})
	if err == nil || got != nil || !strings.Contains(err.Error(), "read "+missing+" at "+commit) || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing path read = %q, %v; want no contents and an error naming %s at %s", got, err, missing, commit)
	}
	if _, err := (repository{partial.dir}).blobs(ctx, commit, []string{"line\nbreak.sql"}); err == nil || !strings.Contains(err.Error(), "a path with a line break") {
		t.Errorf("line-break path read = %v, want the batch protocol refusal", err)
	}
	events, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	fetches := 0
	for line := range bytes.SplitSeq(bytes.TrimSpace(events), []byte("\n")) {
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatalf("decode Git trace event: %v", err)
		}
		if event.Event == "start" && slices.Contains(event.Argv, "fetch") {
			fetches++
		}
	}
	if fetches != 1 {
		t.Errorf("the partial-clone reads started %d fetch processes, want one for the six missing requested blobs", fetches)
	}
}
