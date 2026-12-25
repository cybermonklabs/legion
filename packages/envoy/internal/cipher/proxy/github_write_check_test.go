package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// writePath is a GitHub write the rows send: a comment on an issue.
const writePath = "/repos/acme/a/issues/1/comments"

// writeToken is a GitHub token's shape, built at run time so that no file holds one.
var writeToken = "ghp_" + strings.Repeat("A1b2", 9)

// standInLegion is a legion for the write check to run: a script that records its arguments, its
// environment and its standard input in the directory it answers, SEEN to the script, then runs
// script.
func standInLegion(t *testing.T, script string) (legion, seen string) {
	t.Helper()
	seen = t.TempDir()
	legion = filepath.Join(t.TempDir(), "legion")
	body := "#!/bin/sh\n" +
		"SEEN=" + seen + "\n" +
		"printf '%s\\n' \"$@\" > \"$SEEN/args\"\n" +
		"env > \"$SEEN/env\"\n" +
		"cat > \"$SEEN/stdin\"\n" +
		script + "\n"
	if err := testexec.WriteFile(legion, []byte(body), 0o755); err != nil {
		t.Fatalf("write the stand-in legion: %v", err)
	}
	return legion, seen
}

// refusingLegion refuses a body that holds a GitHub token's prefix, as the shared check refuses a
// credential, and passes every other body.
const refusingLegion = `case "$(cat "$SEEN/stdin")" in *ghp_*) echo 'LEAK CHECK REFUSED: github write: a credential' >&2; exit 3 ;; esac`

// newWriteCheckRig is a rig whose GitHub API host is the bound host, with every method and path
// carried (callLineRules), whose write check runs legion under bound, and which counts the checks
// on the registry it answers.
func newWriteCheckRig(t *testing.T, legion string, bound time.Duration) (*rig, *metrics.Registry) {
	t.Helper()
	t.Setenv("LEGION_LEAK_CHECKER_MANIFEST_SHA256", strings.Repeat("a", 64))
	registry := metrics.New()
	r := newRuledRig(t, callLineRules(), Options{
		GitHubAPIHost:     boundHost,
		WriteCheckLegion:  legion,
		WriteCheckBound:   bound,
		WriteChecks:       NewGitHubWriteChecks(registry),
		WriteCheckSeconds: NewGitHubWriteCheckSeconds(registry),
		WriteCheckMaxBody: testWriteMaxBody,
	})
	r.answerWith(conditionalAnswer(http.StatusCreated, nil, `{}`))
	return r, registry
}

// testWriteMaxBody is the largest body the rows' checks read, small so that a row sends a body past
// it in a moment.
const testWriteMaxBody = 1 << 10

// writeChecks is broker_airlock_github_write_checks_total's samples, one line each, as registry
// exposes them.
func writeChecks(registry *metrics.Registry) []string {
	var samples []string
	for line := range strings.Lines(string(registry.Text("broker_airlock_github_write_checks_total"))) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			samples = append(samples, line)
		}
	}
	return samples
}

// readSeen is what the stand-in legion recorded under name, and whether it ran far enough to
// record it.
func readSeen(t *testing.T, seen, name string) (string, bool) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(seen, name))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read what the stand-in legion saw: %v", err)
	}
	return string(body), true
}

