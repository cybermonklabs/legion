package daemon

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

const (
	trunkHead   = "7a1c0de57a1c0de57a1c0de57a1c0de57a1c0de5"
	releaseHead = "8b2d1ef68b2d1ef68b2d1ef68b2d1ef68b2d1ef6"
	mainHead    = "9c3e2f079c3e2f079c3e2f079c3e2f079c3e2f07"
	movedHead   = "0d4f30180d4f30180d4f30180d4f30180d4f3018"
	thirdHead   = "1e5a41291e5a41291e5a41291e5a41291e5a4129"
	earlierHead = "2f6b523a2f6b523a2f6b523a2f6b523a2f6b523a"
)

type roleFileGitHub struct {
	url string

	mu                    sync.Mutex
	files                 map[string]string
	heads                 map[string]string
	trees, blobs          map[string]string
	refStatus, fileStatus int
	refHeaders            func() http.Header
	refBody               string
	blobStatus            int
	defaultBranch         string
	headReads             []string
	reads                 []roleFileRead
	answers               []int
	treeReads, blobReads  []string
	duringHeadRead        func()
	unserved              map[string]int
	unservedPath          string
	unservedAt            map[string]int
	truncatedPath         string
}

type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, refStatus: http.StatusOK, fileStatus: http.StatusOK, blobStatus: http.StatusOK, defaultBranch: "trunk",
		heads: map[string]string{"trunk": trunkHead, "release/v7.1": releaseHead, "main": mainHead}}
	const (
		headsPath = "/repos/acme/widgets/git/ref/heads/"
		treesPath = "/repos/acme/widgets/git/trees/"
		blobsPath = "/repos/acme/widgets/git/blobs/"
	)
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		answered := &roleFileAnswer{ResponseWriter: w, status: http.StatusOK}
		defer func() { g.answers = append(g.answers, answered.status) }()
		w = answered
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"`+g.defaultBranch+`"}`)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, headsPath):
			branch := strings.TrimPrefix(r.URL.Path, headsPath)
			g.headReads = append(g.headReads, branch)
			head, held := g.heads[branch]
			if during := g.duringHeadRead; during != nil {
				g.duringHeadRead = nil
				during()
			}
			switch {
			case g.refStatus != http.StatusOK:
				if g.refHeaders != nil {
					maps.Copy(w.Header(), g.refHeaders())
				}
				w.WriteHeader(g.refStatus)
				_, _ = io.WriteString(w, cmp.Or(g.refBody, `{"message":"Server Error"}`))
			case !held:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			default:
				_, _ = io.WriteString(w, `{"ref":"refs/heads/`+branch+`","object":{"sha":"`+head+`","type":"commit"}}`)
			}
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, treesPath):
			sha := strings.TrimPrefix(r.URL.Path, treesPath)
			g.treeReads = append(g.treeReads, sha)
			tree, held := g.trees[sha]
			if !held {
				tree = `{"sha":"` + sha + `","tree":[],"truncated":false}`
			}
			_, _ = io.WriteString(w, tree)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, blobsPath):
			sha := strings.TrimPrefix(r.URL.Path, blobsPath)
			g.blobReads = append(g.blobReads, sha)
			blob, held := g.blobs[sha]
			switch {
			case g.blobStatus != http.StatusOK:
				w.WriteHeader(g.blobStatus)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			case !held:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			default:
				_, _ = io.WriteString(w, blob)
			}
			return
		case r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/contents/.legion/roles/") && !strings.HasSuffix(r.URL.Path, "/contents/.legion/roles"):
			githubtest.Unexpected(t, w, r)
			return
		}
		ref := r.URL.Query().Get("ref")
		g.reads = append(g.reads, roleFileRead{path: r.URL.Path, ref: ref, accept: r.Header.Get("Accept"), authorization: r.Header.Get("Authorization")})
		if g.fileStatus != http.StatusOK {
			w.WriteHeader(g.fileStatus)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		if (g.unservedPath == "" || g.unservedPath == r.URL.Path) && g.unserved[ref] > 0 {
			g.unserved[ref]--
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No commit found for the ref `+ref+`"}`)
			return
		}
		if at := r.URL.Path + "@" + ref; g.unservedAt[at] > 0 {
			g.unservedAt[at]--
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No commit found for the ref `+ref+`"}`)
			return
		}
		text, held := g.files[r.URL.Path+"@"+ref]
		if !held {
			text, held = g.files[r.URL.Path]
		}
		if !held {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		if g.truncatedPath == r.URL.Path {
			w.Header().Set("Content-Length", fmt.Sprint(len(text)+1))
		}
		_, _ = io.WriteString(w, text)
	}})
	return g
}

func (g *roleFileGitHub) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refStatus, g.fileStatus = status, status
	g.refHeaders, g.refBody = nil, ""
}

func (g *roleFileGitHub) refuseHeads(status int, headers func() http.Header, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refStatus, g.refHeaders, g.refBody = status, headers, body
}

func (g *roleFileGitHub) requests() (charged, total int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, status := range g.answers {
		if status != http.StatusNotModified {
			charged++
		}
	}
	return charged, len(g.answers)
}

type roleFileAnswer struct {
	http.ResponseWriter
	status int
}

func (a *roleFileAnswer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func (g *roleFileGitHub) answerFiles(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fileStatus = status
}

func (g *roleFileGitHub) moveBranch(branch, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[branch] = head
}

func (g *roleFileGitHub) contentsReads() []roleFileRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]roleFileRead(nil), g.reads...)
}

func (g *roleFileGitHub) branchReads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.headReads...)
}

func (g *roleFileGitHub) answerBlobs(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blobStatus = status
}

func (g *roleFileGitHub) treesAndBlobsRead() (trees, blobs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.treeReads...), append([]string(nil), g.blobReads...)
}

func newTestRoleFiles(github *roleFileGitHub, defaultRepo func(context.Context, string) (string, error), logs *bytes.Buffer) *repositoryRoles {
	branches := newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now)
	return newRepositoryRoles(roleTokens{}, nil, github.url, branches, "ACME", defaultRepo, time.Now, slog.New(slog.NewTextHandler(logs, nil)))
}

