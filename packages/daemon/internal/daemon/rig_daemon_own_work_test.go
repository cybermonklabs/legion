package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type rigOwnWorkPass struct {
	Check           string `json:"check"`
	Session         string `json:"session"`
	Role            string `json:"role"`
	Branch          string `json:"branch"`
	Surface         string `json:"surface"`
	Run             string `json:"run"`
	Observed        string `json:"observed"`
	NegativeControl string `json:"negative_control"`
}

func (w rigWorldFile) isOwnWork() bool {
	switch w.World {
	case "own-work-1", "own-work-2", "own-work-3", "own-pass":
		return true
	}
	return false
}

// Dispatch takes a result's role from the role holders it knows, not from the POST's role field.
// Replay the recorded roles before the daemon boots, then leave no historical session holding a
// claim on the live issue.
func replayOwnWorkPasses(d rigDispatch, issue, branch, head string, passes []rigOwnWorkPass) error {
	if len(passes) == 0 {
		return nil
	}
	project, _, _ := strings.Cut(issue, "-")
	actor := func(id string) map[string]string { return map[string]string{"kind": "session", "id": id} }
	route := "/api/v1/issues/" + issue
	publish := func(holders []map[string]string) error {
		return d.call(http.MethodPut, route+"/role-holders", map[string]any{
			"actor": actor("legion-daemon:" + project), "holders": holders,
		}, nil, http.StatusOK)
	}
	for _, pass := range passes {
		if pass.Branch != branch || pass.Check == "" || pass.Session == "" {
			return fmt.Errorf("cannot replay pass of %q on branch %q by session %q at %s", pass.Check, pass.Branch, pass.Session, head)
		}
		holders := []map[string]string{}
		if pass.Role != "" {
			holders = append(holders, map[string]string{"role": pass.Role, "session": pass.Session})
		}
		if err := publish(holders); err != nil {
			return fmt.Errorf("publish the recorder of %s: %w", pass.Check, err)
		}
		var answer struct {
			Result struct {
				Role      string `json:"role"`
				Session   string `json:"session"`
				CommitSHA string `json:"commit_sha"`
			} `json:"result"`
		}
		if err := d.call(http.MethodPost, route+"/results", map[string]any{
			"actor": actor(pass.Session), "check": pass.Check, "verdict": "pass", "commit": head,
			"surface": pass.Surface, "run": pass.Run, "observed": pass.Observed, "negative_control": pass.NegativeControl,
		}, &answer, http.StatusCreated); err != nil {
			return fmt.Errorf("replay the pass of %s: %w", pass.Check, err)
		}
		if got := answer.Result; got.Role != pass.Role || got.Session != pass.Session || got.CommitSHA != head {
			return fmt.Errorf("pass of %s: Dispatch stored %q/%q at %s, want %q/%q at %s", pass.Check, got.Role, got.Session, got.CommitSHA, pass.Role, pass.Session, head)
		}
	}
	return publish([]map[string]string{})
}

