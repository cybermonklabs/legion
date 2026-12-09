package collect

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// localGitCannotRead is the answer of an immutable file that local git cannot read (readSource):
// the file is unreadable, with no content and no blob, and no read of GitHub stands in for it.
const localGitCannotRead = "local git cannot read this immutable file; no network read was allowed"

// The revisions the source facts name that no clone given holds: sourceLacked, the head of a pull
// request whose run the facts hold, sourceCalled, the revision of a workflow that run calls from a
// repository no clone is given for, sourceOffBase, a tip of a branch that is not the base branch,
// and sourceForked, a tip of the base branch of another repository.
var (
	sourceLacked  = strings.Repeat("c", 40)
	sourceCalled  = strings.Repeat("e", 40)
	sourceOffBase = strings.Repeat("d", 40)
	sourceForked  = strings.Repeat("8", 40)
)

// sourceClone is a clone of acme/repo-1 whose main branch holds two commits: a, where the workflow
// ci.yml and CODEOWNERS stand beside a Makefile and a local action, which are no source file, and
// b, the clone's HEAD, which changes ci.yml and CODEOWNERS and adds the workflow nightly.yml. files
// is what the test wrote at each commit, by path, and run the test's own git, which reads the
// clone apart from the collector's.
type sourceClone struct {
	dir   string
	a, b  string
	files map[string]map[string]string
	run   fixturegit.Runner
}

