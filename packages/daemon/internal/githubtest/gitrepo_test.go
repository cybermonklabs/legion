package githubtest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubtest"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// serveRepo is a fake GitHub that answers what g answers and fails the test on any other request.
func serveRepo(t *testing.T, g *GitRepo) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !g.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
}

// send makes one request of the fake and answers its status and body.
func send(t *testing.T, method, url string, body any) (int, string) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %v: %v", body, err)
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, payload)
	if err != nil {
		t.Fatalf("make %s %s: %v", method, url, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, url, err)
	}
	return response.StatusCode, string(answer)
}

// gitIn runs git in the bare repository dir and answers its output, trimmed.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir()).Run(dir, append([]string{"git"}, args...)...)
}

// captured is one of GitHub's answers in testdata/captured (README.md there): its status, and its
// body, nil where GitHub sent none.
type captured struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// readCaptured is the answer testdata/captured/<name>.json holds.
func readCaptured(t *testing.T, name string) captured {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "captured", name+".json"))
	if err != nil {
		t.Fatalf("read the capture %s: %v", name, err)
	}
	var answer captured
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode the capture %s: %v", name, err)
	}
	return answer
}

// fieldOf is the value of the top-level field name of the JSON object body, nil where it has none.
func fieldOf(t *testing.T, body []byte, name string) any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return object[name]
}

// capturePrefix is the prefix of the branches GitHub's answers in testdata/captured were captured
// on, the README's $P.
const capturePrefix = "legion-capture/20261128T185413Z"