// TestAGitHubWriteHoldingACredentialIsRefusedBeforeItLeaves: a POST to the GitHub API host whose
// body holds a token is given whole to legion leak-check text on its standard input; legion's
// exit 3 answers the command 403 LEAK_CHECK_REFUSED, GitHub is sent nothing, and the check counts
// as refused. Legion runs with the leak check's settings of the broker's environment and its
// bound, and without the retired private-name rule file.
func TestAGitHubWriteHoldingACredentialIsRefusedBeforeItLeaves(t *testing.T) {
	legion, seen := standInLegion(t, refusingLegion)
	t.Setenv("PUBLIC_LEAK_CHECK", "/opt/leak-check/public-leak-check.sh")
	t.Setenv("LEGION_LEAK_CHECKER_MANIFEST_SHA256", strings.Repeat("a", 64))
	t.Setenv("LEGION_PRIVATE_NAME_RULES_FILE", "/etc/legion-private-names/gitleaks.toml")
	t.Setenv("BROKER_DATABASE_URL", "postgres://broker@db/broker")
	r, registry := newWriteCheckRig(t, legion, 2*time.Second)
	body := `{"body":"the token is ` + writeToken + `"}`
	answer, text := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+writePath, body, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeLeakCheckRefused {
		t.Fatalf("the write answered %d %s %q; want 403 %s", answer.StatusCode, answer.Header.Get(codeHeader), text, codeLeakCheckRefused)
	}
	if strings.Contains(text, writeToken) {
		t.Errorf("the refusal %q quotes the token", text)
	}
	if sent := r.requests(); len(sent) != 0 {
		t.Errorf("GitHub was sent %d requests; want none", len(sent))
	}
	if stdin, _ := readSeen(t, seen, "stdin"); stdin != body {
		t.Errorf("legion read %q on its standard input; want the write's body %q", stdin, body)
	}
	if args, _ := readSeen(t, seen, "args"); args != "leak-check\ntext\ngithub write\n" {
		t.Errorf("legion ran with %q; want leak-check text \"github write\"", args)
	}
	env, _ := readSeen(t, seen, "env")
	for _, want := range []string{"PUBLIC_LEAK_CHECK=/opt/leak-check/public-leak-check.sh\n", "LEGION_LEAK_CHECKER_MANIFEST_SHA256=" + strings.Repeat("a", 64) + "\n", "LEGION_LEAK_CHECK_DEADLINE=2\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("legion's environment has no %q:\n%s", strings.TrimSpace(want), env)
		}
	}
	for _, unwanted := range []string{"LEGION_PRIVATE_NAME_RULES_FILE=", "BROKER_DATABASE_URL="} {
		if strings.Contains(env, unwanted) {
			t.Errorf("legion's environment holds %s, which the write check does not hand it:\n%s", strings.TrimSuffix(unwanted, "="), env)
		}
	}
	if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="refused"`) || !strings.HasSuffix(got[0], " 1") {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want one refused check", got)
	}
	if lines := r.logs.lines(writeUncheckedMessage); len(lines) != 0 {
		t.Errorf("a refused write logged %d did-not-finish lines; want none", len(lines))
	}
}

// TestACleanGitHubWriteIsCheckedThenSentWhole: a write legion passes goes to GitHub byte for byte,
// counts as clean, and logs no did-not-finish line. So does a write that names the company and
// its repositories, which the shared check does not refuse; this stand-in passes every body it is
// given.
func TestACleanGitHubWriteIsCheckedThenSentWhole(t *testing.T) {
	legion, seen := standInLegion(t, "exit 0")
	r, registry := newWriteCheckRig(t, legion, 2*time.Second)
	body := `{"body":"ready for review in theorem-labs/agent-infra"}`
	answer, text := r.do(r.client(workerPlaceholder), http.MethodPatch, "https://"+boundHost+writePath, body, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the write answered %d %q; want GitHub's 201", answer.StatusCode, text)
	}
	if sent := r.requests(); len(sent) != 1 || sent[0].Body != body || sent[0].Method != http.MethodPatch {
		t.Fatalf("GitHub was sent %+v; want the one PATCH with its body whole", sent)
	}
	if stdin, ran := readSeen(t, seen, "stdin"); !ran || stdin != body {
		t.Errorf("legion read %q (ran %v); want the write's body", stdin, ran)
	}
	if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="clean"`) {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want one clean check", got)
	}
	if lines := r.logs.lines(writeUncheckedMessage); len(lines) != 0 {
		t.Errorf("a clean write logged %d did-not-finish lines; want none", len(lines))
	}
}