// newSourceClone builds the clone in a directory of the test's.
func newSourceClone(t *testing.T) *sourceClone {
	t.Helper()
	s := &sourceClone{dir: filepath.Join(t.TempDir(), "repo-1"), files: map[string]map[string]string{}}
	s.run = fixturegit.Isolated(t, t.TempDir()).With("GIT_AUTHOR_DATE=2001-03-05T09:00:00Z", "GIT_COMMITTER_DATE=2001-03-05T09:00:00Z")
	s.run.Run("", fixturegit.InitWorkTree(s.dir, "main")...)
	commit := func(message string, files map[string]string) string {
		t.Helper()
		for name, text := range files {
			file := filepath.Join(s.dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		s.run.Run(s.dir, "git", "add", "--all")
		s.run.Run(s.dir, "git", "commit", "--quiet", "--message", message)
		sha := strings.TrimSpace(s.run.Out(s.dir, "git", "rev-parse", "HEAD"))
		s.files[sha] = files
		return sha
	}
	s.a = commit("a", map[string]string{".github/workflows/ci.yml": "name: ci at a\n", ".github/CODEOWNERS": "* @owner-a\n",
		".github/actions/setup/action.yml": "name: setup\n", "Makefile": "all:\n"})
	s.b = commit("b", map[string]string{".github/workflows/ci.yml": "name: ci at b\n", ".github/CODEOWNERS": "* @owner-b\n",
		".github/workflows/nightly.yml": "name: nightly at b\n"})
	return s
}

// sourceManifest is the raw manifest of the fixtures' window: its inputs' reach is [09:00, 13:30).
func sourceManifest(t *testing.T) raw.RawManifest {
	t.Helper()
	return raw.RawManifest{Project: "ACME", From: at(t, fixtureFrom), To: at(t, fixtureTo),
		Before: window.Duration(fixtureBefore), After: window.Duration(fixtureAfter)}
}

// sourceRun is a completed run of the CI workflow at path on revision, made by event on branch.
func sourceRun(t *testing.T, id int64, event, branch, path, revision, created, started string) raw.Run {
	t.Helper()
	return raw.Run{ID: id, Name: "CI", Event: event, HeadBranch: branch, HeadSHA: revision, Status: "completed", Conclusion: "success",
		Attempt: 1, Created: at(t, created), Started: at(t, started), Updated: at(t, started), Path: path}
}

// facts is the capacity facts `capacity inputs` reads of a raw directory of the fixtures' window,
// as raw.ReadCapacity gives them, with held the sources the directory holds of acme/repo-1. Of
// acme/repo-1, a project repository whose candidate revision the collection did not record:
//
//   - a push run of ci.yml at a, which calls a workflow of other/lib, a repository no clone is
//     given for, and names two more called workflows, one by a path out of .github/workflows and
//     one at the revision HEAD;
//   - a pull_request run of ci.yml at a head no clone holds, of #7 on a and of #8 on a base its
//     record names as main, created before the base branch moved from a to b and started after;
//   - a push run of nightly.yml at a, which a does not hold;
//   - runs whose path is no source file (a traversal out of .github/workflows, a file of the
//     repository's root, a local action, an absolute path, one holding ':' and one written with
//     backslashes, and one that is not clean) and runs whose revision is no immutable one (a
//     branch, HEAD, an abbreviated or upper-case sha, the all-zero sha and none at all);
//   - the base branch's move from a to b, a move of another branch and a move of another
//     repository's base branch;
//   - #7 on a, and #8, whose base the record does not name.
//
// Beside it, acme/occupancy is read for occupancy alone, and other/repo-2 holds a pull request
// the window read and no capacity fact; no clone is given for either.
func (s *sourceClone) facts(t *testing.T, held ...raw.SourceFile) raw.CapacityFacts {
	t.Helper()
	manifest := sourceManifest(t)
	reach, end := manifest.From.Add(-fixtureBefore), manifest.To.Add(fixtureAfter)
	push := func(id int64, path, revision string) raw.Run {
		return sourceRun(t, id, "push", "main", path, revision, "2001-03-05T10:10:00Z", "2001-03-05T10:11:00Z")
	}
	calling := push(101, ".github/workflows/ci.yml@refs/heads/main", s.a)
	calling.ReferencedWorkflows = []raw.ReferencedWorkflow{
		{Path: "other/lib/.github/workflows/reusable.yml@refs/tags/v1", Ref: "refs/tags/v1", SHA: sourceCalled},
		{Path: "acme/repo-1/.github/workflows/../../Makefile@refs/heads/main", Ref: "refs/heads/main", SHA: s.a},
		{Path: "acme/repo-1/.github/workflows/ci.yml@refs/heads/main", Ref: "refs/heads/main", SHA: "HEAD"},
	}
	pull := sourceRun(t, 102, "pull_request", "feature", ".github/workflows/ci.yml", sourceLacked, "2001-03-05T10:50:00Z", "2001-03-05T11:05:00Z")
	pull.PullRequests = []int{7}
	pull.PullRequestRefs = []raw.RunPullRequest{
		{Number: 7, Head: raw.RunRef{SHA: sourceLacked, Ref: "feature"}, Base: raw.RunRef{SHA: s.a, Ref: "main"}},
		{Number: 8, Head: raw.RunRef{SHA: sourceLacked, Ref: "feature"}, Base: raw.RunRef{SHA: "main", Ref: "main"}},
	}
	runs := []raw.Run{calling, pull, push(103, ".github/workflows/nightly.yml", s.a)}
	for i, unasked := range []struct{ path, revision string }{
		{".github/workflows/../../Makefile", s.a},
		{"Makefile", s.a},
		{".github/actions/setup/action.yml", s.a},
		{"/.github/workflows/ci.yml", s.a},
		{".github/workflows/ci.yml:Makefile", s.a},
		{`.github\workflows\ci.yml`, s.a},
		{".github/workflows/./ci.yml", s.a},
		{".github/workflows/ci.yml", "main"},
		{".github/workflows/ci.yml", "HEAD"},
		{".github/workflows/ci.yml", s.a[:12]},
		{".github/workflows/ci.yml", strings.ToUpper(s.a)},
		{".github/workflows/ci.yml", strings.Repeat("0", 40)},
		{".github/workflows/ci.yml", ""},
	} {
		runs = append(runs, push(int64(200+i), unasked.path, unasked.revision))
	}
	project := &raw.CapacityRepository{DefaultBranch: "main", Runs: runs, Sources: held}
	project.Coverage = &raw.CapacityCoverage{Repository: "acme/repo-1", From: reach, End: end, ReadAt: end}
	project.Activity = []raw.Activity{
		{ID: 1, Before: s.a, After: s.b, Ref: "refs/heads/main", At: at(t, "2001-03-05T11:00:00Z"), Type: "push", SourceRepository: "acme/repo-1"},
		{ID: 2, Before: s.a, After: sourceOffBase, Ref: "refs/heads/feature", At: at(t, "2001-03-05T11:01:00Z"), Type: "push", SourceRepository: "acme/repo-1"},
		{ID: 3, Before: s.a, After: sourceForked, Ref: "refs/heads/main", At: at(t, "2001-03-05T11:02:00Z"), Type: "push", SourceRepository: "other/fork"},
	}
	project.Pulls = map[int]raw.PullRequest{
		7: {Number: 7, BaseRef: "main", BaseSHA: s.a, HeadRef: "feature", HeadSHA: sourceLacked},
		8: {Number: 8, BaseRef: "main", HeadRef: "feature", HeadSHA: sourceLacked},
	}
	project.Workflows = []raw.Workflow{{ID: 1, Name: "CI", Path: ".github/workflows/ci.yml"}}
	occupancy := &raw.CapacityRepository{Runs: []raw.Run{push(301, ".github/workflows/ci.yml", s.a)}}
	occupancy.Coverage = &raw.CapacityCoverage{Repository: "acme/occupancy", From: reach, End: end, ReadAt: end, OccupancyOnly: true}
	native := &raw.CapacityRepository{Pulls: map[int]raw.PullRequest{fixtureOtherPull: {Number: fixtureOtherPull, BaseRef: "main", BaseSHA: fixtureOtherBase}}}
	return raw.CapacityFacts{Manifest: manifest,
		Repositories: map[string]*raw.CapacityRepository{"acme/repo-1": project, "acme/occupancy": occupancy, "other/repo-2": native}}
}

// unreadableSource is the answer of a file local git cannot read, as LocalCapacitySources and
// readSource give it, read at no moment yet.
func unreadableSource(repository, revision, path string) raw.SourceFile {
	return raw.SourceFile{Repository: repository, Revision: revision, Path: path, Source: "unreadable", Unavailable: localGitCannotRead}
}

// describeSource is the source file as a failure names it.
func describeSource(f raw.SourceFile) string {
	content := "no content"
	if f.Content != nil {
		content = "content " + strconv.Quote(*f.Content)
	}
	return fmt.Sprintf("%s@%s:%s from %q, blob %q, %s, unavailable %q, read at %s", f.Repository, f.Revision, f.Path, f.Source,
		f.BlobSHA, content, f.Unavailable, f.ReadAt.Format(time.RFC3339Nano))
}

// readSources is the sources LocalCapacitySources left, sorted by repository, revision and path:
// each is held to the rules a raw directory holds a source file to (raw.SourceFile.Validate), and
// each one it read, whose read time is not heldAt, to a read time in [start, finish], which is
// then taken off, so the reading compares whole with one written out by hand.
func readSources(t *testing.T, files []raw.SourceFile, heldAt, start, finish time.Time) []raw.SourceFile {
	t.Helper()
	read := make([]raw.SourceFile, 0, len(files))
	for _, file := range files {
		if err := file.Validate(); err != nil {
			t.Errorf("%s is no source file a raw directory holds: %v", describeSource(file), err)
		}
		if !file.ReadAt.Equal(heldAt) {
			if file.ReadAt.Before(start) || file.ReadAt.After(finish) {
				t.Errorf("%s was read outside the call, which ran from %s to %s", describeSource(file),
					start.Format(time.RFC3339Nano), finish.Format(time.RFC3339Nano))
			}
			file.ReadAt = time.Time{}
		}
		read = append(read, file)
	}
	sortSources(read)
	return read
}

// sortSources sorts files by repository, revision and path.
func sortSources(files []raw.SourceFile) {
	slices.SortStableFunc(files, func(a, b raw.SourceFile) int {
		return strings.Compare(a.Repository+"\x00"+a.Revision+"\x00"+a.Path, b.Repository+"\x00"+b.Revision+"\x00"+b.Path)
	})
}

// requireSources fails the test unless got is want, each named on its own line.
func requireSources(t *testing.T, got, want []raw.SourceFile) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	describe := func(files []raw.SourceFile) string {
		lines := make([]string, 0, len(files))
		for _, file := range files {
			lines = append(lines, "  "+describeSource(file))
		}
		return strings.Join(lines, "\n")
	}
	t.Errorf("the sources are\n%s\nwant\n%s", describe(got), describe(want))
}

// `capacity inputs` reads the candidate definitions of each project repository from the clone it
// is given, with the collector's git, which reaches no remote, and no read of GitHub at all. Of a
// project repository whose candidate revision the collection did not record, the candidate is the
// clone's HEAD, b, and the sources are the files a selection reads: the workflow of each run at its
// own revision, at each base its pull requests record and at each tip the base branch moved
// between the run's creation and its start, CODEOWNERS at each base and each tip the base branch
// held in the inputs' reach, and every workflow of the candidate's tree. Each file the clone holds
// is its exact bytes, with git's own blob id of them and the source git; a file of a commit that
// lacks it, a file of a commit the clone lacks and a file of a repository no clone is given for
// are each unreadable, with no content, no blob and the answer that no network read was allowed,
// never an empty or absent file. A path that is no workflow or CODEOWNERS file of the repository,
// and a revision that is no whole commit id, are asked for by no source, and a source the
// directory holds already is not read again. Nothing else of the facts changes, a repository read
// for occupancy alone and one with no capacity facts need no clone, and the clone's refs and
// working tree are as they were. A project repository with no clone and a clone whose HEAD names
// no commit fail the call with what is missing; a candidate revision the collection recorded stays
// the candidate though the clone does not hold it, and each file of it is unreadable.
func TestLocalCapacitySourcesReadsImmutableGitFilesOffline(t *testing.T) {
	t.Parallel()
	s := newSourceClone(t)
	// The clone is as the facts expect, read with the test's own git: b is its HEAD, a holds no
	// nightly.yml, and sourceLacked is no commit of it.
	if head := strings.TrimSpace(s.run.Out(s.dir, "git", "rev-parse", "HEAD")); head != s.b {
		t.Fatalf("the clone's HEAD is %s, want b, %s", head, s.b)
	}
	if _, err := s.run.Try(s.dir, "git", "cat-file", "-e", s.a+":.github/workflows/nightly.yml"); err == nil {
		t.Fatalf("a, %s, holds .github/workflows/nightly.yml, which this test reads as a file a commit lacks", s.a)
	}
	if _, err := s.run.Try(s.dir, "git", "cat-file", "-e", sourceLacked+"^{commit}"); err == nil {
		t.Fatalf("the clone holds %s, which this test reads as a commit the clone lacks", sourceLacked)
	}
	gitSource := func(revision, path string) raw.SourceFile {
		content, written := s.files[revision][path]
		if !written {
			t.Fatalf("the test wrote no %s at %s", path, revision)
		}
		blob := strings.TrimSpace(s.run.Out(s.dir, "git", "rev-parse", revision+":"+path))
		return raw.SourceFile{Repository: "acme/repo-1", Revision: revision, Path: path, BlobSHA: blob, Content: &content, Source: "git"}
	}
	held := gitSource(s.b, ".github/CODEOWNERS")
	held.ReadAt = at(t, "2001-03-05T13:30:00Z")
	refs := cloneObjects(t, s.dir)
	gitDirs := map[string]string{"acme/repo-1": s.dir}

	facts := s.facts(t, held)
	start := time.Now().UTC()
	if err := LocalCapacitySources(context.Background(), &facts, gitDirs); err != nil {
		t.Fatalf("LocalCapacitySources: %v", err)
	}
	finish := time.Now().UTC()
	project := facts.Repositories["acme/repo-1"]
	if project == nil || project.Coverage == nil || project.Coverage.CandidateRevision != s.b {
		t.Fatalf("acme/repo-1 of the facts is %+v, want its candidate revision the clone's HEAD, b, %s", project, s.b)
	}
	want := []raw.SourceFile{
		held,
		gitSource(s.a, ".github/CODEOWNERS"),
		gitSource(s.a, ".github/workflows/ci.yml"),
		unreadableSource("acme/repo-1", s.a, ".github/workflows/nightly.yml"),
		gitSource(s.b, ".github/workflows/ci.yml"),
		gitSource(s.b, ".github/workflows/nightly.yml"),
		unreadableSource("acme/repo-1", sourceLacked, ".github/workflows/ci.yml"),
		unreadableSource("other/lib", sourceCalled, ".github/workflows/reusable.yml"),
	}
	sortSources(want)
	requireSources(t, readSources(t, project.Sources, held.ReadAt, start, finish), want)
	unchanged := s.facts(t, held)
	unchanged.Repositories["acme/repo-1"].Coverage.CandidateRevision = s.b
	project.Sources, unchanged.Repositories["acme/repo-1"].Sources = nil, nil
	if !reflect.DeepEqual(facts, unchanged) {
		t.Errorf("LocalCapacitySources changed the facts beyond the sources it adds and the candidate revision it takes:\n"+
			"  %+v\nwant\n  %+v", facts, unchanged)
	}
	if after := cloneObjects(t, s.dir); !slices.Equal(after, refs) {
		t.Errorf("the clone's refs are %v after LocalCapacitySources and were %v before", after, refs)
	}
	if status := s.run.Out(s.dir, "git", "status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Errorf("LocalCapacitySources changed the clone's working tree:\n%s", status)
	}

	// A candidate revision the collection recorded is the candidate, though the clone does not
	// hold it: the workflows of its tree are those the raw directory's workflow listing names, of
	// which a path that is no workflow file asks for nothing, and each file is unreadable.
	t.Run("a recorded candidate revision the clone lacks", func(t *testing.T) {
		lacking := func() raw.CapacityFacts {
			r := &raw.CapacityRepository{DefaultBranch: "main"}
			r.Coverage = &raw.CapacityCoverage{Repository: "acme/repo-1", CandidateRevision: sourceLacked}
			r.Workflows = []raw.Workflow{{ID: 1, Name: "CI", Path: ".github/workflows/ci.yml"}, {ID: 2, Name: "Make", Path: "Makefile"},
				{ID: 3, Name: "Out", Path: ".github/workflows/../../Makefile"}}
			return raw.CapacityFacts{Manifest: sourceManifest(t), Repositories: map[string]*raw.CapacityRepository{"acme/repo-1": r}}
		}
		facts := lacking()
		start := time.Now().UTC()
		if err := LocalCapacitySources(context.Background(), &facts, gitDirs); err != nil {
			t.Fatalf("LocalCapacitySources: %v", err)
		}
		finish := time.Now().UTC()
		r := facts.Repositories["acme/repo-1"]
		requireSources(t, readSources(t, r.Sources, time.Time{}, start, finish), []raw.SourceFile{
			unreadableSource("acme/repo-1", sourceLacked, ".github/CODEOWNERS"),
			unreadableSource("acme/repo-1", sourceLacked, ".github/workflows/ci.yml"),
		})
		r.Sources = nil
		if want := lacking(); !reflect.DeepEqual(facts, want) {
			t.Errorf("LocalCapacitySources changed the facts beyond the sources it adds:\n  %+v\nwant\n  %+v", facts, want)
		}
	})

	// A project repository that no clone is given for, and a clone whose HEAD names no commit,
	// fail the call with what is missing, and the facts are as they were.
	empty := filepath.Join(t.TempDir(), "empty")
	fixturegit.Isolated(t, t.TempDir()).Run("", fixturegit.InitWorkTree(empty, "main")...)
	for _, row := range []struct {
		name    string
		repo    string
		gitDirs map[string]string
		refusal string
	}{
		{"a project repository no clone is given for", "acme/repo-2", gitDirs, "capacity inputs: no --git-dir clone of acme/repo-2"},
		{"a clone whose HEAD names no commit", "acme/repo-1", map[string]string{"acme/repo-1": empty},
			"capacity inputs: clone of acme/repo-1 cannot resolve HEAD"},
	} {
		t.Run(row.name, func(t *testing.T) {
			facts := func() raw.CapacityFacts {
				r := &raw.CapacityRepository{DefaultBranch: "main", Coverage: &raw.CapacityCoverage{Repository: row.repo}}
				r.Runs = []raw.Run{sourceRun(t, 101, "push", "main", ".github/workflows/ci.yml", s.a, "2001-03-05T10:10:00Z", "2001-03-05T10:11:00Z")}
				occupancy := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: "acme/occupancy", OccupancyOnly: true}}
				return raw.CapacityFacts{Manifest: sourceManifest(t),
					Repositories: map[string]*raw.CapacityRepository{row.repo: r, "acme/occupancy": occupancy}}
			}
			got := facts()
			if err := LocalCapacitySources(context.Background(), &got, row.gitDirs); err == nil || err.Error() != row.refusal {
				t.Fatalf("LocalCapacitySources: %v, want %q", err, row.refusal)
			}
			if want := facts(); !reflect.DeepEqual(got, want) {
				t.Errorf("the refused call changed the facts:\n  %+v\nwant\n  %+v", got, want)
			}
		})
	}
}

