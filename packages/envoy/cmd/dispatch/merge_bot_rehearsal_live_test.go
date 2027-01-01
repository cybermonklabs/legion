//go:build testhooks

package main

// The live mode of the merge-bot runtime harness (INFRA-7964 takeover rehearsals). With
// -rehearsal-live (env LEGION_MERGE_BOT_REHEARSAL_LIVE) naming a JSON config, each scenario that
// startMergeBotRuntime starts runs against a real scratch repository on GitHub in place of the
// stand-in:
//
//   - Dispatch's GitHub calls still reach serveGitHub, so runtimeScenario.GitHub plants its faults
//     and h.recorder records each call; next forwards a call about the repository to GitHub with a
//     real token in place of Dispatch's: the checks token for a check-run write and for the
//     GITHUB_DISPATCH_CHECKS profile, the write token otherwise. The app's installation and token
//     calls, and the build service's storage, stay with the stand-in. A call about any other
//     repository is refused.
//   - The conflict worker's origin (MERGE_WINDOW_ORIGIN) is a loopback git proxy that puts the
//     write token on each request and refuses a push to any ref but the bot's staging refs and the
//     run's own branches.
//   - The harness pushes each member to rehearsal/<run>/feature-<member> with the author token,
//     opens its pull request, approves it with the checks token, and publishes the pull_request
//     events with GitHub's numbers and heads. A merge GitHub answers 200 is fetched into the
//     harness's mirror (h.bare) and published as GitHub's closed and push events.
//   - At the end it closes the run's open pull requests and deletes each branch the run pushed.
//
// The config: {"repo": "owner/name", "write_token_file": ..., "author_token_file": ...,
// "checks_token_file": ... (optional; the write token by default)}. A relative config path is read
// under RT_INPUTS (legion-remote-test --input), a token file under the config's directory. The
// author token must be another App's than the write and checks tokens: an App cannot approve its
// own pull request. cybermonklabs/legion is refused by name and by id.
//
// TestMergeBotRehearsalLiveDryRun runs the land scenario in live mode with GitHub replaced by a
// second stand-in (the upstream API and a smart-HTTP git server), so the proxy, the token routes,
// the members, the merge sync and the cleanup run on each build without GitHub.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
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

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var mergeBotRehearsalLive = flag.String("rehearsal-live", os.Getenv("LEGION_MERGE_BOT_REHEARSAL_LIVE"), "run the merge-bot runtime scenarios against the scratch repository a JSON config names (merge_bot_rehearsal_live_test.go)")

const (
	runtimeLiveProductionRepo   = "cybermonklabs/legion"
	runtimeLiveProductionRepoID = 1146927990
	runtimeLiveTokenPlaceholder = "agent-secrets-placeholder-"
	// runtimeLiveSpike is the scratch repository the rehearsals run on, and its GitHub id; the dry
	// run names it too, though it reaches no GitHub.
	runtimeLiveSpike   = "cybermonklabs/merge-queue-spike"
	runtimeLiveSpikeID = 1487346090
)

type runtimeLiveConfig struct {
	Repo            string `json:"repo"`
	WriteTokenFile  string `json:"write_token_file"`
	ChecksTokenFile string `json:"checks_token_file"`
	AuthorTokenFile string `json:"author_token_file"`
}

// runtimeLiveTarget is a read live config: the repository, its GitHub id, the tokens and the bases
// of GitHub's API and git (the dry run's stand-ins when dry).
type runtimeLiveTarget struct {
	repo                  string
	id                    int
	write, checks, author string
	api, git              string
	dry                   bool
}

var (
	runtimeLiveOnce   sync.Once
	runtimeLiveEnv    *runtimeLiveTarget
	runtimeLiveEnvErr error
	// runtimeLiveDry, set by TestMergeBotRehearsalLiveDryRun alone (it is not parallel, so no other
	// test runs while it is set), makes startMergeBotRuntime run live against the dry stand-ins.
	runtimeLiveDry *runtimeLiveTarget
	// runtimeLiveSerial lets one live scenario run at a time: each one's Dispatch reads each open
	// pull request of the repository, and its merges move main under the others.
	runtimeLiveSerial sync.Mutex
)

var runtimeLiveNamePart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func runtimeLiveRepoAllowed(repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !runtimeLiveNamePart.MatchString(owner) || !runtimeLiveNamePart.MatchString(name) {
		return fmt.Errorf("repo %q is not owner/name", repo)
	}
	if strings.EqualFold(repo, runtimeLiveProductionRepo) {
		return fmt.Errorf("refused: %s is the production repository", repo)
	}
	return nil
}

func runtimeLiveToken(name, raw string) (string, error) {
	token := strings.TrimSpace(raw)
	switch {
	case token == "":
		return "", fmt.Errorf("%s is empty", name)
	case strings.ContainsAny(token, " \t\r\n"):
		return "", fmt.Errorf("%s holds more than one word", name)
	case strings.HasPrefix(token, runtimeLiveTokenPlaceholder):
		return "", fmt.Errorf("%s is an agent-secrets placeholder, which works only through a session's broker proxy", name)
	}
	return token, nil
}

// runtimeLiveLoad reads the config at path: under RT_INPUTS when relative, with its token files
// under its own directory when relative.
func runtimeLiveLoad(path string) (*runtimeLiveTarget, error) {
	if inputs := os.Getenv("RT_INPUTS"); !filepath.IsAbs(path) && inputs != "" {
		path = filepath.Join(inputs, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the live config: %w", err)
	}
	var c runtimeLiveConfig
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return nil, fmt.Errorf("the live config %s: %w", path, err)
	}
	if err := runtimeLiveRepoAllowed(c.Repo); err != nil {
		return nil, err
	}
	read := func(name, file string) (string, error) {
		if file == "" {
			return "", fmt.Errorf("the live config sets no %s", name)
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(filepath.Dir(path), file)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", name, err)
		}
		return runtimeLiveToken(name, string(raw))
	}
	target := &runtimeLiveTarget{repo: c.Repo, api: "https://api.github.com", git: "https://github.com"}
	if target.write, err = read("write_token_file", c.WriteTokenFile); err != nil {
		return nil, err
	}
	target.checks = target.write
	if c.ChecksTokenFile != "" {
		if target.checks, err = read("checks_token_file", c.ChecksTokenFile); err != nil {
			return nil, err
		}
	}
	if target.author, err = read("author_token_file", c.AuthorTokenFile); err != nil {
		return nil, err
	}
	if target.author == target.write || target.author == target.checks {
		return nil, errors.New("the author token must be another App's than the write and checks tokens: an App cannot approve its own pull request")
	}
	return target, nil
}

func runtimeLiveClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// runtimeLiveRepository reads repo with token and refuses the production repository, an archived
// one, one whose default branch is not main, and one that is not id (when id is not 0). It answers
// GitHub's id and full name.
func runtimeLiveRepository(ctx context.Context, client *http.Client, api, repo, token string, id int) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/repos/"+repo, nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(request)
	if err != nil {
		return 0, "", fmt.Errorf("read %s: %w", repo, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("read %s with the write token: HTTP %d %s", repo, response.StatusCode, body)
	}
	var answer struct {
		ID            int    `json:"id"`
		FullName      string `json:"full_name"`
		Archived      bool   `json:"archived"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, "", fmt.Errorf("read %s: %w", repo, err)
	}
	switch {
	case answer.ID == runtimeLiveProductionRepoID || strings.EqualFold(answer.FullName, runtimeLiveProductionRepo):
		return 0, "", fmt.Errorf("refused: %s is the production repository (id %d)", answer.FullName, answer.ID)
	case !strings.EqualFold(answer.FullName, repo):
		return 0, "", fmt.Errorf("GitHub names %s as %q", repo, answer.FullName)
	case answer.Archived:
		return 0, "", fmt.Errorf("%s is archived", repo)
	case answer.DefaultBranch != "main":
		return 0, "", fmt.Errorf("%s's default branch is %q, not main", repo, answer.DefaultBranch)
	case id != 0 && answer.ID != id:
		return 0, "", fmt.Errorf("%s is id %d, not %d", repo, answer.ID, id)
	}
	return answer.ID, answer.FullName, nil
}

// runtimeLiveSetRepository makes the harness's repository variables name repo.
func runtimeLiveSetRepository(repo string, id int) {
	owner, name, _ := strings.Cut(repo, "/")
	runtimeOwner, runtimeName, runtimeRepo, runtimeRepoPath, runtimeRepoID = owner, name, repo, "/repos/"+repo, id
}

// runtimeLiveFor answers the live mode of a scenario t starts, or nil for the stand-in. A live
// scenario holds runtimeLiveSerial until t ends.
func runtimeLiveFor(t *testing.T) *runtimeLive {
	t.Helper()
	target := runtimeLiveDry
	if target == nil {
		if *mergeBotRehearsalLive == "" {
			return nil
		}
		runtimeLiveOnce.Do(func() {
			loaded, err := runtimeLiveLoad(*mergeBotRehearsalLive)
			if err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				loaded.id, loaded.repo, err = runtimeLiveRepository(ctx, runtimeLiveClient(), loaded.api, loaded.repo, loaded.write, 0)
			}
			if err == nil {
				runtimeLiveSetRepository(loaded.repo, loaded.id)
			}
			runtimeLiveEnv, runtimeLiveEnvErr = loaded, err
		})
		if runtimeLiveEnvErr != nil {
			t.Fatalf("live mode (-rehearsal-live %s): %v", *mergeBotRehearsalLive, runtimeLiveEnvErr)
		}
		target = runtimeLiveEnv
	}
	runtimeLiveSerial.Lock()
	t.Cleanup(runtimeLiveSerial.Unlock)
	return &runtimeLive{
		runtimeLiveTarget: *target,
		run:               strings.ToLower(time.Now().UTC().Format("20060102t150405") + "-" + rand.Text()[:6]),
		mark:              "rehearsal-author-" + rand.Text(),
		client:            runtimeLiveClient(),
		members:           map[int]int{},
		dryPulls:          map[int]string{},
		dryClosed:         map[int]bool{},
	}
}

// runtimeLiveBound bounds a wait on GitHub's progress in the live mode, where the stand-in's
// answer comes in seconds. On the spike one member took about 35 s from the window's check to its
// merge (run 20270101T044405Z-a012b044ae03-3eae), so three members take about 2 minutes, after
// the pull requests' own ci. go test's timeout and the token's hour still bound the run.
const runtimeLiveBound = 10 * time.Minute

// onGitHub reports whether the scenario runs on GitHub itself: live, and not the dry run, whose
// stand-ins answer as fast as the harness's.
func (h *mergeBotRuntime) onGitHub() bool {
	return h.live != nil && !h.live.dry
}

// bound is how long a wait on the landing's progress may take: standIn on the stand-in and in the
// dry run, at least runtimeLiveBound on GitHub. The controls that fail by the end of such a wait
// keep their stand-in bound.
func (h *mergeBotRuntime) bound(standIn time.Duration) time.Duration {
	if h.onGitHub() {
		return max(standIn, runtimeLiveBound)
	}
	return standIn
}

type runtimeLiveOpened struct {
	Number int    `json:"number"`
	Branch string `json:"branch"`
	Member int    `json:"member"`
}

// runtimeLive is one live scenario: the target, the run's name, the git proxy and what the run did
// on the repository, which its cleanup undoes.
type runtimeLive struct {
	runtimeLiveTarget
	run      string // the run's id: its branches are rehearsal/<run>/..., its files rehearsals/<run>/...
	mark     string // the password by which the harness's own git asks the proxy for the author token
	gitProxy string
	client   *http.Client
	dir      string
	syncMu   sync.Mutex
	mu       sync.Mutex
	members  map[int]int // pull request number -> scenario member
	opened   []runtimeLiveOpened
	pushed   []string // refs/heads/... the run pushed through the proxy
	refused  []string
	// others are the heads of the repository's pull requests that the run did not open, by head, as
	// the live mode dropped them from GitHub's answers: Dispatch must post on none of them.
	others map[string]int
	// forwarded counts Dispatch's calls sent to GitHub.
	forwarded int
	// calls are the harness's own GitHub calls (setup and cleanup), gitCalls the proxy's requests.
	calls, gitCalls runtimeRecorder
	// The dry run's upstream: its pull requests (number -> branch), the ones it closed, its
	// reviews, the check-run writes it took with the checks token and the calls it refused.
	dryNext                       int
	dryPulls                      map[int]string
	dryClosed                     map[int]bool
	dryReviews, dryChecks, dryBad int
}

func (l *runtimeLive) remote() string { return l.gitProxy + "/" + l.repo + ".git" }

func (l *runtimeLive) branch(member int) string {
	return fmt.Sprintf("rehearsal/%s/feature-%d", l.run, member)
}

func (l *runtimeLive) file(member int) string {
	return "rehearsals/" + l.run + "/" + runtimePullFile(member)
}

func (l *runtimeLive) memberOf(number int) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m, ok := l.members[number]
	return m, ok
}

// dryWriter reports whether token is the dry run's checks token, which the dry upstream's stand-in
// takes as the merge bot App's, as it takes a broker grant in the stand-in mode.
func (l *runtimeLive) dryWriter(token string) bool { return l != nil && l.dry && token == l.checks }

// member is the scenario's member number of pull request number: the live mode's pull requests
// have GitHub's numbers.
func (h *mergeBotRuntime) member(number int) int {
	if h.live != nil {
		if m, ok := h.live.memberOf(number); ok {
			return m
		}
	}
	return number
}

// workerOrigin is the conflict worker's MERGE_WINDOW_ORIGIN.
func (h *mergeBotRuntime) workerOrigin() string {
	if h.live != nil {
		return h.live.gitProxy
	}
	return h.origin.URL()
}

// runtimeGitConfigEnv adds one git configuration key to env through GIT_CONFIG_COUNT.
func runtimeGitConfigEnv(env []string, key, value string) []string {
	out, count := make([]string, 0, len(env)+3), 0
	for _, kv := range env {
		if n, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(n)
			continue
		}
		out = append(out, kv)
	}
	return append(out, fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+1), fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", count, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", count, value))
}

// runGit runs git on the mirror as the harness: through the proxy, its requests carry l.mark, for
// which the proxy puts the author token on them.
func (l *runtimeLive) runGit(h *mergeBotRuntime, env []string, stdin string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"--git-dir=" + h.bare}, args...)...)
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + l.mark))
	command.Env = append(runtimeGitConfigEnv(h.origin.Environment(), "http.extraHeader", "Authorization: Basic "+auth),
		"GIT_AUTHOR_NAME=merge-bot-rehearsals", "GIT_AUTHOR_EMAIL=merge-bot-rehearsals@users.noreply.github.com",
		"GIT_COMMITTER_NAME=merge-bot-rehearsals", "GIT_COMMITTER_EMAIL=merge-bot-rehearsals@users.noreply.github.com")
	command.Env = append(command.Env, env...)
	command.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// sync fetches the repository's main, the bot's staging branches and the run's branches into the
// mirror.
func (l *runtimeLive) sync(h *mergeBotRuntime) error {
	l.syncMu.Lock()
	defer l.syncMu.Unlock()
	own := "refs/heads/rehearsal/" + l.run + "/*"
	_, err := l.runGit(h, nil, "", "fetch", "--quiet", "--no-tags", l.remote(), "+refs/heads/main:refs/heads/main",
		"+refs/heads/automation/*:refs/heads/automation/*", "+"+own+":"+own)
	return err
}

// commit writes files over parent in the mirror and answers the commit.
func (l *runtimeLive) commit(h *mergeBotRuntime, parent, message string, files map[string]string) string {
	h.t.Helper()
	// An index and an empty work tree of the commit's own: read-tree and update-index write
	// neither, but the mirror is bare.
	work := filepath.Join(l.dir, "work-"+rand.Text())
	if err := os.Mkdir(work, 0o700); err != nil {
		h.t.Fatal(err)
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(l.dir, "index-"+rand.Text()), "GIT_WORK_TREE=" + work}
	git := func(stdin string, args ...string) string {
		out, err := l.runGit(h, index, stdin, args...)
		if err != nil {
			h.t.Fatal(err)
		}
		return out
	}
	git("", "read-tree", parent)
	for _, path := range slices.Sorted(maps.Keys(files)) {
		blob := git(files[path], "hash-object", "-w", "--stdin")
		git("", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	}
	return git("", "commit-tree", git("", "write-tree"), "-p", parent, "-m", message)
}

func (l *runtimeLive) push(h *mergeBotRuntime, commit, branch string) {
	h.t.Helper()
	if _, err := l.runGit(h, nil, "", "push", "--quiet", l.remote(), commit+":refs/heads/"+branch); err != nil {
		h.t.Fatalf("push %s: %v", branch, err)
	}
	if _, err := l.runGit(h, nil, "", "update-ref", "refs/heads/"+branch, commit); err != nil {
		h.t.Fatal(err)
	}
}

// call sends one request to GitHub's API with token, which replaces any Authorization of header.
func (l *runtimeLive) call(ctx context.Context, method, url string, body []byte, token string, header http.Header) (int, []byte, http.Header, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	for key, values := range header {
		switch http.CanonicalHeaderKey(key) {
		case "Authorization", "Host", "Content-Length", "Accept-Encoding", "Connection", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade":
			continue
		}
		request.Header[key] = slices.Clone(values)
	}
	if request.Header.Get("Accept") == "" {
		request.Header.Set("Accept", "application/vnd.github+json")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := l.client.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, response.Header, err
}

// harnessCall is one of the harness's own calls, recorded with the name of its token, never the token.
func (l *runtimeLive) harnessCall(ctx context.Context, method, path string, payload any, token, kind string) (int, []byte) {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	header := http.Header{}
	if body != nil {
		header.Set("Content-Type", "application/json")
	}
	status, answer, _, err := l.call(ctx, method, l.api+path, body, token, header)
	record := runtimeHTTP{At: time.Now().UTC(), Method: method, URL: path, Bearer: kind, Body: string(body), Status: status, Answer: string(answer)}
	if err != nil {
		record.Answer = err.Error()
	}
	l.calls.add(record)
	return status, answer
}

var (
	runtimeLiveMerge = regexp.MustCompile(`^/pulls/([0-9]+)/merge$`)
	// runtimeLivePullPath is a path under one pull request or issue; runtimeLivePullList a REST list
	// of pull requests.
	runtimeLivePullPath = regexp.MustCompile(`^/(?:pulls|issues)/([0-9]+)(?:/|$)`)
	runtimeLivePullList = regexp.MustCompile(`^/(?:pulls|commits/[^/]+/pulls)$`)
)

// answer is serveGitHub's next in the live mode: it answers a call about the repository from GitHub
// and every other call from the stand-in. Of GitHub's pull requests it shows Dispatch only those the
// run opened, and it refuses a write about any other: the repository's other pull requests are not
// the rehearsal's to judge, post on or merge.
func (l *runtimeLive) answer(h *mergeBotRuntime, w http.ResponseWriter, r *http.Request, body []byte) (int, []byte) {
	route, rest, reason := runtimeLiveRouteOf(l.repo, l.id, r.Method, r.URL.Path, body)
	switch route {
	case runtimeLiveLocal:
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.githubAnswer(w, r, body)
	case runtimeLiveRefuse:
		return l.refuse(h, r, reason)
	}
	if reason := runtimeLiveOthersWrite(r.Method, rest, body, l.opens, l.otherHead); reason != "" {
		return l.refuse(h, r, reason)
	}
	token := l.write
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); route == runtimeLiveChecks || ok && h.broker.TokenProfile(bearer) == brokertokens.GITHUB_DISPATCH_CHECKS {
		token = l.checks
	}
	status, answer, header, err := l.call(r.Context(), r.Method, l.api+r.URL.RequestURI(), body, token, r.Header)
	if err != nil {
		return githubMessage(http.StatusBadGateway, "the rehearsal's live mode could not reach GitHub: "+err.Error())
	}
	l.mu.Lock()
	l.forwarded++
	l.mu.Unlock()
	for key, values := range header {
		switch key = http.CanonicalHeaderKey(key); {
		case key == "Content-Type", key == "Etag", key == "Last-Modified", key == "Retry-After", key == "X-Github-Request-Id", strings.HasPrefix(key, "X-Ratelimit-"):
			w.Header()[key] = slices.Clone(values)
		case key == "Link", key == "Location":
			w.Header().Set(key, strings.ReplaceAll(header.Get(key), l.api, h.githubURL))
		}
	}
	if status == http.StatusOK && (r.URL.Path == "/graphql" && bytes.Contains(body, []byte("pullRequests")) || r.Method == http.MethodGet && runtimeLivePullList.MatchString(rest)) {
		kept, dropped, err := runtimeLiveRunsPulls(answer, l.opens)
		if err != nil {
			h.t.Errorf("the live mode could not keep the run's pull requests alone in GitHub's answer to %s %s: %v", r.Method, r.URL.Path, err)
			return githubMessage(http.StatusBadGateway, "the rehearsal's live mode could not read GitHub's pull requests: "+err.Error())
		}
		l.mu.Lock()
		if l.others == nil {
			l.others = map[string]int{}
		}
		maps.Copy(l.others, dropped)
		l.mu.Unlock()
		answer = kept
	}
	if m := runtimeLiveMerge.FindStringSubmatch(rest); m != nil && r.Method == http.MethodPut && status == http.StatusOK {
		number, _ := strconv.Atoi(m[1])
		l.merged(h, number, answer)
	}
	return status, answer
}

// refuse fails the test at once with the call and reason, and answers Dispatch 403.
func (l *runtimeLive) refuse(h *mergeBotRuntime, r *http.Request, reason string) (int, []byte) {
	l.mu.Lock()
	l.refused = append(l.refused, r.Method+" "+r.URL.Path+": "+reason)
	l.mu.Unlock()
	h.t.Errorf("the live mode refused %s %s: %s", r.Method, r.URL.Path, reason)
	return githubMessage(http.StatusForbidden, "the rehearsal's live mode refuses this call: "+reason)
}

// opens reports whether the run opened pull request number.
func (l *runtimeLive) opens(number int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.opened, func(o runtimeLiveOpened) bool { return o.Number == number })
}

// otherHead is the pull request whose head is sha, of those the live mode kept from Dispatch.
func (l *runtimeLive) otherHead(sha string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	number, ok := l.others[sha]
	return number, ok
}

// runtimeLiveOthersWrite answers why a call of Dispatch's writes about a pull request that the run
// did not open (opened), or "": a write under /pulls/<n> or /issues/<n>, or a check run or commit
// status on a head that headOf names as another pull request's. rest is the path after the
// repository's.
func runtimeLiveOthersWrite(method, rest string, body []byte, opened func(int) bool, headOf func(string) (int, bool)) string {
	if method == http.MethodGet || method == http.MethodHead {
		return ""
	}
	if m := runtimeLivePullPath.FindStringSubmatch(rest); m != nil {
		if number, _ := strconv.Atoi(m[1]); !opened(number) {
			return fmt.Sprintf("%s %s writes about #%d, which the run did not open", method, rest, number)
		}
		return ""
	}
	var sha string
	switch {
	case method == http.MethodPost && rest == "/check-runs":
		var run struct {
			HeadSHA string `json:"head_sha"`
		}
		_ = json.Unmarshal(body, &run)
		sha = run.HeadSHA
	case method == http.MethodPost && strings.HasPrefix(rest, "/statuses/"):
		sha = strings.TrimPrefix(rest, "/statuses/")
	}
	if sha == "" {
		return ""
	}
	if number, ok := headOf(sha); ok && !opened(number) {
		return fmt.Sprintf("%s %s posts on %s, the head of #%d, which the run did not open", method, rest, sha, number)
	}
	return ""
}

// runtimeLiveRunsPulls keeps, of GitHub's answer, only the pull requests that own names: the nodes
// of each GraphQL pullRequests connection, whose totalCount it lowers to match, and the items of a
// REST list of pull requests. It answers the kept answer and the heads of the pull requests it
// dropped, by number. A connection with a next page is an error: its totalCount counts every page,
// and the live mode reads one.
func runtimeLiveRunsPulls(answer []byte, own func(int) bool) ([]byte, map[string]int, error) {
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, nil, err
	}
	dropped := map[string]int{}
	keep := func(items []any, head func(map[string]any) string) ([]any, error) {
		kept := []any{}
		for _, item := range items {
			pull, _ := item.(map[string]any)
			number, ok := pull["number"].(json.Number)
			n, err := number.Int64()
			if !ok || err != nil {
				return nil, fmt.Errorf("a pull request without a number: %v", item)
			}
			if own(int(n)) {
				kept = append(kept, item)
			} else if sha := head(pull); sha != "" {
				dropped[sha] = int(n)
			}
		}
		return kept, nil
	}
	var walk func(any) error
	walk = func(value any) error {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				connection, ok := inner.(map[string]any)
				nodes, listed := connection["nodes"].([]any)
				if key != "pullRequests" || !ok || !listed {
					if err := walk(inner); err != nil {
						return err
					}
					continue
				}
				if page, _ := connection["pageInfo"].(map[string]any); page["hasNextPage"] == true {
					return errors.New("the open pull requests fill more than one page")
				}
				kept, err := keep(nodes, func(pull map[string]any) string { sha, _ := pull["headRefOid"].(string); return sha })
				if err != nil {
					return err
				}
				connection["nodes"] = kept
				if total, ok := connection["totalCount"].(json.Number); ok {
					n, err := total.Int64()
					if err != nil {
						return err
					}
					connection["totalCount"] = n - int64(len(nodes)-len(kept))
				}
			}
		case []any:
			for _, inner := range value {
				if err := walk(inner); err != nil {
					return err
				}
			}
		}
		return nil
	}
	var err error
	if list, ok := document.([]any); ok {
		document, err = keep(list, func(pull map[string]any) string {
			head, _ := pull["head"].(map[string]any)
			sha, _ := head["sha"].(string)
			return sha
		})
	} else {
		err = walk(document)
	}
	if err != nil {
		return nil, nil, err
	}
	kept, err := json.Marshal(document)
	return kept, dropped, err
}

// merged takes in a merge GitHub made: the mirror fetches it, the pull request is merged, and
// GitHub's pull_request closed and push events are published, as GitHub's webhooks would send them.
func (l *runtimeLive) merged(h *mergeBotRuntime, number int, answer []byte) {
	var reply struct {
		SHA string `json:"sha"`
	}
	if json.Unmarshal(answer, &reply) != nil || !fullCommit.MatchString(reply.SHA) {
		h.t.Errorf("GitHub merged #%d with an answer that names no commit: %s", number, answer)
		return
	}
	before, err := l.runGit(h, nil, "", "rev-parse", "refs/heads/main")
	if err == nil {
		err = l.sync(h)
	}
	if err != nil {
		h.t.Errorf("fetch main after #%d merged: %v", number, err)
		return
	}
	h.mu.Lock()
	i := slices.IndexFunc(h.pulls, func(p runtimePull) bool { return p.Number == number })
	if i < 0 {
		h.mu.Unlock()
		return
	}
	h.pulls[i].Merged, h.pulls[i].MergeCommit = true, reply.SHA
	if h.pulls[i].MergedAt.IsZero() {
		h.pulls[i].MergedAt = time.Now().UTC().Truncate(time.Second)
	}
	p := h.pulls[i]
	h.mu.Unlock()
	h.publishMerged(p, before)
}

type runtimeLiveRoute string

const (
	runtimeLiveLocal   runtimeLiveRoute = "local"
	runtimeLiveForward runtimeLiveRoute = "forward"
	runtimeLiveChecks  runtimeLiveRoute = "forward with the checks token"
	runtimeLiveRefuse  runtimeLiveRoute = "refuse"
)

// runtimeLiveRouteOf decides where the live mode sends a call of Dispatch's: to GitHub (with the
// checks token for a check-run write), to the stand-in (the app's installation and tokens, the build
// service's storage), or nowhere: a call about another repository is refused. rest is the path
// after the repository's.
func runtimeLiveRouteOf(repo string, id int, method, path string, body []byte) (runtimeLiveRoute, string, string) {
	var rest string
	switch {
	case strings.HasPrefix(path, "/repos/"):
		parts := strings.SplitN(strings.TrimPrefix(path, "/repos/"), "/", 3)
		if len(parts) < 2 {
			return runtimeLiveRefuse, "", "the path names no repository"
		}
		named := parts[0] + "/" + parts[1]
		if strings.EqualFold(named, runtimeLiveProductionRepo) {
			return runtimeLiveRefuse, "", "the call is about the production repository"
		}
		if !strings.EqualFold(named, repo) {
			return runtimeLiveRefuse, "", named + " is not " + repo
		}
		if len(parts) == 3 {
			rest = "/" + parts[2]
		}
		if rest == "/installation" {
			return runtimeLiveLocal, rest, ""
		}
	case strings.HasPrefix(path, "/repositories/"):
		named, after, _ := strings.Cut(strings.TrimPrefix(path, "/repositories/"), "/")
		if named != strconv.Itoa(id) {
			return runtimeLiveRefuse, "", "repository id " + named + " is not " + strconv.Itoa(id)
		}
		if after != "" {
			rest = "/" + after
		}
	case path == "/graphql":
		if reason := runtimeLiveGraphQLRefusal(repo, body); reason != "" {
			return runtimeLiveRefuse, "", reason
		}
		return runtimeLiveForward, "", ""
	default:
		return runtimeLiveLocal, "", ""
	}
	if method == http.MethodPost && rest == "/check-runs" || method == http.MethodPatch && strings.HasPrefix(rest, "/check-runs/") {
		return runtimeLiveChecks, rest, ""
	}
	return runtimeLiveForward, rest, ""
}

var runtimeLiveGraphQLRepository = regexp.MustCompile(`repository\s*\(\s*owner\s*:\s*"([^"]*)"\s*,\s*name\s*:\s*"([^"]*)"`)

// runtimeLiveGraphQLRefusal answers why a GraphQL request is not about repo alone, or "".
func runtimeLiveGraphQLRefusal(repo string, body []byte) string {
	if bytes.Contains(bytes.ToLower(body), []byte(runtimeLiveProductionRepo)) {
		return "the GraphQL request names the production repository"
	}
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return "the body is not a GraphQL request: " + err.Error()
	}
	for _, m := range runtimeLiveGraphQLRepository.FindAllStringSubmatch(request.Query, -1) {
		if !strings.EqualFold(m[1]+"/"+m[2], repo) {
			return "the GraphQL request asks about " + m[1] + "/" + m[2]
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	productionOwner, productionName, _ := strings.Cut(runtimeLiveProductionRepo, "/")
	var ownerNamed, productionNamed bool
	for key, value := range request.Variables {
		text, ok := value.(string)
		if !ok {
			continue
		}
		switch {
		case key == "owner" && !strings.EqualFold(text, owner), (key == "name" || key == "repo") && !strings.EqualFold(text, name):
			return fmt.Sprintf("the GraphQL variable %s is %q, not %s's", key, text, repo)
		case strings.EqualFold(text, productionOwner):
			ownerNamed = true
		case strings.EqualFold(text, productionName):
			productionNamed = true
		}
	}
	if ownerNamed && productionNamed {
		return "the GraphQL variables name the production repository"
	}
	return ""
}

// runtimeReceivePackRefs reads the refs a git-receive-pack request updates.
func runtimeReceivePackRefs(body []byte) ([]string, error) {
	var refs []string
	for len(body) >= 4 {
		n, err := strconv.ParseUint(string(body[:4]), 16, 16)
		if err != nil {
			return nil, fmt.Errorf("a pkt-line length %q", body[:4])
		}
		if n == 0 {
			return refs, nil
		}
		if n < 4 || int(n) > len(body) {
			return nil, fmt.Errorf("a pkt-line of %d bytes in %d", n, len(body))
		}
		line, _, _ := strings.Cut(string(body[4:n]), "\x00")
		body = body[n:]
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "shallow ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("not a ref update: %q", line)
		}
		refs = append(refs, fields[2])
	}
	return nil, errors.New("the commands end with no flush packet")
}

// runtimeLivePushAllowed reports whether the live mode lets a push update ref: a staging ref of
// the bot (conflicts.GitHubStagingRefs, BuildStagingRefs, ShadowStagingRefs) or a branch of the run.
func runtimeLivePushAllowed(run, ref string) bool {
	for _, prefix := range []string{"refs/heads/automation/merge-bot/", "refs/heads/automation/merge-bot-build/", "refs/heads/automation/merge-bot-shadow/", "refs/heads/rehearsal/" + run + "/"} {
		if rest, ok := strings.CutPrefix(ref, prefix); ok && rest != "" && !strings.Contains(rest, "..") && !strings.HasSuffix(rest, "/") {
			return true
		}
	}
	return false
}

// serveGit is the git proxy: it serves smart HTTP for the repository alone, puts the write token
// (or the author token, for the harness's own git) on each request, and refuses a push to a ref
// runtimeLivePushAllowed does not allow.
func (l *runtimeLive) serveGit(w http.ResponseWriter, r *http.Request) {
	record := runtimeHTTP{At: time.Now().UTC(), Method: r.Method, URL: r.URL.RequestURI()}
	defer func() { l.gitCalls.add(record) }()
	refuse := func(why string) {
		record.Status, record.Answer = http.StatusForbidden, why
		l.mu.Lock()
		l.refused = append(l.refused, "git "+r.Method+" "+r.URL.Path+": "+why)
		l.mu.Unlock()
		http.Error(w, why, http.StatusForbidden)
	}
	prefix := "/" + l.repo + ".git/"
	if len(r.URL.Path) <= len(prefix) || !strings.EqualFold(r.URL.Path[:len(prefix)], prefix) {
		refuse("the proxy serves " + l.repo + " alone")
		return
	}
	var service string
	switch rest := r.URL.Path[len(prefix):]; {
	case r.Method == http.MethodGet && rest == "info/refs":
		service = r.URL.Query().Get("service")
	case r.Method == http.MethodPost:
		service = rest
	}
	if service != "git-upload-pack" && service != "git-receive-pack" {
		refuse("the proxy serves git's smart HTTP alone")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		record.Status = http.StatusBadRequest
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodPost && service == "git-receive-pack" {
		commands := body
		if r.Header.Get("Content-Encoding") == "gzip" {
			reader, err := gzip.NewReader(bytes.NewReader(body))
			if err == nil {
				commands, err = io.ReadAll(reader)
			}
			if err != nil {
				refuse("an unreadable gzip push: " + err.Error())
				return
			}
		}
		refs, err := runtimeReceivePackRefs(commands)
		if err != nil {
			refuse("an unreadable push: " + err.Error())
			return
		}
		for _, ref := range refs {
			if !runtimeLivePushAllowed(l.run, ref) {
				refuse("a push to " + ref + ", which is neither a staging ref nor this run's")
				return
			}
		}
		record.Body = strings.Join(refs, " ")
		l.mu.Lock()
		l.pushed = append(l.pushed, refs...)
		l.mu.Unlock()
	}
	token, kind := l.write, "write"
	if _, password, ok := r.BasicAuth(); ok && password == l.mark {
		token, kind = l.author, "author"
	}
	record.Bearer = kind
	target := l.git + r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	request, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(body))
	if err != nil {
		record.Status = http.StatusInternalServerError
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, key := range []string{"Content-Type", "Content-Encoding", "Accept", "Git-Protocol", "User-Agent"} {
		if value := r.Header.Get(key); value != "" {
			request.Header.Set(key, value)
		}
	}
	request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
	response, err := l.client.Do(request)
	if err != nil {
		record.Status, record.Answer = http.StatusBadGateway, err.Error()
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = response.Body.Close() }()
	for _, key := range []string{"Content-Type", "Cache-Control", "Expires", "Pragma", "WWW-Authenticate"} {
		if value := response.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	record.Status = response.StatusCode
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

// start puts the scenario's members on the repository in place of the stand-in's (startMergeBotRuntime
// calls it where the stand-in writes its base and members). served is the stand-in's repository,
// the dry run's upstream.
func (l *runtimeLive) start(h *mergeBotRuntime, served string, pulls int) {
	t := h.t
	t.Helper()
	switch {
	case h.scenario.Stacked, len(h.scenario.SharedHead) > 0, len(h.scenario.LegionBranches) > 0:
		t.Fatalf("the live mode cannot run scenario %q: it stacks members, shares heads or names Legion branches", h.scenario.Name)
	}
	l.dir = t.TempDir()
	if l.dry {
		h.served = served
		l.serveDry(h, served)
	}
	proxy := httptest.NewServer(http.HandlerFunc(l.serveGit))
	t.Cleanup(proxy.Close)
	l.gitProxy = proxy.URL
	// Registered after the servers it calls, the cleanup runs before they close.
	t.Cleanup(func() { l.cleanup(h) })
	ctx := t.Context()
	if _, _, err := runtimeLiveRepository(ctx, l.client, l.api, l.repo, l.write, runtimeRepoID); err != nil {
		t.Fatal(err)
	}
	h.bare = filepath.Join(l.dir, "mirror.git")
	mirror := exec.Command("git", "init", "--quiet", "--bare", h.bare)
	mirror.Env = h.origin.Environment()
	if out, err := mirror.CombinedOutput(); err != nil {
		t.Fatalf("make the mirror: %v: %s", err, out)
	}
	if err := l.sync(h); err != nil {
		t.Fatalf("fetch %s: %v", l.repo, err)
	}
	base, err := l.runGit(h, nil, "", "rev-parse", "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	h.base = base
	t.Logf("live run %s on %s (id %d): main %s", l.run, l.repo, l.id, h.base)
	for member := 1; member <= pulls; member++ {
		file := h.pullFile(member)
		head := l.commit(h, h.base, fmt.Sprintf("rehearsal %s: member %d", l.run, member), map[string]string{file: fmt.Sprintf("changed %d\n", member)})
		branch := h.headRef(member)
		l.push(h, head, branch)
		number := l.open(h, branch, h.pullTitle(member), h.pullBody(member), member)
		if status, answer := l.harnessCall(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", l.repo, number),
			map[string]any{"commit_id": head, "event": "APPROVE", "body": "The merge bot's rehearsal approves its own member."}, l.checks, "checks"); status != http.StatusOK {
			t.Fatalf("approve #%d with the checks token: HTTP %d %s", number, status, answer)
		}
		l.mu.Lock()
		l.members[number] = member
		l.mu.Unlock()
		h.pulls = append(h.pulls, runtimePull{Number: number, Head: head, BaseRef: "main", Files: []string{file}})
		if l.dry {
			h.mu.Lock()
			h.runs[int64(100+member-1)] = runtimeRun{ID: int64(100 + member - 1), SHA: head, Branch: branch, Event: "pull_request", Title: "pull request CI", Status: "completed", Conclusion: "success", Attempt: 1,
				PullNumber: number, BaseRef: "main", BaseSHA: h.base}
			h.mu.Unlock()
		}
	}
	if l.dry {
		// A pull request no scenario sees, which the cleanup must close and whose branch it must
		// delete, so the dry run proves both.
		head := l.commit(h, h.base, "rehearsal "+l.run+": cleanup probe", map[string]string{"rehearsals/" + l.run + "/probe.txt": "probe\n"})
		branch := "rehearsal/" + l.run + "/cleanup-probe"
		l.push(h, head, branch)
		l.open(h, branch, "Rehearsal cleanup probe", "The dry run's cleanup closes this.", 0)
	}
}

func (l *runtimeLive) open(h *mergeBotRuntime, branch, title, body string, member int) int {
	h.t.Helper()
	status, answer := l.harnessCall(h.t.Context(), http.MethodPost, "/repos/"+l.repo+"/pulls", map[string]any{"title": title, "body": body, "head": branch, "base": "main", "maintainer_can_modify": false}, l.author, "author")
	var pull struct {
		Number int `json:"number"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &pull) != nil || pull.Number <= 0 {
		h.t.Fatalf("open a pull request for %s: HTTP %d %s", branch, status, answer)
	}
	l.mu.Lock()
	l.opened = append(l.opened, runtimeLiveOpened{Number: pull.Number, Branch: branch, Member: member})
	l.mu.Unlock()
	return pull.Number
}

// cleanup closes the run's pull requests that did not merge and deletes each branch the run pushed,
// then writes the live traces and checks that no token reached them.
func (l *runtimeLive) cleanup(h *mergeBotRuntime) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	l.mu.Lock()
	opened, pushed := slices.Clone(l.opened), slices.Clone(l.pushed)
	l.mu.Unlock()
	h.mu.Lock()
	merged := map[int]bool{}
	for _, p := range h.pulls {
		merged[p.Number] = p.Merged
	}
	h.mu.Unlock()
	for _, o := range opened {
		if merged[o.Number] {
			continue
		}
		if status, answer := l.harnessCall(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", l.repo, o.Number), map[string]string{"state": "closed"}, l.author, "author"); status != http.StatusOK {
			h.t.Errorf("close the run's pull request #%d: HTTP %d %s", o.Number, status, answer)
		}
	}
	deleted := map[string]bool{}
	for _, ref := range pushed {
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok || deleted[branch] || branch == "main" || !runtimeLivePushAllowed(l.run, ref) {
			continue
		}
		deleted[branch] = true
		switch status, answer := l.harnessCall(ctx, http.MethodDelete, "/repos/"+l.repo+"/git/refs/heads/"+branch, nil, l.write, "write"); status {
		case http.StatusNoContent, http.StatusUnprocessableEntity, http.StatusNotFound:
		default:
			h.t.Errorf("delete the run's branch %s: HTTP %d %s", branch, status, answer)
		}
	}
	l.mu.Lock()
	summary := map[string]any{"run": l.run, "repo": l.repo, "id": l.id, "dry": l.dry, "opened": l.opened, "pushed": l.pushed, "deleted": slices.Sorted(maps.Keys(deleted)), "refused": l.refused, "forwarded": l.forwarded}
	l.mu.Unlock()
	runtimeWrite(h.t, filepath.Join(h.trace, "live.json"), runtimeJSON(h.t, summary))
	runtimeWrite(h.t, filepath.Join(h.trace, "live-github.json"), runtimeJSON(h.t, l.calls.all()))
	runtimeWrite(h.t, filepath.Join(h.trace, "live-git.json"), runtimeJSON(h.t, l.gitCalls.all()))
	var leaks []string
	for name, records := range map[string][]runtimeHTTP{"github": h.recorder.all(), "worker": h.workerRecorder.all(), "live-github": l.calls.all(), "live-git": l.gitCalls.all()} {
		for _, record := range records {
			text := record.URL + record.Bearer + record.Body + record.Answer
			for kind, token := range map[string]string{"write": l.write, "checks": l.checks, "author": l.author} {
				if strings.Contains(text, token) {
					leaks = append(leaks, fmt.Sprintf("%s: the %s token in %s %s", name, kind, record.Method, record.URL))
				}
			}
		}
	}
	h.expect("live-no-token-in-a-trace", "live", nil, len(leaks) == 0, leaks)
	l.mu.Lock()
	refused := slices.Clone(l.refused)
	l.mu.Unlock()
	h.expect("live-nothing-refused", "live", nil, len(refused) == 0, refused)
	if l.dry {
		l.checkDry(h, opened, deleted)
	}
}