// TestAGitHubWriteWhoseCheckCannotFinishIsSentWithOneWarning: whatever keeps the check from
// finishing - no legion, a legion that answers exit 2 (a setup failure before Legion let such a
// write go), a legion that says itself it did not finish, a legion still running at the bound, a
// body larger than the check reads, a compressed body - the write goes to GitHub byte for byte,
// one did-not-finish line names why, and the check counts as unchecked. The bound holds: a legion
// that would run for a minute ends the wait at the bound.
func TestAGitHubWriteWhoseCheckCannotFinishIsSentWithOneWarning(t *testing.T) {
	large := `{"body":"` + strings.Repeat("x", 2*testWriteMaxBody) + `"}`
	for _, row := range []struct {
		name, script, body string
		missing, relative  bool
		unpinned           bool
		headers            []string
		why                string
		ran                bool
	}{
		{name: "no legion", missing: true, body: `{"body":"x"}`, why: "legion could not be started"},
		{name: "a setup failure", script: "echo 'LEAK CHECK SETUP ERROR: github write: no check' >&2; exit 2", body: `{"body":"x"}`, why: "legion answered exit 2", ran: true},
		{name: "legion's own warning", script: "echo 'LEAK CHECK DID NOT FINISH: the shared check was not found. This text went out unchecked.' >&2; exit 0", body: `{"body":"x"}`, why: "the shared check was not found", ran: true},
		{name: "past the bound", script: "sleep 60", body: `{"body":"x"}`, why: "the check ran out of its bound", ran: true},
		{name: "a body larger than the check reads", script: "exit 0", body: large, why: "the body is larger than"},
		{name: "a compressed body", script: "exit 0", body: `{"body":"x"}`, headers: []string{"Content-Encoding", "gzip"}, why: "the body carries a Content-Encoding"},
		{name: "a legion path that is not absolute", relative: true, body: `{"body":"x"}`, why: "BROKER_GITHUB_WRITE_CHECK_LEGION names no absolute path"},
		{name: "no manifest pin", unpinned: true, script: "exit 0", body: `{"body":"x"}`, why: "LEGION_LEAK_CHECKER_MANIFEST_SHA256 is unset", ran: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			legion, seen := standInLegion(t, row.script)
			if row.missing {
				legion = filepath.Join(t.TempDir(), "no-legion")
			}
			if row.relative {
				legion = "legion"
			}
			bound := 30 * time.Second
			if row.script == "sleep 60" {
				bound = 500 * time.Millisecond
			}
			r, registry := newWriteCheckRig(t, legion, bound)
			if row.unpinned {
				t.Setenv("LEGION_LEAK_CHECKER_MANIFEST_SHA256", "")
			}
			headers := append([]string{"Authorization", "Bearer " + workerPlaceholder}, row.headers...)
			started := time.Now()
			answer, text := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+writePath, row.body, headers...)
			if took := time.Since(started); took > 20*time.Second {
				t.Errorf("the write took %s; want it sent once the bound ended the check", took)
			}
			if answer.StatusCode != http.StatusCreated {
				t.Fatalf("the write answered %d %q; want GitHub's 201", answer.StatusCode, text)
			}
			if sent := r.requests(); len(sent) != 1 || !bytes.Equal([]byte(sent[0].Body), []byte(row.body)) {
				t.Fatalf("GitHub was sent %d requests; want the one write with its body whole", len(sent))
			}
			lines := r.logs.linesAtLeast(t, writeUncheckedMessage, 1)
			if len(lines) != 1 {
				t.Fatalf("the write logged %d did-not-finish lines; want one", len(lines))
			}
			if why, _ := lines[0].fields["why"].(string); !strings.Contains(why, row.why) {
				t.Errorf("the did-not-finish line's why = %q; want it to name %q", why, row.why)
			}
			if lines[0].fields["path"] != writePath || lines[0].fields["method"] != http.MethodPost {
				t.Errorf("the did-not-finish line names %v %v; want POST %s", lines[0].fields["method"], lines[0].fields["path"], writePath)
			}
			if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="unchecked"`) {
				t.Errorf("broker_airlock_github_write_checks_total = %q; want one unchecked check", got)
			}
			if _, ran := readSeen(t, seen, "args"); ran != row.ran {
				t.Errorf("legion ran: %v; want %v", ran, row.ran)
			}
		})
	}
}

// TestWhatLegionPrintsIsKeptToItsCap: the check keeps the first maxLegionOutput bytes of what
// legion prints and no more, also when exec copies a child's output into it, as cmd.Stderr does.
func TestWhatLegionPrintsIsKeptToItsCap(t *testing.T) {
	const limit = 64
	cmd := exec.Command("/bin/sh", "-c", "head -c 4096 /dev/zero | tr '\\000' x >&2")
	kept := &cappedBuffer{limit: limit}
	cmd.Stderr = kept
	if err := cmd.Run(); err != nil {
		t.Fatalf("the child that prints 4096 bytes: %v", err)
	}
	if got := len(kept.String()); got != limit {
		t.Errorf("the buffer kept %d bytes of 4096; want its cap, %d", got, limit)
	}
}

// checkerInAGroupOfItsOwn is a stand-in legion's script that starts a checker as Legion starts the
// shared check, in a process group of its own, records the checker's process id in SEEN/checker,
// and on SIGTERM stops that checker and exits, as Legion stops its children when its context
// ends.
const checkerInAGroupOfItsOwn = `setsid sh -c 'echo $$ > "$0/checker"; exec sleep 300' "$SEEN" &
trap 'kill -KILL "$(cat "$SEEN/checker")" 2>/dev/null; exit 143' TERM
wait`

// running reports whether process pid runs: it exists and is no zombie.
func running(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	after := string(stat[bytes.LastIndexByte(stat, ')')+1:])
	return !strings.HasPrefix(strings.TrimSpace(after), "Z")
}

// TestACheckPastItsBoundLeavesNothingLegionStartedRunning: Legion runs the shared check in a
// process group of its own, which a kill of legion's group does not reach. At the bound the proxy
// sends legion's group SIGTERM, on which Legion stops what it started, and kills the group only
// after a grace, so a checker the stand-in legion starts in a group of its own does not outlive
// the check, and the write still goes out unchecked.
func TestACheckPastItsBoundLeavesNothingLegionStartedRunning(t *testing.T) {
	legion, seen := standInLegion(t, checkerInAGroupOfItsOwn)
	r, registry := newWriteCheckRig(t, legion, 3*time.Second)
	answer, text := r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+writePath, `{"body":"x"}`, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the write answered %d %q; want GitHub's 201 once the bound ended the check", answer.StatusCode, text)
	}
	recorded, started := readSeen(t, seen, "checker")
	pid, err := strconv.Atoi(strings.TrimSpace(recorded))
	if !started || err != nil {
		t.Fatalf("the stand-in legion recorded checker %q (%v); want the process id of the checker it started before the bound", recorded, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	testwait.Eventually(t, "the checker legion started stops with its check", func() bool { return !running(pid) })
	if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="unchecked"`) {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want one unchecked check", got)
	}
}

