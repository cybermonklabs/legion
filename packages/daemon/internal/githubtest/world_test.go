package githubtest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The repository and branch state of the World's captures (testdata/captured/README.md, "The
// World's captures"): $R, $S, $P/notes, $H and the file the branch adds.
const (
	worldOwner  = "cybermonklabs"
	worldRepo   = "legion-verdict-scratch"
	worldStamp  = "20261218T070559Z"
	worldBranch = "legion-capture/" + worldStamp + "/notes"
	worldHead   = "f0dde72bd941f20928322446b087e4811357c130"
	worldNotes  = "capture-" + worldStamp + "/NOTES.md"
	worldFact   = "The capture of " + worldStamp + " for the stand-in GitHub: FACT-capture-" + worldStamp + ".\n"
)

// captureWorld is the World in the state of the captured repository: the private repository with the
// branch that adds the notes file and pull request 1 from it, an App that may write its owner and an
// App that may only read it.
func captureWorld(t testing.TB, allowAll bool) *World {
	t.Helper()
	return NewWorld(t, WorldSpec{
		Apps: []App{
			{Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement", Owners: map[string]string{worldOwner: "write"}},
			{Slug: "legion-review", ID: 102, Login: "legion-reviewer[bot]", Role: "review", Owners: map[string]string{worldOwner: "read"}},
		},
		Repos: []Repo{{
			Owner: worldOwner, Name: worldRepo, Private: true, DefaultBranch: "main",
			Files: map[string]map[string]string{worldBranch: {worldNotes: worldFact}},
			Pulls: []Pull{{
				Number: 1, Title: "capture " + worldStamp + ": the pull request the stand-in GitHub's captures read",
				Head: worldHead, HeadRef: worldBranch, Base: "main", State: "open",
			}},
		}},
		AllowAll: allowAll,
	})
}

// worldRow is one capture of the World's: the request the README gives for it, sent with a token of
// app, and the fields of the answer compared with the capture's.
type worldRow struct {
	capture      string
	app          string
	method, path string
	request      map[string]string
	// literal are the paths (valueAt) whose value is the capture's.
	literal []string
	// typed are the paths whose JSON type is the capture's: a value the World holds as its own (an
	// id, a login, an address).
	typed []string
	// content compares the decoded `content` of a file with the capture's.
	content bool
}

// worldRows are the World's captures, in the order GitHub was sent them.
var worldRows = []worldRow{
	{
		capture: "repo-get-200", app: "legion-implement", method: http.MethodGet, path: "",
		literal: []string{"name", "full_name", "private", "visibility", "default_branch", "owner.login"},
		typed:   []string{"id", "html_url", "owner.id"},
	},
	{
		capture: "contents-get-200", app: "legion-implement", method: http.MethodGet, path: "/contents/" + worldNotes + "?ref=" + worldBranch,
		literal: []string{"type", "encoding", "name", "path", "size", "sha"},
		typed:   []string{"html_url", "download_url"},
		content: true,
	},
	{
		capture: "contents-get-404", app: "legion-implement", method: http.MethodGet, path: "/contents/capture-" + worldStamp + "/MISSING.md?ref=" + worldBranch,
		literal: []string{"message", "status"},
	},
	{
		capture: "pull-get-200", app: "legion-implement", method: http.MethodGet, path: "/pulls/1",
		literal: []string{"number", "state", "title", "head.ref", "head.sha", "base.ref"},
		typed: []string{
			"id", "user.login", "html_url", "updated_at", "closed_at", "merged_at", "mergeable", "mergeable_state",
			"merge_commit_sha", "requested_reviewers", "requested_teams",
		},
	},
	{
		capture: "pull-review-create-200", app: "legion-implement", method: http.MethodPost, path: "/pulls/1/reviews",
		request: map[string]string{"commit_id": worldHead, "body": "capture " + worldStamp + ": a review the captures make, deleted after them"},
		literal: []string{"state", "body", "commit_id"},
		typed:   []string{"id", "user.login", "html_url"},
	},
	{
		capture: "pull-reviews-200", app: "legion-implement", method: http.MethodGet, path: "/pulls/1/reviews",
		literal: []string{"#", "[0].state", "[0].body", "[0].commit_id"},
		typed:   []string{"[0].id", "[0].user.login"},
	},
	{
		capture: "issue-comment-create-201", app: "legion-implement", method: http.MethodPost, path: "/issues/1/comments",
		request: map[string]string{"body": "capture " + worldStamp + ": a comment the captures make, deleted after them"},
		literal: []string{"body"},
		typed:   []string{"id", "user.login", "html_url", "created_at"},
	},
	{
		capture: "issue-comments-200", app: "legion-implement", method: http.MethodGet, path: "/issues/1/comments",
		literal: []string{"#", "[0].body"},
		typed:   []string{"[0].id", "[0].user.login"},
	},
	{
		capture: "issue-comment-create-refused", app: "legion-review", method: http.MethodPost, path: "/issues/1/comments",
		request: map[string]string{"body": "capture " + worldStamp + ": a write the read-only token cannot make"},
		literal: []string{"message", "documentation_url", "status"},
	},
}

// testTheWorldAnswersEachShapeAsGitHubAnswered runs the World's rows of
// TestTheFakeAnswersEachShapeAsGitHubAnswered, in order, on one World.
func testTheWorldAnswersEachShapeAsGitHubAnswered(t *testing.T) {
	w := captureWorld(t, false)
	for _, row := range worldRows {
		t.Run(row.capture, func(t *testing.T) { checkWorldRow(t, t.Errorf, w, row) })
	}
}

// checkWorldRow sends row's request to w with a token of row.app and reports each way its answer
// differs from the capture to report, naming the route.
func checkWorldRow(t *testing.T, report func(string, ...any), w *World, row worldRow) {
	t.Helper()
	want := readCaptured(t, row.capture)
	grant, err := w.Token(row.app, worldOwner, false, worldRepo)
	if err != nil {
		report("%s: the World minted no token of %s on %s: %v", row.capture, row.app, worldOwner, err)
		return
	}
	route := row.method + " /repos/" + worldOwner + "/" + worldRepo + strings.SplitN(row.path, "?", 2)[0]
	status, body := sendAs(t, row.method, w.URL()+"/repos/"+worldOwner+"/"+worldRepo+row.path, grant.Token, row.request)
	if status != want.Status {
		report("%s = %d %s, want %d as GitHub answered", route, status, body, want.Status)
		return
	}
	for _, path := range row.literal {
		got, gotOK := valueAt([]byte(body), path)
		captured, capturedOK := valueAt(want.Body, path)
		if !capturedOK {
			t.Fatalf("the capture %s holds no %s", row.capture, path)
		}
		if !gotOK || !reflect.DeepEqual(got, captured) {
			report("%s answered %s %v, want %v as GitHub answered", route, path, got, captured)
		}
	}
	for _, path := range row.typed {
		got, gotOK := valueAt([]byte(body), path)
		captured, capturedOK := valueAt(want.Body, path)
		if !capturedOK {
			t.Fatalf("the capture %s holds no %s", row.capture, path)
		}
		if !gotOK || reflect.TypeOf(got) != reflect.TypeOf(captured) {
			report("%s answered %s %#v, want a JSON value of the type GitHub answered, %#v", route, path, got, captured)
		}
	}
	if row.content {
		got, _ := valueAt([]byte(body), "content")
		captured, _ := valueAt(want.Body, "content")
		if decoded, wanted := decodeContent(got), decodeContent(captured); decoded == "" || decoded != wanted {
			report("%s answered the content %q, want %q as GitHub answered", route, decoded, wanted)
		}
	}
}

// decodeContent is a contents answer's `content`, base64 with line breaks, decoded; "" for one that
// is no such string.
func decodeContent(content any) string {
	text, ok := content.(string)
	if !ok {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(text, "\n", ""))
	if err != nil {
		return ""
	}
	return string(decoded)
}

// sendAs makes one request of the World with token, its request a JSON object, and answers the
// status and body.
func sendAs(t *testing.T, method, url, token string, request map[string]string) (int, string) {
	t.Helper()
	var payload io.Reader
	if request != nil {
		encoded, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, url, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}

// valueAt is the value at path of the JSON document body: dot-separated keys, `[N]` for an array's
// element and `#` for an array's length.
func valueAt(body []byte, path string) (any, bool) {
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, false
	}
	for _, step := range strings.Split(strings.ReplaceAll(path, "[", ".["), ".") {
		switch {
		case step == "":
		case step == "#":
			list, ok := value.([]any)
			if !ok {
				return nil, false
			}
			value = float64(len(list))
		case strings.HasPrefix(step, "["):
			index, err := strconv.Atoi(strings.Trim(step, "[]"))
			list, ok := value.([]any)
			if err != nil || !ok || index >= len(list) {
				return nil, false
			}
			value = list[index]
		default:
			object, ok := value.(map[string]any)
			if !ok {
				return nil, false
			}
			if value, ok = object[step]; !ok {
				return nil, false
			}
		}
	}
	return value, true
}

// ghConfigDir writes a gh configuration directory as the daemon's gh bundle writes one: hosts.yml
// holding token, and config.yml.
func ghConfigDir(t *testing.T, token string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ghconfig.HostsFile), []byte(ghconfig.Hosts(token)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ghconfig.ConfigFile), []byte(ghconfig.Config), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The real gh, the release the worker image ships, reaches the World through the shim, as the
// daemon's gh tool runs it: a gh configuration directory holding one installation token, and the
// shim named as gh. A read of a file, a comment write with the implement App's token for acme, and
// the same write to other/library with its token there, which may only read: the World records each
// request, over its socket, with the token gh sent, stores the first comment by the App, and refuses
// the third write, which gh prints as GitHub's refusal (testdata/captured,
// issue-comment-create-refused).
func TestTheRealGhReachesTheWorldThroughTheShim(t *testing.T) {
	realGh := testbin.GH(t)
	notes := "acme's widgets: FACT-widgets-notes\n"
	w := NewWorld(t, WorldSpec{
		Apps: []App{{
			Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement",
			Owners: map[string]string{"acme": "write", "other": "read"},
		}},
		Repos: []Repo{
			{
				Owner: "acme", Name: "widgets", DefaultBranch: "main",
				Files: map[string]map[string]string{"main": {"NOTES.md": notes}},
				Pulls: []Pull{{Number: 8, Title: "widgets", Head: strings.Repeat("8", 40), HeadRef: "widgets", Base: "main", State: "open"}},
			},
			{Owner: "other", Name: "library", DefaultBranch: "main", Issues: []int{1}},
		},
	})
	gh := w.Gh(t, GhShimBinary(t), realGh)
	acme, acmeErr := w.Token("legion-implement", "acme", false, "widgets")
	other, otherErr := w.Token("legion-implement", "other", false, "library")
	if acmeErr != nil || otherErr != nil || acme.Access != "write" || other.Access != "read" {
		t.Fatalf("the World minted %+v (%v) on acme and %+v (%v) on other, want a write token and a read token", acme, acmeErr, other, otherErr)
	}
	run := func(token string, args ...string) (string, string, error) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		command := exec.CommandContext(testwait.Context(t), gh, args...)
		command.Env = []string{
			"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "GH_CONFIG_DIR=" + ghConfigDir(t, token),
			"GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1",
		}
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		t.Logf("gh %s: exit %v\nstdout: %s\nstderr: %s", strings.Join(args, " "), err, stdout.String(), stderr.String())
		return stdout.String(), stderr.String(), err
	}

	out, _, err := run(acme.Token, "api", "repos/acme/widgets/contents/NOTES.md")
	if err != nil {
		t.Fatalf("gh's read of acme/widgets' NOTES.md failed: %v", err)
	}
	if content, _ := valueAt([]byte(out), "content"); decodeContent(content) != notes {
		t.Errorf("gh read NOTES.md as %q, want %q", decodeContent(content), notes)
	}

	if _, _, err := run(acme.Token, "api", "repos/acme/widgets/issues/8/comments", "-f", "body=the implementer's comment"); err != nil {
		t.Errorf("gh's comment on acme/widgets#8 failed: %v", err)
	}
	if got, want := w.Comments("acme", "widgets", 8), []Comment{{Body: "the implementer's comment", Author: "legion-implementer[bot]"}}; len(got) != 1 || got[0].Body != want[0].Body || got[0].Author != want[0].Author {
		t.Errorf("acme/widgets#8 holds %+v, want one comment %+v", got, want[0])
	}

	refusal := fieldOf(t, readCaptured(t, "issue-comment-create-refused").Body, "message")
	out, errOut, err := run(other.Token, "api", "repos/other/library/issues/1/comments", "-f", "body=a write the read token cannot make")
	if err == nil {
		t.Errorf("gh's comment on other/library#1 with a read token succeeded, want GitHub's refusal")
	}
	if want := fmt.Sprintf("%s (HTTP 403)", refusal); !strings.Contains(errOut, want) {
		t.Errorf("gh printed %q for the refused write, want it to hold %q", errOut, want)
	}
	if got, _ := valueAt([]byte(out), "message"); got != refusal {
		t.Errorf("gh's output holds the message %v, want %v as GitHub answered", got, refusal)
	}
	if got := w.Comments("other", "library", 1); len(got) != 0 {
		t.Errorf("other/library#1 holds %+v after a refused write, want none", got)
	}

	type seen struct{ method, path, via, host, token, app, owner, access string }
	var got []seen
	var statuses []int
	for _, r := range w.Requests() {
		got = append(got, seen{r.Method, r.Path, r.Via, r.Host, r.Token, r.App, r.Owner, r.Access})
		statuses = append(statuses, r.Status)
	}
	want := []seen{
		{"GET", "/repos/acme/widgets/contents/NOTES.md", "socket", "api.github.com", acme.Token, "legion-implement", "acme", "write"},
		{"POST", "/repos/acme/widgets/issues/8/comments", "socket", "api.github.com", acme.Token, "legion-implement", "acme", "write"},
		{"POST", "/repos/other/library/issues/1/comments", "socket", "api.github.com", other.Token, "legion-implement", "other", "read"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the World recorded\n%+v\nwant\n%+v", got, want)
	}
	if wantStatuses := []int{200, 201, 403}; !slices.Equal(statuses, wantStatuses) {
		t.Errorf("the World answered %v, want %v", statuses, wantStatuses)
	}
}

// The World's planted fault: with AllowAll, a write a read token makes is stored, and the refusal
// row of the World's contract fails naming its route. The same row on a World as GitHub answers
// reports nothing, so the row can pass and the failure is the fault's.
func TestAChangedRouteFailsItsRow(t *testing.T) {
	refused := worldRows[len(worldRows)-1]
	var control []string
	checkWorldRow(t, collect(&control), captureWorld(t, false), refused)
	if len(control) != 0 {
		t.Errorf("the refusal row failed on a World as GitHub answers: %s", strings.Join(control, "; "))
	}

	var fault []string
	allowAll := captureWorld(t, true)
	checkWorldRow(t, collect(&fault), allowAll, refused)
	route := "POST /repos/" + worldOwner + "/" + worldRepo + "/issues/1/comments"
	if !slices.ContainsFunc(fault, func(line string) bool { return strings.Contains(line, route) }) {
		t.Errorf("the refusal row on a World with AllowAll reported %q, want a failure naming %s", fault, route)
	}
	if got := allowAll.Comments(worldOwner, worldRepo, 1); len(got) != 1 {
		t.Errorf("the World with AllowAll holds %+v after the read token's write, want that comment", got)
	}
	t.Logf("the refusal row on a World with AllowAll: %s", strings.Join(fault, "; "))
}

// scopeWorld is the World of the token scope rows: the captured repository, and three repositories
// of acme (widgets and gadgets private, tools public), with the implement App installed on both owners
// and writing each. ignoreRepositories is the planted fault.
func scopeWorld(t testing.TB, ignoreRepositories bool) *World {
	t.Helper()
	return NewWorld(t, WorldSpec{
		Apps: []App{{
			Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement",
			Owners: map[string]string{worldOwner: "write", "acme": "write"},
		}},
		Repos: []Repo{
			{Owner: worldOwner, Name: worldRepo, Private: true, DefaultBranch: "main", Issues: []int{1}},
			{Owner: "acme", Name: "widgets", Private: true, DefaultBranch: "main", Issues: []int{1}},
			{Owner: "acme", Name: "gadgets", Private: true, DefaultBranch: "main", Issues: []int{1}},
			{Owner: "acme", Name: "tools", DefaultBranch: "main", Issues: []int{1}},
		},
		IgnoreRepositories: ignoreRepositories,
	})
}

// checkTokenScope sends the token scope rows to w and reports, naming the row, each answer that
// differs from GitHub's: a token the World did not mint; acme's token for widgets on the captured
// repository, another owner's private one; that token on widgets, and on the other repositories of
// acme, which it does not name; acme's token naming no repository, which reaches every repository of
// acme and none of another owner's; and a token naming a repository acme does not hold.
func checkTokenScope(t *testing.T, report func(string, ...any), w *World) {
	t.Helper()
	widgets, err := w.Token("legion-implement", "acme", false, "widgets")
	if err != nil {
		t.Fatalf("the World minted no token of legion-implement on acme for widgets: %v", err)
	}
	whole, err := w.Token("legion-implement", "acme", false)
	if err != nil {
		t.Fatalf("the World minted no token of legion-implement on acme naming no repository: %v", err)
	}
	comment := map[string]string{"body": "a comment"}
	captured := "/repos/" + worldOwner + "/" + worldRepo
	rows := []struct {
		name, token, method, path string
		request                   map[string]string
		status                    int
		message                   string // the refusal's message, "" for an answer that is no refusal
	}{
		{"a token the World did not mint", "ghs_" + strings.Repeat("x", 36), http.MethodGet, captured, nil, http.StatusUnauthorized, "Bad credentials"},
		{"another owner's token on a private repository", widgets.Token, http.MethodGet, captured, nil, http.StatusNotFound, "Not Found"},
		{"the repository the token names", widgets.Token, http.MethodPost, "/repos/acme/widgets/issues/1/comments", comment, http.StatusCreated, ""},
		{"a private repository the token does not name", widgets.Token, http.MethodGet, "/repos/acme/gadgets", nil, http.StatusNotFound, "Not Found"},
		{"a write to a public repository the token does not name", widgets.Token, http.MethodPost, "/repos/acme/tools/issues/1/comments", comment, http.StatusForbidden, "Resource not accessible by integration"},
		{"a token naming no repository on a private one of its owner", whole.Token, http.MethodGet, "/repos/acme/gadgets", nil, http.StatusOK, ""},
		{"a token naming no repository on another owner's private one", whole.Token, http.MethodGet, captured, nil, http.StatusNotFound, "Not Found"},
		{"a read of a public repository the token does not name", widgets.Token, http.MethodGet, "/repos/acme/tools", nil, http.StatusOK, ""},
	}
	for _, row := range rows {
		status, body := sendAs(t, row.method, w.URL()+row.path, row.token, row.request)
		message, _ := valueAt([]byte(body), "message")
		if status != row.status || (row.message != "" && message != row.message) {
			report("%s: %s %s = %d %s, want %d %s", row.name, row.method, row.path, status, body, row.status, row.message)
		}
	}
	if grant, err := w.Token("legion-implement", "acme", false, "widgets", "missing"); !errors.Is(err, ErrNotHeld) {
		report("a token naming a repository acme does not hold: the World minted %+v (%v), want ErrNotHeld", grant, err)
	}
}

// A token reaches the repositories it names alone, as a GitHub installation token narrowed to
// repositories does, and no token reaches another owner's private repository or answers without the
// World having minted it: on a World as GitHub answers, no token scope row reports anything.
func TestATokenReachesTheRepositoriesItNamesAlone(t *testing.T) {
	var lines []string
	checkTokenScope(t, collect(&lines), scopeWorld(t, false))
	for _, line := range lines {
		t.Error(line)
	}
}

// The token scope's planted fault: a World whose tokens reach every repository of their owner fails
// the rows of the repositories a token does not name, and those alone, each by its name.
func TestATokenReachingEveryRepositoryFailsItsRows(t *testing.T) {
	var lines []string
	checkTokenScope(t, collect(&lines), scopeWorld(t, true))
	var got []string
	for _, line := range lines {
		name, _, _ := strings.Cut(line, ":")
		got = append(got, name)
	}
	want := []string{
		"a private repository the token does not name",
		"a write to a public repository the token does not name",
		"a token naming a repository acme does not hold",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the token scope rows on a World with IgnoreRepositories reported %q, want failures of exactly %q", lines, want)
	}
	t.Logf("the token scope rows on a World with IgnoreRepositories: %s", strings.Join(lines, "; "))
}

// Each App and owner pair has an installation of its own: two owners whose names are as long as each
// other's, and two Apps on one owner, get different installation ids, and a second token of one pair
// names the first's.
func TestEachAppAndOwnerHasAnInstallationOfItsOwn(t *testing.T) {
	w := NewWorld(t, WorldSpec{Apps: []App{
		{Slug: "legion-implement", ID: 101, Login: "legion-implementer[bot]", Role: "implement", Owners: map[string]string{"acme": "write", "beta": "write"}},
		{Slug: "legion-review", ID: 102, Login: "legion-reviewer[bot]", Role: "review", Owners: map[string]string{"acme": "read"}},
	}})
	installation := func(slug, owner string) int64 {
		t.Helper()
		grant, err := w.Token(slug, owner, false)
		if err != nil {
			t.Fatalf("the World minted no token of %s on %s: %v", slug, owner, err)
		}
		return grant.Installation
	}
	acme, beta, review := installation("legion-implement", "acme"), installation("legion-implement", "beta"), installation("legion-review", "acme")
	if acme == beta || acme == review || beta == review {
		t.Errorf("the installations are %d (implement on acme), %d (implement on beta) and %d (review on acme), want three ids", acme, beta, review)
	}
	if again := installation("legion-implement", "ACME"); again != acme {
		t.Errorf("a second token of the implement App on acme names installation %d, want %d, the first's", again, acme)
	}
}

// failures is a testing.TB that keeps the World's Errorf calls rather than failing the test with
// them.
type failures struct {
	testing.TB
	mu    sync.Mutex
	lines []string
}

func (f *failures) Errorf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, fmt.Sprintf(format, args...))
}