func roleLogLines(logs *bytes.Buffer, level string) []string {
	var lines []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "level="+level+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func assertRoleFileLines(t *testing.T, lines []string, want ...roleFileLine) {
	t.Helper()
	if len(lines) != len(want) {
		t.Fatalf("logged %d lines %q, want %d", len(lines), lines, len(want))
	}
	for i, row := range want {
		names := append([]string{"repo=acme/widgets", "role=" + string(row.role), "path=" + repositoryRolePath(row.role), "commit=" + row.commit}, row.also...)
		for _, name := range names {
			if !strings.Contains(lines[i], name) {
				t.Errorf("logged line %d %q, want it to carry %q", i+1, lines[i], name)
			}
		}
	}
}

type roleFileLine struct {
	role   claim.Role
	commit string
	also   []string
}

func TestARepositorysRoleFileIsReadAtItsBranchsHeadCommit(t *testing.T) {
	t.Parallel()
	const tester = "# Tester rules\n\nRun the slow suite.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")

	if role, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleTester); err != nil || role.Text != tester {
		t.Fatalf("read of the tester's file = %q, %v; want the file's text", role.Text, err)
	}
	if role, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleReviewer); err != nil || role.Text != "" {
		t.Fatalf("read of a file the repository does not hold = %q, %v; want no text and no error", role.Text, err)
	}
	if heads := github.branchReads(); !slices.Equal(heads, []string{"release/v7.1"}) {
		t.Fatalf("GitHub was asked the head of %q, want release/v7.1 once for both role files", heads)
	}
	reads := github.contentsReads()
	if len(reads) != 2 {
		t.Fatalf("GitHub answered %d contents reads, want one per read: %+v", len(reads), reads)
	}
	lease, err := roleTokens{}.ReadToken(context.Background(), appauth.Implement, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range reads {
		if read.ref != releaseHead || read.accept != "application/vnd.github.raw+json" || read.authorization != "Bearer "+lease.Token {
			t.Errorf("a read asked %+v, want ref %s, the head commit of release/v7.1, the raw media type and the implement App's read token for acme", read, releaseHead)
		}
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleTester, commit: releaseHead}, roleFileLine{role: claim.RoleReviewer, commit: releaseHead})
	if warned := roleLogLines(&logs, "WARN"); len(warned) != 0 {
		t.Errorf("the reads warned %q, want nothing", warned)
	}
}

func TestRepeatedRoleLaunchesUseTheKeptHeadAndFile(t *testing.T) {
	t.Parallel()
	const text = "Use the repository's test commands.\n"
	github := newRoleFileGitHub(t, map[string]string{
		"/repos/acme/widgets/contents/.legion/roles/tester.md": text,
	})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	repo := ghrepo.MustParse("acme/widgets")

	for range 2 {
		role, err := files.read(t.Context(), repo, "main", claim.RoleTester)
		if err != nil || role.Text != text {
			t.Fatalf("launch role = %q, %v; want %q", role.Text, err, text)
		}
	}
	if heads, contents := len(github.branchReads()), len(github.contentsReads()); heads != 1 || contents != 1 {
		t.Fatalf("two launches on the same head asked GitHub for %d heads and %d files, want one of each", heads, contents)
	}
}

// The read of one role's definition, which a task's GitHub role makes where no read of the launch gave the
// role's type, goes through the caches of the launch's own read of the repository's roles: after that read
// at a commit it asks GitHub nothing; with nothing kept it asks for the branch head, the listing and the one
// file, with the token of the launch's read; and the launch's read after it asks only for the other files.
func TestARoleDefinitionReadAfterTheLaunchsReadAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	const roles = "/repos/acme/widgets/contents/.legion/roles"
	files := map[string]string{
		roles:                `[{"name":"fuzzer.md","type":"file","size":40},{"name":"prober.md","type":"file","size":46}]`,
		roles + "/fuzzer.md": "---\ntype: testing\n---\n# Fuzzer\n\nFuzz it.\n",
		roles + "/prober.md": "---\ntype: implementation\n---\n# Prober\n\nProbe it.\n",
	}
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := t.Context()

	github := newRoleFileGitHub(t, files)
	launched := newTestRoleFiles(github, nil, &bytes.Buffer{})
	if defined, err := launched.definedRoles(ctx, widgets, "main"); err != nil || len(defined) != 2 {
		t.Fatalf("the launch's read of the roles = %+v, %v; want fuzzer and prober", defined, err)
	}
	launchCharged, launchTotal := github.requests()
	defined, refused, err := launched.definitions(ctx, widgets, "main", []string{"fuzzer"})
	charged, total := github.requests()
	if err != nil || len(refused) != 0 || len(defined) != 1 || defined[0].Type != stepplan.TypeTesting ||
		charged != launchCharged || total != launchTotal {
		t.Fatalf("fuzzer's definition after the launch's read = %+v, %+v, %v after %d charged of %d requests; want its testing type "+
			"and no request past the launch's %d charged of %d", defined, refused, err, charged, total, launchCharged, launchTotal)
	}

	cold := newRoleFileGitHub(t, files)
	coldFiles := newTestRoleFiles(cold, nil, &bytes.Buffer{})
	defined, refused, err = coldFiles.definitions(ctx, widgets, "main", []string{"fuzzer"})
	charged, total = cold.requests()
	heads, reads := cold.branchReads(), cold.contentsReads()
	if err != nil || len(refused) != 0 || len(defined) != 1 || charged != 3 || total != 3 || !reflect.DeepEqual(heads, []string{"main"}) ||
		len(reads) != 2 || reads[0].path != roles || reads[1].path != roles+"/fuzzer.md" {
		t.Fatalf("fuzzer's definition with nothing kept = %+v, %+v, %v after %d charged of %d requests, heads %v and reads %+v; "+
			"want one head of main, the listing and fuzzer's file", defined, refused, err, charged, total, heads, reads)
	}
	readToken := string(appauth.Implement) + "-app-token-for-acme-read"
	if launchReads := github.contentsReads(); reads[0].authorization != launchReads[0].authorization || !strings.HasSuffix(reads[0].authorization, readToken) {
		t.Fatalf("the definition's read sent %q, and the launch's read %q; want the same token, the implement App's read token %q",
			reads[0].authorization, launchReads[0].authorization, readToken)
	}
	// The launch's read after it takes the head, the listing and fuzzer's file from the cache, and reads
	// prober's file alone.
	if all, err := coldFiles.definedRoles(ctx, widgets, "main"); err != nil || len(all) != 2 {
		t.Fatalf("the launch's read after fuzzer's definition = %+v, %v; want fuzzer and prober", all, err)
	}
	charged, total = cold.requests()
	reads = cold.contentsReads()
	if charged != 4 || total != 4 || len(cold.branchReads()) != 1 || len(reads) != 3 || reads[2].path != roles+"/prober.md" {
		t.Fatalf("the launch's read after fuzzer's definition brought the requests to %d charged of %d, heads %v and reads %+v; "+
			"want one more, prober's file", charged, total, cold.branchReads(), reads)
	}
}