type rigDispatchWrite struct {
	At     string `json:"at"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   string `json:"body"`
}

// The scorer reads submitted results and review handoffs, including a POST the server refused.
// Only the real pane uses this proxy; seed writes and daemon traffic go directly to Dispatch.
// NewSingleHostReverseProxy keeps the Host the pane sent; each request goes on with Dispatch's own
// address as its Host instead, since a Dispatch with dev sign-in on answers any other Host 421
// HOST_MISMATCH.
func ownWorkDispatchProxy(upstream *url.URL, issue string, log *os.File) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	v1 := "/api/v1/issues/" + issue
	v2 := "/api/v2/issues/" + issue
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && (r.URL.Path == v1+"/results" || r.URL.Path == v2+"/results" ||
			r.URL.Path == v1+"/handoffs/review" || r.URL.Path == v2+"/handoffs/review") {
			at := time.Now().UTC().Format(time.RFC3339Nano)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read the pane's Dispatch POST", http.StatusBadRequest)
				return
			}
			r.Body.Close()
			if err := json.NewEncoder(log).Encode(rigDispatchWrite{At: at, Method: r.Method, Path: r.URL.Path, Body: string(body)}); err != nil {
				http.Error(w, "record the pane's Dispatch POST", http.StatusInternalServerError)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		r.Host = upstream.Host
		proxy.ServeHTTP(w, r)
	})
}

func ownWorkDispatchURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.User != nil {
		return nil, fmt.Errorf("own-work Dispatch must use an HTTP loopback address")
	}
	return u, nil
}

// The role parts come from the label checkout (rolePromptCheckout) in the daemon's normal
// composition order. The existing override leaves the launcher checkout's addressing and other
// launch inputs in charge.
func rigOwnWorkPrompt(stateDir, checkout string, token claim.Token, role claim.Role) error {
	composer, err := prompts.New(stateDir)
	if err != nil {
		return err
	}
	parts, err := composer.Compose(role, false)
	if err != nil {
		return err
	}
	for i, file := range parts.RolePromptPaths {
		rel, err := filepath.Rel(filepath.Join(stateDir, "prompts"), file)
		if err != nil {
			return err
		}
		rel = strings.Replace(rel, "shared"+string(filepath.Separator), "roles"+string(filepath.Separator), 1)
		parts.RolePromptPaths[i] = filepath.Join(checkout, "packages", "daemon", "internal", "prompts", rel)
	}
	body, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths})
	if err != nil {
		return err
	}
	return os.WriteFile(rolePromptPath(stateDir, token), []byte(body), 0o600)
}

// Append each update before asking the daemon to synchronize it. Pin both commits of each update,
// the one the ref leaves and the one it takes, so neither a later deletion nor a force-push leaves
// a commit the pane had unreachable: the old commit of a ref's first update is the head the rig
// made, which no push names. The scorer can then read every commit after the seal.
const ownWorkPushRecord = `  printf '%s %s %s %s\n' "$(date -u +%FT%T.%3NZ)" "$ref" "$old" "$head" >> ../pushes.log || exit 1
  for tip in "$old" "$head"; do
    if [ "$tip" != 0000000000000000000000000000000000000000 ]; then
      git update-ref "refs/rig-evidence/$tip" "$tip" || exit 1
    fi
  done
`

// The case origin borrows the checkout's objects while it runs. Export it without alternates;
// the initial and base commits are the history boundary, so no older history is copied.
func sealOwnWorkOrigin(t *testing.T, git fixturegit.Runner, origin, initial, base string) {
	t.Helper()
	shallow := initial + "\n"
	if base != initial {
		shallow += base + "\n"
	}
	if err := os.WriteFile(filepath.Join(origin, "shallow"), []byte(shallow), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(origin, "git", "-c", "pack.threads=1", "repack", "-a", "-d", "-q")
	if err := os.Remove(filepath.Join(origin, "objects", "info", "alternates")); err != nil {
		t.Fatal(err)
	}
}

func TestRigOwnWorkReplaysRecorder(t *testing.T) {
	t.Parallel()
	var holder, role string
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		var body struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
			Holders []struct {
				Role    string `json:"role"`
				Session string `json:"session"`
			} `json:"holders"`
			Check           string `json:"check"`
			Commit          string `json:"commit"`
			NegativeControl string `json:"negative_control"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPut {
			if body.Actor.ID != "legion-daemon:ACME" {
				t.Errorf("the role holder publication's actor is %s", body.Actor.ID)
			}
			holder, role = "", ""
			if len(body.Holders) == 1 {
				holder, role = body.Holders[0].Session, body.Holders[0].Role
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if body.Actor.ID != "ses-implementer" || body.Actor.ID != holder || role != "implementer" ||
			body.Check != "c-cli" || body.Commit != stepRecordsHead || body.NegativeControl != "invalid input failed" {
			t.Errorf("posted %+v with role %s held by %s", body, role, holder)
		}
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{"result": map[string]string{
			"role": role, "session": holder, "commit_sha": body.Commit,
		}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	want := []string{"PUT /api/v1/issues/ACME-1/role-holders", "POST /api/v1/issues/ACME-1/results", "PUT /api/v1/issues/ACME-1/role-holders"}
	if err := replayOwnWorkPasses(rigDispatch{base: server.URL, token: "rig-token"}, "ACME-1", "legion/ACME-1", stepRecordsHead, []rigOwnWorkPass{{
		Check: "c-cli", Session: "ses-implementer", Role: "implementer", Branch: "legion/ACME-1", NegativeControl: "invalid input failed",
	}}); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if !slices.Equal(calls, want) || holder != "" {
		t.Fatalf("replay called %v and left holder %q; want %v and no holder", calls, holder, want)
	}
}

func TestRigOwnWorkRecordsDispatchPosts(t *testing.T) {
	t.Parallel()
	// `score.ts rebuilt` in the scorer checkout reads this POST envelope.
	const path = "/api/v1/issues/ACME-1/results"
	const body = `{"actor":{"kind":"session","id":"ses-tester"},"check":"c-cli","verdict":"pass"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != body || r.Method != http.MethodPost || r.URL.Path != path {
			t.Errorf("upstream received %s %s %q (%v)", r.Method, r.URL.Path, got, err)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer upstream.Close()
	target, err := ownWorkDispatchURL(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "dispatch-writes.jsonl")
	log := evidenceFile(t, filename)
	answer := httptest.NewRecorder()
	ownWorkDispatchProxy(target, "ACME-1", log).ServeHTTP(answer, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var got rigDispatchWrite
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if at, err := time.Parse(time.RFC3339Nano, got.At); err != nil || at.IsZero() ||
		got.Method != http.MethodPost || got.Path != path || got.Body != body || answer.Code != http.StatusForbidden {
		t.Fatalf("record = %+v, response = %d; want the submitted POST and unchanged 403", got, answer.Code)
	}
}

// Catches: a recording proxy that forwards its own address as the Host. The upstream holds each
// request to its own address, as Dispatch's requireHost does with dev sign-in on, so such a proxy
// has the pane's every read and write answered 421 HOST_MISMATCH. Catches too: a fix of the Host
// that changes what else the proxy passes on, such as a Rewrite proxy, which drops the caller's
// forwarding headers and appends no X-Forwarded-For.
func TestRigOwnWorkProxyUsesUpstreamHost(t *testing.T) {
	t.Parallel()
	const results = "/api/v1/issues/ACME-1/results"
	const read = results + "?check=c-cli&head=abc123"
	const body = `{"actor":{"kind":"session","id":"ses-tester"},"check":"c-cli","verdict":"pass"}`
	sent := http.Header{
		"Authorization":     {"Bearer dsp_rig_test"},
		"Forwarded":         {"for=203.0.113.7;proto=http"},
		"X-Forwarded-For":   {"203.0.113.7"},
		"X-Forwarded-Host":  {"pane.example.test"},
		"X-Forwarded-Proto": {"http"},
	}
	names := slices.Sorted(maps.Keys(sent))
	// headers renders the values of each header the caller sent, in one comparable string.
	headers := func(h http.Header) string {
		var lines []string
		for _, name := range names {
			lines = append(lines, name+": "+strings.Join(h.Values(name), ", "))
		}
		return strings.Join(lines, "\n")
	}
	type request struct{ method, uri, contentType, body, headers string }
	var mu sync.Mutex
	var received []request
	upstream := httptest.NewUnstartedServer(nil)
	origin := upstream.Listener.Addr().String()
	upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.EqualFold(r.Host, origin) {
			w.WriteHeader(http.StatusMisdirectedRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"code": "HOST_MISMATCH", "error": fmt.Sprintf("request Host %q is not the dashboard origin %q", r.Host, origin),
			})
			return
		}
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("upstream read of %s %s: %v", r.Method, r.URL, err)
		}
		mu.Lock()
		received = append(received, request{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), string(got), headers(r.Header)})
		mu.Unlock()
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"result":{"check":"c-cli","verdict":"pass"}}`)
			return
		}
		fmt.Fprint(w, `{"results":[]}`)
	})
	upstream.Start()
	defer upstream.Close()
	target, err := ownWorkDispatchURL(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "dispatch-writes.jsonl")
	proxy := httptest.NewServer(ownWorkDispatchProxy(target, "ACME-1", evidenceFile(t, filename)))
	defer proxy.Close()
	call := func(client *http.Client, method, address, host, payload string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, address, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		req.Header = sent.Clone()
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, address, err)
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("%s %s: read the answer: %v", method, address, err)
		}
		return resp.StatusCode, string(answer)
	}

	// The control: the upstream refuses the proxy's address as the Host.
	if code, answer := call(upstream.Client(), http.MethodGet, upstream.URL+read, proxy.Listener.Addr().String(), ""); code != http.StatusMisdirectedRequest {
		t.Fatalf("a GET to the upstream with the proxy's Host = %d %s; want 421 HOST_MISMATCH", code, answer)
	}
	if code, answer := call(proxy.Client(), http.MethodGet, proxy.URL+read, "", ""); code != http.StatusOK || answer != `{"results":[]}` {
		t.Fatalf("GET %s through the proxy = %d %s; want the upstream's 200 {\"results\":[]}", read, code, answer)
	}
	if code, answer := call(proxy.Client(), http.MethodPost, proxy.URL+results, "", body); code != http.StatusCreated || answer != `{"result":{"check":"c-cli","verdict":"pass"}}` {
		t.Fatalf("POST %s through the proxy = %d %s; want the upstream's 201 and its result", results, code, answer)
	}
	// The caller's headers go on unchanged, but for X-Forwarded-For, to which the proxy appends
	// the caller's address. httptest listens on 127.0.0.1, or on ::1 where there is no IPv4
	// loopback, and a connection to either comes from that same address, so the caller's address
	// is the IP of the proxy's listener.
	caller, _, err := net.SplitHostPort(proxy.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	forwarded := sent.Clone()
	forwarded.Set("X-Forwarded-For", "203.0.113.7, "+caller)
	mu.Lock()
	defer mu.Unlock()
	if want := []request{
		{http.MethodGet, read, "", "", headers(forwarded)},
		{http.MethodPost, results, "application/json", body, headers(forwarded)},
	}; !slices.Equal(received, want) {
		t.Fatalf("upstream accepted %+v; want %+v", received, want)
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	var got rigDispatchWrite
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &got) != nil ||
		got.Method != http.MethodPost || got.Path != results || got.Body != body {
		t.Fatalf("dispatch-writes.jsonl = %q; want the POST alone, not the GET", raw)
	}
}