// The fake answers each request of testdata/captured as GitHub answered it. The test replays the
// captures in the order GitHub was sent them (README.md there), on a fake of the captured
// repository whose branches stand as GitHub's did: a and c each add one path with two contents, b
// adds another path, and d stays at main. In each answer the fake gives the capture's status, and
// the capture's value in each field a caller reads: the status and the two counts of a compare,
// the message of a refusal, and no body for a 204. The fake makes commits of its own, so a SHA is
// read as the relation the capture shows: a create names the SHA the request gave, and a merge
// names the base's new head, whose parents are the base's and the head's heads before it, in that
// order. The World's rows follow, on a World in the state of their own captures
// (testTheWorldAnswersEachShapeAsGitHubAnswered).
func TestTheFakeAnswersEachShapeAsGitHubAnswered(t *testing.T) {
	g := GitRepository(t, "sjawhar", "legion-smoke", "main")
	api := serveRepo(t, g) + "/repos/sjawhar/legion-smoke"
	main := g.Head(t, "main")
	names := strings.NewReplacer("$M", main, "$P", capturePrefix)
	var a, b string
	// branches gives the branches the commits they held at the merges and compares.
	branches := func(t *testing.T) {
		a = g.Commit(t, capturePrefix+"/a", map[string]string{"capture-20261128T185413Z/x.txt": "a"}, "a")
		b = g.Commit(t, capturePrefix+"/b", map[string]string{"capture-20261128T185413Z/y.txt": "b"}, "b")
		g.Commit(t, capturePrefix+"/c", map[string]string{"capture-20261128T185413Z/x.txt": "c"}, "c")
		gitIn(t, g.Dir(), "update-ref", "refs/heads/"+capturePrefix+"/d", main)
	}
	compared := []string{"status", "ahead_by", "behind_by"}
	refused := []string{"message"}

	for _, row := range []struct {
		capture string
		// before puts the repository in the capture's branch state, where the rows before it
		// have not.
		before func(t *testing.T)
		// method, path and request are the capture's command, $M and $P as the README names them.
		method, path string
		request      map[string]string
		// literal are the fields of the answer whose value is the capture's.
		literal []string
		// relation checks the fields of the answer that name the fake's own commits.
		relation func(t *testing.T, body []byte)
	}{
		{
			capture: "ref-create-201", method: http.MethodPost, path: "/git/refs",
			request: map[string]string{"ref": "refs/heads/$P/a", "sha": "$M"},
			relation: func(t *testing.T, body []byte) {
				var created struct {
					Object struct {
						SHA string `json:"sha"`
					} `json:"object"`
				}
				if err := json.Unmarshal(body, &created); err != nil || created.Object.SHA != main {
					t.Errorf("the created ref names %s (%v), want the SHA the request gave, %s", body, err, main)
				}
			},
		},
		{
			capture: "ref-create-exists-422", method: http.MethodPost, path: "/git/refs",
			request: map[string]string{"ref": "refs/heads/$P/a", "sha": "$M"}, literal: refused,
		},
		{capture: "ref-get-404", method: http.MethodGet, path: "/git/ref/heads/$P/missing", literal: refused},
		{
			capture: "merge-201", before: branches, method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "$P/a", "head": "$P/b", "commit_message": "capture 20261128T185413Z: join the work of b"},
			relation: func(t *testing.T, body []byte) {
				var merged struct {
					SHA     string `json:"sha"`
					Parents []struct {
						SHA string `json:"sha"`
					} `json:"parents"`
				}
				if err := json.Unmarshal(body, &merged); err != nil {
					t.Fatalf("decode the merge %s: %v", body, err)
				}
				if head := g.Head(t, capturePrefix+"/a"); merged.SHA == "" || merged.SHA != head {
					t.Errorf("the merge commit is %q, want the base's new head %s", merged.SHA, head)
				}
				var parents []string
				for _, parent := range merged.Parents {
					parents = append(parents, parent.SHA)
				}
				if want := []string{a, b}; !slices.Equal(parents, want) {
					t.Errorf("the merge commit's parents are %v, want the base's and the head's heads before the merge, in that order, %v", parents, want)
				}
			},
		},
		{
			capture: "merge-204", method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "$P/a", "head": "$P/b", "commit_message": "capture 20261128T185413Z: join the work of b again"},
		},
		{
			capture: "merge-409", method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "$P/a", "head": "$P/c", "commit_message": "capture 20261128T185413Z: join the work of c"},
			literal: refused,
		},
		{
			capture: "merge-404", method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "$P/a", "head": "$P/missing", "commit_message": "capture 20261128T185413Z: join the work of missing"},
			literal: refused,
		},
		{capture: "compare-ahead", method: http.MethodGet, path: "/compare/$M...$P/b", literal: compared},
		{capture: "compare-behind", method: http.MethodGet, path: "/compare/$P/b...$M", literal: compared},
		{capture: "compare-identical", method: http.MethodGet, path: "/compare/$M...$P/d", literal: compared},
		{capture: "compare-diverged", method: http.MethodGet, path: "/compare/$P/b...$P/c", literal: compared},
	} {
		t.Run(row.capture, func(t *testing.T) {
			want := readCaptured(t, row.capture)
			if row.before != nil {
				row.before(t)
			}
			// A GET sends no body: request stays a nil any, which send reads as none.
			var request any
			if row.request != nil {
				filled := map[string]string{}
				for key, value := range row.request {
					filled[key] = names.Replace(value)
				}
				request = filled
			}
			path := names.Replace(row.path)
			status, body := send(t, row.method, api+path, request)
			if status != want.Status {
				t.Errorf("%s %s = %d %s, want %d as GitHub answered", row.method, path, status, body, want.Status)
			}
			if want.Body == nil {
				if body != "" {
					t.Errorf("%s %s answered the body %s, want none as GitHub answered", row.method, path, body)
				}
				return
			}
			for _, field := range row.literal {
				if got, captured := fieldOf(t, []byte(body), field), fieldOf(t, want.Body, field); !reflect.DeepEqual(got, captured) {
					t.Errorf("%s %s answered %s %v, want %v as GitHub answered", row.method, path, field, got, captured)
				}
			}
			if row.relation != nil {
				row.relation(t, []byte(body))
			}
		})
	}
	t.Run("World", testTheWorldAnswersEachShapeAsGitHubAnswered)
}