// TestGitHubReadsAreNotChecked: a GET, and a GraphQL request whose document is queries alone,
// write nothing, so legion does not run for them and nothing is counted; a GraphQL mutation is
// checked, and refused for the token it carries.
func TestGitHubReadsAreNotChecked(t *testing.T) {
	legion, seen := standInLegion(t, refusingLegion)
	r, registry := newWriteCheckRig(t, legion, 2*time.Second)
	client := r.client(workerPlaceholder)
	if answer, text := r.get(client, "https://"+boundHost+"/repos/acme/a?token="+writeToken, "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusCreated {
		t.Fatalf("the GET answered %d %q; want GitHub's answer", answer.StatusCode, text)
	}
	query := `{"query":"query { viewer { login } }","variables":{"note":"` + writeToken + `"}}`
	if answer, text := r.do(client, http.MethodPost, "https://"+boundHost+githubGraphQLPath, query, "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusCreated {
		t.Fatalf("the GraphQL query answered %d %q; want GitHub's answer", answer.StatusCode, text)
	}
	if _, ran := readSeen(t, seen, "args"); ran {
		t.Errorf("legion ran for a read; want it to run for writes alone")
	}
	if got := writeChecks(registry); len(got) != 0 {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want nothing counted for reads", got)
	}
	mutation := `{"query":"mutation($b: String!) { addComment(input: {subjectId: \"I_1\", body: $b}) { clientMutationId } }","variables":{"b":"` + writeToken + `"}}`
	answer, text := r.do(client, http.MethodPost, "https://"+boundHost+githubGraphQLPath, mutation, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeLeakCheckRefused {
		t.Fatalf("the GraphQL mutation answered %d %q; want 403 %s", answer.StatusCode, text, codeLeakCheckRefused)
	}
	if sent := r.requests(); len(sent) != 2 {
		t.Errorf("GitHub was sent %d requests; want the two reads and not the mutation", len(sent))
	}
}

// TestAPlaceholderInATrailerOfACheckedGitHubWriteIsRefused: the check reads a write's body to its
// end, which brings the write's trailers to the proxy before anything goes upstream, so a
// placeholder in one is refused 403 PLACEHOLDER_NOT_SWAPPED and GitHub is sent nothing, as where
// the proxy reads an upload's body to hash it (TestAPlaceholderInATrailerIsRefusedWhereTheBodyIsRead).
// The control, in the same run: the same write whose trailer holds no placeholder reaches GitHub.
func TestAPlaceholderInATrailerOfACheckedGitHubWriteIsRefused(t *testing.T) {
	legion, _ := standInLegion(t, "exit 0")
	r, _ := newWriteCheckRig(t, legion, 2*time.Second)
	client := r.client(workerPlaceholder)
	send := func(note string) (*http.Response, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://"+boundHost+writePath, io.NopCloser(strings.NewReader(`{"body":"x"}`)))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+workerPlaceholder)
		request.Trailer = http.Header{"X-Note": []string{note}}
		request.ContentLength = -1
		request.TransferEncoding = []string{"chunked"}
		answer, err := client.Do(request)
		if err != nil {
			t.Fatalf("the write through the proxy: %v", err)
		}
		defer answer.Body.Close()
		body, err := io.ReadAll(answer.Body)
		if err != nil {
			t.Fatalf("read the answer: %v", err)
		}
		return answer, string(body)
	}
	if answer, text := send("carried: " + workerPlaceholder); answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codePlaceholderLeft {
		t.Fatalf("the write carrying a placeholder in a trailer answered %d %s %q; want 403 %s", answer.StatusCode, answer.Header.Get(codeHeader), text, codePlaceholderLeft)
	}
	if sent := r.requests(); len(sent) != 0 {
		t.Fatalf("GitHub was sent %d write(s) carrying a placeholder in a trailer; want none", len(sent))
	}
	if answer, text := send("nothing of a grant"); answer.StatusCode != http.StatusCreated {
		t.Fatalf("the control write answered %d %q; want GitHub's 201, since its trailer holds no placeholder", answer.StatusCode, text)
	}
	if sent := r.requests(); len(sent) != 1 {
		t.Fatalf("GitHub was sent %d writes; want the control alone", len(sent))
	}
}

// TestAWriteWhoseGrantEndsWhileItIsCheckedIsNotSent: the check holds a write for as long as legion
// runs, after the write's own request read its grant, so the grant is read again as the write goes
// on: a write whose grant ended while legion ran is refused 407 GRANT_NOT_LIVE, as the watch of a
// carried call would end it, and GitHub is sent nothing. The control, in the same run: the same
// write whose grant stays live reaches GitHub.
func TestAWriteWhoseGrantEndsWhileItIsCheckedIsNotSent(t *testing.T) {
	for _, row := range []struct {
		name string
		ends bool
	}{
		{name: "the grant ends while legion runs", ends: true},
		{name: "the grant stays live", ends: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			legion, seen := standInLegion(t, `while [ ! -e "$SEEN/go" ]; do sleep 0.05; done`)
			r, registry := newWriteCheckRig(t, legion, 30*time.Second)
			done := r.callInBackground(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+writePath, `{"body":"x"}`, "Authorization", "Bearer "+workerPlaceholder)
			testwait.Eventually(t, "legion to run for the write", func() bool {
				_, ran := readSeen(t, seen, "stdin")
				return ran
			})
			if row.ends {
				r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
			}
			if err := os.WriteFile(filepath.Join(seen, "go"), nil, 0o600); err != nil {
				t.Fatalf("let the stand-in legion finish: %v", err)
			}
			got := testwait.Receive(t, "the write to be answered once legion passed it", done)
			if got.err != nil {
				t.Fatalf("the write through the proxy: %v", got.err)
			}
			if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="clean"`) {
				t.Errorf("broker_airlock_github_write_checks_total = %q; want one clean check", got)
			}
			if !row.ends {
				if got.answer.StatusCode != http.StatusCreated || len(r.requests()) != 1 {
					t.Fatalf("the write answered %d %q, GitHub sent %d; want GitHub's 201 to the one write", got.answer.StatusCode, got.body, len(r.requests()))
				}
				return
			}
			if got.answer.StatusCode != http.StatusProxyAuthRequired || got.answer.Header.Get(codeHeader) != codeGrantNotLive {
				t.Fatalf("the write whose grant ended while legion ran answered %d %s %q; want 407 %s", got.answer.StatusCode, got.answer.Header.Get(codeHeader), got.body, codeGrantNotLive)
			}
			if sent := r.requests(); len(sent) != 0 {
				t.Errorf("GitHub was sent %d writes whose grant had ended; want none", len(sent))
			}
		})
	}
}

// TestAWriteWhoseBodyOutlastsTheBoundGoesOnUnchecked: the bound covers the read of the body as well
// as legion. A write whose body has not all arrived when the bound ends goes on unchecked, with one
// did-not-finish line that comes while the command still holds back the rest of its body; legion
// does not run, and GitHub is sent the body byte for byte, the bytes read before the bound in front
// of the rest.
func TestAWriteWhoseBodyOutlastsTheBoundGoesOnUnchecked(t *testing.T) {
	legion, seen := standInLegion(t, "exit 0")
	r, registry := newWriteCheckRig(t, legion, 500*time.Millisecond)
	head, rest := `{"body":"the first half `, `and the second"}`
	body, send := io.Pipe()
	t.Cleanup(func() { _ = send.CloseWithError(errors.New("the test ended")) })
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://"+boundHost+writePath, body)
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = int64(len(head + rest))
	request.Header.Set("Authorization", "Bearer "+workerPlaceholder)
	done := make(chan called, 1)
	go func() {
		answer, err := r.client(workerPlaceholder).Do(request)
		if err != nil {
			done <- called{err: err}
			return
		}
		defer answer.Body.Close()
		read, err := io.ReadAll(answer.Body)
		done <- called{answer: answer, body: string(read), err: err}
	}()
	if _, err := io.WriteString(send, head); err != nil {
		t.Fatalf("send the first half of the body: %v", err)
	}
	lines := r.logs.linesAtLeast(t, writeUncheckedMessage, 1)
	if why, _ := lines[0].fields["why"].(string); !strings.Contains(why, "did not arrive within") {
		t.Errorf("the did-not-finish line's why = %q; want it to say the body did not arrive within the bound", why)
	}
	if _, err := io.WriteString(send, rest); err != nil {
		t.Fatalf("send the rest of the body: %v", err)
	}
	_ = send.Close()
	got := testwait.Receive(t, "the write to be answered", done)
	if got.err != nil || got.answer.StatusCode != http.StatusCreated {
		t.Fatalf("the write answered %v %q (%v); want GitHub's 201", got.answer, got.body, got.err)
	}
	if sent := r.requests(); len(sent) != 1 || sent[0].Body != head+rest {
		t.Fatalf("GitHub was sent %+v; want the one write with its body whole", sent)
	}
	if _, ran := readSeen(t, seen, "args"); ran {
		t.Errorf("legion ran for a body that did not arrive within the bound")
	}
	if got := writeChecks(registry); len(got) != 1 || !strings.Contains(got[0], `answer="unchecked"`) {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want one unchecked check", got)
	}
}

// TestAnEmptyChunkedGitHubWriteKeepsItsTrailers: the check reads a chunked write's body to its end
// and puts it back as it came, its length still unknown, so an empty chunked write still carries
// its trailers to GitHub. An empty body gives the check nothing to read: legion does not run and
// nothing is counted.
func TestAnEmptyChunkedGitHubWriteKeepsItsTrailers(t *testing.T) {
	legion, seen := standInLegion(t, "exit 0")
	r, registry := newWriteCheckRig(t, legion, 2*time.Second)
	var mu sync.Mutex
	var notes []string
	r.answerWith(func(w http.ResponseWriter, req *http.Request, _ proxyrulestest.Request) bool {
		mu.Lock()
		notes = append(notes, req.Trailer.Get("X-Note"))
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		return true
	})
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://"+boundHost+writePath, io.NopCloser(strings.NewReader("")))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+workerPlaceholder)
	request.Trailer = http.Header{"X-Note": []string{"kept"}}
	request.ContentLength = -1
	request.TransferEncoding = []string{"chunked"}
	answer, err := r.client(workerPlaceholder).Do(request)
	if err != nil {
		t.Fatalf("the write through the proxy: %v", err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the empty chunked write answered %d; want GitHub's 201", answer.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notes) != 1 || notes[0] != "kept" {
		t.Errorf("GitHub read the trailer X-Note as %q; want the one write's \"kept\"", notes)
	}
	if _, ran := readSeen(t, seen, "args"); ran {
		t.Errorf("legion ran for an empty body")
	}
	if got := writeChecks(registry); len(got) != 0 {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want nothing counted for an empty body", got)
	}
}

// TestAGitHubDeleteIsCheckedByItsBody: a DELETE can carry a body - the contents API deletes a file
// with a commit message in one - so a DELETE whose body holds a token is refused 403
// LEAK_CHECK_REFUSED and GitHub is sent nothing. A DELETE with no body, the common one, has nothing
// to check: it reaches GitHub, legion does not run and nothing is counted.
func TestAGitHubDeleteIsCheckedByItsBody(t *testing.T) {
	legion, seen := standInLegion(t, refusingLegion)
	r, registry := newWriteCheckRig(t, legion, 2*time.Second)
	client := r.client(workerPlaceholder)
	if answer, text := r.do(client, http.MethodDelete, "https://"+boundHost+"/repos/acme/a/git/refs/heads/topic", "", "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusCreated {
		t.Fatalf("the DELETE with no body answered %d %q; want GitHub's answer", answer.StatusCode, text)
	}
	if _, ran := readSeen(t, seen, "args"); ran {
		t.Errorf("legion ran for a DELETE with no body")
	}
	if got := writeChecks(registry); len(got) != 0 {
		t.Errorf("broker_airlock_github_write_checks_total = %q; want nothing counted for a DELETE with no body", got)
	}
	body := `{"message":"remove the key ` + writeToken + `","sha":"0123abcd"}`
	answer, text := r.do(client, http.MethodDelete, "https://"+boundHost+"/repos/acme/a/contents/key.txt", body, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeLeakCheckRefused {
		t.Fatalf("the DELETE whose body holds a token answered %d %s %q; want 403 %s", answer.StatusCode, answer.Header.Get(codeHeader), text, codeLeakCheckRefused)
	}
	if sent := r.requests(); len(sent) != 1 || sent[0].Method != http.MethodDelete || sent[0].Body != "" {
		t.Errorf("GitHub was sent %+v; want the DELETE with no body alone", sent)
	}
	if stdin, _ := readSeen(t, seen, "stdin"); stdin != body {
		t.Errorf("legion read %q; want the DELETE's body %q", stdin, body)
	}
}