const secondaryLimitBody = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`

func TestHeldStartRetriesSendOneHeadReadPerRateLimitPeriod(t *testing.T) {
	t.Parallel()
	const text = "Use the repository's test commands.\n"
	const retry = 30 * time.Second
	for _, tc := range []struct {
		name       string
		status     int
		header     http.Header
		body       string
		retryAfter time.Duration
	}{
		{name: "a 403 with Retry-After: 600", status: http.StatusForbidden, header: http.Header{"Retry-After": {"600"}}, body: secondaryLimitBody,
			retryAfter: 10 * time.Minute},
		{name: "a 429 with Retry-After: 300", status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"300"}}, body: secondaryLimitBody,
			retryAfter: 5 * time.Minute},
		{name: "a 403 that refuses access", status: http.StatusForbidden, header: http.Header{"X-RateLimit-Remaining": {"4999"}},
			body: `{"message":"Resource not accessible by integration"}`},
		{name: "a 502", status: http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": text})
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			now := time.Now()
			files.now = func() time.Time { return now }
			widgets := ghrepo.MustParse("acme/widgets")
			launch := func() {
				t.Helper()
				if role, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err != nil || role.Text != text {
					t.Fatalf("launch role = %q, %v; want the kept %q", role.Text, err, text)
				}
			}
			heads := func() int { return len(github.branchReads()) }
			wantHeads := func(want int, after string) {
				t.Helper()
				if got := heads() - 1; got != want {
					t.Fatalf("%s brought the head reads during GitHub's %d to %d, want %d", after, tc.status, got, want)
				}
			}

			launch()
			now = now.Add(30 * time.Minute)
			github.refuseHeads(tc.status, func() http.Header { return tc.header.Clone() }, tc.body)
			if tc.retryAfter == 0 {
				for range 10 {
					launch()
					now = now.Add(retry)
				}
				wantHeads(10, "10 held-start retries 30 s apart")
				return
			}

			retries := int(tc.retryAfter / retry)
			for i := range retries {
				if i > 0 {
					now = now.Add(retry)
				}
				launch()
			}
			wantHeads(1, fmt.Sprintf("%d held-start retries 30 s apart inside one Retry-After", retries))
			_, err := files.read(t.Context(), widgets, "main", claim.RoleImplementer)
			var refused *githubrest.Answer
			if !errors.As(err, &refused) || refused.Status != tc.status {
				t.Fatalf("a launch with no earlier copy during the Retry-After period = %v, want GitHub's %d", err, tc.status)
			}
			wantHeads(1, "a launch with no earlier copy during the Retry-After period")
			now = now.Add(retry)
			launch()
			wantHeads(2, "the retry at the end of the Retry-After period")
			now = now.Add(retry)
			launch()
			wantHeads(2, "a retry inside the next Retry-After period")
			files.invalidateHead(widgets, "main")
			launch()
			wantHeads(3, "a retry after a push notice")
			now = now.Add(tc.retryAfter - retry)
			launch()
			wantHeads(3, "the last retry inside the Retry-After period that the read after the push notice started")
			github.answer(http.StatusOK)
			now = now.Add(retry)
			launch()
			now = now.Add(retry)
			launch()
			wantHeads(4, "two retries after GitHub answers again")
			if reads := github.contentsReads(); len(reads) != 1 {
				t.Fatalf("GitHub was asked for the role file %d times, want once: %+v", len(reads), reads)
			}
		})
	}
}

func TestAnHourOfHeldStartRetriesStaysWithinItsRequestBound(t *testing.T) {
	t.Parallel()
	const text = "Use the repository's test commands.\n"
	headers := func(pairs ...string) func() http.Header {
		return func() http.Header {
			header := http.Header{}
			for i := 0; i < len(pairs); i += 2 {
				header.Set(pairs[i], pairs[i+1])
			}
			return header
		}
	}
	resetIn := func(wait time.Duration) func() http.Header {
		return func() http.Header {
			return headers("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(wait).Unix(), 10))()
		}
	}
	type refusal struct {
		status  int
		headers func() http.Header
		body    string
	}
	for _, tc := range []struct {
		name    string
		cold    bool
		refuse  *refusal
		answers time.Duration
		bound   int
		want    int
	}{
		{name: "a launch on an empty cache", cold: true, bound: 2, want: 2},
		{name: "steady state: GitHub answers", bound: 2, want: 2},
		{name: "a 403 with Retry-After: 60", refuse: &refusal{http.StatusForbidden, headers("Retry-After", "60"), secondaryLimitBody}, bound: 120, want: 60},
		{name: "a 403 with no requests left until a reset 20 minutes away", refuse: &refusal{http.StatusForbidden, resetIn(20 * time.Minute),
			`{"message":"API rate limit exceeded for installation ID 7."}`}, bound: 120, want: 3},
		{name: "a 403 for a secondary limit naming no time", refuse: &refusal{http.StatusForbidden, nil, secondaryLimitBody}, bound: 120, want: 60},
		{name: "a 403 naming the limit in its body alone", refuse: &refusal{http.StatusForbidden, headers("X-RateLimit-Remaining", "14671"),
			`{"message":"API rate limit exceeded for installation ID 7."}`}, bound: 120, want: 60},
		{name: "a 403 that refuses access", refuse: &refusal{http.StatusForbidden, headers("X-RateLimit-Remaining", "4999"),
			`{"message":"Resource not accessible by integration"}`}, bound: 120, want: 120},
		{name: "a 502", refuse: &refusal{http.StatusBadGateway, nil, ""}, bound: 120, want: 120},
		{name: "a 429 with Retry-After: 600, then answers", refuse: &refusal{http.StatusTooManyRequests, headers("Retry-After", "600"), secondaryLimitBody},
			answers: 10 * time.Minute, bound: 22, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": text})
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			now := time.Now()
			files.now = func() time.Time { return now }
			widgets := ghrepo.MustParse("acme/widgets")
			launch := func() {
				t.Helper()
				if role, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err != nil || role.Text != text {
					t.Fatalf("launch role = %q, %v; want %q", role.Text, err, text)
				}
			}

			if !tc.cold {
				launch()
				now = now.Add(30 * time.Minute)
			}
			warmCharged, warmTotal := github.requests()
			if tc.refuse != nil {
				github.refuseHeads(tc.refuse.status, tc.refuse.headers, tc.refuse.body)
			}
			retries := 120
			if tc.cold {
				retries = 1
			}
			for retry := range retries {
				if tc.answers > 0 && time.Duration(retry)*30*time.Second == tc.answers {
					github.answer(http.StatusOK)
				}
				launch()
				now = now.Add(30 * time.Second)
			}
			charged, total := github.requests()
			charged, total = charged-warmCharged, total-warmTotal
			t.Logf("%s: %d charged and %d total GitHub requests in %d launches 30 s apart; the bound is %d", tc.name, charged, total, retries, tc.bound)
			if charged > tc.bound || total > tc.bound {
				t.Errorf("%s: %d charged and %d total GitHub requests, more than the bound %d", tc.name, charged, total, tc.bound)
			}
			if charged != tc.want || total != tc.want {
				t.Errorf("%s: %d charged and %d total GitHub requests, want %d", tc.name, charged, total, tc.want)
			}
		})
	}
}

func TestABranchMovedBetweenTwoLaunchesIsReadAtEachCommit(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "Rules before the merge.\n", path + "@" + movedHead: "Rules after the merge.\n"})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	now := time.Now()
	files.now = func() time.Time { return now }
	widgets := ghrepo.MustParse("acme/widgets")

	if role, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || role.Text != "Rules before the merge.\n" {
		t.Fatalf("the first launch's read = %q, %v; want the text at %s", role.Text, err, mainHead)
	}
	github.moveBranch("main", movedHead)
	now = now.Add(30 * time.Minute)
	if role, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || role.Text != "Rules after the merge.\n" {
		t.Fatalf("the second launch's read = %q, %v; want the text at %s", role.Text, err, movedHead)
	}
	var refs []string
	for _, read := range github.contentsReads() {
		refs = append(refs, read.ref)
	}
	if want := []string{mainHead, movedHead}; !slices.Equal(refs, want) {
		t.Fatalf("the two launches read the file at %q, want each at the commit main stood at then: %q", refs, want)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleImplementer, commit: mainHead}, roleFileLine{role: claim.RoleImplementer, commit: movedHead})
}

func TestAPushThatDeletesARoleFileGivesTheNextLaunchNoFile(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	const before = "Rules before the push.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: before})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()

	if role, err := files.read(ctx, widgets, "main", claim.RoleImplementer); err != nil || role.Text != before {
		t.Fatalf("read before the push = %q, %v; want the file at %s", role.Text, err, mainHead)
	}
	github.moveBranch("main", movedHead)
	files.invalidateHead(widgets, "main")
	if role, err := files.read(ctx, widgets, "main", claim.RoleImplementer); err != nil || role.Text != "" {
		t.Fatalf("read after deletion = %q, %v; want no role file at %s", role.Text, err, movedHead)
	}
	var refs []string
	for _, read := range github.contentsReads() {
		refs = append(refs, read.ref)
	}
	if !slices.Equal(refs, []string{mainHead, movedHead}) {
		t.Fatalf("the two launches read the file at %q; want [%s %s]", refs, mainHead, movedHead)
	}
}

func TestAFailedRoleFileReadKeepsTheLastGoodCopy(t *testing.T) {
	t.Parallel()
	const merger = "Merge with a merge commit.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/merger.md": merger})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()

	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("first read = %q, %v; want the file's text", role.Text, err)
	}
	if role, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || role.Text != "" {
		t.Fatalf("first read of a missing file = %q, %v; want no text", role.Text, err)
	}
	github.answer(http.StatusBadGateway)
	files.invalidateHead(widgets, "main")
	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("read GitHub refused = %q, %v; want the last good copy", role.Text, err)
	}
	if role, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || role.Text != "" {
		t.Fatalf("read GitHub refused after a 404 = %q, %v; want the missing file it last answered", role.Text, err)
	}
	github.answer(http.StatusOK)
	github.moveBranch("main", movedHead)
	github.answerFiles(http.StatusBadGateway)
	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("read of the file at a newer head GitHub refused = %q, %v; want the last good copy", role.Text, err)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"),
		roleFileLine{role: claim.RoleMerger, commit: mainHead, also: []string{"502"}},
		roleFileLine{role: claim.RolePlanner, commit: mainHead, also: []string{"502"}},
		roleFileLine{role: claim.RoleMerger, commit: mainHead, also: []string{"502"}})
	if warned := roleLogLines(&logs, "WARN"); strings.Contains(warned[2], "commit="+movedHead) {
		t.Errorf("the fallback logged %q, which names as its copy's commit the head it could not read the file at, want the kept copy's commit", warned[2])
	}
	_, err := files.read(ctx, widgets, "main", claim.RoleTester)
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || !strings.Contains(err.Error(), "tester") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("read with no earlier copy = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}
}

func TestNoSuchCommitForTheFileAtAHeadReadsCommitIsAFailedRead(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	const before, after = "Test the original behavior.\n", "Test the changed behavior.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: before, path + "@" + movedHead: after})
	files, logs, waits := recordingRoleFiles(github)
	repo := ghrepo.MustParse("acme/widgets")
	ctx := t.Context()

	if role, err := files.read(ctx, repo, "main", claim.RoleTester); err != nil || role.Text != before {
		t.Fatalf("initial role = %q, %v, want %q", role.Text, err, before)
	}
	github.moveBranch("main", movedHead)
	files.invalidateHead(repo, "main")
	github.serveLater(movedHead, 2)
	if role, err := files.read(ctx, repo, "main", claim.RoleTester); err != nil || role.Text != before {
		t.Fatalf("role when GitHub cannot read the new commit = %q, %v, want the earlier file", role.Text, err)
	}
	if !slices.Equal(*waits, []time.Duration{roleFileRecheckWait}) {
		t.Errorf("waits = %v, want one delay of %s before retrying the same commit", *waits, roleFileRecheckWait)
	}
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{
		role: claim.RoleTester, commit: mainHead, also: []string{"no such commit"},
	})
	if role, err := files.read(ctx, repo, "main", claim.RoleTester); err != nil || role.Text != after {
		t.Fatalf("role after GitHub can read the new commit = %q, %v, want %q", role.Text, err, after)
	}
	var refs []string
	for _, read := range github.contentsReads() {
		refs = append(refs, read.ref)
	}
	if want := []string{mainHead, movedHead, movedHead, movedHead}; !slices.Equal(refs, want) {
		t.Fatalf("role file refs = %v, want %v", refs, want)
	}
}

func TestTheControllersRoleFileIsItsProjectsDefaultRepositorys(t *testing.T) {
	t.Parallel()
	const controller = "Answer requests in the thread.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": controller})
	var logs bytes.Buffer
	var asked []string
	defaultRepo, refusal := "acme/widgets", error(nil)
	files := newTestRoleFiles(github, func(_ context.Context, project string) (string, error) {
		asked = append(asked, project)
		return defaultRepo, refusal
	}, &logs)
	ctx := context.Background()

	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller = %q, %v; want the default repository's file", role.Text, err)
	}
	if reads := github.contentsReads(); len(reads) != 1 || reads[0].path != "/repos/acme/widgets/contents/.legion/roles/controller.md" || reads[0].ref != trunkHead {
		t.Fatalf("GitHub answered %+v, want one read of controller.md at %s, the head commit of the default branch trunk", reads, trunkHead)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleController, commit: trunkHead})
	refusal = errors.New("the project list answered 503")
	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller while Dispatch refuses = %q, %v; want the last answer", role.Text, err)
	}
	warned := roleLogLines(&logs, "WARN")
	if len(warned) != 1 || !strings.Contains(warned[0], "role=controller") || !strings.Contains(warned[0], "commit="+trunkHead) {
		t.Errorf("the fallback logged %q, want one WARN naming the role and the commit of the copy it kept", warned)
	}

	defaultRepo, refusal = "", nil
	if role, err := files.controller(ctx); err != nil || role.Text != "" {
		t.Fatalf("controller of a project with no default repository = %q, %v; want none", role.Text, err)
	}
	if reads := github.contentsReads(); len(reads) != 1 {
		t.Fatalf("a project with no default repository read %d files, want none past the first", len(reads)-1)
	}
	if len(asked) != 3 || asked[0] != "ACME" {
		t.Fatalf("Dispatch was asked for %v, want the project ACME at each read", asked)
	}

	fresh := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "", errors.New("the project list answered 503") }, &logs)
	if _, err := fresh.controller(ctx); err == nil || !strings.Contains(err.Error(), "ACME") || !strings.Contains(err.Error(), "controller") {
		t.Fatalf("controller with no earlier answer while Dispatch refuses = %v, want a failure naming the project and the role", err)
	}
}

func TestAnUnsureAnswerNeverReplacesTheControllersLastGoodFile(t *testing.T) {
	t.Parallel()
	const controller = "Answer requests in the thread.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": controller})
	var refusal error
	var logs bytes.Buffer
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) {
		return "acme/widgets", refusal
	}, &logs)
	ctx := t.Context()

	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("initial controller role = %q, %v; want the default repository's file", role.Text, err)
	}
	github.moveBranch("trunk", movedHead)
	files.invalidateHead(ghrepo.MustParse("acme/widgets"), "trunk")
	github.answerFiles(http.StatusNotFound)
	if role, err := files.controller(ctx); err != nil || role.Text != "" {
		t.Fatalf("controller role after an ambiguous GitHub 404 = %q, %v; want no file", role.Text, err)
	}
	refusal = errors.New("the project list answered 503")
	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller role after Dispatch fails = %q, %v; want the last good file", role.Text, err)
	}
}

func TestARoleFilesModeIsReadAtLoadAndAnUnknownOneIsRefused(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead:  "---\nmode: replace\n---\n# Tester\n",
		path + "@" + movedHead: "---\nmode: merge\n---\n# Tester, merged\n",
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	replaced := prompts.RepositoryRole{Mode: prompts.Replace, Text: "# Tester\n"}

	if role, err := files.read(ctx, widgets, "main", claim.RoleTester); err != nil || role != replaced {
		t.Fatalf("read of a file whose mode is replace = %+v, %v; want %+v", role, err, replaced)
	}
	github.moveBranch("main", movedHead)
	files.invalidateHead(widgets, "main")
	if role, err := files.read(ctx, widgets, "main", claim.RoleTester); err != nil || role != replaced {
		t.Fatalf("read of a file whose mode is merge = %+v, %v; want the last good copy, %+v", role, err, replaced)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"), roleFileLine{role: claim.RoleTester, commit: mainHead, also: []string{"merge"}})

	fresh := newTestRoleFiles(github, nil, &logs)
	role, err := fresh.read(ctx, widgets, "main", claim.RoleTester)
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || !strings.Contains(err.Error(), "tester") || !strings.Contains(err.Error(), "merge") {
		t.Fatalf("read of a file whose mode is merge, with no earlier copy = %+v, %v; want a failure naming the repository, the role and the mode", role, err)
	}
}

func TestARoleFileForANameOfItsOwnDefinesARole(t *testing.T) {
	t.Parallel()
	const roles = "/repos/acme/widgets/contents/.legion/roles/"
	huge := "---\ntype: testing\n---\n" + strings.Repeat("p", 70000)
	github := newRoleFileGitHub(t, map[string]string{
		strings.TrimSuffix(roles, "/"): `[{"name":"fuzzer.md","type":"file","size":63},{"name":"binary.md","type":"file","size":31},` +
			`{"name":"untyped.md","type":"file","size":33},{"name":"merged.md","type":"file","size":42},{"name":"huge.md","type":"file","size":70022}]`,
		roles + "fuzzer.md":  "---\ntype: testing\nmodel: fuzz-model\n---\n\n# Fuzzer\n\nFuzz the parser.\n",
		roles + "binary.md":  "---\ntype: testing\n---\n# Binary \xff\n",
		roles + "untyped.md": "---\nmodel: fuzz-model\n---\n# Untyped\n",
		roles + "merged.md":  "---\nmode: merge\ntype: testing\n---\n# Merged\n",
		roles + "huge.md":    huge,
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()

	defined, refused, err := files.definitions(ctx, widgets, "release/v7.1", []string{"fuzzer", "absent", "ghost", "huge"})
	want := []stepplan.PlanRole{{Name: "fuzzer", Type: stepplan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}}
	if err != nil || len(refused) != 1 || !reflect.DeepEqual(defined, want) {
		t.Fatalf("definitions of fuzzer, absent, ghost and huge = %+v, %+v, %v; want %+v and huge's refusal", defined, refused, err, want)
	}
	if reason := refused["huge"].Reason; !strings.Contains(reason, ".legion/roles/huge.md") || !strings.Contains(reason, "70022") || !strings.Contains(reason, "65536") {
		t.Errorf("huge's refusal = %q, want it to name the file, its 70022 bytes and the 65536 a role file may hold", reason)
	}
	var paths []string
	for _, read := range github.contentsReads() {
		paths = append(paths, read.path)
		if read.ref != releaseHead {
			t.Errorf("a read asked %+v, want ref %s, the head commit of release/v7.1", read, releaseHead)
		}
	}
	if wantPaths := []string{strings.TrimSuffix(roles, "/"), roles + "fuzzer.md"}; !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("definitions of four names read %v, want the listing and fuzzer's file alone: %v", paths, wantPaths)
	}
	if heads := github.branchReads(); len(heads) != 1 {
		t.Fatalf("definitions of four names read the head of release/v7.1 %d times (%v), want once for all", len(heads), heads)
	}

	defined, refused, err = files.definitions(ctx, widgets, "release/v7.1", []string{"binary", "untyped", "merged"})
	if err != nil || len(defined) != 0 || len(refused) != 3 {
		t.Fatalf("definitions of binary, untyped and merged = %+v, %+v, %v; want three refusals and no role", defined, refused, err)
	}
	for name, words := range map[string][]string{
		"binary":  {".legion/roles/binary.md", "UTF-8"},
		"untyped": {".legion/roles/untyped.md", "no type"},
		"merged":  {".legion/roles/merged.md", "mode"},
	} {
		reason, ok := refused[name]
		if !ok || reason.Task != "" || !strings.HasSuffix(reason.Reason, ".") {
			t.Errorf("refusal of %s = %+v (%t), want a reason of the whole plan that ends its sentence", name, reason, ok)
		}
		for _, word := range append(words, "acme/widgets", releaseHead) {
			if !strings.Contains(reason.Reason, word) {
				t.Errorf("refusal of %s = %q, want it to name %q", name, reason.Reason, word)
			}
		}
	}

	github.answer(http.StatusBadGateway)
	files.invalidateHead(widgets, "release/v7.1")
	for what, roleFiles := range map[string]*repositoryRoles{"with the copy kept": files, "with no copy kept": newTestRoleFiles(github, nil, &logs)} {
		defined, refused, err := roleFiles.definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err == nil || !strings.Contains(err.Error(), ".legion/roles/fuzzer.md") || !strings.Contains(err.Error(), "acme/widgets") {
			t.Fatalf("definitions while GitHub refuses, %s = %+v, %+v, %v; want a failure naming the file and the repository", what, defined, refused, err)
		}
	}
}

func TestAnOwnerIsToldTheRolesItsRepositorysFilesDefine(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	file := func(name, typ string) string { return `{"name":"` + name + `","type":"` + typ + `"}` }
	github := newRoleFileGitHub(t, map[string]string{
		dir + "@" + releaseHead: "[" + strings.Join([]string{file("fuzzer.md", "file"), file("auditor.md", "file"), file("untyped.md", "file"),
			file("tester.md", "file"), file("notes.txt", "file"), file("drafts.md", "dir")}, ",") + "]",
		dir + "/fuzzer.md":  "---\ntype: testing\nmodel: fuzz-model\n---\n# Fuzzer\n",
		dir + "/auditor.md": "---\ntype: review\n---\n# Auditor\n",
		dir + "/untyped.md": "---\nmodel: fuzz-model\n---\n# Untyped\n",
		dir + "/tester.md":  "# The tester's own words\n",
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	want := []stepplan.PlanRole{
		{Name: "auditor", Type: stepplan.TypeReview, Prompt: "# Auditor\n"},
		{Name: "fuzzer", Type: stepplan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n"},
	}

	got, err := files.definedRoles(ctx, widgets, "release/v7.1")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("definedRoles of release/v7.1 = %+v, %v; want %+v", got, err, want)
	}
	if !strings.Contains(logs.String(), ".legion/roles/untyped.md") {
		t.Errorf("the log = %q, want the file that defines no role named", logs.String())
	}
	if got, err := files.definedRoles(ctx, widgets, "main"); err != nil || len(got) != 0 {
		t.Errorf("definedRoles of main, whose commit holds no .legion/roles = %+v, %v; want none", got, err)
	}

	github.answer(http.StatusBadGateway)
	files.invalidateHead(widgets, "release/v7.1")
	if got, err := files.definedRoles(ctx, widgets, "release/v7.1"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("definedRoles while GitHub refuses = %+v, %v; want the roles last read, %+v", got, err, want)
	}
	if got, err := newTestRoleFiles(github, nil, &logs).definedRoles(ctx, widgets, "release/v7.1"); err == nil || !strings.Contains(err.Error(), "acme/widgets") {
		t.Errorf("definedRoles of a reader that holds no listing while GitHub refuses = %+v, %v; want a failure naming the repository", got, err)
	}
}

func TestTheRoleFileListingKeepsEveryFileADirectReadFinds(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	fuzzer := "---\ntype: testing\n---\n# Fuzzer\n"
	wantFuzzer := []stepplan.PlanRole{{Name: "fuzzer", Type: stepplan.TypeTesting, Prompt: "# Fuzzer\n"}}
	t.Run("a symlink is read as a file", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{dir: `[{"name":"fuzzer.md","type":"symlink","size":24}]`, dir + "/fuzzer.md": fuzzer})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err != nil || len(refused) != 0 || !reflect.DeepEqual(defined, wantFuzzer) {
			t.Fatalf("definitions of fuzzer, a listed symlink = %+v, %+v, %v; want %+v", defined, refused, err, wantFuzzer)
		}
	})
	t.Run("a .legion/roles that is a file lists no role", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{dir: `{"name":"roles","type":"file","size":7}`})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err != nil || len(refused) != 0 || len(defined) != 0 {
			t.Fatalf("definitions of fuzzer where .legion/roles is a file = %+v, %+v, %v; want no role and no failure", defined, refused, err)
		}
	})
	t.Run("a name a full listing lacks is read directly", func(t *testing.T) {
		entries := make([]string, 1000)
		for i := range entries {
			entries[i] = fmt.Sprintf(`{"name":"other%04d.md","type":"file","size":30}`, i)
		}
		github := newRoleFileGitHub(t, map[string]string{dir: "[" + strings.Join(entries, ",") + "]", dir + "/fuzzer.md": fuzzer})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer", "absent"})
		if err != nil || len(refused) != 0 || !reflect.DeepEqual(defined, wantFuzzer) {
			t.Fatalf("definitions of fuzzer and absent over a listing of 1,000 others = %+v, %+v, %v; want %+v", defined, refused, err, wantFuzzer)
		}
	})
	t.Run("the owner's list reads no file listed over the bound", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{
			dir:                `[{"name":"fuzzer.md","type":"file","size":32},{"name":"huge.md","type":"file","size":70000}]`,
			dir + "/fuzzer.md": fuzzer,
			dir + "/huge.md":   "---\ntype: testing\n---\n" + strings.Repeat("p", 70000),
		})
		var logs bytes.Buffer
		got, err := newTestRoleFiles(github, nil, &logs).definedRoles(ctx, widgets, "release/v7.1")
		if err != nil || !reflect.DeepEqual(got, wantFuzzer) {
			t.Fatalf("definedRoles = %+v, %v; want %+v", got, err, wantFuzzer)
		}
		for _, read := range github.contentsReads() {
			if read.path == dir+"/huge.md" {
				t.Fatalf("definedRoles read %s, which the listing sizes at 70000 bytes", read.path)
			}
		}
		if !strings.Contains(logs.String(), ".legion/roles/huge.md") {
			t.Errorf("the log = %q, want the file over the bound named", logs.String())
		}
	})
}

func TestCustomRoleFileReadsStopAtTheSizeLimit(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	const front = "---\ntype: testing\n---\n"
	exactPrompt := strings.Repeat("p", 65536-len(front))
	oversized := front + exactPrompt + "x"
	overlay := "---\nmode: overlay\n---\n" + exactPrompt + "This overlay is longer than 64 KiB.\n"
	symlink := `[{"name":"large.md","type":"symlink","size":8},{"name":"fuzzer.md","type":"file","size":65536}]`
	entry := `{"name":"ignored","type":"dir","size":0}`
	full := "[" + strings.Repeat(entry+",", 999) + entry + "]"
	for _, tc := range []struct {
		name, listing string
		owner         bool
	}{
		{"symlink target", symlink, true},
		{"name omitted from a full listing", full, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newRoleFileGitHub(t, map[string]string{
				dir:                     tc.listing,
				dir + "/large.md":       oversized,
				dir + "/fuzzer.md":      front + exactPrompt,
				dir + "/implementer.md": overlay,
			})
			github.mu.Lock()
			github.truncatedPath = dir + "/large.md"
			github.mu.Unlock()
			files, logs, _ := recordingRoleFiles(github)
			ctx := context.Background()
			widgets := ghrepo.MustParse("acme/widgets")
			const reason = "it is at least 65537 bytes, more than the 65536 a role file may hold"

			defined, refused, err := files.definitions(ctx, widgets, "main", []string{"large", "fuzzer"})
			if err != nil || len(defined) != 1 || defined[0].Name != "fuzzer" || defined[0].Prompt != exactPrompt {
				t.Fatalf("definitions returned %d roles, %v; want only fuzzer with its full prompt at the size limit", len(defined), err)
			}
			if got := refused["large"].Reason; len(refused) != 1 || !strings.Contains(got, ".legion/roles/large.md") || !strings.Contains(got, reason) {
				t.Fatalf("definitions refusals = %v; want only a size refusal naming large.md", refused)
			}

			if tc.owner {
				if _, err := files.definedRoleListing(ctx, widgets, "main"); err != nil {
					t.Fatalf("owner's first directory read: %v", err)
				}
				github.moveBranch("main", movedHead)
				files.invalidateHead(widgets, "main")
				github.mu.Lock()
				github.unservedPath = dir + "/large.md"
				github.mu.Unlock()
				github.serveLater(mainHead, 2)
				roles, err := files.definedRoles(ctx, widgets, "main")
				if err != nil || len(roles) != 1 || roles[0].Name != "fuzzer" || roles[0].Prompt != exactPrompt {
					t.Fatalf("owner's roles = %d roles, %v; want only fuzzer with its full prompt at the size limit", len(roles), err)
				}
				warned := roleLogLines(logs, "WARN")
				if len(warned) != 1 || !strings.Contains(warned[0], movedHead) || !strings.Contains(warned[0], "/large.md") || !strings.Contains(warned[0], reason) {
					t.Fatalf("owner's role warning = %q; want the size refusal naming large.md", warned)
				}
				builtIn, err := files.read(ctx, widgets, "main", claim.RoleImplementer)
				if err != nil || builtIn.Mode != prompts.Overlay || builtIn.Text != strings.TrimPrefix(overlay, "---\nmode: overlay\n---\n") {
					t.Fatalf("built-in overlay returned %d bytes, mode %v, err %v; want all overlay text", len(builtIn.Text), builtIn.Mode, err)
				}
			}
		})
	}
}

func (g *roleFileGitHub) hold(trees, blobs map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trees, g.blobs = trees, blobs
}

func TestTheControllerIsGivenItsDefaultRepositorysSkills(t *testing.T) {
	t.Parallel()
	const file = "---\nmode: replace\n---\n# Controller\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": file})
	blobs := map[string]string{
		"filing-skill":       "---\nname: filing\n---\nFollow references/procedure.md.\n",
		"procedure":          "The procedure's marker.\n",
		"script":             "#!/bin/sh\n",
		"review-skill":       "---\nname: review\n---\nFollow references/checklist.md.\n",
		"checklist":          "The checklist's marker.\n",
		"filing-skill-moved": "---\nname: filing\n---\nThe moved skill.\n",
	}
	github.hold(map[string]string{
		trunkHead: `{"tree":[{"path":".claude","mode":"040000","type":"tree","sha":"claude"},` +
			`{"path":".omp","mode":"040000","type":"tree","sha":"omp"},{"path":"README.md","mode":"100644","type":"blob","sha":"readme"}]}`,
		"omp": `{"tree":[{"path":"settings.json","mode":"100644","type":"blob","sha":"settings"},` +
			`{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills"}]}`,
		"omp-skills": `{"tree":[{"path":"filing","mode":"040000","type":"tree","sha":"filing"},` +
			`{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill"},` +
			`{"path":"filing/references","mode":"040000","type":"tree","sha":"filing-references"},` +
			`{"path":"filing/references/procedure.md","mode":"100644","type":"blob","sha":"procedure"},` +
			`{"path":"filing/scripts/file.sh","mode":"100755","type":"blob","sha":"script"}]}`,
		"claude": `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"claude-skills"}]}`,
		"claude-skills": `{"tree":[{"path":"review/SKILL.md","mode":"100644","type":"blob","sha":"review-skill"},` +
			`{"path":"review/references/checklist.md","mode":"100644","type":"blob","sha":"checklist"}]}`,
		movedHead:          `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp-moved"}]}`,
		"omp-moved":        `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills-moved"}]}`,
		"omp-skills-moved": `{"tree":[{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill-moved"}]}`,
	}, blobs)
	want := []api.RepositorySkillFile{
		{Path: ".omp/skills/filing/SKILL.md", Content: []byte(blobs["filing-skill"])},
		{Path: ".omp/skills/filing/references/procedure.md", Content: []byte(blobs["procedure"])},
		{Path: ".omp/skills/filing/scripts/file.sh", Content: []byte(blobs["script"]), Executable: true},
		{Path: ".claude/skills/review/SKILL.md", Content: []byte(blobs["review-skill"])},
		{Path: ".claude/skills/review/references/checklist.md", Content: []byte(blobs["checklist"])},
	}
	defaultRepo := func(context.Context, string) (string, error) { return "acme/widgets", nil }
	var logs bytes.Buffer
	files := newTestRoleFiles(github, defaultRepo, &logs)
	ctx := context.Background()

	read, err := files.controllerRepository(ctx)
	if err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository = %q, %+v, %v; want the file as GitHub holds it and %+v", read.Role, read.Skills, err, want)
	}
	trees, blobsRead := github.treesAndBlobsRead()
	if len(trees) == 0 || trees[0] != trunkHead || len(blobsRead) != len(want) {
		t.Fatalf("GitHub was asked the trees %q and the blobs %q; want first the tree of %s, the commit controller.md was read at, and one blob for each file of a skill",
			trees, blobsRead, trunkHead)
	}
	if skills := files.controllerSkills(); !reflect.DeepEqual(skills, want) {
		t.Fatalf("controllerSkills = %+v, want the skills of the last read", skills)
	}
	if role, err := files.controller(ctx); err != nil || role != (prompts.RepositoryRole{Mode: prompts.Replace, Text: "# Controller\n"}) {
		t.Fatalf("controller = %+v, %v; want the file's mode and its text after the front matter", role, err)
	}
	if againTrees, again := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(again) != len(want) {
		t.Fatalf("a second read at the same commit asked GitHub the trees %q and the blobs %q, want no tree or blob it read before asked again",
			againTrees[len(trees):], again[len(want):])
	}

	github.moveBranch("trunk", movedHead)
	files.invalidateHead(ghrepo.MustParse("acme/widgets"), "trunk")
	github.answerBlobs(http.StatusBadGateway)
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository while GitHub refuses a blob = %q, %+v, %v; want the last good copy", read.Role, read.Skills, err)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"), roleFileLine{role: claim.RoleController, commit: trunkHead, also: []string{"502"}})
	fresh := newTestRoleFiles(github, defaultRepo, &logs)
	if _, err := fresh.controllerRepository(ctx); err == nil || !strings.Contains(err.Error(), "acme/widgets") ||
		!strings.Contains(err.Error(), "controller") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("controllerRepository with no earlier copy while GitHub refuses a blob = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}
}

