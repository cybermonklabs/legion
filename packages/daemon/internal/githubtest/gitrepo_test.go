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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// serveRepo is a fake GitHub that answers what g answers and fails the test on any other request.
func serveRepo(t *testing.T, g *GitRepo) string {
	t.Helper()
	return Server(t, Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !g.Handler(w, r) {
			Unexpected(t, w, r)
		}
	}})
}

// send makes one request of the fake and answers its status and body.
func send(t *testing.T, method, url string, body any) (int, string) {
	t.Helper()
	return sendAs(t, "", method, url, body)
}

// sendAs is send with token as the request's bearer, where it is not empty.
func sendAs(t *testing.T, token, method, url string, body any) (int, string) {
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
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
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

// valueAt is the value at path in the JSON body, whose steps, joined by `.`, are the names of
// object fields and the numbers of array items, nil where the body holds none.
func valueAt(t *testing.T, body []byte, path string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	for _, step := range strings.Split(path, ".") {
		switch node := value.(type) {
		case map[string]any:
			value = node[step]
		case []any:
			at, err := strconv.Atoi(step)
			if err != nil || at < 0 || at >= len(node) {
				return nil
			}
			value = node[at]
		default:
			return nil
		}
	}
	return value
}

// capturePrefix is the prefix of the branches GitHub's answers in testdata/captured were captured
// on, the README's $P.
const capturePrefix = "legion-capture/20261128T185413Z"

// The fake answers each request of testdata/captured as GitHub answered it. The test replays the
// captures in the order GitHub was sent them (README.md there), on a fake of the captured
// repository whose branches stand as GitHub's did: a and c each add one path with two contents, b
// adds another path, and d stays at main. In each answer the fake gives the capture's status, and
// the capture's value in each field the test compares: the `status`, `ahead_by` and `behind_by` of
// a compare; the `message` of a 404, a 409 and the 422 of the create of a ref that exists; the
// `message`, `errors` (errors[].message says why), `documentation_url` and `status` of a 422 that
// refuses the open of a pull request; of a pull request its `state`, `title`, `draft`, `merged`,
// `merged_at` and the branch of each end, of an opened or a listed one also its `body`,
// `closed_at` and the label and repository of each end, and of the opened one its
// `merge_commit_sha`; and no body for a 204. The fake makes commits of its own and numbers its own
// pull requests, so a SHA and a number are read as the relation the capture shows: a create names
// the SHA the request gave, a merge names the base's new head, whose parents are the base's and
// the head's heads before it, in that order, and a pull request names the commits its branches
// stand at and the number its open gave it. The closed one names a time in its `closed_at`.
func TestTheFakeAnswersEachShapeAsGitHubAnswered(t *testing.T) {
	g := GitRepository(t, "sjawhar", "legion-smoke", "main")
	api := serveRepo(t, g) + "/repos/sjawhar/legion-smoke"
	main := g.Head(t, "main")
	// names is the capture's $M and $P, and $N once the pull request is opened: the number the fake
	// gave it, where GitHub gave 1038.
	names := strings.NewReplacer("$M", main, "$P", capturePrefix)
	number := 0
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
	// unprocessable is what a caller reads of GitHub's 422 for a pull request it cannot open: the
	// reason, in errors[].message, which tells a head that has a pull request from one that holds
	// no commit its base lacks.
	unprocessable := []string{"message", "errors", "documentation_url", "status"}
	// pulled are the fields of the answer to the open of a pull request that the capture holds
	// literally: its state, title and body, and the branch and repository of each end.
	pulled := []string{"state", "title", "body", "draft", "head.ref", "head.label", "head.repo.full_name", "base.ref", "base.label", "base.repo.full_name"}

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
		{
			capture: "pull-create-201", method: http.MethodPost, path: "/pulls",
			request: map[string]string{"base": "main", "head": "$P/b", "title": "capture 20261128T185413Z: b",
				"body": "A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."},
			literal: append(slices.Clone(pulled), "merged", "merged_at", "closed_at", "merge_commit_sha"),
			relation: func(t *testing.T, body []byte) {
				var created struct {
					Number  int    `json:"number"`
					HTMLURL string `json:"html_url"`
					Head    struct {
						SHA string `json:"sha"`
					} `json:"head"`
					Base struct {
						SHA string `json:"sha"`
					} `json:"base"`
				}
				if err := json.Unmarshal(body, &created); err != nil {
					t.Fatalf("decode the pull request %s: %v", body, err)
				}
				number = created.Number
				names = strings.NewReplacer("$M", main, "$P", capturePrefix, "$N", strconv.Itoa(number))
				if number != 1 || !strings.HasSuffix(created.HTMLURL, "/pull/1") {
					t.Errorf("the pull request is numbered %d at %s, want the first the fake opened, 1", number, created.HTMLURL)
				}
				if created.Head.SHA != b || created.Base.SHA != main {
					t.Errorf("the pull request's head is at %s and its base at %s, want the commits of its branches, %s and %s",
						created.Head.SHA, created.Base.SHA, b, main)
				}
			},
		},
		{
			capture: "pull-create-exists-422", method: http.MethodPost, path: "/pulls",
			request: map[string]string{"base": "main", "head": "$P/b", "title": "capture 20261128T185413Z: b again",
				"body": "A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."},
			literal: unprocessable,
		},
		{
			capture: "pull-create-nocommits-422", method: http.MethodPost, path: "/pulls",
			request: map[string]string{"base": "main", "head": "$P/d", "title": "capture 20261128T185413Z: d",
				"body": "A capture of GitHub's answers for INFRA-4113 (cybermonklabs/legion); closed at once."},
			literal: unprocessable,
		},
		{
			capture: "pull-list", method: http.MethodGet, path: "/pulls?head=sjawhar:$P/b&state=all",
			literal: []string{"0.state", "0.title", "0.body", "0.draft", "0.head.ref", "0.head.label", "0.head.repo.full_name", "0.base.ref",
				"0.base.label", "0.base.repo.full_name", "0.merged", "0.merged_at", "0.closed_at"},
			relation: func(t *testing.T, body []byte) {
				var listed []struct {
					Number int `json:"number"`
					Head   struct {
						SHA string `json:"sha"`
					} `json:"head"`
				}
				if err := json.Unmarshal(body, &listed); err != nil {
					t.Fatalf("decode the list %s: %v", body, err)
				}
				if len(listed) != 1 || listed[0].Number != number || listed[0].Head.SHA != b {
					t.Errorf("the list is %+v, want the one pull request the create opened, #%d at %s", listed, number, b)
				}
			},
		},
		{
			capture: "pull-close-200", method: http.MethodPatch, path: "/pulls/$N", request: map[string]string{"state": "closed"},
			literal: []string{"state", "title", "draft", "merged", "merged_at", "head.ref", "base.ref"},
			relation: func(t *testing.T, body []byte) {
				if closed, ok := valueAt(t, body, "closed_at").(string); !ok {
					t.Errorf("the closed pull request has closed_at %v, want the time it closed", valueAt(t, body, "closed_at"))
				} else if _, err := time.Parse(time.RFC3339, closed); err != nil {
					t.Errorf("the closed pull request has closed_at %q, want a time: %v", closed, err)
				}
			},
		},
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
				if got, captured := valueAt(t, []byte(body), field), valueAt(t, want.Body, field); !reflect.DeepEqual(got, captured) {
					t.Errorf("%s %s answered %s %v, want %v as GitHub answered", row.method, path, field, got, captured)
				}
			}
			if row.relation != nil {
				row.relation(t, []byte(body))
			}
		})
	}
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
			if message := valueAt(t, []byte(body), "message"); message != row.message {
				t.Errorf("%s %s answered the message %v, want %q", row.method, row.path, message, row.message)
			}
		})
	}
}

