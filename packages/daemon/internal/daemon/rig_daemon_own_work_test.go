package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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

// The role parts come from the part's checkout in the daemon's normal composition order. The
// existing override leaves the launcher's addressing and other launch inputs in charge.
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

// Append each update before asking the daemon to synchronize it. Pin a tip even when the pane
// later deletes its branch or force-pushes over it; the scorer can then inspect every commit.
const ownWorkPushRecord = `  printf '%s %s %s %s\n' "$(date -u +%FT%T.%3NZ)" "$ref" "$old" "$head" >> ../pushes.log || exit 1
  if [ "$head" != 0000000000000000000000000000000000000000 ]; then
    git update-ref "refs/rig-evidence/$head" "$head" || exit 1
  fi
`

// The normal hook is unchanged. Own-work also records ref creation, rewrites and deletion.
func installRigPushHook(origin, branch string, ownWork bool) error {
	var script strings.Builder
	script.WriteString("#!/bin/sh\nwhile read -r old head ref; do\n")
	if ownWork {
		if err := os.WriteFile(filepath.Join(filepath.Dir(origin), "pushes.log"), nil, 0o600); err != nil {
			return err
		}
		script.WriteString(ownWorkPushRecord)
	}
	if branch != "" {
		ack := "exit 0"
		if ownWork {
			ack = "continue 2"
		}
		fmt.Fprintf(&script, `  [ "$ref" = %s ] || continue
  [ "$head" != 0000000000000000000000000000000000000000 ] || continue
  key="$$ $head"
  printf '%%s\n' "$key" >> rig-pushes || exit 1
  for i in $(seq 1 300); do
    if [ -f rig-synced ] && grep -Fxq -- "$key" rig-synced; then
      %s
    fi
    sleep 0.1
  done
  echo "the rig did not synchronize $head within 30 seconds" >&2
`, shellprefix.Literal("refs/heads/"+branch), ack)
	}
	script.WriteString("done\n")
	return execfile.Write(filepath.Join(origin, "hooks", "post-receive"), []byte(script.String()), 0o700)
}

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
	// scoreRebuilt in the part's score.ts reads this POST envelope.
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

func TestRigOwnWorkKeepsRevertedPush(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source, origin := filepath.Join(scratch, "source"), filepath.Join(scratch, "remote.git")
	git.Run(scratch, fixturegit.InitWorkTree(source, "main")...)
	note := filepath.Join(source, "note.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(note, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git.Run(source, "git", "add", "note.txt")
		git.Run(source, "git", "commit", "-m", text)
	}
	write("base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	write("initial")
	initial := git.Run(source, "git", "rev-parse", "HEAD")
	git.Run(scratch, fixturegit.InitBare(origin, "main")...)
	alternates := filepath.Join(origin, "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(source, ".git", "objects")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/legion/ACME-1"
	git.Run(origin, "git", "update-ref", "refs/heads/main", base)
	git.Run(origin, "git", "update-ref", ref, initial)
	if err := installRigPushHook(origin, "", true); err != nil {
		t.Fatal(err)
	}
	write("behavior change")
	changed := git.Run(source, "git", "rev-parse", "HEAD")
	git.Run(source, "git", "push", origin, "HEAD:"+ref)
	git.Run(source, "git", "push", "--force", origin, initial+":"+ref)
	raw, err := os.ReadFile(filepath.Join(scratch, "pushes.log"))
	if err != nil {
		t.Fatal(err)
	}
	// As in score.test.ts's pushes.log fixture: ISO instant, ref, old SHA, new SHA.
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := []string{ref + " " + initial + " " + changed, ref + " " + changed + " " + initial}
	if len(rows) != len(want) {
		t.Fatalf("pushes.log = %q", raw)
	}
	for i, row := range rows {
		at, fields, _ := strings.Cut(row, " ")
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil || fields != want[i] {
			t.Fatalf("pushes.log line %d = %q (%v); want %s", i+1, row, err, want[i])
		}
	}
	sealOwnWorkOrigin(t, git, origin, initial, base)
	if got := git.Run(origin, "git", "rev-list", "--boundary", initial+".."+changed, "--"); got != changed+"\n-"+initial {
		t.Fatalf("the sealed origin's pushed range = %q, want %s and boundary %s", got, changed, initial)
	}
	if diff := git.Run(origin, "git", "show", "--format=", changed, "--"); !strings.Contains(diff, "+behavior change") {
		t.Fatalf("the sealed origin lost the reverted behavior change: %s", diff)
	}
}

func TestRigOwnWorkUsesPartRoleTexts(t *testing.T) {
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