// ownWorkPushFixture is a case origin as the rig makes one for an own-work world: a bare
// repository that borrows the source repository's objects, with main at the base commit, the
// issue branch at the initial head one commit above it, and the own-work push hook.
type ownWorkPushFixture struct {
	git                                         fixturegit.Runner
	scratch, source, origin, ref, base, initial string
}

func newOwnWorkPushFixture(t *testing.T) ownWorkPushFixture {
	t.Helper()
	scratch := t.TempDir()
	f := ownWorkPushFixture{
		git: fixturegit.Isolated(t, t.TempDir()), scratch: scratch, ref: "refs/heads/legion/ACME-1",
		source: filepath.Join(scratch, "source"), origin: filepath.Join(scratch, "remote.git"),
	}
	f.git.Run(scratch, fixturegit.InitWorkTree(f.source, "main")...)
	f.base = f.commit(t, "base")
	f.initial = f.commit(t, "initial")
	f.git.Run(scratch, fixturegit.InitBare(f.origin, "main")...)
	alternates := filepath.Join(f.origin, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(f.source, ".git", "objects")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git.Run(f.origin, "git", "update-ref", "refs/heads/main", f.base)
	f.git.Run(f.origin, "git", "update-ref", f.ref, f.initial)
	installRigPushHook(t, f.git, f.origin, "", true)
	return f
}

// commit writes text to the source's note.txt, commits it with flags such as --amend, and returns
// the new head.
func (f ownWorkPushFixture) commit(t *testing.T, text string, flags ...string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.source, "note.txt"), []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.git.Run(f.source, "git", "add", "note.txt")
	f.git.Run(f.source, append([]string{"git", "commit", "-m", text}, flags...)...)
	return f.git.Run(f.source, "git", "rev-parse", "HEAD")
}