// serveDry puts the dry run's stand-ins in GitHub's place: an API that answers from the stand-in
// (h.githubAnswer over served) and takes the harness's own calls, and a smart-HTTP git server for
// served. Each takes the dry tokens alone.
func (l *runtimeLive) serveDry(h *mergeBotRuntime, served string) {
	// The fixture origin holds its commits under refs/fixture/ alone; a repository on GitHub has a
	// main, which the stand-in otherwise writes itself (standInPulls).
	h.origin.Git(h.t, served, "update-ref", "refs/heads/main", h.origin.SHA("main"))
	api := githubtest.Serve(h.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { l.serveDryAPI(h, w, r) }})
	l.api = api.URL
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.serveDryGit(h, served, w, r) }))
	h.t.Cleanup(git.Close)
	l.git = git.URL
}

func (l *runtimeLive) serveDryAPI(h *mergeBotRuntime, w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	kind := map[string]string{l.write: "write", l.checks: "checks", l.author: "author"}[token]
	answer := func(status int, v any) {
		b, _ := json.Marshal(v)
		w.WriteHeader(status)
		_, _ = w.Write(b)
	}
	refuse := func(status int, message string) {
		l.mu.Lock()
		l.dryBad++
		l.mu.Unlock()
		h.t.Errorf("the dry upstream refused %s %s with the %q token: %s", r.Method, r.URL.Path, kind, message)
		answer(status, map[string]string{"message": message})
	}
	if kind == "" {
		refuse(http.StatusUnauthorized, "Bad credentials")
		return
	}
	repo := "/repos/" + l.repo
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == repo+"/check-runs", r.Method == http.MethodPatch && strings.HasPrefix(path, repo+"/check-runs/"):
		if kind != "checks" {
			refuse(http.StatusForbidden, "Resource not accessible by integration")
			return
		}
		l.mu.Lock()
		l.dryChecks++
		l.mu.Unlock()
	case r.Method == http.MethodPost && path == repo+"/pulls":
		if kind != "author" {
			refuse(http.StatusForbidden, "the dry run's members are the author's")
			return
		}
		var request struct{ Head, Base string }
		_ = json.Unmarshal(body, &request)
		head, err := h.bareGit("rev-parse", "--verify", "--quiet", "refs/heads/"+request.Head)
		if err != nil || request.Base != "main" {
			answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
			return
		}
		l.mu.Lock()
		l.dryNext++
		number := 1000 + l.dryNext
		l.dryPulls[number] = request.Head
		l.mu.Unlock()
		answer(http.StatusCreated, map[string]any{"number": number, "head": map[string]string{"ref": request.Head, "sha": head}})
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, repo+"/pulls/") && strings.HasSuffix(path, "/reviews"):
		if kind != "checks" {
			refuse(http.StatusForbidden, "the dry run's members are approved by the checks App")
			return
		}
		l.mu.Lock()
		l.dryReviews++
		review := 900 + l.dryReviews
		l.mu.Unlock()
		answer(http.StatusOK, map[string]any{"id": review, "state": "APPROVED"})
		return
	case r.Method == http.MethodPatch && strings.HasPrefix(path, repo+"/pulls/"):
		number, _ := strconv.Atoi(strings.TrimPrefix(path, repo+"/pulls/"))
		var request struct{ State string }
		_ = json.Unmarshal(body, &request)
		l.mu.Lock()
		_, known := l.dryPulls[number]
		if known && request.State == "closed" {
			l.dryClosed[number] = true
		}
		l.mu.Unlock()
		if !known {
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		answer(http.StatusOK, map[string]any{"number": number, "state": request.State})
		return
	case r.Method == http.MethodDelete && strings.HasPrefix(path, repo+"/git/refs/heads/"):
		ref := "refs/heads/" + strings.TrimPrefix(path, repo+"/git/refs/heads/")
		if _, err := h.bareGit("rev-parse", "--verify", "--quiet", ref); err != nil {
			answer(http.StatusUnprocessableEntity, map[string]string{"message": "Reference does not exist"})
			return
		}
		if _, err := h.bareGit("update-ref", "-d", ref); err != nil {
			answer(http.StatusInternalServerError, map[string]string{"message": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.mu.Lock()
	status, b := h.githubAnswer(w, r, body)
	h.mu.Unlock()
	if status == 0 {
		githubtest.Unexpected(h.t, w, r)
		return
	}
	if strings.HasSuffix(path, "/zip") {
		parts := strings.Split(path, "/")
		w.Header().Set("Location", h.githubURL+"/download/"+parts[len(parts)-2])
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// serveDryGit is git's smart HTTP for served, the dry run's upstream repository, with git
// upload-pack and receive-pack in their stateless mode. It takes the dry write and author tokens.
func (l *runtimeLive) serveDryGit(h *mergeBotRuntime, served string, w http.ResponseWriter, r *http.Request) {
	user, password, ok := r.BasicAuth()
	if !ok || user != "x-access-token" || password != l.write && password != l.author {
		l.mu.Lock()
		l.dryBad++
		l.mu.Unlock()
		h.t.Errorf("the dry git server refused %s %s: no dry write or author token", r.Method, r.URL.Path)
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	prefix := "/" + l.repo + ".git/"
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok {
		http.Error(w, "Repository not found", http.StatusNotFound)
		return
	}
	advertise := r.Method == http.MethodGet && rest == "info/refs"
	service := rest
	if advertise {
		service = r.URL.Query().Get("service")
	}
	if service != "git-upload-pack" && service != "git-receive-pack" || !advertise && r.Method != http.MethodPost {
		http.Error(w, "not a smart HTTP request", http.StatusBadRequest)
		return
	}
	args := []string{strings.TrimPrefix(service, "git-"), "--stateless-rpc"}
	if advertise {
		args = append(args, "--advertise-refs")
	}
	command := exec.CommandContext(r.Context(), "git", append(args, served)...)
	protocol := r.Header.Get("Git-Protocol")
	command.Env = append(h.origin.Environment(), "GIT_PROTOCOL="+protocol)
	var input io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		input = reader
	}
	command.Stdin = input
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		h.t.Errorf("the dry git server's %s: %v: %s", service, err, stderr.String())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	if advertise {
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		if !strings.Contains(protocol, "version=2") {
			line := "# service=" + service + "\n"
			_, _ = fmt.Fprintf(w, "%04x%s0000", len(line)+4, line)
		}
	} else {
		w.Header().Set("Content-Type", "application/x-"+service+"-result")
	}
	_, _ = w.Write(out)
}

// checkDry checks, after the cleanup, that the dry upstream took each call of the run with the
// right token, that Dispatch's check-run writes reached it with the checks token, and that the
// cleanup closed each pull request that did not merge and left no branch of the run.
func (l *runtimeLive) checkDry(h *mergeBotRuntime, opened []runtimeLiveOpened, deleted map[string]bool) {
	l.mu.Lock()
	bad, checks, reviews, forwarded, closed := l.dryBad, l.dryChecks, l.dryReviews, l.forwarded, maps.Clone(l.dryClosed)
	l.mu.Unlock()
	h.expect("live-dry-upstream-took-each-call", "live", nil, bad == 0 && forwarded > 0 && checks > 0 && reviews == len(h.pulls),
		map[string]int{"refused": bad, "forwarded": forwarded, "check_run_writes_with_the_checks_token": checks, "reviews": reviews, "members": len(h.pulls)})
	h.mu.Lock()
	merged := map[int]bool{}
	for _, p := range h.pulls {
		merged[p.Number] = p.Merged
	}
	h.mu.Unlock()
	var open []int
	for _, o := range opened {
		if !merged[o.Number] && !closed[o.Number] {
			open = append(open, o.Number)
		}
	}
	h.expect("live-cleanup-closed-each-unmerged-pull-request", "live", nil, len(open) == 0 && len(closed) > 0, map[string]any{"open": open, "closed": closed})
	left, err := h.bareGit("for-each-ref", "--format=%(refname)", "refs/heads/rehearsal/"+l.run+"/")
	var staging []string
	for branch := range deleted {
		if strings.HasPrefix(branch, "automation/") {
			if _, err := h.bareGit("rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
				staging = append(staging, branch)
			}
		}
	}
	h.expect("live-cleanup-left-no-branch-of-the-run", "live", nil, err == nil && left == "" && len(staging) == 0 && len(deleted) > len(h.pulls),
		map[string]any{"left": left, "staging_left": staging, "deleted": slices.Sorted(maps.Keys(deleted)), "error": err})
}

// runtimeLiveDryRun makes the scenarios t starts run live against the dry stand-ins, naming repo
// with id, until t ends.
func runtimeLiveDryRun(t *testing.T, repo string, id int) {
	saved := []any{runtimeOwner, runtimeName, runtimeRepo, runtimeRepoPath, runtimeRepoID}
	t.Cleanup(func() {
		runtimeLiveDry = nil
		runtimeOwner, runtimeName, runtimeRepo, runtimeRepoPath, runtimeRepoID = saved[0].(string), saved[1].(string), saved[2].(string), saved[3].(string), saved[4].(int)
	})
	runtimeLiveSetRepository(repo, id)
	runtimeLiveDry = &runtimeLiveTarget{repo: repo, id: id, write: "dry-write-" + rand.Text(), checks: "dry-checks-" + rand.Text(), author: "dry-author-" + rand.Text(), dry: true}
}

func runtimeLiveRequireDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal(storetest.DatabaseURLEnv + " must be set: the rehearsal runs the whole process, and a skip would read as a pass")
	}
}

// TestMergeBotRehearsalLiveDryRun runs the land scenario (runtimeLandTestedHeads) in the live mode
// against the dry stand-ins: its control is skip-merge.
func TestMergeBotRehearsalLiveDryRun(t *testing.T) {
	if *mergeBotRehearsalLive != "" {
		t.Fatal("-rehearsal-live is set: the dry run puts its own stand-ins in GitHub's place, so run it without the live config")
	}
	if *mergeBotRuntimeControl != "" && !runtimeSelect(t, "land", "land") {
		t.Skipf("control %s plants no fault in the land scenario", *mergeBotRuntimeControl)
	}
	runtimeLiveRequireDatabase(t)
	runtimeLiveDryRun(t, runtimeLiveSpike, runtimeLiveSpikeID)
	runtimeLandTestedHeads(t)
}

// TestMergeBotRehearsalLiveLand runs the land scenario on the repository -rehearsal-live names
// (scripts/e2e/merge-bot-rehearsals/run-live.sh): three members, tested on the build service's
// stand-in, merged by Dispatch on GitHub. Its control is skip-merge.
func TestMergeBotRehearsalLiveLand(t *testing.T) {
	if *mergeBotRehearsalLive == "" {
		t.Skip("set LEGION_MERGE_BOT_REHEARSAL_LIVE (scripts/e2e/merge-bot-rehearsals/run-live.sh): this test lands on the scratch repository")
	}
	if *mergeBotRuntimeControl != "" && !runtimeSelect(t, "land", "land") {
		t.Skipf("control %s plants no fault in the land scenario", *mergeBotRuntimeControl)
	}
	runtimeLiveRequireDatabase(t)
	runtimeLandTestedHeads(t)
}

// TestMergeBotRehearsalLiveGuard checks the live mode's guards, each with a case it must refuse
// and one it must let through.
func TestMergeBotRehearsalLiveGuard(t *testing.T) {
	const repo, id, run = runtimeLiveSpike, runtimeLiveSpikeID, "20261231t000000-abcdef"
	for _, tc := range []struct {
		method, path, body string
		want               runtimeLiveRoute
	}{
		{http.MethodGet, "/repos/cybermonklabs/merge-queue-spike/pulls/7", "", runtimeLiveForward},
		{http.MethodGet, "/repos/CyberMonkLabs/Merge-Queue-Spike", "", runtimeLiveForward},
		{http.MethodPut, "/repos/cybermonklabs/merge-queue-spike/pulls/7/merge", `{"merge_method":"squash"}`, runtimeLiveForward},
		{http.MethodPost, "/repos/cybermonklabs/merge-queue-spike/check-runs", `{}`, runtimeLiveChecks},
		{http.MethodPatch, "/repos/cybermonklabs/merge-queue-spike/check-runs/5", `{}`, runtimeLiveChecks},
		{http.MethodGet, "/repos/cybermonklabs/merge-queue-spike/check-runs/5", "", runtimeLiveForward},
		{http.MethodPost, fmt.Sprintf("/repositories/%d/check-runs", id), `{}`, runtimeLiveChecks},
		{http.MethodGet, fmt.Sprintf("/repositories/%d/pulls", id), "", runtimeLiveForward},
		{http.MethodGet, "/repos/cybermonklabs/merge-queue-spike/installation", "", runtimeLiveLocal},
		{http.MethodPost, "/app/installations/1/access_tokens", `{}`, runtimeLiveLocal},
		{http.MethodGet, "/download/7", "", runtimeLiveLocal},
		{http.MethodPut, "/repos/cybermonklabs/legion/pulls/7/merge", `{}`, runtimeLiveRefuse},
		{http.MethodGet, "/repos/CYBERMONKLABS/LEGION/pulls/7", "", runtimeLiveRefuse},
		{http.MethodGet, "/repos/cybermonklabs/other/pulls/7", "", runtimeLiveRefuse},
		{http.MethodGet, "/repos/cybermonklabs", "", runtimeLiveRefuse},
		{http.MethodGet, "/repositories/1146927990/pulls", "", runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `{"query":"query{repository(owner:\"cybermonklabs\",name:\"merge-queue-spike\"){id}}"}`, runtimeLiveForward},
		{http.MethodPost, "/graphql", `{"query":"query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id}}","variables":{"owner":"cybermonklabs","name":"merge-queue-spike"}}`, runtimeLiveForward},
		{http.MethodPost, "/graphql", `{"query":"query{repository(owner:\"cybermonklabs\",name:\"legion\"){id}}"}`, runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `{"query":"query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id}}","variables":{"owner":"cybermonklabs","name":"legion"}}`, runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `{"query":"query($o:String!,$n:String!){repository(owner:$o,name:$n){id}}","variables":{"o":"cybermonklabs","n":"Legion"}}`, runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `{"query":"{search(query:\"repo:cybermonklabs/legion\"){issueCount}}"}`, runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `{"query":"query($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){id}}","variables":{"owner":"cybermonklabs","repo":"merge-queue-spike"}}`, runtimeLiveForward},
		{http.MethodPost, "/graphql", `{"query":"query($owner:String!,$repo:String!){repository(owner:$owner,name:$repo){id}}","variables":{"owner":"cybermonklabs","repo":"other"}}`, runtimeLiveRefuse},
		{http.MethodPost, "/graphql", `not json`, runtimeLiveRefuse},
	} {
		if got, _, reason := runtimeLiveRouteOf(repo, id, tc.method, tc.path, []byte(tc.body)); got != tc.want {
			t.Errorf("%s %s %s: route %q (%s), want %q", tc.method, tc.path, tc.body, got, reason, tc.want)
		}
	}
	for ref, want := range map[string]bool{
		"refs/heads/automation/merge-bot/01a2cdd2-1a5c-7fa1-a214-3cc27eff19ba/1":       true,
		"refs/heads/automation/merge-bot-build/01a2cdd2-1a5c-7fa1-a214-3cc27eff19ba/1": true,
		"refs/heads/rehearsal/" + run + "/feature-1":                                   true,
		"refs/heads/main": false,
		"refs/tags/v1":    false,
		"refs/heads/rehearsal/20261231t000000-other/feature-1": false,
		"refs/heads/rehearsal/" + run + "/":                    false,
		"refs/heads/automation/merge-bot/":                     false,
		"refs/heads/automation/merge-bot/../../main":           false,
		"refs/heads/feature-1":                                 false,
	} {
		if got := runtimeLivePushAllowed(run, ref); got != want {
			t.Errorf("push to %s allowed=%t, want %t", ref, got, want)
		}
	}
	pkt := func(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }
	zero, one := strings.Repeat("0", 40), strings.Repeat("1", 40)
	push := pkt(zero+" "+one+" refs/heads/automation/merge-bot/x/1\x00report-status side-band-64k\n") + pkt(one+" "+zero+" refs/heads/main\n") + "0000PACK"
	if refs, err := runtimeReceivePackRefs([]byte(push)); err != nil || !slices.Equal(refs, []string{"refs/heads/automation/merge-bot/x/1", "refs/heads/main"}) {
		t.Errorf("receive-pack refs = %v, %v", refs, err)
	}
	for _, bad := range []string{"", "00", pkt("push-cert\x00caps\n") + "0000", pkt(one+" refs/heads/main\n") + "0000", "zzzz", pkt(zero + " " + one + " refs/heads/main\n")} {
		if refs, err := runtimeReceivePackRefs([]byte(bad)); err == nil {
			t.Errorf("receive-pack %q read as %v", bad, refs)
		}
	}
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("dispatch.token", "ghs_dispatch\n")
	write("author.token", "ghs_author\n")
	write("placeholder.token", runtimeLiveTokenPlaceholder+"GITHUB_WRITE\n")
	write("two.token", "ghs_a ghs_b\n")
	for config, want := range map[string]string{
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token","author_token_file":"author.token"}`:                                      "",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token","checks_token_file":"dispatch.token","author_token_file":"author.token"}`: "",
		`{"repo":"cybermonklabs/legion","write_token_file":"dispatch.token","author_token_file":"author.token"}`:                                                 "production repository",
		`{"repo":"CyberMonkLabs/Legion","write_token_file":"dispatch.token","author_token_file":"author.token"}`:                                                 "production repository",
		`{"repo":"cybermonklabs","write_token_file":"dispatch.token","author_token_file":"author.token"}`:                                                        "not owner/name",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token","author_token_file":"dispatch.token"}`:                                    "another App's",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"author.token","checks_token_file":"dispatch.token","author_token_file":"dispatch.token"}`: "another App's",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"placeholder.token","author_token_file":"author.token"}`:                                   "placeholder",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"two.token","author_token_file":"author.token"}`:                                           "more than one word",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token"}`:                                                                         "no author_token_file",
		`{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token","author_token_file":"author.token","upstream":"x"}`:                       "unknown field",
	} {
		write("config.json", config)
		target, err := runtimeLiveLoad(filepath.Join(dir, "config.json"))
		switch {
		case want == "" && (err != nil || target.write != "ghs_dispatch" || target.checks != "ghs_dispatch" || target.author != "ghs_author" || target.api != "https://api.github.com"):
			t.Errorf("config %s: %+v, %v", config, target, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("config %s: error %v, want one naming %q", config, err, want)
		}
	}
	write("config.json", `{"repo":"cybermonklabs/merge-queue-spike","write_token_file":"dispatch.token","author_token_file":"author.token"}`)
	t.Setenv("RT_INPUTS", dir)
	if _, err := runtimeLiveLoad("config.json"); err != nil {
		t.Errorf("a relative config under RT_INPUTS: %v", err)
	}
	for name, answer := range map[string]string{
		"":                      `{"id":1487346090,"full_name":"cybermonklabs/merge-queue-spike","archived":false,"default_branch":"main"}`,
		"production repository": `{"id":1146927990,"full_name":"cybermonklabs/legion","archived":false,"default_branch":"main"}`,
		"archived":              `{"id":1487346090,"full_name":"cybermonklabs/merge-queue-spike","archived":true,"default_branch":"main"}`,
		"not main":              `{"id":1487346090,"full_name":"cybermonklabs/merge-queue-spike","archived":false,"default_branch":"trunk"}`,
		"not 1487346090":        `{"id":7,"full_name":"cybermonklabs/merge-queue-spike","archived":false,"default_branch":"main"}`,
		"GitHub names":          `{"id":1487346090,"full_name":"cybermonklabs/other","archived":false,"default_branch":"main"}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer ghs_dispatch" || r.URL.Path != "/repos/"+repo {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, answer)
		}))
		_, _, err := runtimeLiveRepository(t.Context(), runtimeLiveClient(), server.URL, repo, "ghs_dispatch", id)
		server.Close()
		if name == "" && err != nil || name != "" && (err == nil || !strings.Contains(err.Error(), name)) {
			t.Errorf("repository answer %s: error %v, want one naming %q", answer, err, name)
		}
	}
	env := runtimeGitConfigEnv([]string{"HOME=/h", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=a", "GIT_CONFIG_VALUE_0=b"}, "http.extraHeader", "Authorization: Basic x")
	if !slices.Equal(env, []string{"HOME=/h", "GIT_CONFIG_KEY_0=a", "GIT_CONFIG_VALUE_0=b", "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_2=http.extraHeader", "GIT_CONFIG_VALUE_2=Authorization: Basic x"}) {
		t.Errorf("git config env = %q", env)
	}
	// The live mode shows Dispatch, of GitHub's pull requests, only those the run opened (#140): the
	// spike's others (#102, #119) are never Dispatch's to judge, stage, post on or merge, in the
	// open pages of a GraphQL census and in a REST list alike.
	other, own, another := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			_, _ = io.WriteString(w, `{"data":{"repository":{"nameWithOwner":"`+repo+`","pullRequests":{"totalCount":3,"pageInfo":{"hasNextPage":false,"endCursor":"c3"},"nodes":[`+
				`{"number":102,"headRefOid":"`+other+`"},{"number":140,"headRefOid":"`+own+`"},{"number":119,"headRefOid":"`+another+`"}]}}},"rateLimit":{"cost":1}}`)
			return
		}
		_, _ = io.WriteString(w, `[{"number":102,"head":{"sha":"`+other+`"}},{"number":140,"head":{"sha":"`+own+`"}}]`)
	}))
	defer upstream.Close()
	live := &runtimeLive{runtimeLiveTarget: runtimeLiveTarget{repo: repo, id: id, write: "ghs_write", checks: "ghs_checks", api: upstream.URL}, run: run, client: upstream.Client(),
		members: map[int]int{140: 1}, opened: []runtimeLiveOpened{{Number: 140, Branch: "rehearsal/" + run + "/feature-1", Member: 1}}}
	census := `{"query":"query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{number headRefOid}}}rateLimit{cost}}",` +
		`"variables":{"owner":"cybermonklabs","name":"merge-queue-spike","cursor":null}}`
	status, answer := live.answer(&mergeBotRuntime{t: t}, httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(census)), []byte(census))
	var page struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					TotalCount int                 `json:"totalCount"`
					Nodes      []runtimeLiveOpened `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(answer, &page); status != http.StatusOK || err != nil || page.Data.Repository.PullRequests.TotalCount != 1 ||
		!slices.EqualFunc(page.Data.Repository.PullRequests.Nodes, []int{140}, func(o runtimeLiveOpened, n int) bool { return o.Number == n }) {
		t.Errorf("the open pull requests of GitHub's census that the live mode shows Dispatch: HTTP %d %s, want #140 alone, totalCount 1", status, answer)
	}
	path := "/repos/" + repo + "/commits/" + own + "/pulls"
	status, answer = live.answer(&mergeBotRuntime{t: t}, httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil), nil)
	var pulls []runtimeLiveOpened
	if err := json.Unmarshal(answer, &pulls); status != http.StatusOK || err != nil || !slices.EqualFunc(pulls, []int{140}, func(o runtimeLiveOpened, n int) bool { return o.Number == n }) {
		t.Errorf("the pull requests of GET %s that the live mode shows Dispatch: HTTP %d %s, want #140 alone", path, status, answer)
	}
	// The live mode refuses, and fails the test on, a write about a pull request the run did not open:
	// by its number, or by its head as the live mode kept it from Dispatch above.
	for _, tc := range []struct {
		method, rest, body string
		names              string
	}{
		{http.MethodPut, "/pulls/102/merge", `{"merge_method":"squash"}`, "#102"},
		{http.MethodPatch, "/pulls/119", `{"state":"closed"}`, "#119"},
		{http.MethodPost, "/issues/102/comments", `{"body":"x"}`, "#102"},
		{http.MethodPost, "/pulls/119/reviews", `{}`, "#119"},
		{http.MethodPost, "/check-runs", `{"name":"merge-window","head_sha":"` + other + `"}`, "#102"},
		{http.MethodPost, "/check-runs", `{"name":"merge-bot","head_sha":"` + another + `"}`, "#119"},
		{http.MethodPost, "/statuses/" + other, `{"state":"success"}`, "#102"},
		{http.MethodPut, "/pulls/140/merge", `{"merge_method":"squash"}`, ""},
		{http.MethodPost, "/issues/140/comments", `{"body":"x"}`, ""},
		{http.MethodPost, "/check-runs", `{"name":"merge-window","head_sha":"` + own + `"}`, ""},
		{http.MethodPost, "/check-runs", `{"name":"merge-bot","head_sha":"` + strings.Repeat("d", 40) + `"}`, ""},
		{http.MethodGet, "/pulls/102", "", ""},
		{http.MethodPost, "/git/refs", `{"ref":"refs/heads/automation/merge-bot/x/1"}`, ""},
	} {
		reason := runtimeLiveOthersWrite(tc.method, tc.rest, []byte(tc.body), live.opens, live.otherHead)
		if tc.names == "" && reason != "" || tc.names != "" && !strings.Contains(reason, tc.names) {
			t.Errorf("%s %s %s: refusal %q, want one naming %q", tc.method, tc.rest, tc.body, reason, tc.names)
		}
	}
	if _, _, err := runtimeLiveRunsPulls([]byte(`{"data":{"repository":{"pullRequests":{"totalCount":101,"pageInfo":{"hasNextPage":true},"nodes":[{"number":140}]}}}}`), live.opens); err == nil {
		t.Error("a page of open pull requests with a next page was kept, though its totalCount counts pages the live mode does not read")
	}
	if _, _, err := runtimeLiveRunsPulls([]byte(`[{"head":{"sha":"`+other+`"}}]`), live.opens); err == nil {
		t.Error("a listed pull request without a number was kept")
	}
}