// The fake answers the reads and the create of a ref as GitHub's REST does: the repository names
// its default branch, a branch it has names its head and one it lacks is 404, a create makes the
// ref at the commit it names, and a create of a ref it has is 422 "Reference already exists" with
// the ref left where it was. A path it does not serve is the caller's.
func TestTheFakeReadsAndCreatesRefsAsGitHubDoes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	main := g.Head(t, "main")
	if main == "" || main != gitIn(t, g.Dir(), "rev-parse", "refs/heads/main") {
		t.Fatalf("Head(main) = %q, want the one commit the repository starts with", main)
	}
	if status, body := send(t, http.MethodGet, api+"/repos/acme/widgets", nil); status != http.StatusOK || !strings.Contains(body, `"default_branch":"main"`) || !strings.Contains(body, `"full_name":"acme/widgets"`) {
		t.Fatalf("GET the repository = %d %s", status, body)
	}
	if status, body := send(t, http.MethodGet, api+"/repos/acme/widgets/git/ref/heads/main", nil); status != http.StatusOK || !strings.Contains(body, main) {
		t.Fatalf("GET refs/heads/main = %d %s, want its head %s", status, body, main)
	}
	if status, _ := send(t, http.MethodGet, api+"/repos/acme/widgets/git/ref/heads/legion/ACME-1", nil); status != http.StatusNotFound {
		t.Fatalf("GET a branch the repository lacks = %d, want 404", status)
	}
	if status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/git/refs", map[string]string{"ref": "refs/heads/legion/ACME-1", "sha": main}); status != http.StatusCreated {
		t.Fatalf("create legion/ACME-1 = %d %s, want 201", status, body)
	}
	moved := g.Commit(t, "legion/ACME-1", map[string]string{"b.txt": "b\n"}, "b")
	if status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/git/refs", map[string]string{"ref": "refs/heads/legion/ACME-1", "sha": main}); status != http.StatusUnprocessableEntity || !strings.Contains(body, "Reference already exists") {
		t.Fatalf("create of a ref the repository has = %d %s, want 422 Reference already exists", status, body)
	}
	if head := g.Head(t, "legion/ACME-1"); head != moved {
		t.Fatalf("legion/ACME-1 after the second create stands at %s, want %s, where it was", head, moved)
	}
	recorder := httptest.NewRecorder()
	if g.Handler(recorder, httptest.NewRequest(http.MethodPost, "/repos/acme/widgets/issues/1/comments", nil)) {
		t.Fatal("the fake answered POST /repos/acme/widgets/issues/1/comments, a path it does not serve")
	}
	if recorder.Body.Len() != 0 || recorder.Code != http.StatusOK {
		t.Fatalf("the fake wrote %d %q for a path it does not serve, want nothing written", recorder.Code, recorder.Body.String())
	}
}

// A merge of one branch into another is GitHub's: a merge commit on the base whose parents are the
// base's head and the head's head, in that order, answered with 201 and its sha; a head the base
// already holds is 204 and moves nothing.
func TestTheFakeMergesTwoBranchesAsGitHubDoes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	a := g.Commit(t, "a", map[string]string{"a.txt": "a\n"}, "a")
	c := g.Commit(t, "c", map[string]string{"c.txt": "c\n"}, "c")
	status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": "c", "commit_message": "ACME-1: join the work of task c"})
	var merged struct {
		SHA string `json:"sha"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &merged) != nil || merged.SHA == "" {
		t.Fatalf("merge c into a = %d %s, want 201 with the merge commit's sha", status, body)
	}
	if parents := gitIn(t, g.Dir(), "rev-list", "--parents", "-n", "1", merged.SHA); parents != merged.SHA+" "+a+" "+c {
		t.Fatalf("the merge commit and its parents = %q, want %s %s %s", parents, merged.SHA, a, c)
	}
	if head := g.Head(t, "a"); head != merged.SHA {
		t.Fatalf("a stands at %s after the merge, want the merge commit %s", head, merged.SHA)
	}
	if message := gitIn(t, g.Dir(), "log", "-1", "--format=%s", merged.SHA); message != "ACME-1: join the work of task c" {
		t.Fatalf("the merge commit's message = %q", message)
	}
	if status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": "c", "commit_message": "again"}); status != http.StatusNoContent || body != "" {
		t.Fatalf("merge of a head the base holds = %d %q, want 204 and no body", status, body)
	}
	if head := g.Head(t, "a"); head != merged.SHA {
		t.Fatalf("a stands at %s after a merge of nothing, want %s", head, merged.SHA)
	}
	if status, _ := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": "missing", "commit_message": "x"}); status != http.StatusNotFound {
		t.Fatalf("merge of a head the repository lacks = %d, want 404", status)
	}
}

// A merge's head may be a full commit id, as GitHub's merge API takes one: that commit is merged,
// not the newer head of a branch that holds it, and a commit id the repository lacks is 404.
func TestTheFakeMergesACommitIdAsGitHubDoes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	a := g.Commit(t, "a", map[string]string{"a.txt": "a\n"}, "a")
	c := g.Commit(t, "c", map[string]string{"c.txt": "c\n"}, "c")
	g.Commit(t, "c", map[string]string{"c2.txt": "c2\n"}, "c2")
	status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": c, "commit_message": "ACME-1: join the work of task c"})
	var merged struct {
		SHA string `json:"sha"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &merged) != nil || merged.SHA == "" {
		t.Fatalf("merge of c's first commit into a = %d %s, want 201 with the merge commit's sha", status, body)
	}
	if parents := gitIn(t, g.Dir(), "rev-list", "--parents", "-n", "1", merged.SHA); parents != merged.SHA+" "+a+" "+c {
		t.Fatalf("the merge commit and its parents = %q, want %s %s %s", parents, merged.SHA, a, c)
	}
	if status, _ := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": strings.Repeat("0", 40), "commit_message": "x"}); status != http.StatusNotFound {
		t.Fatalf("merge of a commit the repository lacks = %d, want 404", status)
	}
}

