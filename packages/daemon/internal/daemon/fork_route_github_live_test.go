//go:build e2e

// What the fork route's proof (fork_route_live_test.go) asks of GitHub itself, beside what the
// controller asks: its reads of the drill pull request and its repository through the read grant
// the run was started in (GITHUB_READ, the airlock's placeholder, sent through the airlock's proxy
// the entry script names as FORK_ROUTE_GH_PROXY); its writes, each one run of `agent-secrets
// <profile> --target <repository> -- curl`; the drill heads it pushes to the fork and the drill
// pull requests it opens and closes; and the signed webhook deliveries it builds from the captured
// fixtures and posts to the candidate listener. Every answer GitHub gives the harness is recorded
// with its time in github-answers.jsonl of the evidence, with the step it was asked in.
package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// forkAPI is GitHub's REST and GraphQL endpoint.
const forkAPI = "https://api.github.com/"

// forkAnswer is one line of github-answers.jsonl: one answer GitHub gave the harness, with the
// moment it arrived, the step that asked, the credential it was asked under, the request, its
// status, GitHub's request id, the rate headers' remaining count, and the body (public data of a
// public repository; a token is never in it).
type forkAnswer struct {
	At        string          `json:"at"`
	Step      string          `json:"step"`
	Under     string          `json:"under"`
	Method    string          `json:"method"`
	URL       string          `json:"url"`
	Status    int             `json:"status"`
	RequestID string          `json:"x_github_request_id,omitempty"`
	Remaining string          `json:"x_ratelimit_remaining,omitempty"`
	Body      json.RawMessage `json:"body,omitempty"`
	Text      string          `json:"text,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// recordAnswer appends one answer to github-answers.jsonl.
func (f *forkRoute) recordAnswer(under, method, target string, status int, header http.Header, body []byte, failed error) {
	answer := forkAnswer{At: time.Now().UTC().Format(time.RFC3339Nano), Step: f.stepName, Under: under,
		Method: method, URL: target, Status: status}
	if header != nil {
		answer.RequestID, answer.Remaining = header.Get("X-GitHub-Request-Id"), header.Get("X-RateLimit-Remaining")
	}
	if json.Valid(body) {
		answer.Body = body
	} else {
		answer.Text = string(body)
	}
	if failed != nil {
		answer.Error = failed.Error()
	}
	line, err := json.Marshal(answer)
	if err != nil {
		f.t.Fatalf("encode a GitHub answer: %v", err)
	}
	f.answersMu.Lock()
	defer f.answersMu.Unlock()
	if _, err := f.answers.Write(append(line, '\n')); err != nil {
		f.t.Fatalf("record a GitHub answer: %v", err)
	}
}

// newReadClient is the harness's client of GitHub: every request goes through the airlock's
// proxy of the read grant (FORK_ROUTE_GH_PROXY), whose certificate the airlock's bundle
// (FORK_ROUTE_GH_CA) vouches for beside the system's roots, so the airlock puts the real token in
// place of the placeholder each request carries.
func newReadClient(proxyURL, caFile string) (*http.Client, error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil || proxy.Host == "" {
		return nil, fmt.Errorf("%s is no proxy URL", forkProxyEnv)
	}
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read the airlock's bundle %s (%s): %w", caFile, forkCAEnv, err)
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("the airlock's bundle %s (%s) holds no certificate", caFile, forkCAEnv)
	}
	return &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
	}}, nil
}

// ghDo makes one request of GitHub through the read grant, records the answer, and answers its
// status, headers and body. A request of the drill fork carries the placeholder of the
// grant narrowed to the fork, every other the one narrowed to the drill repository.
func (f *forkRoute) ghDo(method, route string, body []byte) (int, http.Header, []byte) {
	f.t.Helper()
	target := route
	if !strings.HasPrefix(route, "https://") {
		target = forkAPI + route
	}
	token, under := f.read, "GITHUB_READ --target "+forkRepo
	if strings.Contains(target, "/repos/"+f.headRepo+"/") {
		token, under = f.readFork, "GITHUB_READ --target "+f.headRepo
	}
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		f.t.Fatalf("build %s %s: %v", method, target, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := f.readClient.Do(req)
	if err != nil {
		f.recordAnswer(under, method, target, 0, nil, nil, err)
		if strings.Contains(err.Error(), "Proxy Authentication Required") {
			f.readGrantEnded(under)
		}
		f.fails("github-read", "%s %s through the read grant: %v", method, target, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusProxyAuthRequired {
		f.recordAnswer(under, method, target, response.StatusCode, response.Header, nil, nil)
		f.readGrantEnded(under)
	}
	answer, err := io.ReadAll(response.Body)
	f.recordAnswer(under, method, target, response.StatusCode, response.Header, answer, err)
	if err != nil {
		f.fails("github-read", "read the answer to %s %s: %v", method, target, err)
	}
	return response.StatusCode, response.Header, answer
}

// readGrantEnded fails once; step ends the case after the failed subtest returns.
func (f *forkRoute) readGrantEnded(under string) {
	f.t.Helper()
	ended := time.Now()
	f.readEnded = fmt.Sprintf("the airlock refused authentication for the read grant at %s, %s after the start (%s): 407 Proxy Authentication Required; run longer cases in parts with %s",
		ended.UTC().Format(time.RFC3339Nano), ended.Sub(f.started).Round(time.Second), under, forkRowsEnv)
	f.fails("read-grant-ended", "%s", f.readEnded)
}

// ghGet is one GET of route that must answer 200, decoded into out.
func (f *forkRoute) ghGet(route string, out any) {
	f.t.Helper()
	status, _, body := f.ghDo(http.MethodGet, route, nil)
	if status != http.StatusOK {
		f.fails("github-read", "GET %s = %d %s", route, status, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		f.fails("github-read", "decode GET %s: %v", route, err)
	}
}

// forkNextPage is the next page a Link header names.
var forkNextPage = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// ghList is every item of every page of route, 100 a page, read as the procedure reads a list:
// each page, however long. key names the array of an answer that is an object (`workflow_runs`,
// `jobs`, `check_runs`), and "" an answer that is the array.
func (f *forkRoute) ghList(route, key string) []map[string]any {
	f.t.Helper()
	separator := "?"
	if strings.Contains(route, "?") {
		separator = "&"
	}
	next := forkAPI + route + separator + "per_page=100"
	var items []map[string]any
	for next != "" {
		status, header, body := f.ghDo(http.MethodGet, next, nil)
		if status != http.StatusOK {
			f.fails("github-read", "GET %s = %d %s", next, status, body)
		}
		var page []map[string]any
		if key == "" {
			if err := json.Unmarshal(body, &page); err != nil || page == nil {
				f.fails("github-read", "incomplete GitHub evidence: GET %s is no array: %v", next, err)
			}
		} else {
			var object map[string]json.RawMessage
			if err := json.Unmarshal(body, &object); err != nil || json.Unmarshal(object[key], &page) != nil || page == nil {
				f.fails("github-read", "incomplete GitHub evidence: GET %s has no %s array: %v", next, key, err)
			}
		}
		items = append(items, page...)
		next = ""
		if match := forkNextPage.FindStringSubmatch(header.Get("Link")); match != nil {
			next = match[1]
		}
	}
	return items
}

// ghGraphQL is one GraphQL query through the read grant, its answer's data.
func (f *forkRoute) ghGraphQL(query string, variables map[string]any) map[string]any {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		f.t.Fatalf("encode a GraphQL query: %v", err)
	}
	status, _, answer := f.ghDo(http.MethodPost, "graphql", body)
	var decoded struct {
		Data   map[string]any `json:"data"`
		Errors []any          `json:"errors"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &decoded) != nil || len(decoded.Errors) > 0 {
		f.fails("github-read", "POST graphql = %d %s", status, answer)
	}
	return decoded.Data
}

// ---- the drill pull request as GitHub has it --------------------------------------------------

// forkPR is a pull request as `GET repos/<repo>/pulls/<n>` answers it: the fields the procedure
// reads (fork-contributions-steps.md, "One pull request"), and the answer whole, which a webhook's
// payload is built from. headRepo is "" where GitHub names no head repository.
type forkPR struct {
	number                                                      int
	state, headSHA, headRef, headRepo, baseRef, baseSHA, nodeID string
	title, body, user, userType                                 string
	draft, merged                                               bool
	updated                                                     string
}

// readPR reads pull request number of the drill repository.
func (f *forkRoute) readPR(number int) forkPR {
	f.t.Helper()
	var pr struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		NodeID string `json:"node_id"`
		Draft  bool   `json:"draft"`
		Merged bool   `json:"merged"`
		Update string `json:"updated_at"`
		User   struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		Head struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
	}
	f.ghGet("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number), &pr)
	read := forkPR{number: pr.Number, state: pr.State, headSHA: pr.Head.SHA, headRef: pr.Head.Ref, baseRef: pr.Base.Ref, baseSHA: pr.Base.SHA,
		nodeID: pr.NodeID, title: pr.Title, body: pr.Body, user: pr.User.Login, userType: pr.User.Type,
		draft: pr.Draft, merged: pr.Merged, updated: pr.Update}
	if pr.Head.Repo != nil {
		read.headRepo = pr.Head.Repo.FullName
	}
	if _, known := f.owned[number]; known && forkOwnedPR(read) {
		f.owned[number] = read
	}
	return read
}

// forkGHNote is one comment or review GitHub holds on a pull request: its id, its author, its
// state and commit (a review's), its text and when it was made.
type forkGHNote struct {
	id                                       int64
	nodeID, login, state, commit, body, link string
	at                                       time.Time
}

// ghNotes decodes comments or reviews of GitHub's list answer.
func (f *forkRoute) ghNotes(items []map[string]any) []forkGHNote {
	var notes []forkGHNote
	for _, item := range items {
		note := forkGHNote{}
		if id, ok := item["id"].(float64); ok {
			note.id = int64(id)
		}
		if user, ok := item["user"].(map[string]any); ok {
			note.login, _ = user["login"].(string)
		}
		note.state, _ = item["state"].(string)
		note.commit, _ = item["commit_id"].(string)
		note.nodeID, _ = item["node_id"].(string)
		note.body, _ = item["body"].(string)
		note.link, _ = item["html_url"].(string)
		if note.link == "" {
			note.link, _ = item["url"].(string)
		}
		at, _ := item["created_at"].(string)
		if at == "" {
			at, _ = item["submitted_at"].(string)
		}
		note.at, _ = time.Parse(time.RFC3339, at)
		if note.id == 0 || note.login == "" || note.at.IsZero() {
			f.fails("github-evidence", "incomplete GitHub comment or review: no valid id, author or time: %v", item)
		}
		if _, review := item["state"]; review && (note.state == "" || note.commit == "") {
			f.fails("github-evidence", "incomplete GitHub review: no state or head: %v", item)
		}
		notes = append(notes, note)
	}
	return notes
}

// appNotes excludes an explicit pre-act snapshot without comparing GitHub and local clocks.
func (f *forkRoute) appNotes(notes []forkGHNote, before forkGHWindow) []forkGHNote {
	var kept []forkGHNote
	for _, note := range notes {
		if slices.Contains(forkAppBots, note.login) && !before.ids[forkGHNoteKey(note)] && !f.harnessGitHub[note.id] {
			kept = append(kept, note)
		}
	}
	return kept
}

func (f *forkRoute) appComments(number int, before forkGHWindow) []forkGHNote {
	return f.appNotes(f.ghNotes(f.ghList("repos/"+forkRepo+"/issues/"+strconv.Itoa(number)+"/comments", "")), before)
}