// pullRequest is the part of GitHub's pull request a test reads.
type pullRequest struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	ClosedAt string `json:"closed_at"`
	Base     struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
}

// The fake opens a pull request as GitHub does: 201 with its number, state, branches and head
// commit, and 422 for a head that already has an open one, for a head with no commit its base
// lacks, or for a branch the repository lacks. It lists the pull requests of a head (head=
// owner:branch) and a state, newest first, reads one by its number, closes one (PATCH with the
// state closed, again with no change), and keeps, for the test, the bearer each was opened with. A
// list or read names the head branch's commit as it stands when it is asked, and a closed pull
// request leaves the list of the open ones, so a branch that has a closed one may be opened again.
// A path beneath a pull request (`/pulls/1/files`) is the caller's: the fake writes nothing for it.
func TestTheFakeOpensListsAndClosesPullRequestsAsGitHubDoes(t *testing.T) {
	g := GitRepository(t, "acme", "widgets", "main")
	api := serveRepo(t, g)
	g.Commit(t, "legion/ACME-1.d", map[string]string{"d.txt": "d\n"}, "d")
	gitIn(t, g.Dir(), "update-ref", "refs/heads/legion/ACME-1.e", g.Head(t, "main"))
	pulls := api + "/repos/acme/widgets/pulls"
	open := map[string]string{"title": "feat: d", "head": "legion/ACME-1.d", "base": "main", "body": "The work of d."}

	status, body := sendAs(t, "implement-app-token", http.MethodPost, pulls, open)
	var opened pullRequest
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &opened) != nil || opened.Number != 1 || opened.State != "open" ||
		opened.Base.Ref != "main" || opened.Base.SHA != g.Head(t, "main") || opened.Base.Repo.FullName != "acme/widgets" ||
		opened.Head.Ref != "legion/ACME-1.d" || opened.Head.SHA != g.Head(t, "legion/ACME-1.d") || opened.Head.Repo.FullName != "acme/widgets" ||
		opened.Title != "feat: d" || opened.Body != "The work of d." || opened.ClosedAt != "" {
		t.Fatalf("open a pull request of legion/ACME-1.d = %d %s, want 201 with number 1, open, on main, held by acme/widgets", status, body)
	}
	for _, refused := range []struct {
		why  string
		head string
		want string
	}{
		{"a head that has an open pull request", "acme:legion/ACME-1.d", "A pull request already exists for acme:legion/ACME-1.d."},
		{"a head with no commit its base lacks", "legion/ACME-1.e", "No commits between main and legion/ACME-1.e"},
		{"a head the repository lacks", "legion/ACME-1.gone", `"field":"head"`},
	} {
		again := map[string]string{"title": "again", "head": refused.head, "base": "main"}
		if status, body := sendAs(t, "implement-app-token", http.MethodPost, pulls, again); status != http.StatusUnprocessableEntity || !strings.Contains(body, refused.want) {
			t.Errorf("open a pull request of %s = %d %s, want 422 %q", refused.why, status, body, refused.want)
		}
	}

	moved := g.Commit(t, "legion/ACME-1.d", map[string]string{"d.txt": "d, again\n"}, "d again")
	var listed []pullRequest
	status, body = send(t, http.MethodGet, pulls+"?"+url.Values{"head": {"acme:legion/ACME-1.d"}, "state": {"open"}}.Encode(), nil)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &listed) != nil || len(listed) != 1 || listed[0].Number != 1 || listed[0].Head.SHA != moved {
		t.Fatalf("list the open pull requests of legion/ACME-1.d = %d %s, want number 1 at its head %s", status, body, moved)
	}
	for _, query := range []url.Values{{"head": {"acme:legion/ACME-1.e"}}, {"head": {"acme:legion/ACME-1.d"}, "state": {"closed"}}} {
		if status, body := send(t, http.MethodGet, pulls+"?"+query.Encode(), nil); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
			t.Errorf("list the pull requests of %v = %d %s, want none", query, status, body)
		}
	}
	var read pullRequest
	if status, body := send(t, http.MethodGet, pulls+"/1", nil); status != http.StatusOK || json.Unmarshal([]byte(body), &read) != nil || read.Number != 1 || read.Head.SHA != moved {
		t.Fatalf("read pull request 1 = %d %s, want it at its head %s", status, body, moved)
	}
	if status, _ := send(t, http.MethodGet, pulls+"/2", nil); status != http.StatusNotFound {
		t.Errorf("read pull request 2, which nobody opened = %d, want 404", status)
	}
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		recorder := httptest.NewRecorder()
		if g.Handler(recorder, httptest.NewRequest(method, "/repos/acme/widgets/pulls/1/files", nil)) || recorder.Body.Len() != 0 {
			t.Errorf("the fake answered %s /repos/acme/widgets/pulls/1/files with %d %q, want it left to the caller: the fake serves no path beneath a pull request",
				method, recorder.Code, recorder.Body.String())
		}
	}

	for range 2 {
		var closed pullRequest
		if status, body := send(t, http.MethodPatch, pulls+"/1", map[string]string{"state": "closed"}); status != http.StatusOK ||
			json.Unmarshal([]byte(body), &closed) != nil || closed.Number != 1 || closed.State != "closed" || closed.ClosedAt == "" {
			t.Fatalf("close pull request 1 = %d %s, want 200 with it closed at a time", status, body)
		}
	}
	if status, _ := send(t, http.MethodPatch, pulls+"/1", map[string]string{"state": "open"}); status != http.StatusUnprocessableEntity {
		t.Errorf("reopen pull request 1 = %d, want 422: the fake closes and never reopens", status)
	}
	if status, _ := send(t, http.MethodPatch, pulls+"/2", map[string]string{"state": "closed"}); status != http.StatusNotFound {
		t.Errorf("close pull request 2, which nobody opened = %d, want 404", status)
	}
	if status, body := send(t, http.MethodGet, pulls+"?"+url.Values{"head": {"acme:legion/ACME-1.d"}, "state": {"closed"}}.Encode(), nil); status != http.StatusOK ||
		json.Unmarshal([]byte(body), &listed) != nil || len(listed) != 1 || listed[0].Number != 1 || listed[0].State != "closed" {
		t.Errorf("list the closed pull requests of legion/ACME-1.d = %d %s, want number 1", status, body)
	}
	if status, body := sendAs(t, "implement-app-token", http.MethodPost, pulls, open); status != http.StatusCreated || !strings.Contains(body, `"number":2`) {
		t.Errorf("open a pull request of legion/ACME-1.d again after its first closed = %d %s, want 201 with number 2", status, body)
	}
	if got := g.PullRequests(); len(got) != 2 || got[0].Number != 1 || got[0].State != "closed" || got[0].Head != "legion/ACME-1.d" || got[0].Base != "main" ||
		got[0].OpenedWith != "implement-app-token" || got[1].Number != 2 || got[1].State != "open" {
		t.Fatalf("the fake's pull requests = %+v, want #1 of legion/ACME-1.d on main opened with implement-app-token and closed, and #2 open", got)
	}
}