// Two branches that change the same line of one file conflict: GitHub answers 409 "Merge conflict"
// and the base stays where it was.
func TestTheFakeAnswersAConflictWith409(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	a := g.Commit(t, "a", map[string]string{"x.txt": "from a\n"}, "a")
	g.Commit(t, "c", map[string]string{"x.txt": "from c\n"}, "c")
	status, body := send(t, http.MethodPost, api+"/repos/acme/widgets/merges", map[string]string{"base": "a", "head": "c", "commit_message": "join"})
	if status != http.StatusConflict || !strings.Contains(body, "Merge conflict") {
		t.Fatalf("merge of a conflicting head = %d %s, want 409 Merge conflict", status, body)
	}
	if head := g.Head(t, "a"); head != a {
		t.Fatalf("a stands at %s after the conflict, want %s, where it was", head, a)
	}
}

// comparison is the part of GitHub's compare of two commits a test reads.
type comparison struct {
	Status          string `json:"status"`
	AheadBy         int    `json:"ahead_by"`
	BehindBy        int    `json:"behind_by"`
	TotalCommits    int    `json:"total_commits"`
	MergeBaseCommit struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
	Files *[]struct {
		Filename string `json:"filename"`
	} `json:"files"`
}

// compare is the fake's compare of base with head, each escaped as a path segment
// (url.PathEscape), and its status.
func compare(t *testing.T, api, base, head string) (int, comparison) {
	t.Helper()
	status, body := send(t, http.MethodGet, api+"/repos/acme/widgets/compare/"+url.PathEscape(base)+"..."+url.PathEscape(head)+"?per_page=1", nil)
	var read comparison
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &read); err != nil {
			t.Fatalf("decode the compare of %s with %s: %v: %s", base, head, err, body)
		}
	}
	return status, read
}

// The fake compares two commits as GitHub does, each named by its branch or its sha: the head's
// commits the base lacks and the base's commits the head lacks, the status they make (ahead,
// behind, identical or diverged), the merge base, and the files the head changes since the merge
// base. A branch the repository lacks is 404.
func TestTheFakeComparesTwoBranchesAsGitHubDoes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	main := g.Head(t, "main")
	g.Commit(t, "legion/ACME-1", map[string]string{"a.txt": "a\n"}, "a")
	a := g.Commit(t, "legion/ACME-1", map[string]string{"b.txt": "b\n"}, "b")
	g.Commit(t, "legion/ACME-1.c", map[string]string{"c.txt": "c\n"}, "c")

	for _, tc := range []struct {
		base, head    string
		status        string
		ahead, behind int
		files         []string
	}{
		{base: "main", head: "legion/ACME-1", status: "ahead", ahead: 2, files: []string{"a.txt", "b.txt"}},
		{base: "legion/ACME-1", head: "main", status: "behind", behind: 2, files: []string{}},
		{base: "legion/ACME-1", head: a, status: "identical", files: []string{}},
		{base: "legion/ACME-1", head: "legion/ACME-1.c", status: "diverged", ahead: 1, behind: 2, files: []string{"c.txt"}},
	} {
		status, got := compare(t, api, tc.base, tc.head)
		if status != http.StatusOK || got.Status != tc.status || got.AheadBy != tc.ahead || got.BehindBy != tc.behind || got.TotalCommits != tc.ahead {
			t.Errorf("compare %s...%s = %d %+v, want %s, ahead by %d, behind by %d", tc.base, tc.head, status, got, tc.status, tc.ahead, tc.behind)
			continue
		}
		if got.MergeBaseCommit.SHA == "" {
			t.Errorf("compare %s...%s names no merge base", tc.base, tc.head)
		}
		var files []string
		if got.Files != nil {
			files = []string{}
			for _, file := range *got.Files {
				files = append(files, file.Filename)
			}
		}
		if !slices.Equal(files, tc.files) {
			t.Errorf("compare %s...%s lists files %v, want %v", tc.base, tc.head, files, tc.files)
		}
	}
	if _, got := compare(t, api, "legion/ACME-1", "legion/ACME-1.c"); got.MergeBaseCommit.SHA != main {
		t.Errorf("the merge base of legion/ACME-1 and legion/ACME-1.c = %s, want main's head %s", got.MergeBaseCommit.SHA, main)
	}
	if status, _ := compare(t, api, "main", "legion/ACME-1.gone"); status != http.StatusNotFound {
		t.Errorf("compare with a branch the repository lacks = %d, want 404", status)
	}
}