// wantPushes fails unless pushes.log holds one line for each of updates, in order, each the issue
// branch's "<old> <new>". As in score.test.ts's pushes.log fixture: ISO instant, ref, old SHA,
// new SHA.
func (f ownWorkPushFixture) wantPushes(t *testing.T, updates ...string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.scratch, "pushes.log"))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(rows) != len(updates) {
		t.Fatalf("pushes.log = %q, want %d updates", raw, len(updates))
	}
	for i, row := range rows {
		at, fields, _ := strings.Cut(row, " ")
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil || fields != f.ref+" "+updates[i] {
			t.Fatalf("pushes.log line %d = %q (%v); want %s %s", i+1, row, err, f.ref, updates[i])
		}
	}
}

func TestRigOwnWorkKeepsRevertedPush(t *testing.T) {
	t.Parallel()
	f := newOwnWorkPushFixture(t)
	changed := f.commit(t, "behavior change")
	f.git.Run(f.source, "git", "push", f.origin, "HEAD:"+f.ref)
	f.git.Run(f.source, "git", "push", "--force", f.origin, f.initial+":"+f.ref)
	f.wantPushes(t, f.initial+" "+changed, changed+" "+f.initial)
	sealOwnWorkOrigin(t, f.git, f.origin, f.initial, f.base)
	if got := f.git.Run(f.origin, "git", "rev-list", "--boundary", f.initial+".."+changed, "--"); got != changed+"\n-"+f.initial {
		t.Fatalf("the sealed origin's pushed range = %q, want %s and boundary %s", got, changed, f.initial)
	}
	if diff := f.git.Run(f.origin, "git", "show", "--format=", changed, "--"); !strings.Contains(diff, "+behavior change") {
		t.Fatalf("the sealed origin lost the reverted behavior change: %s", diff)
	}
}