func (g *roleFileGitHub) serveLater(commit string, times int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unserved == nil {
		g.unserved = map[string]int{}
	}
	g.unserved[commit] = times
}

func recordingRoleFiles(github *roleFileGitHub) (files *repositoryRoles, logs *bytes.Buffer, waits *[]time.Duration) {
	logs, waits = &bytes.Buffer{}, &[]time.Duration{}
	files = newTestRoleFiles(github, nil, logs)
	files.wait = func(d time.Duration) <-chan time.Time {
		*waits = append(*waits, d)
		ended := make(chan time.Time, 1)
		ended <- time.Time{}
		return ended
	}
	return files, logs, waits
}

// serveLaterAt makes GitHub answer the first read of each of paths at commit as a read of a commit that it does
// not know yet.
func (g *roleFileGitHub) serveLaterAt(commit string, paths ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unservedAt == nil {
		g.unservedAt = map[string]int{}
	}
	for _, path := range paths {
		g.unservedAt[path+"@"+commit] = 1
	}
}

// The read of one role's definition that a task's GitHub role makes where no read of the pass gave the role's
// type (the last row of the request table, where main makes no request) makes, in an hour of passes of one held
// start over one repository, branch and role, the requests that each case counts. A head read is kept 30
// minutes, or until a push notice; the listing and the file are kept for each head commit; a commit that GitHub
// does not know yet costs one more read of each; a failed head read is kept only through a rate limit's hold.
// Each part costs at most one read per pass, and one more of the listing and the file, so the passes bound the
// hour: push notices beyond one for each pass add nothing.
func TestTheOneRoleReadOfAnHourOfPassesMakesTheseRequests(t *testing.T) {
	t.Parallel()
	const roles = "/repos/acme/widgets/contents/.legion/roles"
	const file = roles + "/fuzzer.md"
	files := map[string]string{
		roles: `[{"name":"fuzzer.md","type":"file","size":40}]`,
		file:  "---\ntype: testing\n---\n# Fuzzer\n\nFuzz it.\n",
	}
	widgets := ghrepo.MustParse("acme/widgets")
	var everyHalfMinute, retrySpacing []time.Duration
	for at := time.Duration(0); at < time.Hour; at += 30 * time.Second {
		everyHalfMinute = append(everyHalfMinute, at)
	}
	// The issue reconcile retries a task issue 30 s after a failed pass, and doubles the wait up to 10 minutes
	// (productionRepositoryReads).
	retry := productionRepositoryReads().retry
	for at, wait := time.Duration(0), retry.Initial; at < time.Hour; at, wait = at+wait, min(2*wait, retry.Max) {
		retrySpacing = append(retrySpacing, at)
	}
	type counts struct{ heads, listings, files, readsAgain, total int }
	for _, tc := range []struct {
		name   string
		passes []time.Duration
		push   bool
		status int
		body   string
		want   counts
	}{
		{name: "a pass every 30 s with no push", passes: everyHalfMinute, want: counts{2, 1, 1, 0, 4}},
		{name: "a pass every 30 s, each after the first after a push to a commit that GitHub does not know yet", passes: everyHalfMinute, push: true,
			want: counts{120, 120, 120, 238, 598}},
		{name: "a pass at each retry of the issue reconcile, each after the first after such a push", passes: retrySpacing, push: true,
			want: counts{10, 10, 10, 18, 48}},
		{name: "a pass every 30 s while GitHub answers each head read 502", passes: everyHalfMinute, status: http.StatusBadGateway,
			want: counts{120, 0, 0, 0, 120}},
		{name: "a pass every 30 s while GitHub answers each head read with a secondary limit that names no time", passes: everyHalfMinute,
			status: http.StatusTooManyRequests, body: secondaryLimitBody, want: counts{60, 0, 0, 0, 60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, files)
			roleFiles := newTestRoleFiles(github, nil, &bytes.Buffer{})
			start := time.Now()
			now := start
			roleFiles.now = func() time.Time { return now }
			roleFiles.wait = func(time.Duration) <-chan time.Time {
				ended := make(chan time.Time, 1)
				ended <- now
				return ended
			}
			if tc.status != 0 {
				github.refuseHeads(tc.status, nil, tc.body)
			}
			for i, at := range tc.passes {
				now = start.Add(at)
				if tc.push && i > 0 {
					commit := fmt.Sprintf("%040x", i)
					github.moveBranch("main", commit)
					github.serveLaterAt(commit, roles, file)
					roleFiles.invalidateHead(widgets, "main")
				}
				_, _, _ = roleFiles.definitions(t.Context(), widgets, "main", []string{"fuzzer"})
			}
			got := counts{heads: len(github.branchReads())}
			seen := map[string]bool{}
			for _, read := range github.contentsReads() {
				switch at := read.path + "@" + read.ref; {
				case seen[at]:
					got.readsAgain++
				case read.path == roles:
					seen[at] = true
					got.listings++
				case read.path == file:
					seen[at] = true
					got.files++
				}
			}
			charged, total := github.requests()
			got.total = total
			t.Logf("HOUR %s: %d passes: %d head reads, %d listing reads, %d file reads, %d reads again of a path at a commit already read; %d requests, %d charged",
				tc.name, len(tc.passes), got.heads, got.listings, got.files, got.readsAgain, total, charged)
			if got != tc.want || got.total != got.heads+got.listings+got.files+got.readsAgain {
				t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
			}
		})
	}
}