// take is the failures kept since the last take.
func (f *failures) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := f.lines
	f.lines = nil
	return lines
}

// A write GitHub refuses with 422, whose answer no capture holds, fails the test naming the request
// and why, is answered 422 and is stored nowhere: a COMMENT or REQUEST_CHANGES review with no body, a
// comment with no body, and any review of an App while its pending review on that pull request is
// open (GitHub: "User can only have one pending review per pull request"), whether pending or
// submitted. Its controls (an APPROVE review with no body and a COMMENT review with a body, both
// before the pending review, and a first pending review) are stored and fail nothing.
func TestAWriteGitHubRefusesFailsTheTest(t *testing.T) {
	recorder := &failures{TB: t}
	w := captureWorld(recorder, false)
	grant, err := w.Token("legion-implement", worldOwner, false, worldRepo)
	if err != nil {
		t.Fatalf("the World minted no token of legion-implement on %s: %v", worldOwner, err)
	}
	reviews := "/repos/" + worldOwner + "/" + worldRepo + "/pulls/1/reviews"
	comments := "/repos/" + worldOwner + "/" + worldRepo + "/issues/1/comments"
	rows := []struct {
		name, path string
		request    map[string]string
		refusal    string // what the failure names as the refused write, "" for a control
	}{
		{"an APPROVE review with no body", reviews, map[string]string{"event": "APPROVE"}, ""},
		{"a COMMENT review with no body", reviews, map[string]string{"event": "COMMENT"}, "no body"},
		{"a REQUEST_CHANGES review with no body", reviews, map[string]string{"event": "REQUEST_CHANGES"}, "no body"},
		{"a COMMENT review with a body", reviews, map[string]string{"event": "COMMENT", "body": "a note"}, ""},
		{"a comment with no body", comments, map[string]string{"body": ""}, "no body"},
		{"a first pending review", reviews, map[string]string{"body": "pending"}, ""},
		{"a second pending review", reviews, map[string]string{"body": "pending again"}, "pending review"},
		{"an APPROVE review while the pending review is open", reviews, map[string]string{"event": "APPROVE", "body": "approved"}, "pending review"},
	}
	for _, row := range rows {
		status, body := sendAs(t, http.MethodPost, w.URL()+row.path, grant.Token, row.request)
		failed := recorder.take()
		route := "POST " + row.path
		switch {
		case row.refusal != "" && (status != http.StatusUnprocessableEntity || len(failed) != 1 || !strings.HasPrefix(failed[0], route) || !strings.Contains(failed[0], row.refusal)):
			t.Errorf("%s: answered %d %s and failed the test with %q, want 422 and one failure naming %s and %q", row.name, status, body, failed, route, row.refusal)
		case row.refusal == "" && (status >= http.StatusMultipleChoices || len(failed) != 0):
			t.Errorf("%s: answered %d %s and failed the test with %q, want it stored and no failure", row.name, status, body, failed)
		}
	}
	if got := w.Reviews(worldOwner, worldRepo, 1); len(got) != 3 {
		t.Errorf("pull request 1 holds the reviews %+v, want the three controls", got)
	}
	if got := w.Comments(worldOwner, worldRepo, 1); len(got) != 0 {
		t.Errorf("pull request 1 holds the comments %+v, want none", got)
	}
}

// collect is a report that keeps each line in lines.
func collect(lines *[]string) func(string, ...any) {
	return func(format string, args ...any) { *lines = append(*lines, fmt.Sprintf(format, args...)) }
}