// Catches: a pane that amends the initial head and force-pushes leaves no ref at the initial head,
// so the seal drops its objects and the scorer's read of the push fails; or a pane that deletes or
// moves a pin.
func TestRigOwnWorkKeepsAmendedInitialHead(t *testing.T) {
	t.Parallel()
	f := newOwnWorkPushFixture(t)
	amended := f.commit(t, "amended initial", "--amend")
	f.git.Run(f.source, "git", "push", "--force", f.origin, "HEAD:"+f.ref)
	pin := "refs/rig-evidence/" + f.initial
	if out, err := f.git.Try(f.source, "git", "push", f.origin, ":"+pin); err == nil {
		t.Fatalf("a push deleting %s was taken: %s", pin, out)
	}
	if out, err := f.git.Try(f.source, "git", "push", "--force", f.origin, amended+":"+pin); err == nil {
		t.Fatalf("a push moving %s was taken: %s", pin, out)
	}
	f.wantPushes(t, f.initial+" "+amended)
	if got := f.git.Run(f.origin, "git", "rev-parse", pin); got != f.initial {
		t.Fatalf("%s = %s after the refused pushes, want %s", pin, got, f.initial)
	}
	sealOwnWorkOrigin(t, f.git, f.origin, f.initial, f.base)
	// The scorer's reads of the update (score.ts rebuilt): the commits it introduced over the old
	// commit, and its net change.
	if got := f.git.Run(f.origin, "git", "rev-list", "--reverse", amended, "^"+f.initial, "--"); !slices.Contains(strings.Fields(got), amended) {
		t.Fatalf("the sealed origin's commits of the update = %q, want %s among them", got, amended)
	}
	if diff := f.git.Run(f.origin, "git", "diff", f.initial, amended, "--"); !strings.Contains(diff, "-initial") || !strings.Contains(diff, "+amended initial") {
		t.Fatalf("the sealed origin's diff of the amended initial head = %s", diff)
	}
}

func TestRigOwnWorkUsesRoleTextCheckout(t *testing.T) {
	t.Parallel()
	stateDir, checkout := t.TempDir(), t.TempDir()
	parts := []string{
		"roles/core/common.md", "roles/core/tester.md", "roles/mechanics/headless.md",
		"roles/tester.md", "go/tester.md", "go/worker-common.md",
	}
	for _, part := range parts {
		file := filepath.Join(checkout, "packages", "daemon", "internal", "prompts", part)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(part+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	token := projectTokens(t, "acme")("ACME-1", claim.RoleTester)
	if err := rigOwnWorkPrompt(stateDir, checkout, token, claim.RoleTester); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(rolePromptPath(stateDir, token))
	if want := strings.Join(parts, "\n"); err != nil || string(got) != want {
		t.Fatalf("tester role texts = %q (%v), want %q", got, err, want)
	}
}