// A file the clone does not hold is answered by local git alone, even by the collection's own
// readSource, which holds a GitHub reader and the token of the file's owner: the file is
// unreadable, with no content and no blob, and GitHub is sent no request. The GitHub the
// collection reads answers a native read of the repository with that token, and would answer the
// file's contents read with the file, so no request is sent because none may be, not because none
// could be answered. The file is a workflow of a commit the clone holds that lacks it, and a
// workflow of a commit the clone does not hold.
func TestMissingLocalSourceNeverFallsBackToGitHub(t *testing.T) {
	t.Parallel()
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	const token = "github-token-of-acme"
	var fake served
	f.cfg.GitHubAPI = githubtest.Server(t, githubtest.Spec{
		Token:  token,
		Record: fake.record,
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/acme/repo-1":
				fmt.Fprint(w, `{"full_name":"acme/repo-1","default_branch":"main"}`)
			case strings.HasPrefix(r.URL.Path, "/repos/acme/repo-1/contents/"):
				fmt.Fprint(w, "name: the workflow as GitHub holds it\n")
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	f.cfg.GitHubTokens = map[string]string{"acme": token}
	var stderr strings.Builder
	f.cfg.Stderr = &stderr
	c, err := newCollection(context.Background(), f.cfg)
	if err != nil {
		t.Fatalf("newCollection: %v", err)
	}
	body, _, err := c.github.read(context.Background(), "acme", c.repository("acme/repo-1"))
	if err != nil {
		t.Fatalf("the collection's own GitHub reader, with the token of acme, read nothing of acme/repo-1: %v", err)
	}
	if name, err := raw.ParseRepositoryName(body); err != nil || name != "acme/repo-1" {
		t.Fatalf("the collection's GitHub answers acme/repo-1 with %q (%v), want its name", name, err)
	}
	const workflow = ".github/workflows/ci.yml"
	for _, row := range []struct {
		name     string
		revision string
		held     bool
	}{
		{"a workflow its commit does not hold", f.base1, true},
		{"a workflow of a commit the clone does not hold", strings.Repeat("c", 40), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := fixturegit.Isolated(t, t.TempDir())
			if _, err := run.Try(f.clone, "git", "cat-file", "-e", row.revision+"^{commit}"); (err == nil) != row.held {
				t.Fatalf("the clone holding %s is %t, want %t: %v", row.revision, err == nil, row.held, err)
			}
			if _, err := run.Try(f.clone, "git", "cat-file", "-e", row.revision+":"+workflow); err == nil {
				t.Fatalf("the clone holds %s at %s, which this test reads as a file it lacks", workflow, row.revision)
			}
			mark := fake.count()
			file, read, err := c.readSource(context.Background(), sourceRequest{repository: "acme/repo-1", revision: row.revision, path: workflow})
			want := unreadableSource("acme/repo-1", row.revision, workflow)
			want.ReadAt = f.cfg.Now().UTC()
			if err != nil || !read || !reflect.DeepEqual(file, want) {
				t.Errorf("readSource answers %s (read %t, %v), want %s", describeSource(file), read, err, describeSource(want))
			}
			for _, sent := range fake.since(mark) {
				t.Errorf("readSource sent GitHub %s %s?%s: a file local git cannot read is answered locally, with no read of GitHub; "+
					"the collection told %q", sent.method, sent.path, sent.query, stderr.String())
			}
		})
	}
}