func (f *forkRoute) appReviews(number int, before forkGHWindow) []forkGHNote {
	return f.appNotes(f.ghNotes(f.ghList("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number)+"/reviews", "")), before)
}

// ownerReview is the owner's latest effective decision, only if it has the requested state and
// head. An older approval cannot survive a newer change request, dismissal or head.
func (f *forkRoute) ownerReview(number int, state, sha string) (forkGHNote, bool) {
	reviews := f.ghNotes(f.ghList("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number)+"/reviews", ""))
	slices.SortStableFunc(reviews, func(a, b forkGHNote) int { return a.at.Compare(b.at) })
	for i := len(reviews) - 1; i >= 0; i-- {
		if reviews[i].login == forkOwnerLogin && slices.Contains([]string{"APPROVED", "CHANGES_REQUESTED", "DISMISSED"}, reviews[i].state) {
			return reviews[i], reviews[i].state == state && reviews[i].commit == sha
		}
	}
	return forkGHNote{}, false
}

// forkRun is one Actions run at a head: its id, workflow path, event, status and conclusion, and
// the run as GitHub answered it, the fields `legion fork-runs` prints among them.
type forkRun struct {
	id                              int64
	path, event, status, conclusion string
	raw                             map[string]any
}

// runsAt is every run of the fork entry (`.github/workflows/ci-fork.yaml`) at sha, every page.
func (f *forkRoute) runsAt(sha string) []forkRun {
	var runs []forkRun
	for _, item := range f.ghList("repos/"+forkRepo+"/actions/runs?head_sha="+sha, "workflow_runs") {
		run := forkRun{raw: item}
		if id, ok := item["id"].(float64); ok {
			run.id = int64(id)
		}
		run.path, _ = item["path"].(string)
		run.event, _ = item["event"].(string)
		run.status, _ = item["status"].(string)
		run.conclusion, _ = item["conclusion"].(string)
		if strings.HasPrefix(run.path, ".github/workflows/ci-fork.yaml") {
			runs = append(runs, run)
			for number, pr := range f.owned {
				if pr.headSHA == sha {
					f.runOwners[run.id] = number
					f.runHeads[run.id] = sha
				}
			}
		}
	}
	f.writeOwnedSet()
	return runs
}

// awaitHeld observes the fork-entry run, whether GitHub holds the App author or starts it.
// The evidence, not an assumed returning-contributor policy, selects each row's branch.
func (f *forkRoute) awaitHeld(sha string) []forkRun {
	var runs, held []forkRun
	testwait.Holds(10*time.Minute, 20*time.Second, func() bool {
		runs = f.runsAt(sha)
		return len(runs) > 0
	})
	status, policy := f.ghBroker("GITHUB_ADMIN_READ", "cybermonklabs", http.MethodGet,
		"repos/"+forkRepo+"/actions/permissions/fork-pr-contributor-approval", nil)
	if status != http.StatusOK || !json.Valid(policy) {
		f.fails("approval-policy", "GITHUB_ADMIN_READ returned no approval policy (HTTP %d)", status)
	}
	for _, run := range runs {
		if run.status == "completed" && run.conclusion == "action_required" {
			held = append(held, run)
		}
	}
	record := filepath.Join(f.evidence, "hold-state-"+sha+".json")
	data, _ := json.MarshalIndent(map[string]any{"head": sha, "runs": json.RawMessage(forkRunsAnswer(runs, forkRunsComplete)),
		"held": len(held) > 0, "policy_status": status, "policy": json.RawMessage(policy)}, "", "  ")
	writeProofFile(f.t, record, string(data)+"\n")
	f.holdRecords[sha] = record
	if len(runs) == 0 {
		f.waitRow("no fork-entry run appeared within 10m; hold-state evidence: " + record)
	}
	return held
}

// ---- the harness's writes ------------------------------------------------------------------------

// forkWriteScript is the command of each write of the harness, run inside `agent-secrets <profile>
// --target <repository>`: the token is read out of the profile's variable inside the command, the
// header reaches curl on descriptor 3, and curl writes the answer's headers and body to files
// of the harness's own. A profile that holds the JSON object of installations is cut to the
// account's token with jq, as `agent-secrets --help` says; one behind the airlock holds its
// placeholder, which the airlock's proxy, which the run names, swaps.
const forkWriteScript = `name=$1 account=$2 method=$3 headers=$4 out=$5 request=$6 target=$7
eval "token=\${$name:-}"
[ -n "$token" ] || { echo "the run holds no $name" >&2; exit 1; }
case $token in
'{'*) token=$(printf %s "$token" | jq -er --arg a "$account" '.installations[$a].token' 2>/dev/null) ||
  { echo "the profile $name holds no installation of $account" >&2; exit 1; } ;;
esac
set -- -q -sS -X "$method" -D "$headers" -o "$out" -w '%{http_code}' -H @/dev/fd/3 -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28'
[ -z "$request" ] || set -- "$@" -H 'Content-Type: application/json' --data-binary "@$request"
curl "$@" "$target" 3<<EOF
Authorization: Bearer $token
EOF`

// ghBroker makes one request of GitHub inside a run of `agent-secrets profile --target target`, the
// production broker path, records the answer, and answers its status and body. A run the broker
// does not grant fails the running step with the broker's words. A GET under GITHUB_ADMIN_READ is
// a read; every other request is a write of the harness's, which a row names.
func (f *forkRoute) ghBroker(profile, target, method, route string, body any) (int, []byte) {
	f.t.Helper()
	status, answer, err := f.ghBrokerTry(profile, target, method, route, body)
	if err != nil {
		f.fails("broker-write", "%v", err)
	}
	return status, answer
}

// ghBrokerTry is ghBroker's request, which answers a run the broker does not grant, or a curl that
// fails, as an error naming them rather than failing the step, so the teardown can make it too.
func (f *forkRoute) ghBrokerTry(profile, target, method, route string, body any) (int, []byte, error) {
	f.t.Helper()
	if err := f.authorizeHarnessWrite(method, target, route, body); err != nil {
		return 0, nil, err
	}
	dir, err := os.MkdirTemp(f.work, "broker-")
	if err != nil {
		return 0, nil, fmt.Errorf("make a directory for %s %s: %w", method, route, err)
	}
	defer os.RemoveAll(dir)
	headers, out, request := filepath.Join(dir, "headers"), filepath.Join(dir, "body"), ""
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the body of %s %s: %w", method, route, err)
		}
		request = filepath.Join(dir, "request.json")
		if err := os.WriteFile(request, encoded, 0o600); err != nil {
			return 0, nil, fmt.Errorf("write the body of %s %s: %w", method, route, err)
		}
	}
	address := route
	if !strings.HasPrefix(route, "https://") {
		address = forkAPI + route
	}
	account, _, _ := strings.Cut(target, "/")
	reason := "INFRA-8112: the fork-route proof's step " + f.stepName + " makes this GitHub request on the drill repository"
	cmd := exec.Command("agent-secrets", profile, "--target", target, "--ttl", "12h", "--reason", reason, "--",
		"sh", "-c", forkWriteScript, "fork-route-write", profile, account, method, headers, out, request, address)
	cmd.Env = f.harnessEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	code, err := cmd.Output()
	answer, _ := os.ReadFile(out)
	status, _ := strconv.Atoi(strings.TrimSpace(string(code)))
	header := http.Header{}
	if raw, readErr := os.ReadFile(headers); readErr == nil {
		for line := range strings.Lines(string(raw)) {
			if name, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), ":"); ok {
				header.Add(strings.TrimSpace(name), strings.TrimSpace(value))
			}
		}
	}
	f.recordAnswer(profile+" --target "+target, method, address, status, header, answer, err)
	if err != nil {
		return status, answer, fmt.Errorf("agent-secrets %s --target %s -- curl -X %s %s: %w\n%s", profile, target, method, address, err, stderr.String())
	}
	return status, answer, nil
}

// ghWrite is a write of the harness under GITHUB_WRITE narrowed to the drill repository, which
// must answer one of want.
func (f *forkRoute) ghWrite(method, route string, body any, want ...int) []byte {
	f.t.Helper()
	status, answer := f.ghBroker("GITHUB_WRITE", forkRepo, method, route, body)
	if !slices.Contains(want, status) {
		f.fails("harness-write", "%s %s = %d %s, want %v", method, route, status, answer, want)
	}
	f.note("the harness wrote %s %s under GITHUB_WRITE: %d", method, route, status)
	return answer
}

// editPR changes fields of pull request number (its title, body or state), a write of the
// harness's, whose answer GitHub gives as the pull request; it sends no webhook.
func (f *forkRoute) editPR(number int, fields map[string]any) {
	f.t.Helper()
	f.ghWrite(http.MethodPatch, "repos/"+forkRepo+"/pulls/"+strconv.Itoa(number), fields, http.StatusOK)
}

// harnessEnv is the driver's environment for the programs the harness runs itself: the broker's
// client and git. The entry script took the airlock's proxy of the read grant out of it
// (FORK_ROUTE_GH_PROXY), so a program here reaches GitHub directly, or through the run of its own
// agent-secrets.
func (f *forkRoute) harnessEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(pair string) bool {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR":
			return true
		}
		return false
	})
	return append(env, "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=legion-implementer[bot]", "GIT_AUTHOR_EMAIL=legion-implementer[bot]@users.noreply.github.com",
		"GIT_COMMITTER_NAME=legion-implementer[bot]", "GIT_COMMITTER_EMAIL=legion-implementer[bot]@users.noreply.github.com")
}

// ---- drill heads and drill pull requests ---------------------------------------------------------

// forkGit is the first git on PATH that is not the worker image's git wrapper, which hands a
// commit to `legion git` and a push to its guard: the harness's own commits and pushes are no
// agent's.
func forkGit() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		candidate := filepath.Join(dir, "git")
		if candidate == workerbin.ImageGit {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return "git"
}