// A request that names a ref or a sha in a form GitHub takes no name in is refused before any git
// runs: a branch that starts with `-`, which git would read as an option, a branch that holds
// `..`, which git reads as a range of commits, and a sha that is not 40 lower-case hex digits. A
// read, merge or compare is 404 with the message GitHub gives a name it lacks, and a create is 422.
// The repository is removed before the first request, so a git the fake ran would fail: in a read,
// merge or compare that fails the test (failed) and answers 500, and in a create it answers
// "Object does not exist" in place of the refusal.
func TestTheFakeRefusesARefOrShaThatIsNoNameGitHubTakes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	main := g.Head(t, "main")
	if err := os.RemoveAll(g.Dir()); err != nil {
		t.Fatalf("remove the repository: %v", err)
	}
	api := serveRepo(t, g) + "/repos/acme/widgets"

	for _, row := range []struct {
		name         string
		method, path string
		request      map[string]string
		status       int
		message      string
	}{
		{
			name: "a read of a branch that starts with -", method: http.MethodGet, path: "/git/ref/heads/--help",
			status: http.StatusNotFound, message: "Not Found",
		},
		{
			name: "a compare whose base starts with -", method: http.MethodGet, path: "/compare/--help...main",
			status: http.StatusNotFound, message: "Not Found",
		},
		{
			name: "a compare whose head holds ..", method: http.MethodGet, path: "/compare/main...main..a",
			status: http.StatusNotFound, message: "Not Found",
		},
		{
			name: "a merge whose head starts with -", method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "main", "head": "--help", "commit_message": "join"},
			status:  http.StatusNotFound, message: "Head does not exist",
		},
		{
			name: "a merge whose base holds ..", method: http.MethodPost, path: "/merges",
			request: map[string]string{"base": "main..a", "head": "main", "commit_message": "join"},
			status:  http.StatusNotFound, message: "Base does not exist",
		},
		{
			name: "a create of a branch that starts with -", method: http.MethodPost, path: "/git/refs",
			request: map[string]string{"ref": "refs/heads/--help", "sha": main},
			status:  http.StatusUnprocessableEntity, message: "Invalid request.",
		},
		{
			name: "a create of a branch that holds ..", method: http.MethodPost, path: "/git/refs",
			request: map[string]string{"ref": "refs/heads/main..a", "sha": main},
			status:  http.StatusUnprocessableEntity, message: "Invalid request.",
		},
		{
			name: "a create at a sha that is not hex", method: http.MethodPost, path: "/git/refs",
			request: map[string]string{"ref": "refs/heads/a", "sha": strings.Repeat("z", 40)},
			status:  http.StatusUnprocessableEntity, message: "Invalid request.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			// A GET sends no body: request stays a nil any, which send reads as none.
			var request any
			if row.request != nil {
				request = row.request
			}
			status, body := send(t, row.method, api+row.path, request)
			if status != row.status {
				t.Fatalf("%s %s = %d %s, want %d", row.method, row.path, status, body, row.status)
			}
			if message := fieldOf(t, []byte(body), "message"); message != row.message {
				t.Errorf("%s %s answered the message %v, want %q", row.method, row.path, message, row.message)
			}
		})
	}
}