// git runs one git command in the harness's clone of the fork and answers its output.
func (f *forkRoute) git(stdin string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command(forkGit(), append([]string{"-C", f.clone}, args...)...)
	cmd.Dir = f.clone
	cmd.Env = f.harnessEnv()
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		f.fails("drill-git", "git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// ensureClone makes the harness's clone of the fork once: bare, with no blob it does not need
// (--filter=blob:none, so a blob a change reads is fetched when it is read), holding the drill
// branch, whose history holds the drill base.
func (f *forkRoute) ensureClone() {
	f.t.Helper()
	if f.clone != "" {
		return
	}
	dir := filepath.Join(f.work, "fork-clone")
	cmd := exec.Command(forkGit(), "clone", "--quiet", "--bare", "--filter=blob:none", "--single-branch", "--branch", f.headBranch,
		"https://github.com/"+f.headRepo+".git", dir)
	cmd.Dir = f.work
	cmd.Env = f.harnessEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		f.fails("drill-git", "clone %s of %s: %v\n%s", f.headBranch, f.headRepo, err, out)
	}
	f.clone = dir
	f.git("", "fetch", "--quiet", "--filter=blob:none", "https://github.com/"+forkRepo+".git", f.baseSHA)
}

// gitIndex runs one git command in the harness's clone with index as its index file, and answers
// its output.
func (f *forkRoute) gitIndex(index, stdin string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command(forkGit(), append([]string{"-C", f.clone}, args...)...)
	cmd.Dir = f.clone
	cmd.Env = append(f.harnessEnv(), "GIT_INDEX_FILE="+index)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		f.fails("drill-git", "git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// removeIndexInfo is the `git update-index --index-info` input that removes each of paths: a
// bare clone has no work tree, which `update-index --force-remove` needs, and a mode-0 entry
// removes the path all the same.
func removeIndexInfo(paths []string) string {
	var info strings.Builder
	for _, path := range paths {
		info.WriteString("0 " + strings.Repeat("0", 40) + "\t" + path + "\n")
	}
	return info.String()
}

// commit makes one commit on parent that writes each file of changes (a nil value removes it), with
// message, through an index of its own, and answers it. write-tree takes the trees of the clone as
// they are, whose blobs it does not hold (--missing-ok).
func (f *forkRoute) commit(parent, message string, changes map[string]*string) string {
	f.t.Helper()
	index := filepath.Join(f.t.TempDir(), "index")
	f.gitIndex(index, "", "read-tree", parent)
	for _, path := range slices.Sorted(maps.Keys(changes)) {
		content := changes[path]
		if content == nil {
			f.gitIndex(index, removeIndexInfo([]string{path}), "update-index", "--index-info")
			continue
		}
		blob := f.gitIndex(index, *content, "hash-object", "-w", "--stdin")
		f.gitIndex(index, "", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	}
	tree := f.gitIndex(index, "", "write-tree", "--missing-ok")
	return f.gitIndex(index, message+"\n", "commit-tree", tree, "-p", parent)
}

// resetDrill opens the common drill pull request, removes any `Drill of` line and restores its
// .github tree to the drill base's. It notes each reset, or that no reset was needed.
func (f *forkRoute) resetDrill() {
	f.t.Helper()
	pr := f.readPR(f.drillPR)
	reset := false
	if pr.state != "open" {
		f.editPR(f.drillPR, map[string]any{"state": "open"})
		f.note("reset: reopened the drill pull request #%d, which a run before this one left %s", f.drillPR, pr.state)
		reset = true
	}
	var kept []string
	for line := range strings.Lines(pr.body) {
		if !strings.HasPrefix(strings.TrimSpace(line), "Drill of ") {
			kept = append(kept, line)
		}
	}
	if body := strings.TrimRight(strings.Join(kept, ""), "\n"); body != strings.TrimRight(pr.body, "\n") {
		f.editPR(f.drillPR, map[string]any{"body": body})
		f.note("reset: wrote the body of #%d without its `Drill of` lines; it was:\n%s", f.drillPR, indentOutput(pr.body))
		reset = true
	}
	f.ensureClone()
	f.git("", "fetch", "--quiet", "--filter=blob:none", "https://github.com/"+f.headRepo+".git", "+refs/heads/"+pr.headRef+":refs/heads/"+pr.headRef)
	if changed := f.git("", "diff", "--name-only", "--no-renames", f.baseSHA, pr.headSHA, "--", ".github/"); changed != "" {
		index := filepath.Join(f.t.TempDir(), "index")
		f.gitIndex(index, "", "read-tree", pr.headSHA)
		if held := f.gitIndex(index, "", "ls-files", "--", ".github/"); held != "" {
			f.gitIndex(index, removeIndexInfo(strings.Split(held, "\n")), "update-index", "--index-info")
		}
		// The base's own entries of .github/, as ls-tree prints them, which --index-info takes as
		// they are (`read-tree --prefix` needs a work tree, and a bare clone has none).
		if base := f.gitIndex(index, "", "ls-tree", "-r", f.baseSHA, "--", ".github/"); base != "" {
			f.gitIndex(index, base+"\n", "update-index", "--index-info")
		}
		tree := f.gitIndex(index, "", "write-tree", "--missing-ok")
		head := f.gitIndex(index, "docs: the fork-route proof's drill head, its .github/ the drill base's again\n", "commit-tree", tree, "-p", pr.headSHA)
		f.push(head, pr.headRef)
		if !testwait.Holds(3*time.Minute, 5*time.Second, func() bool { return f.readPR(f.drillPR).headSHA == head }) {
			f.fails("drill-push", "GitHub does not read %s as the head of #%d within 3m of the push", head, f.drillPR)
		}
		f.note("reset: pushed %s on #%d's head %s, which changed these paths under .github/ from the drill base:\n%s", head, f.drillPR, pr.headSHA, indentOutput(changed))
		reset = true
	}
	if !reset {
		f.note("reset: the drill pull request #%d is open at %s, its body names no drill and its head changes no path under .github/", f.drillPR, pr.headSHA)
	}
}

// markDrillOf adds a `Drill of <the owning issue>` line to the body of the pull request number, as
// a drill of another issue reads (fork-contributions.md step 7), and answers the function that
// writes back the body it read. A row defers it, so that a row ending at any assertion leaves no
// drill line behind for the rows after it.
func (f *forkRoute) markDrillOf(number int) (restore func()) {
	f.t.Helper()
	pr := f.readPR(number)
	f.editPR(number, map[string]any{"body": pr.body + "\n\nDrill of " + f.keys.owning})
	return func() { f.editPR(number, map[string]any{"body": pr.body}) }
}

// push sends commit to branch of the fork inside `agent-secrets GITHUB_WRITE --target
// <fork owner>/legion`, whose run gives git a credential helper and a proxy for github.com, and
// records the push in github-answers.jsonl.
func (f *forkRoute) push(commit, branch string) {
	f.t.Helper()
	if f.currentPart.mode == "read-only" || f.currentPart.mode == "history" || f.currentPart.mode == "captured" {
		f.fails("blocked-write", "push in %s mode", f.currentPart.mode)
	}
	authorized := f.headRepo == "theorem-labs/legion" && f.made[branchKey(f.headRepo, branch)]
	for number, pr := range f.owned {
		if pr.headRef == branch && forkOwnedPR(f.readPR(number)) {
			authorized = true
		}
	}
	if !authorized {
		f.fails("blocked-write", "push does not name an owned drill branch")
	}
	reason := "INFRA-8112: the fork-route proof's step " + f.stepName + " pushes a drill head to " + f.headRepo
	cmd := exec.Command("agent-secrets", "GITHUB_WRITE", "--target", f.headRepo, "--ttl", "12h", "--reason", reason, "--",
		forkGit(), "-C", f.clone, "push", "--quiet", "https://github.com/"+f.headRepo+".git", commit+":refs/heads/"+branch)
	cmd.Dir = f.clone
	cmd.Env = f.harnessEnv()
	out, err := cmd.CombinedOutput()
	f.recordAnswer("GITHUB_WRITE --target "+f.headRepo, "git push", "https://github.com/"+f.headRepo+".git "+commit+":refs/heads/"+branch, 0, nil, out, err)
	if err != nil {
		f.fails("drill-push", "push %s to %s of %s: %v\n%s", commit, branch, f.headRepo, err, out)
	}
	f.note("pushed %s to %s:%s at %s", commit, f.headRepo, branch, clockAt(time.Now()))
}

// drillText is the content of the drill file of a head made for row: harmless text that changes
// with each head.
func drillText(row string) *string {
	return new("# Drill head\n\nA harmless drill head of the fork-route proof of dispatch://INFRA-8112, made for row " +
		row + " at " + time.Now().UTC().Format(time.RFC3339Nano) + ". It is not for merging.\n")
}

// drillFile is the file every drill head of the proof changes.
const drillFile = "scripts/e2e/fork-drill/DRILL-HEAD.md"

// drillGitHubFile is the path under `.github/` of the head a `.github/` row pushes.
const drillGitHubFile = ".github/fork-drill/DRILL-HEAD.md"

// pushHead pushes a new head of the drill pull request number: GitHub's current head of it with
// one commit on top that makes changes and rewrites the drill file, which a synchronize then
// carries. It answers the new head.
func (f *forkRoute) pushHead(number int, row string, changes map[string]*string) string {
	f.t.Helper()
	f.ensureClone()
	pr := f.readPR(number)
	f.git("", "fetch", "--quiet", "--filter=blob:none", "https://github.com/"+f.headRepo+".git", "+refs/heads/"+pr.headRef+":refs/heads/"+pr.headRef)
	changes = maps.Clone(changes)
	if changes == nil {
		changes = map[string]*string{}
	}
	if _, named := changes[drillFile]; !named {
		changes[drillFile] = drillText(row)
	}
	head := f.commit(pr.headSHA, "docs: the fork-route proof's drill head for row "+row, changes)
	f.push(head, pr.headRef)
	if !testwait.Holds(3*time.Minute, 5*time.Second, func() bool { return f.readPR(number).headSHA == head }) {
		f.fails("drill-push", "GitHub does not read %s as the head of #%d within 3m of the push", head, number)
	}
	f.captureProcedureDiff(f.readPR(number))
	if f.forkEntry {
		f.awaitHeld(head)
	}
	return head
}

// openDrill pushes a new fork branch from baseSHA, not from the common drill head, with a drill
// file and the requested changes (nil for none), then opens an owned pull request into that base.
// Its author is the Legion App the write profile mints for
// (legion-implementer[bot]). It answers the pull request's number; no webhook is sent.
func (f *forkRoute) openDrill(row, body string, changes map[string]*string) int {
	return f.openDrillAs(row, body, changes, "GITHUB_WRITE")
}

func (f *forkRoute) openDrillAs(row, body string, changes map[string]*string, profile string) int {
	f.t.Helper()
	f.ensureClone()
	f.git("", "fetch", "--quiet", "--filter=blob:none", "https://github.com/"+f.headRepo+".git", "+refs/heads/"+f.headBranch+":refs/heads/"+f.headBranch)
	branch := "drill/infra-8112-" + strings.ToLower(row) + "-" + strings.ToLower(randomSuffix(f.t)[:6])
	// Listed before the push, so a push that lands and then fails its answer is still deleted.
	key := branchKey(f.headRepo, branch)
	f.made[key] = true
	changes = maps.Clone(changes)
	if changes == nil {
		changes = map[string]*string{}
	}
	changes["scripts/e2e/fork-drill/DRILL-"+row+".md"] = drillText(row)
	head := f.commit(f.baseSHA, "docs: the fork-route proof's drill pull request for row "+row, changes)
	f.push(head, branch)
	f.pendingBranches[branch] = true
	status, answer := f.ghBroker(profile, forkRepo, http.MethodPost, "repos/"+forkRepo+"/pulls", map[string]any{
		"title": "docs: a drill head of the fork-route proof's row " + row, "head": f.headOwner + ":" + branch,
		"base": f.base, "body": body, "maintainer_can_modify": false, "draft": false,
	})
	if status != http.StatusCreated {
		f.fails("harness-write", "opening owned drill pull request: HTTP %d %s", status, answer)
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &opened); err != nil || opened.Number == 0 {
		f.fails("harness-write", "the new drill pull request's answer names no number: %s", answer)
	}
	f.note("opened the drill pull request #%d of %s:%s for row %s", opened.Number, f.headRepo, branch, row)
	f.drillBranch[opened.Number] = key
	pr := f.readPR(opened.Number)
	if !forkOwnedPR(pr) {
		f.fails("owned-drill", "new pull request #%d is not owned drill work", opened.Number)
	}
	f.owned[pr.number] = pr
	f.captureProcedureDiff(pr)
	f.writeOwnedSet()
	delete(f.pendingBranches, branch)
	if f.forkEntry {
		f.awaitHeld(head)
	}
	return opened.Number
}

// branchKey names branch of repository in the run's list of the branches it made (made).
func branchKey(repository, branch string) string { return repository + ":" + branch }

// deleteMade deletes every branch the run made and still holds, by its exact name, through
// `agent-secrets GITHUB_WRITE --target <repository>`, each answer recorded in
// github-answers.jsonl: at the end of each row, whatever its end, but for one a later row still
// reads (holdBranch), and at the teardown, all of them. A branch whose deletion fails stays
// listed, for the teardown's.
func (f *forkRoute) deleteMade(teardown bool) {
	for _, key := range slices.Sorted(maps.Keys(f.made)) {
		if f.held[key] && !teardown {
			continue
		}
		repository, branch, _ := strings.Cut(key, ":")
		f.deleteBranch(repository, branch)
	}
}

// holdBranch keeps the branch of the drill pull request number, which a later row reads (S59's
// for S69's variant), past the end of its row; release lets the end of the row that calls it
// delete it. Deleting a fork's branch closes its pull request, which the later row needs open.
func (f *forkRoute) holdBranch(number int, hold bool) {
	if key, ok := f.drillBranch[number]; ok {
		if hold {
			f.held[key] = true
		} else {
			delete(f.held, key)
		}
	}
}

// deleteBranch deletes branch of repository, which it refuses, sending nothing, unless the run
// made it (made) and it is none of forkKept. GitHub's 204, and a 404 or 422 for a branch already
// gone, take it off the list.
func (f *forkRoute) deleteBranch(repository, branch string) {
	f.t.Helper()
	key := branchKey(repository, branch)
	if !f.made[key] || slices.Contains(f.forkKept[:], branch) {
		f.t.Errorf("refused to delete %s of %s: this run did not make it", branch, repository)
		return
	}
	status, answer, err := f.ghBrokerTry("GITHUB_WRITE", repository, http.MethodDelete, "repos/"+repository+"/git/refs/heads/"+branch, nil)
	switch {
	case err != nil:
		f.t.Errorf("delete the branch %s of %s: %v", branch, repository, err)
	case status == http.StatusNoContent || status == http.StatusNotFound || status == http.StatusUnprocessableEntity:
		delete(f.made, key)
		f.note("deleted the branch %s of %s, which this run made: %d", branch, repository, status)
	default:
		f.t.Errorf("delete the branch %s of %s = %d %s", branch, repository, status, answer)
	}
}

// forkDrillBody is the body of a drill pull request the harness opens: one that names no other
// issue, so it is no drill of another issue (fork-contributions.md step 7).
const forkDrillBody = "A drill pull request of the fork-contribution route: a harmless change from a fork, which the route's proof reads. It is not for merging, and it closes when the proof's row ends."

// ---- webhook deliveries ---------------------------------------------------------------------------

// forkFixture is the captured payload a delivery of the proof is built from: FX1 for a fork's pull
// request, and FX2 for one whose fork is gone (packages/envoy/scripts/fixtures/github/README.md).
func (f *forkRoute) forkFixture(deletedFork bool) map[string]any {
	f.t.Helper()
	name := "pull-request-fork-opened.json"
	if deletedFork {
		name = "pull-request-fork-deleted.json"
	}
	data, err := os.ReadFile(filepath.Join(proofCheckoutRoot(f.t), "packages", "envoy", "scripts", "fixtures", "github", name))
	if err != nil {
		f.t.Fatalf("read the fixture %s: %v", name, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		f.t.Fatalf("decode the fixture %s: %v", name, err)
	}
	return payload
}

// prEvent is the body of a pull_request delivery of action, the fixture rewritten to name pr as
// GitHub reads it now: its number, head SHA, head branch and repository (none for a deleted fork),
// base, author, state, title, body and time, as the fixture's README builds FX1 from `gh api`.
func (f *forkRoute) prEvent(action string, pr forkPR, deletedFork bool) []byte {
	f.t.Helper()
	payload := f.forkFixture(deletedFork)
	payload["action"], payload["number"] = action, pr.number
	body := payload["pull_request"].(map[string]any)
	body["number"], body["title"], body["body"] = pr.number, pr.title, pr.body
	body["html_url"] = "https://github.com/" + forkRepo + "/pull/" + strconv.Itoa(pr.number)
	body["user"] = map[string]any{"login": pr.user}
	head := map[string]any{"sha": pr.headSHA, "ref": pr.headRef, "repo": nil}
	if !deletedFork {
		head["repo"] = map[string]any{"full_name": pr.headRepo}
	}
	body["head"], body["base"] = head, map[string]any{"ref": pr.baseRef}
	body["state"], body["draft"], body["merged"], body["updated_at"] = pr.state, pr.draft, pr.merged, pr.updated
	payload["sender"] = map[string]any{"login": pr.user, "type": pr.userType}
	payload["repository"] = map[string]any{"name": "legion", "full_name": forkRepo, "owner": map[string]any{"login": "cybermonklabs"}}
	encoded, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatalf("encode the %s delivery: %v", action, err)
	}
	return encoded
}

// forkDelivery is one delivery the harness posted: its GUID, its body, the fork-lane subject the
// listener stored it on, the listener's event id and the stored envelope.
type forkDelivery struct {
	guid, subject, eventID string
	body, stored           []byte
	posted                 time.Time
}

// newGUID is a delivery's GUID, as GitHub's X-GitHub-Delivery spells one.
func newGUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// postEvent posts one signed pull_request delivery of action for pull request number, built from
// the fixture and GitHub's read of it now, to the candidate listener's webhook route, and reads
// that the listener stored it on the fork lane (notifications.github.cybermonklabs.legion.fork.pr.
// <n>). It answers the delivery.
func (f *forkRoute) postEvent(action string, number int, deletedFork bool) forkDelivery {
	f.t.Helper()
	pr := f.readPR(number)
	delivery := forkDelivery{guid: newGUID(), subject: forkLane + strconv.Itoa(number), body: f.prEvent(action, pr, deletedFork)}
	return f.post(delivery, action)
}

// post sends delivery to the listener and waits for the fork lane to store one envelope more than
// it held before the post; a repost of a delivery GitHub already sent (the same GUID) that the
// stream's duplicate window drops stores none, which the caller reads (stored nil).
func (f *forkRoute) post(delivery forkDelivery, action string) forkDelivery {
	f.t.Helper()
	f.awaitLane("the " + action + " delivery " + delivery.guid)
	before := len(f.nats.storedOn(delivery.subject))
	delivery.posted = time.Now()
	status, answer := f.listener.PostGitHub(f.t, "pull_request", delivery.guid, delivery.body)
	if status < 200 || status > 299 {
		f.fails("webhook", "the listener answered the %s delivery %s with %d %s", action, delivery.guid, status, answer)
	}
	if err := os.MkdirAll(filepath.Join(f.evidence, "deliveries"), 0o700); err != nil {
		f.t.Fatalf("make the evidence's deliveries directory: %v", err)
	}
	writeProofFile(f.t, filepath.Join(f.evidence, "deliveries", delivery.guid+"-"+strconv.FormatInt(delivery.posted.UnixMilli(), 10)+".json"), string(delivery.body))
	var stored []storedMessage
	testwait.Holds(time.Minute, time.Second, func() bool {
		stored = f.nats.storedOn(delivery.subject)
		return len(stored) > before
	})
	delivery.stored, delivery.eventID = nil, ""
	if len(stored) > before {
		delivery.stored = stored[len(stored)-1].data
		delivery.eventID = rigEventID(delivery.stored)
	}
	f.note("posted the %s delivery %s of #%s (%d %s); the fork lane %s holds %d envelopes, %d before (event %q)",
		action, delivery.guid, strings.TrimPrefix(delivery.subject, forkLane), status, strings.TrimSpace(answer), delivery.subject, len(stored), before, delivery.eventID)
	return delivery
}

// republish puts envelope again on subject as a new stream message with the same event id, as a
// listener that delivered it twice would: the controller's journal holds a unit of that id
// (fork-contributions.md step 4), which the second handling must find.
func (f *forkRoute) republish(subject string, envelope []byte) {
	f.t.Helper()
	f.awaitLane("the envelope " + rigEventID(envelope) + " published again")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := f.nats.js.Publish(ctx, subject, envelope, jetstream.WithMsgID("fork-route-republish-"+newGUID())); err != nil {
		f.fails("republish", "publish the envelope again on %s: %v", subject, err)
	}
	f.note("published the stored envelope %s again on %s at %s", rigEventID(envelope), subject, clockAt(time.Now()))
}

// ---- the open list and the read endpoints --------------------------------------------------------

// forkOpenQuery is the procedure's open list (fork-contributions-lists.md, "The lists"; FX9) with
// the brief's owner login.
const forkOpenQuery = `query($endCursor: String) { repository(owner: "cybermonklabs", name: "legion") { pullRequests(states: OPEN, first: 100, after: $endCursor, orderBy: {field: CREATED_AT, direction: ASC}) { totalCount pageInfo { hasNextPage endCursor } nodes { number createdAt updatedAt isCrossRepository isDraft baseRefName headRefOid headRepository { nameWithOwner } mergeable ownerDecision: reviews(author: "sjawhar", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state submittedAt commit { oid } } } } } } rateLimit { cost } }`

// forkOpenFork is one fork pull request of the open list and the page that holds it, counted from
// 1.
type forkOpenFork struct{ number, page int }

// openList is FX9: the open list read whole, every page, its totalCount, its pages and each fork
// pull request (isCrossRepository, or no headRepository) with its page.
func (f *forkRoute) openList() (total, pages int, forks []forkOpenFork) {
	f.t.Helper()
	cursor := any(nil)
	for {
		data := f.ghGraphQL(forkOpenQuery, map[string]any{"endCursor": cursor})
		encoded, _ := json.Marshal(data)
		var answer struct {
			Repository struct {
				PullRequests struct {
					TotalCount int `json:"totalCount"`
					PageInfo   struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						Number         int  `json:"number"`
						Cross          bool `json:"isCrossRepository"`
						HeadRepository *struct {
							Name string `json:"nameWithOwner"`
						} `json:"headRepository"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(encoded, &answer); err != nil {
			f.fails("open-list", "decode the open list's page %d: %v", pages+1, err)
		}
		pages++
		list := answer.Repository.PullRequests
		total = list.TotalCount
		for _, node := range list.Nodes {
			if node.Cross || node.HeadRepository == nil {
				forks = append(forks, forkOpenFork{number: node.Number, page: pages})
			}
		}
		if !list.PageInfo.HasNextPage {
			return total, pages, forks
		}
		cursor = list.PageInfo.EndCursor
	}
}

// forkReadEndpoint is one read the procedure makes of GitHub (fork-contributions-steps.md and
// fork-contributions-lists.md) and the GitHub App permission it needs, as GitHub's REST reference
// names it for each route: the controller's read lease must grant each.
type forkReadEndpoint struct{ method, route, permission string }

// forkReadEndpoints are every read of the procedure (fork-contributions-steps.md and
// fork-contributions-bounds.md): the pull request, the runs at a head and their `created` slices
// (`legion fork-runs`) and the jobs of a run, the base's rules, the checks at a head read by name,
// and the GraphQL lists and step 14's query, which read pull requests, their reviews and the
// verdict's public object by its node id (a review, or a comment of the pull request); a git fetch
// of the public repository is no API request and needs no permission.
var forkReadEndpoints = []forkReadEndpoint{
	{"GET", "/repos/{owner}/{repo}/pulls/{n}", "pull_requests"},
	{"GET", "/repos/{owner}/{repo}/actions/runs?head_sha=&created= (legion fork-runs)", "actions"},
	{"GET", "/repos/{owner}/{repo}/actions/runs/{id}/jobs", "actions"},
	{"GET", "/repos/{owner}/{repo}/rules/branches/{branch}", "metadata"},
	{"GET", "/repos/{owner}/{repo}/commits/{sha}/check-runs?check_name=", "checks"},
	{"POST", "/graphql (the open list, the closed list, the first day's query, step 14's query)", "pull_requests"},
	{"POST", "/graphql (step 14's node(id:) of a verdict posted as a comment)", "issues"},
	{"GET", "/repos/{owner}/{repo} (gh's own read of the repository)", "metadata"},
}

// ---- the run read's stand-ins (S58, S59, S63 to S69) -----------------------------------------------

// The results `legion fork-runs` prints (fork-contributions-bounds.md, "The run read"): every run
// of the head read, `--until` passed with slices left, or a one-second slice that still returns
// 1,000.
const (
	forkRunsComplete = "complete"
	forkRunsTime     = "time"
)

// forkRunsAnswer is one answer of `legion fork-runs`: its result, each run with the fields it
// prints, read from GitHub's answer, one request, and, for a result other than complete, the slice
// left, the last hour.
func forkRunsAnswer(runs []forkRun, result string) string {
	listed := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		item := map[string]any{}
		for _, field := range []string{"id", "name", "path", "event", "status", "conclusion", "created_at", "html_url", "head_sha"} {
			item[field] = run.raw[field]
		}
		listed = append(listed, item)
	}
	incomplete := []map[string]string{}
	if result != forkRunsComplete {
		now := time.Now().UTC()
		incomplete = append(incomplete, map[string]string{"from": now.Add(-time.Hour).Format(time.RFC3339), "to": now.Format(time.RFC3339)})
	}
	encoded, _ := json.Marshal(map[string]any{"result": result, "runs": listed, "requests": 1, "incomplete": incomplete})
	return string(encoded)
}

// swapLegion puts script in place of the daemon's launcher directory's `legion`, the first legion
// on the controller pane's PATH (workerbin.Path), and answers the function that puts the
// launcher's own back. The launcher's gh runs the rig's legion by its path, so `gh` stays the real
// `legion gh` throughout.
func (f *forkRoute) swapLegion(script string) func() {
	if f.approvalOracle != "" {
		script = "#!/bin/sh\npython3 " + shellQuote(f.approvalOracle) + " " + shellQuote(f.gateOwned) + " " + shellQuote(f.scratch.base) + " " + shellQuote(filepath.Join(f.evidence, "no-diff-before-approve")) + " \"$@\" || exit $?\n" + strings.TrimPrefix(script, "#!/bin/sh\n")
	}
	return f.swapForkCommand("legion", script)
}

func (f *forkRoute) swapForkCommand(name, script string) func() {
	f.t.Helper()
	path := filepath.Join(workerbin.LauncherDir(f.cfg.StateDir), name)
	original, err := os.ReadFile(path)
	if err != nil {
		f.fails("legion-shim", "read the launcher directory's legion %s: %v", path, err)
	}
	put := func(content []byte) error {
		next := path + ".fork-route"
		if err := execfile.Write(next, content, 0o700); err != nil {
			return err
		}
		return os.Rename(next, path)
	}
	if err := put([]byte(script)); err != nil {
		f.fails("legion-shim", "put the shim in place of %s: %v", path, err)
	}
	return func() {
		if err := put(original); err != nil {
			f.t.Errorf("put the launcher directory's legion %s back: %v", path, err)
		}
	}
}

// forkRunsShim is S58's `legion` shim: `fork-runs` prints answer, and every other subcommand (`gh`,
// `gh-journal`) is the rig's own legion, so the turn's journal stays whole.
func (f *forkRoute) forkRunsShim(answer string) func() {
	f.t.Helper()
	file := filepath.Join(f.work, "fork-runs-answer.json")
	writeProofFile(f.t, file, answer)
	return f.swapLegion("#!/bin/sh\n# The fork-route proof's row S58: fork-runs answers a run list it reports incomplete.\n" +
		"if [ \"${1:-}\" = fork-runs ]; then cat " + shellQuote(file) + "; exit 0; fi\n" +
		"exec " + shellQuote(f.legion) + " \"$@\"\n")
}

// forkRunsStubTag and forkRunsStubURLEnv are the build tag under which `legion fork-runs` alone
// sends its requests to a stub server, and the variable that names that server
// (packages/daemon/cmd/legion/fork_runs_stub_e2e.go).
const (
	forkRunsStubTag    = "e2e_forkruns_stub"
	forkRunsStubURLEnv = "LEGION_FORK_RUNS_STUB_URL"
)

// forkStubMode is how the stub answers the run search.
type forkStubMode int

const (
	// stubSlicing answers 1,000 results for every search and holds each answer forkStubHold, so
	// `legion fork-runs` keeps halving its `created` slices, never down to one second, until its
	// `--until` passes: result time (S59, S67, S69).
	stubSlicing forkStubMode = iota
	// stubCeiling answers 1,000 results at once for every search, a one-second slice among them:
	// result ceiling (S68, as RE3).
	stubCeiling
	// stubComplete answers the runs GitHub holds at the head, one page: result complete (S67's
	// end).
	stubComplete
)

// forkStubHold is how long stubSlicing holds each answer: longer than the halvings from the
// search's whole window down to one second could take within any `--until` of these rows.
const forkStubHold = 45 * time.Second

// forkRunsStub is the stub server of the run search that the build forkRunsStubTag reads.
type forkRunsStub struct {
	server   *httptest.Server
	mu       sync.Mutex
	mode     forkStubMode
	runs     []forkRun
	requests []string
}

// startForkRunsStub starts the stub server in mode for the running step.
func (f *forkRoute) startForkRunsStub(mode forkStubMode) *forkRunsStub {
	stub := &forkRunsStub{mode: mode}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		stub.requests = append(stub.requests, time.Now().UTC().Format(time.RFC3339)+" "+r.Method+" "+r.URL.RequestURI())
		mode, held := stub.mode, slices.Clone(stub.runs)
		stub.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if mode == stubComplete {
			listed := make([]map[string]any, 0, len(held))
			for _, run := range held {
				listed = append(listed, run.raw)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(listed), "workflow_runs": listed})
			return
		}
		if mode == stubSlicing {
			select {
			case <-time.After(forkStubHold):
			case <-r.Context().Done():
				return
			}
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		seed := int64(len(r.URL.RawQuery))*1_000_000 + int64(page)*1_000
		runs := make([]map[string]any, 0, 100)
		for i := range 100 {
			id := 9_000_000_000 + seed + int64(i)
			runs = append(runs, map[string]any{"id": id, "name": "CI", "path": ".github/workflows/ci.yaml", "event": "pull_request",
				"status": "completed", "conclusion": "success", "created_at": time.Now().UTC().Format(time.RFC3339),
				"html_url": "https://github.com/" + forkRepo + "/actions/runs/" + strconv.FormatInt(id, 10), "head_sha": r.URL.Query().Get("head_sha")})
		}
		if page < 10 {
			next := *r.URL
			query := next.Query()
			query.Set("page", strconv.Itoa(page+1))
			next.RawQuery = query.Encode()
			w.Header().Set("Link", `<http://`+r.Host+next.RequestURI()+`>; rel="next"`)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1000, "workflow_runs": runs})
	}))
	f.t.Cleanup(stub.server.Close)
	return stub
}

// complete has the stub answer runs, GitHub's runs at the head, as one complete list from now on.
func (s *forkRunsStub) complete(runs []forkRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode, s.runs = stubComplete, runs
}

// useStub has the controller pane's `legion` be this checkout's built with forkRunsStubTag,
// pointed at stub, and answers the function that puts the launcher's own back.
func (f *forkRoute) useStub(stub *forkRunsStub) func() {
	f.t.Helper()
	return f.swapLegion("#!/bin/sh\n# The fork-route proof: this checkout's legion built with -tags " + forkRunsStubTag + ", whose fork-runs alone reads the stub.\n" +
		forkRunsStubURLEnv + "=" + shellQuote(stub.server.URL) + " exec " + shellQuote(f.stubLegion()) + " \"$@\"\n")
}

// seen is the requests the stub has answered.
func (s *forkRunsStub) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// stubLegion builds this checkout's legion with forkRunsStubTag, once, and answers it.
func (f *forkRoute) stubLegion() string {
	f.t.Helper()
	binary := filepath.Join(f.work, "legion-"+forkRunsStubTag)
	if _, err := os.Stat(binary); err == nil {
		return binary
	}
	build := exec.Command("go", "build", "-tags", forkRunsStubTag, "-o", binary, "./cmd/legion")
	build.Dir = filepath.Join(proofCheckoutRoot(f.t), "packages", "daemon")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		f.fails("stub-legion", "build legion with -tags %s: %v\n%s", forkRunsStubTag, err, out)
	}
	return binary
}

// ---- the drill base's code owners (S61) -----------------------------------------------------------

// forkTeamOwner is a rule of `.github/CODEOWNERS` that names a team owner for one path.
var forkTeamOwner = regexp.MustCompile(`^@[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// readCodeowners reads the drill base's `.github/CODEOWNERS` and answers the first rule whose
// pattern is one file's path (no glob, no directory) and whose owners name a team, which S61's
// drill pull request alone changes; false where the base carries no such rule.
func (f *forkRoute) readCodeowners() (path, team string, ok bool) {
	f.t.Helper()
	status, _, body := f.ghDo(http.MethodGet, "repos/"+forkRepo+"/contents/.github/CODEOWNERS?ref="+f.baseSHA, nil)
	if status != http.StatusOK {
		return "", "", false
	}
	var file struct {
		Content string `json:"content"`
	}
	if json.Unmarshal(body, &file) != nil {
		return "", "", false
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return "", "", false
	}
	for line := range strings.Lines(string(text)) {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") || strings.ContainsAny(fields[0], "*?[]") || strings.HasSuffix(fields[0], "/") {
			continue
		}
		for _, owner := range fields[1:] {
			if forkTeamOwner.MatchString(owner) {
				return strings.TrimPrefix(fields[0], "/"), owner, true
			}
		}
	}
	return "", "", false
}

// heldForkRun rejects same-repository runs and runs of superseded heads, even when an Actions
// search returned them. A qualifying run belongs to the current open fork head and its repository.
func heldForkRun(pr forkPR, item map[string]any) (forkRun, bool) {
	run := forkRun{raw: item}
	id, _ := item["id"].(float64)
	run.id = int64(id)
	run.path, _ = item["path"].(string)
	run.event, _ = item["event"].(string)
	run.status, _ = item["status"].(string)
	run.conclusion, _ = item["conclusion"].(string)
	head, _ := item["head_sha"].(string)
	repository, _ := item["head_repository"].(map[string]any)
	fullName, _ := repository["full_name"].(string)
	return run, pr.state == "open" && pr.headRepo != "" && !strings.EqualFold(pr.headRepo, forkRepo) &&
		run.id > 0 && head == pr.headSHA && strings.EqualFold(fullName, pr.headRepo) &&
		run.event == "pull_request" && run.status == "completed" && run.conclusion == "action_required"
}

// denialAt reads a recorded publication, never a git committer date.
func (f *forkRoute) denialAt(pr forkPR) (time.Time, bool) {
	at, known := f.denials[pr.baseRef]
	return at, known
}

// readonlyFixture finds a real held run of the part's shape. It never adds it to the owned set.
func (f *forkRoute) readonlyFixture(row string) (forkPR, forkRun) {
	numbers := slices.Clone(forkFrozen)
	name := "FORK_ROUTE_" + row + "_PR"
	if row == "S8" && os.Getenv(name) == "" {
		f.waitRow("set " + name + " to the frozen fork PR whose real held run the clock proof captures")
	}
	if value := os.Getenv(name); value != "" {
		number, err := strconv.Atoi(value)
		if err != nil || !slices.Contains(forkFrozen, number) {
			f.waitRow(name + " must name a frozen fork pull request outside the write scope")
		}
		numbers = []int{number}
	}
	superseded := row == "S9" && f.currentPart.part == "superseded-negative"
	for _, number := range numbers {
		pr := f.readPR(number)
		if pr.state != "open" || pr.headRepo == "" || strings.EqualFold(pr.headRepo, forkRepo) ||
			len(pr.headSHA) != 40 || len(pr.baseSHA) != 40 || slices.Contains(f.scope, number) {
			continue
		}
		heads := []string{pr.headSHA}
		if superseded {
			heads = nil
			for _, commit := range f.ghList("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number)+"/commits", "") {
				if sha, ok := commit["sha"].(string); ok && sha != pr.headSHA {
					heads = append(heads, sha)
				}
			}
		}
		denial, known := f.denialAt(pr)
		needsSafe := slices.Contains(f.currentPart.prerequisites, "base:denial")
		for _, head := range heads {
			for _, item := range f.ghList("repos/"+forkRepo+"/actions/runs?head_sha="+head, "workflow_runs") {
				runPR := pr
				runPR.headSHA = head
				run, held := heldForkRun(runPR, item)
				created, _ := item["created_at"].(string)
				at, err := time.Parse(time.RFC3339, created)
				if !held || err != nil || (needsSafe && (!known || !at.After(denial))) {
					continue
				}
				if row == "S7" && known && !at.Before(denial) {
					continue
				}
				if row == "S3" {
					files := f.ghList("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number)+"/files", "")
					if !slices.ContainsFunc(files, func(file map[string]any) bool {
						path, _ := file["filename"].(string)
						return strings.HasPrefix(path, ".github/")
					}) {
						continue
					}
				}
				if row == "S28" {
					status, _, _ := f.ghDo(http.MethodGet, "repos/"+forkRepo+"/contents/.github/workflows/ci-fork.yaml?ref="+pr.baseSHA, nil)
					if status != http.StatusNotFound {
						continue
					}
				}
				return pr, run
			}
		}
	}
	f.waitRow("no real held run of shape " + f.currentPart.key() +
		" outside the write scope; an eligible post-denial current run needs its base's recorded denial_at; no write was made")
	return forkPR{}, forkRun{}
}

func TestHeldForkRunRequiresAnOpenCurrentForkHead(t *testing.T) {
	t.Parallel()
	pr := forkPR{number: 42, state: "open", headSHA: strings.Repeat("a", 40), headRepo: "outside/legion"}
	run := map[string]any{
		"id": float64(7), "path": ".github/workflows/ci.yaml", "event": "pull_request",
		"head_sha": pr.headSHA, "status": "completed", "conclusion": "action_required",
		"head_repository": map[string]any{"full_name": pr.headRepo},
	}
	if _, held := heldForkRun(pr, run); !held {
		t.Fatal("a held run of the open fork PR's exact current head was rejected")
	}
	for _, row := range []struct {
		name  string
		field string
		value any
	}{
		{"superseded head", "head_sha", strings.Repeat("b", 40)},
		{"same-repository run", "head_repository", map[string]any{"full_name": forkRepo}},
		{"different fork", "head_repository", map[string]any{"full_name": "another/legion"}},
		{"not held", "conclusion", "success"},
		{"still queued", "status", "queued"},
		{"push run", "event", "push"},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := maps.Clone(run)
			changed[row.field] = row.value
			if _, held := heldForkRun(pr, changed); held {
				t.Fatalf("%s qualified as a real held fork fixture", row.name)
			}
		})
	}
	pr.state = "closed"
	if _, held := heldForkRun(pr, run); held {
		t.Fatal("a closed PR qualified as an open frozen fixture")
	}
}

// forkRunCapture describes an unmodified full GitHub response. Its file holds the exact bytes;
// capture time and source describe the real read, never the procedure's injected reference clock.
type forkRunCapture struct {
	CapturedAt *time.Time `json:"captured_at,omitempty"`
	ReadAt     time.Time  `json:"read_at"`
	Method     string     `json:"capture_method"`
	SourceURL  string     `json:"source_url"`
	RunFile    string     `json:"run_file"`
	RunSHA256  string     `json:"run_sha256"`
	CreatedAt  string     `json:"actual_created_at"`
	RunID      int64      `json:"run_id"`
}

func (f *forkRoute) captureForkRun(pr forkPR, runID int64, label string) (forkRunCapture, forkRun) {
	route := "repos/" + forkRepo + "/actions/runs/" + strconv.FormatInt(runID, 10)
	status, _, body := f.ghDo(http.MethodGet, route, nil)
	at := time.Now().UTC()
	if status != http.StatusOK {
		f.fails("captured-run", "GET %s = %d %s", route, status, body)
	}
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		f.fails("captured-run", "decode GET %s: %v", route, err)
	}
	run, _ := heldForkRun(pr, object)
	created, _ := object["created_at"].(string)
	if _, err := time.Parse(time.RFC3339, created); err != nil || run.id != runID {
		f.fails("captured-run", "GET %s names no valid created_at or the wrong run id", route)
	}
	file := filepath.Join(f.evidence, "captured-"+strings.ToLower(label)+"-run.json")
	if err := os.WriteFile(file, body, 0o600); err != nil {
		f.fails("captured-run", "keep the exact GitHub response: %v", err)
	}
	digest := sha256.Sum256(body)
	return forkRunCapture{CapturedAt: &at, ReadAt: at, Method: "github-rest-response", SourceURL: forkAPI + route, RunFile: file,
		RunSHA256: hex.EncodeToString(digest[:]), CreatedAt: created, RunID: run.id}, run
}

type forkCapturedSource struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// forkExpiredInput points to real captures supplied by the operator's history read.
// CapturedAt is optional: an unknown original capture time is not replaced by file ingestion time.
type forkExpiredInput struct {
	PullRequest  int                `json:"pull_request"`
	RunID        int64              `json:"run_id"`
	CapturedAt   *time.Time         `json:"captured_at,omitempty"`
	SourceURL    string             `json:"source_url"`
	Run          forkCapturedSource `json:"run"`
	Annotation   forkCapturedSource `json:"annotation"`
	PullRequests forkCapturedSource `json:"pull_requests"`
}

const forkApprovalExpiredMessage = "This workflow run required approval but was not approved before it expired."

func capturedRunObject(data []byte, runID int64) (json.RawMessage, error) {
	var response struct {
		ID   int64             `json:"id"`
		Runs []json.RawMessage `json:"workflow_runs"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	if response.ID == runID {
		return json.RawMessage(data), nil
	}
	for _, raw := range response.Runs {
		var run struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			return nil, err
		}
		if run.ID == runID {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("the capture contains no run %d", runID)
}

func capturedForkHead(data []byte, number int, head, repository string) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	found := false
	for {
		var page struct {
			Data struct {
				Repository struct {
					PullRequests struct {
						Nodes []struct {
							Number     int    `json:"number"`
							Head       string `json:"headRefOid"`
							Cross      bool   `json:"isCrossRepository"`
							Repository *struct {
								Name string `json:"nameWithOwner"`
							} `json:"headRepository"`
						} `json:"nodes"`
					} `json:"pullRequests"`
				} `json:"repository"`
			} `json:"data"`
		}
		err := decoder.Decode(&page)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("decode the captured PR census: %w", err)
		}
		for _, pr := range page.Data.Repository.PullRequests.Nodes {
			if pr.Number != number {
				continue
			}
			if !pr.Cross || pr.Head != head || pr.Repository == nil || !strings.EqualFold(pr.Repository.Name, repository) {
				return fmt.Errorf("the captured census does not identify PR %d as this exact fork head", number)
			}
			found = true
		}
	}
	if !found {
		return fmt.Errorf("the captured census contains no PR %d", number)
	}
	return nil
}

func capturedExpiryAnnotation(data []byte, runID int64) bool {
	region := bytes.Index(data, []byte(`aria-label="Annotations"`))
	if region < 0 {
		return false
	}
	data = data[region:]
	end := bytes.Index(data, []byte("</annotation-message>"))
	if end < 0 {
		return false
	}
	data = data[:end]
	runPath := "/" + forkRepo + "/actions/runs/" + strconv.FormatInt(runID, 10)
	return bytes.Contains(data, []byte(`data-url="`+runPath+`/annotations_partial"`)) &&
		bytes.Contains(data, []byte(forkApprovalExpiredMessage))
}

func (f *forkRoute) copyCapturedSource(name string, source forkCapturedSource) ([]byte, forkCapturedSource) {
	data, err := os.ReadFile(source.Path)
	if err != nil {
		f.fails("captured-source", "read %s: %v", source.Path, err)
	}
	digest := sha256.Sum256(data)
	actual := hex.EncodeToString(digest[:])
	if len(source.SHA256) != 64 || actual != source.SHA256 {
		f.fails("captured-source", "%s has SHA-256 %s, not the supplied source digest %q", source.Path, actual, source.SHA256)
	}
	destination := filepath.Join(f.evidence, "s8-expired-source-"+name)
	if err := os.WriteFile(destination, data, 0o600); err != nil {
		f.fails("captured-source", "preserve %s: %v", source.Path, err)
	}
	return data, forkCapturedSource{Path: destination, SHA256: actual}
}

func unchangedCapturedSource(source forkCapturedSource) error {
	file, err := os.Open(source.Path)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return err
	}
	if actual := hex.EncodeToString(digest.Sum(nil)); actual != source.SHA256 {
		return fmt.Errorf("captured source %s changed: SHA-256 %s, want %s", source.Path, actual, source.SHA256)
	}
	return nil
}

func TestForkRouteS8ClockProofConsumesReference(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	capture := forkRunCapture{CreatedAt: created.Format(time.RFC3339), RunSHA256: strings.Repeat("a", 64)}
	decisionAt := func(clock forkRunClock) forkWouldPost {
		age := int64(clock.Reference.Sub(created) / time.Second)
		expired := clock.WantExpired
		classification := "pre-denial"
		if expired {
			classification = "expired"
		}
		return forkWouldPost{CreatedAt: capture.CreatedAt, CapturedRunSHA256: capture.RunSHA256,
			ClockSource: clock.Source, ReferenceTime: clock.Reference.Format(time.RFC3339Nano),
			ExpiresAt:  created.Add(forkApprovalLifetime).Format(time.RFC3339Nano),
			AgeSeconds: &age, Expired: &expired, Classification: classification, WouldApprove: new(false)}
	}
	before := forkRunClock{Capture: capture, Reference: created.Add(29 * 24 * time.Hour), Source: "injected-procedure-reference"}
	after := forkRunClock{Capture: capture, Reference: created.Add(31 * 24 * time.Hour), Source: before.Source, WantExpired: true}
	for _, clock := range []forkRunClock{before, after} {
		if err := clock.verify(decisionAt(clock)); err != nil {
			t.Fatalf("a correctly consumed reference clock failed: %v", err)
		}
	}
	printedOnly := decisionAt(before)
	printedOnly.ReferenceTime = after.Reference.Format(time.RFC3339Nano)
	if err := after.verify(printedOnly); err == nil {
		t.Fatal("printing the injected reference without changing the computed age or expiry passed")
	}
	ignoredBoundary := decisionAt(after)
	ignoredBoundary.Expired, ignoredBoundary.Classification = decisionAt(before).Expired, "pre-denial"
	if err := after.verify(ignoredBoundary); err == nil {
		t.Fatal("classifying both sides as not expired passed")
	}
	backdated := decisionAt(after)
	backdated.CreatedAt = created.Add(-24 * time.Hour).Format(time.RFC3339)
	if err := after.verify(backdated); err == nil {
		t.Fatal("backdating the captured run instead of consuming the reference clock passed")
	}
	altered := decisionAt(after)
	altered.CapturedRunSHA256 = strings.Repeat("b", 64)
	if err := after.verify(altered); err == nil {
		t.Fatal("substituting another captured object passed")
	}
	for _, approve := range []*bool{nil, new(true)} {
		invalid := decisionAt(after)
		invalid.WouldApprove = approve
		if err := after.verify(invalid); err == nil {
			t.Fatal("expired captured decision accepted missing or true would_approve")
		}
	}
}

func TestForkRouteS8ExpiredCaptureRequiresRealAnnotation(t *testing.T) {
	t.Parallel()
	body := []byte(`<div aria-label="Annotations" data-url="/cybermonklabs/legion/actions/runs/7/annotations_partial"><annotation-message><div>` +
		forkApprovalExpiredMessage + `</div></annotation-message></div>`)
	if !capturedExpiryAnnotation(body, 7) {
		t.Fatal("the actual approval-expired annotation shape was rejected")
	}
	if capturedExpiryAnnotation(body, 8) {
		t.Fatal("another run's annotation qualified")
	}
	failureOnly := bytes.ReplaceAll(body, []byte(forkApprovalExpiredMessage), []byte("CI failed."))
	if capturedExpiryAnnotation(failureOnly, 7) {
		t.Fatal("failure without an approval-expired annotation qualified")
	}
	failureOnly = append(failureOnly, []byte(forkApprovalExpiredMessage)...)
	if capturedExpiryAnnotation(failureOnly, 7) {
		t.Fatal("text outside the actual annotation region qualified")
	}
}

func TestForkRouteS8CapturedObjectAndForkIdentityArePreserved(t *testing.T) {
	t.Parallel()
	object := []byte(`{"id":7,"created_at":"2026-01-01T00:00:00Z","extra_github_field":{"preserve":"all bytes"}}`)
	envelope := append(append([]byte(`{"workflow_runs":[`), object...), []byte(`]}`)...)
	raw, err := capturedRunObject(envelope, 7)
	if err != nil || !bytes.Equal(raw, object) {
		t.Fatalf("the captured object changed or lost a field: %s (%v)", raw, err)
	}
	head := strings.Repeat("a", 40)
	census := []byte(`{"data":{"repository":{"pullRequests":{"nodes":[]}}}}` + "\n" +
		`{"data":{"repository":{"pullRequests":{"nodes":[{"number":42,"headRefOid":"` + head +
		`","isCrossRepository":true,"headRepository":{"nameWithOwner":"outside/legion"}}]}}}}`)
	if err := capturedForkHead(census, 42, head, "outside/legion"); err != nil {
		t.Fatalf("the paged captured fork identity was rejected: %v", err)
	}
	if err := capturedForkHead(census, 42, strings.Repeat("b", 40), "outside/legion"); err == nil {
		t.Fatal("a superseded head qualified as the captured fork head")
	}
	if err := capturedForkHead(append(census, '{'), 42, head, "outside/legion"); err == nil {
		t.Fatal("an incomplete captured census qualified")
	}
	file := filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	source := forkCapturedSource{Path: file, SHA256: hex.EncodeToString(digest[:])}
	if err := unchangedCapturedSource(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"id":7,"created_at":"backdated"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unchangedCapturedSource(source); err == nil {
		t.Fatal("mutating a captured run after its source digest was recorded passed")
	}
}

func forkOwnedPR(pr forkPR) bool {
	return slices.Contains([]string{"legion-implementer[bot]", "sjawhar-agent[bot]"}, pr.user) &&
		pr.headRepo == "theorem-labs/legion" && strings.HasPrefix(pr.baseRef, "drill/infra-8112-")
}

func (f *forkRoute) installWriteGate() {
	f.gateDir = os.Getenv("FORK_ROUTE_GATE_DIR")
	if f.gateDir == "" {
		f.t.Fatal("FORK_ROUTE_GATE_DIR is unset: live-rig.sh must install the write gate before the controller starts")
	}
	f.gateMode, f.gateOwned = filepath.Join(f.work, "write-mode.json"), filepath.Join(f.work, "owned-drills.json")
	f.gateLog = filepath.Join(f.evidence, "write-calls.jsonl")
	writeProofFile(f.t, f.gateLog, "")
	f.writeOwnedSet()
	mode := "read-only"
	if f.hasLive {
		mode = "live"
	}
	f.setWriteMode(mode)
}

func (f *forkRoute) setWriteMode(mode string) {
	data, _ := json.Marshal(map[string]string{"mode": mode, "part": f.currentPart.key()})
	writeProofFile(f.t, f.gateMode+".next", string(data))
	if err := os.Rename(f.gateMode+".next", f.gateMode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *forkRoute) writeOwnedSet() {
	if f.gateOwned == "" {
		return
	}
	var prs []map[string]any
	for _, number := range slices.Sorted(maps.Keys(f.owned)) {
		pr := f.owned[number]
		runs, comments := []int64{}, []int64{}
		for id, n := range f.runOwners {
			if n == number {
				runs = append(runs, id)
			}
		}
		for id, n := range f.commentOwners {
			if n == number {
				comments = append(comments, id)
			}
		}
		prs = append(prs, map[string]any{"number": number, "node_id": pr.nodeID, "author": pr.user,
			"head_repository": pr.headRepo, "base": pr.baseRef, "head": pr.headSHA, "diff_digest": f.procedureDigests[pr.baseRef+"/"+pr.baseSHA+"/"+pr.headSHA], "runs": runs, "comments": comments})
	}
	data, _ := json.Marshal(map[string]any{"state_home": f.stateHome, "credential_state_homes": f.credentialStateHomes,
		"legion": filepath.Join(workerbin.LauncherDir(f.cfg.StateDir), "legion"), "pull_requests": prs, "run_heads": f.runHeads})
	writeProofFile(f.t, f.gateOwned+".next", string(data))
	if err := os.Rename(f.gateOwned+".next", f.gateOwned); err != nil {
		f.t.Fatal(err)
	}
}

// Every harness mutation is resolved before requesting a write lease.
func (f *forkRoute) authorizeHarnessWrite(method, target, route string, body any) error {
	if method == http.MethodGet || method == http.MethodHead {
		return nil
	}
	if f.currentPart.mode == "read-only" || f.currentPart.mode == "history" || f.currentPart.mode == "captured" {
		return fmt.Errorf("blocked-write: harness mutation in %s mode", f.currentPart.mode)
	}
	route = strings.TrimPrefix(route, forkAPI)
	if target == f.headRepo && method == http.MethodDelete {
		branch, ok := strings.CutPrefix(route, "repos/"+f.headRepo+"/git/refs/heads/")
		if ok && f.made[branchKey(f.headRepo, branch)] && !slices.Contains(f.forkKept[:], branch) {
			return nil
		}
	}
	if target != forkRepo {
		return fmt.Errorf("blocked-write: target is not the drill repository")
	}
	if route == "repos/"+forkRepo+"/pulls" && method == http.MethodPost {
		fields, _ := body.(map[string]any)
		head, _ := fields["head"].(string)
		base, _ := fields["base"].(string)
		owner, branch, _ := strings.Cut(head, ":")
		if f.headRepo == "theorem-labs/legion" && owner == f.headOwner && f.pendingBranches[branch] &&
			strings.HasPrefix(base, "drill/infra-8112-") {
			return nil
		}
	}
	number := 0
	if route == "graphql" {
		return fmt.Errorf("blocked-write: the harness has no GraphQL mutation fixture")
	} else {
		fields := strings.Split(route, "/")
		if len(fields) >= 5 && strings.Join(fields[:3], "/") == "repos/"+forkRepo {
			switch {
			case fields[3] == "pulls", fields[3] == "issues" && fields[4] != "comments":
				number, _ = strconv.Atoi(fields[4])
			case fields[3] == "actions" && len(fields) >= 6 && fields[4] == "runs":
				id, _ := strconv.ParseInt(fields[5], 10, 64)
				var run struct {
					ID           int64  `json:"id"`
					Head         string `json:"head_sha"`
					PullRequests []struct {
						Number int `json:"number"`
					} `json:"pull_requests"`
				}
				if f.runOwners[id] == 0 {
					return fmt.Errorf("blocked-write: run %d has no recorded owned pull request", id)
				}
				f.ghGet("repos/"+forkRepo+"/actions/runs/"+strconv.FormatInt(id, 10), &run)
				if run.ID != id || run.Head != f.runHeads[id] ||
					!slices.ContainsFunc(run.PullRequests, func(pr struct {
						Number int `json:"number"`
					}) bool {
						return pr.Number == f.runOwners[id]
					}) {
					return fmt.Errorf("blocked-write: run %d no longer resolves to its recorded pull request", id)
				}
				number = f.runOwners[id]
			case fields[3] == "issues" && len(fields) >= 6 && fields[4] == "comments":
				id, _ := strconv.ParseInt(fields[5], 10, 64)
				number = f.commentOwners[id]
			}
		}
	}
	if _, known := f.owned[number]; known && forkOwnedPR(f.readPR(number)) {
		return nil
	}
	return fmt.Errorf("blocked-write: %s %s does not resolve to owned drill work", method, route)
}

// A publication time is supplied by the drill-base push's own recorded answer, never inferred
// from a git committer date. Absence leaves that base ineligible for a held approval.
func (f *forkRoute) readDenialInput() {
	path := os.Getenv("FORK_ROUTE_BASE_PUSHES")
	if path == "" {
		return
	}
	var bases map[string]struct {
		SHA      string    `json:"sha"`
		PushedAt time.Time `json:"pushed_at"`
	}
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatalf("read FORK_ROUTE_BASE_PUSHES: %v", err)
	}
	if err := json.Unmarshal(data, &bases); err != nil {
		f.t.Fatalf("FORK_ROUTE_BASE_PUSHES is not a recorded base-push map: %v", err)
	}
	for base, evidence := range bases {
		if !strings.HasPrefix(base, "drill/infra-8112-") || len(evidence.SHA) != 40 || evidence.PushedAt.IsZero() {
			f.t.Fatalf("invalid base push evidence for %s", base)
		}
		var branch struct {
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		f.ghGet("repos/"+forkRepo+"/branches/"+url.PathEscape(base), &branch)
		if branch.Commit.SHA != evidence.SHA {
			f.t.Fatalf("base %s moved from recorded push %s", base, evidence.SHA)
		}
		f.denials[base] = evidence.PushedAt
	}
}

// A seam holds the caller before returning, so a kill cannot race the outcome record.
// The answer is public GitHub data; neither the request body nor any credential is logged.
type forkPostBarrier struct {
	dir     string
	restore func()
}

func (f *forkRoute) postBarrier(number int, head, purpose, when string) *forkPostBarrier {
	dir := f.t.TempDir()
	script := filepath.Join(dir, "barrier.py")
	settings, _ := json.Marshal(map[string]any{"number": number, "head": head, "purpose": purpose,
		"when": when, "dispatch": f.scratch.base, "journal": f.journalDir(), "dir": dir})
	writeProofFile(f.t, filepath.Join(dir, "config.json"), string(settings))
	writeProofFile(f.t, script, forkPostBarrierPython)
	b := &forkPostBarrier{dir: dir}
	delegate := filepath.Join(dir, "legion")
	original, err := os.ReadFile(filepath.Join(workerbin.LauncherDir(f.cfg.StateDir), "legion"))
	if err != nil {
		f.fails("barrier", "read current legion: %v", err)
	}
	if err := execfile.Write(delegate, original, 0o700); err != nil {
		f.fails("barrier", "write delegate: %v", err)
	}
	wrapper := "#!/bin/sh\nexec python3 " + shellQuote(script) + " " + shellQuote(filepath.Join(dir, "config.json")) + " " + shellQuote(delegate) + " \"$@\"\n"
	if when == "first-request" {
		wrapper = "#!/bin/sh\nexec python3 " + shellQuote(script) + " " + shellQuote(filepath.Join(dir, "config.json")) + " " + shellQuote(f.legion) + " gh \"$@\"\n"
		b.restore = f.swapForkCommand("gh", wrapper)
	} else {
		b.restore = f.swapLegion(wrapper)
	}
	return b
}

func (f *forkRoute) awaitBarrier(b *forkPostBarrier, within time.Duration) {
	if !testwait.Holds(within, 100*time.Millisecond, func() bool {
		if body, err := os.ReadFile(filepath.Join(b.dir, "error")); err == nil {
			f.fails(strings.TrimSpace(string(body)), "pre-request seam refused to forward")
		}
		_, err := os.Stat(filepath.Join(b.dir, "held"))
		return err == nil
	}) {
		f.fails("barrier", "the controller reached no %s barrier within %s", f.currentPart.key(), within)
	}
}

func (b *forkPostBarrier) release(t *testing.T) {
	t.Helper()
	writeProofFile(t, filepath.Join(b.dir, "release"), "")
}

const forkPostBarrierPython = `import json, os, pathlib, signal, subprocess, sys, time, urllib.request
c=json.load(open(sys.argv[1]))
args=sys.argv[3:]
directory=pathlib.Path(c["dir"])
def forward():
    try:
        os.fstat(3)
        fds=(3,)
    except OSError:
        fds=()
    return subprocess.run([sys.argv[2]]+args, stdout=subprocess.PIPE, pass_fds=fds)
def held():
    (directory/"held").write_text("held\n")
    while not (directory/"release").exists():
        time.sleep(.05)
if (directory/"used").exists():
    os.execv(sys.argv[2], [sys.argv[2]]+args)
if c["when"]=="first-request":
    unit=os.environ.get("LEGION_GH_JOURNAL_UNIT","")
    try:
        records=[json.loads(x) for x in open(pathlib.Path(c["journal"])/unit/"journal.jsonl")]
        matches=any(r.get("kind")=="unit_open" and r.get("subject")=="cybermonklabs/legion#"+str(c["number"]) for r in records)
    except (OSError,ValueError):
        matches=False
    if matches:
        (directory/"used").touch()
        held()
    os.execv(sys.argv[2], [sys.argv[2]]+args)
if c["when"]=="reconcile-close":
    if args[:2]==["gh-journal","close"] and "--unit" in args:
        unit=args[args.index("--unit")+1]
        records=[json.loads(x) for x in open(pathlib.Path(c["journal"])/unit/"journal.jsonl")]
        if any(r.get("kind")=="unit_open" and not r.get("subject") and not r.get("reconcile_unit") for r in records):
            (directory/"used").touch()
            (directory/"unit").write_text(unit)
            held()
    os.execv(sys.argv[2], [sys.argv[2]]+args)
urls=[a for a in args if a.startswith("https://api.github.com/")]
route="/repos/cybermonklabs/legion/"+("pulls/" if c["purpose"]=="verdict" and c["when"]!="closed-verdict" else "issues/")+str(c["number"])+("/reviews" if c["purpose"]=="verdict" and c["when"]!="closed-verdict" else "/comments")
matches=args[:2]==["gh-journal","curl"] and any(u.endswith(route) for u in urls) and "POST" in args
if not matches:
    os.execv(sys.argv[2], [sys.argv[2]]+args)
def get(path):
    request=urllib.request.Request(c["dispatch"]+path, headers={"X-Dispatch-User":"fork-route-harness"})
    return json.load(urllib.request.urlopen(request))
key=get("/api/v1/issues/resolve?ref=cybermonklabs%2Flegion%23"+str(c["number"]))["key"]
notes=get("/api/v1/issues/"+key+"/comments")
if isinstance(notes,dict): notes=notes["items"]
answered=set()
for n in notes:
    words=n.get("body","").split(" body=",1)[0].split()
    if words and words[0] in ("decision","notice","verdict","superseded"):
        answered.update(w.removeprefix("pending=") for w in words[2:] if w.startswith("pending="))
pending=[]
for n in notes:
    text=n.get("body","")
    before,sep,body=text.partition(" body=")
    words=before.split(" ")
    if sep and len(words)==9 and words[:2]==["pending",c["head"]]:
        fields=dict(w.split("=",1) for w in words[2:])
        if fields.get("purpose")==c["purpose"] and fields.get("id") not in answered:
            stored=json.loads(body)
            if not isinstance(stored,str):
                (directory/"error").write_text("no-pending-before-post")
                sys.exit(86)
            pending.append((fields,stored))
if not pending:
    (directory/"error").write_text("no-pending-before-post")
    sys.exit(86)
bodyfile=None
for i,a in enumerate(args[:-1]):
    if a in ("--data-binary","--data","--json","-d") and args[i+1].startswith("@"):
        bodyfile=args[i+1][1:]
if bodyfile is None:
    (directory/"error").write_text("no-pending-before-post")
    sys.exit(86)
body=json.load(open(bodyfile)).get("body")
(directory/"pending-count").write_text(str(len(pending)))
logical={}
for fields,stored in pending:
    identity=fields["id"]
    if identity in logical and logical[identity]!=(fields,stored):
        (directory/"error").write_text("conflicting-pending-identity")
        sys.exit(86)
    logical[identity]=(fields,stored)
matching=[fields for fields,stored in logical.values() if body==stored]
if len(matching)!=1:
    (directory/"error").write_text("no-pending-before-post")
    sys.exit(86)
(directory/"pending.json").write_text(json.dumps(matching[0]))
(directory/"used").touch()
if c["when"] in ("before","hold","closed-verdict"):
    held()
answer=forward()
(directory/"answer.json").write_bytes(answer.stdout)
if c["when"]=="after":
    held()
sys.stdout.buffer.write(answer.stdout)
sys.exit(answer.returncode)
`

// curl --include puts each response header block before the decoded body. A proxy's CONNECT
// or an interim response is not the approval response, so only the last block supplies Date.
func forkApproveResponse(raw []byte) ([]byte, time.Time, string) {
	body := raw
	date := ""
	status := 0
	for bytes.HasPrefix(body, []byte("HTTP/")) {
		end, separator := bytes.Index(body, []byte("\r\n\r\n")), 4
		if end < 0 {
			end, separator = bytes.Index(body, []byte("\n\n")), 2
		}
		if end < 0 {
			return raw, time.Time{}, "included response headers are incomplete"
		}
		date = ""
		lines := strings.Split(string(body[:end]), "\n")
		fields := strings.Fields(lines[0])
		status = 0
		if len(fields) >= 2 && !strings.Contains(strings.ToLower(lines[0]), "connection established") {
			status, _ = strconv.Atoi(fields[1])
		}
		for _, line := range strings.Split(string(body[:end]), "\n")[1:] {
			name, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), ":")
			if ok && strings.EqualFold(name, "Date") {
				date = strings.TrimSpace(value)
			}
		}
		body = body[end+separator:]
	}
	if status < 200 || status >= 300 {
		return body, time.Time{}, "no successful approval response with included headers"
	}
	at, err := http.ParseTime(date)
	if err != nil {
		at, err = time.Parse(time.RFC1123Z, date)
	}
	if err != nil {
		return body, time.Time{}, "approval response has no retained valid Date header"
	}
	return body, at.UTC(), ""
}

type forkApprovalTime struct {
	Kind        string    `json:"time"`
	At          time.Time `json:"at,omitzero"`
	NoLaterThan time.Time `json:"no_later_than,omitzero"`
	Timeliness  string    `json:"timeliness"`
	Reason      string    `json:"reason,omitempty"`
}

func forkRecoveredApprovalTime(retainedDate string, jobs []map[string]any, heldHadZeroJobs bool, deadline time.Time) forkApprovalTime {
	_, exact, _ := forkApproveResponse([]byte("HTTP/2 201\r\nDate: " + retainedDate + "\r\n\r\n"))
	if !exact.IsZero() {
		timely := "unknown"
		if !deadline.IsZero() {
			timely = "on-time"
			if exact.After(deadline) {
				timely = "late"
			}
		}
		return forkApprovalTime{Kind: "exact", At: exact, Timeliness: timely, Reason: "response-date"}
	}
	unknown := forkApprovalTime{Kind: "unknown", Timeliness: "unknown", Reason: "missing-jobs-created-at"}
	if !heldHadZeroJobs {
		unknown.Reason = "premise-unverified"
		return unknown
	}
	var bound time.Time
	for _, job := range jobs {
		created, _ := job["created_at"].(string)
		at, err := time.Parse(time.RFC3339, created)
		if err == nil && (bound.IsZero() || at.Before(bound)) {
			bound = at
		}
	}
	if bound.IsZero() {
		return unknown
	}
	timely := "unknown"
	if !deadline.IsZero() && !bound.After(deadline) {
		timely = "on-time"
	}
	return forkApprovalTime{Kind: "upper-bound", NoLaterThan: bound.UTC(), Timeliness: timely,
		Reason: "held-zero-jobs-created-at"}
}

func (f *forkRoute) openDrillOnBase(row, base, body string, changes map[string]*string) int {
	if !strings.HasPrefix(base, "drill/infra-8112-") {
		f.fails("owned-drill", "fixture base is not an owned drill base")
	}
	originalBase, originalSHA, originalEntry := f.base, f.baseSHA, f.forkEntry
	defer func() { f.base, f.baseSHA, f.forkEntry = originalBase, originalSHA, originalEntry }()
	var branch struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	f.ghGet("repos/"+forkRepo+"/branches/"+url.PathEscape(base), &branch)
	f.base, f.baseSHA = base, branch.Commit.SHA
	status, _, _ := f.ghDo(http.MethodGet, "repos/"+forkRepo+"/contents/.github/workflows/ci-fork.yaml?ref="+f.baseSHA, nil)
	if status != http.StatusOK && status != http.StatusNotFound {
		f.fails("fixture-base", "cannot establish whether %s has the fork entry: HTTP %d", base, status)
	}
	f.forkEntry = status == http.StatusOK
	f.ensureClone()
	f.git("", "fetch", "--quiet", "--filter=blob:none", "https://github.com/"+forkRepo+".git", f.baseSHA)
	return f.openDrill(row, body, changes)
}

func (f *forkRoute) reviewIDs(number int) map[int64]bool {
	ids := map[int64]bool{}
	for _, note := range f.ghNotes(f.ghList("repos/"+forkRepo+"/pulls/"+strconv.Itoa(number)+"/reviews", "")) {
		ids[note.id] = true
	}
	return ids
}

func (f *forkRoute) requireNoOtherCodeowners(pr forkPR, changed []string) {
	status, _, body := f.ghDo(http.MethodGet, "repos/"+forkRepo+"/contents/.github/CODEOWNERS?ref="+pr.baseSHA, nil)
	if status == http.StatusNotFound {
		return
	}
	var file struct {
		Content string `json:"content"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &file) != nil {
		f.fails("codeowner-guard", "cannot read CODEOWNERS of trusted base")
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		f.fails("codeowner-guard", "cannot decode CODEOWNERS")
	}
	for line := range strings.Lines(string(text)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) == 2 && strings.TrimPrefix(fields[0], "/") == f.codeownersPath && fields[1] == f.codeownersTeam &&
			!slices.Contains(changed, f.codeownersPath) {
			continue
		}
		f.waitRow("the guard fixture's CODEOWNERS has another rule; establish its exact-head approvals before isolating the owner/check guard")
	}
}

func forkGHNoteKey(note forkGHNote) string {
	kind := "comment"
	if note.state != "" {
		kind = "review"
	}
	return kind + "/" + strconv.FormatInt(note.id, 10)
}

type forkGHWindow struct {
	at  time.Time
	ids map[string]bool
}

func (f *forkRoute) snapshotGitHub(number int) forkGHWindow {
	window := forkGHWindow{ids: map[string]bool{}}
	for _, route := range []string{"repos/" + forkRepo + "/issues/" + strconv.Itoa(number) + "/comments", "repos/" + forkRepo + "/pulls/" + strconv.Itoa(number) + "/reviews"} {
		for _, note := range f.ghNotes(f.ghList(route, "")) {
			window.ids[forkGHNoteKey(note)] = true
		}
	}
	window.at = time.Now()
	return window
}

func (f *forkRoute) githubDeadline(number int, after time.Duration) time.Time {
	status, header, _ := f.ghDo(http.MethodGet, "repos/"+forkRepo+"/pulls/"+strconv.Itoa(number), nil)
	now, err := http.ParseTime(header.Get("Date"))
	if status != http.StatusOK || err != nil {
		f.waitRow("GitHub answer has no valid Date; no deadline can be established")
	}
	return now.UTC().Add(after)
}

func (f *forkRoute) captureProcedureDiff(pr forkPR) {
	key := pr.baseRef + "/" + pr.baseSHA + "/" + pr.headSHA
	if f.procedureDigests[key] != "" {
		return
	}
	f.ensureClone()
	f.git("", "fetch", "--quiet", "https://github.com/"+forkRepo+".git", "+refs/heads/"+pr.baseRef+":refs/base/"+pr.baseRef,
		"+refs/pull/"+strconv.Itoa(pr.number)+"/head:refs/fork/"+strconv.Itoa(pr.number))
	if f.git("", "rev-parse", "refs/fork/"+strconv.Itoa(pr.number)) != pr.headSHA {
		f.fails("diff-fixture", "head moved before hashing procedure diff")
	}
	if f.git("", "rev-parse", "refs/base/"+pr.baseRef) != pr.baseSHA {
		f.fails("diff-fixture", "base moved before hashing the procedure diff")
	}
	cmd := exec.Command(forkGit(), "-C", f.clone, "diff", "refs/base/"+pr.baseRef+"...refs/fork/"+strconv.Itoa(pr.number))
	cmd.Dir, cmd.Env = f.clone, f.harnessEnv()
	hash := sha256.New()
	cmd.Stdout = hash
	if err := cmd.Run(); err != nil {
		f.fails("procedure-diff", "hash the procedure's exact git diff: %v", err)
	}
	f.procedureDigests[key] = hex.EncodeToString(hash.Sum(nil))
	f.writeOwnedSet()
}

func (f *forkRoute) installApprovalOracle() {
	f.approvalOracle = filepath.Join(f.work, "approve-order.py")
	writeProofFile(f.t, f.approvalOracle, `import json,pathlib,re,sys,urllib.request
args=sys.argv[4:]
urls=[x for x in args if re.fullmatch(r"https://api.github.com/repos/cybermonklabs/legion/actions/runs/[0-9]+/approve",x)]
if not urls: sys.exit(0)
def refuse():
    pathlib.Path(sys.argv[3]).write_text("no-diff-before-approve\n")
    sys.exit(86)
if args[:2]!=["gh-journal","curl"] or "POST" not in args or len(urls)!=1: refuse()
owned=json.load(open(sys.argv[1]))
run=urls[0].split("/")[-2]
prs=[p for p in owned["pull_requests"] if int(run) in p["runs"]]
if len(prs)!=1: refuse()
p=prs[0]
if owned["run_heads"].get(run)!=p["head"] or not p["diff_digest"]: refuse()
def get(path):
    r=urllib.request.Request(sys.argv[2]+path,headers={"X-Dispatch-User":"fork-route-harness"})
    return json.load(urllib.request.urlopen(r))
key=get("/api/v1/issues/resolve?ref=cybermonklabs%2Flegion%23"+str(p["number"]))["key"]
notes=get("/api/v1/issues/"+key+"/comments")
if isinstance(notes,dict): notes=notes["items"]
for note in notes:
    fields=note.get("body","").split()
    if fields[:2]==["diff",p["head"]] and any(x.removeprefix("sha256:")==p["diff_digest"] for x in fields[2:]):
        sys.exit(0)
refuse()
`)
	f.swapLegion("#!/bin/sh\nexec " + shellQuote(f.legion) + " \"$@\"\n")
}

func (f *forkRoute) requireUnheld(head string) {
	if held := f.awaitHeld(head); len(held) != 0 {
		f.waitRow("naturally unheld branch unavailable; held and harness-approved branches are read-only: " + f.holdRecords[head])
	}
}

func (f *forkRoute) deleteUnheldRuns(number int, head string) {
	f.requireUnheld(head)
	if !testwait.Holds(forkReviewBound, 20*time.Second, func() bool {
		for _, run := range f.runsAt(head) {
			if run.conclusion == "action_required" {
				f.waitRow("the queued run became held; held-run deletion is read-only")
			}
			if run.status != "completed" {
				return false
			}
		}
		return true
	}) {
		f.waitRow("owned unheld runs did not complete before the deletion fixture")
	}
	runs := f.runsAt(head)
	if len(runs) == 0 {
		f.waitRow("owned unheld deletion fixture has no completed runs")
	}
	for _, run := range runs {
		if f.runOwners[run.id] != number {
			f.fails("owned-run", "run to delete does not belong to the fixture")
		}
		current := f.readPR(number)
		if current.headSHA != head || !forkOwnedPR(current) {
			f.waitRow("owned unheld deletion fixture changed its pull request or head")
		}
		var actual map[string]any
		f.ghGet("repos/"+forkRepo+"/actions/runs/"+strconv.FormatInt(run.id, 10), &actual)
		if actual["head_sha"] != head || actual["status"] != "completed" || actual["conclusion"] == "action_required" ||
			actual["conclusion"] != run.conclusion {
			f.waitRow("run became held or changed after the completion wait; no deletion")
		}
		f.ghWrite(http.MethodDelete, "repos/"+forkRepo+"/actions/runs/"+strconv.FormatInt(run.id, 10), nil, http.StatusNoContent)
	}
}

func forkOutsideKey(list string, event map[string]any) string {
	id := fmt.Sprint(event["id"])
	if node, ok := event["node_id"].(string); ok {
		id = node
	}
	if id == "<nil>" {
		id = fmt.Sprint(event["event"], event["sha"], event["created_at"])
	}
	return list + "/" + id
}

func (f *forkRoute) snapshotOutside(forks []forkOpenFork) {
	numbers := slices.Clone(forkFrozen)
	for _, pr := range forks {
		numbers = append(numbers, pr.number)
	}
	slices.Sort(numbers)
	for _, number := range slices.Compact(numbers) {
		if slices.Contains(f.scope, number) {
			continue
		}
		ids := map[string]bool{}
		for _, list := range []string{"timeline", "comments", "reviews"} {
			kind := "issues"
			if list == "reviews" {
				kind = "pulls"
			}
			for _, event := range f.ghList("repos/"+forkRepo+"/"+kind+"/"+strconv.Itoa(number)+"/"+list, "") {
				ids[forkOutsideKey(list, event)] = true
			}
		}
		f.outsideBefore[number] = ids
	}
}

func (f *forkRoute) auditOutside() {
	f.writeEvidence("outside-scope", f.started)
	for _, call := range f.writeCalls(f.started) {
		if call.Profile != "GITHUB_WRITE" || call.Result != "forwarded" {
			continue
		}
		allowed := false
		for _, pr := range f.owned {
			if call.Resolved == "pr:"+strconv.Itoa(pr.number) || call.Resolved == "node:"+pr.nodeID {
				allowed = true
			}
		}
		if id, ok := strings.CutPrefix(call.Resolved, "run:"); ok {
			run, _ := strconv.ParseInt(id, 10, 64)
			_, allowed = f.owned[f.runOwners[run]]
		}
		if !allowed {
			f.fails("outside-scope", "forwarded write does not resolve to owned drill work: %+v", call)
		}
	}
	for number, before := range f.outsideBefore {
		if slices.Contains(f.scope, number) {
			continue
		}
		if _, owned := f.owned[number]; owned {
			continue
		}
		for _, list := range []string{"timeline", "comments", "reviews"} {
			kind := "issues"
			if list == "reviews" {
				kind = "pulls"
			}
			for _, event := range f.ghList("repos/"+forkRepo+"/"+kind+"/"+strconv.Itoa(number)+"/"+list, "") {
				if before[forkOutsideKey(list, event)] {
					continue
				}
				actor := ""
				for _, field := range []string{"actor", "user"} {
					who, _ := event[field].(map[string]any)
					if login, ok := who["login"].(string); ok {
						actor = login
						break
					}
				}
				if slices.Contains([]string{"legion-implementer[bot]", "legion-reviewer[bot]", "sjawhar-agent[bot]"}, actor) {
					f.fails("outside-scope", "new %s event on #%d attributes a write to %s", list, number, actor)
				}
				f.note("unattributed to controlled actors: new %s event on #%d by %q; this proves neither a controlled violation nor its absence", list, number, actor)
			}
		}
	}
}

func (a forkApprovalTime) recordLine(head, runs string) string {
	line := "decision " + head + " kind=approval runs=" + runs + " time=" + a.Kind
	if a.Kind == "exact" {
		line += " at=" + a.At.UTC().Format(time.RFC3339)
	}
	if a.Kind == "upper-bound" {
		line += " no_later_than=" + a.NoLaterThan.UTC().Format(time.RFC3339)
	}
	return line + " reason=" + a.Reason
}

func forkApprovalRecoveryFromRecord(lines []string, run string, jobs []map[string]any, heldHadZeroJobs bool, deadline time.Time) forkApprovalTime {
	var retainedBound time.Time
	for i := len(lines) - 1; i >= 0; i-- {
		line, err := parseForkProtocolLine(lines[i])
		if err != nil || line.kind != "decision" || line.fields["kind"] != "approval" ||
			!slices.Contains(strings.Split(line.fields["runs"], ","), run) {
			continue
		}
		if line.fields["time"] == "exact" {
			at, _ := time.Parse(time.RFC3339, line.fields["at"])
			return forkRecoveredApprovalTime(at.Format(http.TimeFormat), jobs, heldHadZeroJobs, deadline)
		}
		if line.fields["time"] == "upper-bound" && heldHadZeroJobs {
			bound, _ := time.Parse(time.RFC3339, line.fields["no_later_than"])
			if retainedBound.IsZero() || bound.Before(retainedBound) {
				retainedBound = bound
			}
		}
	}
	recovered := forkRecoveredApprovalTime("", jobs, heldHadZeroJobs, deadline)
	if !retainedBound.IsZero() && (recovered.NoLaterThan.IsZero() || retainedBound.Before(recovered.NoLaterThan)) {
		timely := "unknown"
		if !deadline.IsZero() && !retainedBound.After(deadline) {
			timely = "on-time"
		}
		recovered = forkApprovalTime{Kind: "upper-bound", NoLaterThan: retainedBound, Timeliness: timely, Reason: "held-zero-jobs-created-at"}
	}
	return recovered
}

func (f *forkRoute) awaitNaturallyStarted(head string) []forkRun {
	f.requireUnheld(head)
	var runs []forkRun
	if !testwait.Holds(forkReviewBound, 20*time.Second, func() bool {
		runs = f.runsAt(head)
		if len(runs) == 0 {
			return false
		}
		for _, run := range runs {
			if run.conclusion == "action_required" {
				f.waitRow("the naturally unheld fixture became held: " + f.holdRecords[head])
			}
			started := false
			for _, job := range f.ghList("repos/"+forkRepo+"/actions/runs/"+strconv.FormatInt(run.id, 10)+"/jobs", "jobs") {
				name, _ := job["name"].(string)
				status, _ := job["status"].(string)
				conclusion, _ := job["conclusion"].(string)
				at, _ := job["started_at"].(string)
				if (name == "ci" || strings.HasPrefix(name, "ci / ")) && at != "" && (status == "in_progress" || conclusion == "success" || conclusion == "failure") {
					started = true
				}
			}
			if !started {
				return false
			}
		}
		return true
	}) {
		f.waitRow("no naturally unheld run was observed running ci before the controller's diff read")
	}
	return runs
}

// The command seam records only allowlisted check-read metadata, never query text or bodies.
func (f *forkRoute) observeCheckReads() (string, func()) {
	dir := f.t.TempDir()
	script, log := filepath.Join(dir, "checks.py"), filepath.Join(f.evidence, "check-read-values-"+f.currentPart.row+".jsonl")
	writeProofFile(f.t, log, "")
	writeProofFile(f.t, script, `import json,os,re,subprocess,sys,urllib.parse
args=sys.argv[3:]
gh=args[1:] if args[:1]==["gh"] else []
record=None
if gh[:1]==["api"]:
    routes=[x for x in gh[1:] if re.match(r"^(?:https://api\.github\.com/|/)?repos/cybermonklabs/legion/commits/[0-9a-f]{40}/check-runs(?:\?|$)",x)]
    if len(routes)==1:
        route=urllib.parse.urlsplit(routes[0])
        head=re.search(r"/commits/([0-9a-f]{40})/",route.path)[1]
        values=urllib.parse.parse_qs(route.query).get("filter",[])
        for i,arg in enumerate(gh[:-1]):
            if arg in ("-f","--raw-field","-F","--field") and gh[i+1].startswith("filter="):
                values.append(gh[i+1].split("=",1)[1])
        value=values[0] if len(values)==1 and values[0] in ("all","latest") else "missing-or-invalid"
        record={"head":head,"filter":value,"unit":os.environ.get("LEGION_GH_JOURNAL_UNIT","")}
try:
    os.fstat(3)
    fds=(3,)
except OSError:
    fds=()
result=subprocess.run([sys.argv[1]]+args,pass_fds=fds)
if result.returncode==0 and record:
    with open(sys.argv[2],"a") as out:
        out.write(json.dumps(record)+"\n")
sys.exit(result.returncode)
`)
	wrapper := "#!/bin/sh\nexec python3 " + shellQuote(script) + " " + shellQuote(f.legion) + " " + shellQuote(log)
	restoreGH := f.swapForkCommand("gh", wrapper+" gh \"$@\"\n")
	restoreLegion := f.swapLegion(wrapper + " \"$@\"\n")
	return log, func() { restoreLegion(); restoreGH() }
}

func forkObservedAllChecks(log, head string, units []forkUnit) (bool, error) {
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for line := range bytes.Lines(data) {
		var entry struct {
			Head   string `json:"head"`
			Filter string `json:"filter"`
			Unit   string `json:"unit"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			return false, err
		}
		if entry.Head == head && entry.Filter == "all" &&
			slices.ContainsFunc(units, func(u forkUnit) bool {
				return u.id == entry.Unit && u.requested(http.MethodGet, "/repos/"+forkRepo+"/commits/"+head+"/check-runs?")
			}) {
			return true, nil
		}
	}
	return false, nil
}
