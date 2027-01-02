package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func TestSlackScripts(t *testing.T) {
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Dir:   filepath.Join("testdata", "slack"),
				Cmds:  map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
				Setup: fakeBrokerSetup,
			})
		})
	}
}

func fakeBrokerSetup(env *testscript.Env) error {
	bin := filepath.Join(env.WorkDir, "broker")
	if err := os.Mkdir(bin, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(slackposttest.BrokerScript), 0o755); err != nil {
		return err
	}
	env.Setenv("PATH", bin+":/usr/bin:/bin")
	env.Setenv("FAKE_ARGS", filepath.Join(env.WorkDir, "args"))
	return nil
}

type failedPosterOutput struct{}

func (failedPosterOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestSlackPosterSendsTheCommandUserAgentAndReportsAWriteFailure(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+r.UserAgent())
		mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"ok":true,"channel":{"is_im":false,"is_mpim":false}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"ts":"12.34"}`)
	}))
	defer slack.Close()

	t.Setenv("SLACK_POST_BOT_TOKEN", "fixture-token")
	program := newProgram(migration)
	program.Root.Version = "7.8.9"
	program.Root.SetIn(strings.NewReader(fmt.Sprintf(`{"api":%q,"channel":"C98765432","text":"hello"}`, slack.URL)))
	program.Root.SetOut(failedPosterOutput{})
	var stderr bytes.Buffer
	program.Root.SetErr(&stderr)

	if exit := program.Run(t.Context(), []string{"slack-poster", "serve"}); exit != 1 || !strings.Contains(stderr.String(), io.ErrClosedPipe.Error()) {
		t.Errorf("exit %d, stderr %q, want exit 1 and the write error", exit, stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(requests, "\n"); got != "GET /conversations.info envoy/7.8.9 (slack-poster serve)\nPOST /chat.postMessage envoy/7.8.9 (slack-poster serve)" {
		t.Errorf("requests %q, want both Slack requests with the poster's User-Agent", got)
	}
}

func processArguments(pid int) []string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func descendants(t *testing.T, root int) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("UNKNOWN: /proc is unreadable (%v)", err)
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 2 {
			continue
		}
		if parent, err := strconv.Atoi(fields[1]); err == nil {
			children[parent] = append(children[parent], pid)
		}
	}
	var out []int
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		for _, child := range children[queue[0]] {
			out = append(out, child)
			queue = append(queue, child)
		}
	}
	return out
}

type heldPost struct {
	exit           int
	stdout, stderr string
	processes      []string
	poster         bool
	leaks          []string
	readsAtPost    int32
	slack          *slackposttest.Slack
}

func sendWithAHeldPost(t *testing.T, envoy, brokerScript string) heldPost {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var heldOnce, releaseOnce sync.Once
	var reads, readsAtPost atomic.Int32
	slack := slackposttest.NewSlack(t, func(string) slackposttest.Answer {
		heldOnce.Do(func() {
			readsAtPost.Store(reads.Load())
			close(held)
		})
		<-release
		return slackposttest.Posted()
	}, func(string) slackposttest.Answer {
		reads.Add(1)
		return slackposttest.ChannelInfo()
	})
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)

	broker := slackposttest.NewBroker(t)
	if err := os.WriteFile(filepath.Join(broker.Dir, "agent-secrets"), []byte(brokerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	envCommand, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	if err := os.Symlink(envCommand, filepath.Join(tools, "env")); err != nil {
		t.Fatal(err)
	}
	path := broker.Dir + string(os.PathListSeparator) + tools
	for _, dir := range filepath.SplitList(path) {
		if _, err := os.Stat(filepath.Join(dir, "bun")); err == nil {
			t.Fatalf("the PATH %s holds bun in %s; want one with none", path, dir)
		}
	}
	cmd := exec.CommandContext(t.Context(), envoy, "slack", "message", "send", "--channel", "C00000000", "--thread-ts", "1700000000.000100", "--message", "Filed as ACME-12.")
	cmd.Env = []string{"PATH=" + path, "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "FAKE_ARGS=" + broker.Args, "FAKE_BROKER=granted",
		"SLACK_POST_SECRET_NAME=" + slackposttest.SecretName, "SLACK_POST_API_URL=" + slack.URL}
	var stdout, stderr cmdtest.LockedBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-held:
	case <-done:
		t.Fatalf("envoy slack message send exited %d before Slack got the post; stderr:\n%s", cmd.ProcessState.ExitCode(), stderr.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("Slack got no post within 20 s; stderr:\n%s", stderr.String())
	}
	run := heldPost{slack: slack, readsAtPost: readsAtPost.Load()}
	for _, pid := range append([]int{cmd.Process.Pid}, descendants(t, cmd.Process.Pid)...) {
		arguments := processArguments(pid)
		if arguments == nil {
			continue
		}
		run.processes = append(run.processes, fmt.Sprintf("%d %q", pid, arguments))
		if pid != cmd.Process.Pid && slices.Equal(arguments[1:], []string{"slack-poster", "serve"}) {
			run.poster = true
		}
		if slices.ContainsFunc(arguments, func(argument string) bool { return strings.Contains(argument, slackposttest.Token) }) {
			run.leaks = append(run.leaks, fmt.Sprintf("%d %q", pid, arguments))
		}
	}
	releaseAll()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("envoy slack message send did not exit within 20 s of Slack's answer; stderr:\n%s", stderr.String())
	}
	run.exit, run.stdout, run.stderr = cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	if !run.poster {
		t.Fatalf("UNKNOWN: no live process under envoy slack message send ran slack-poster serve while Slack held the post, so no poster's argument list was read; processes: %q", run.processes)
	}
	return run
}

func TestSlackMessageSendKeepsTheTokenOutOfTheLivePostersArguments(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skipf("UNKNOWN: the poster's argument list is read from /proc, which %s has not", runtime.GOOS)
	}
	if _, err := os.ReadFile("/proc/self/stat"); err != nil {
		t.Fatalf("UNKNOWN: /proc/self/stat is unreadable (%v), so no argument list can be read", err)
	}
	envoy := cmdtest.Build(t, "envoy")

	t.Run("the broker's exec form", func(t *testing.T) {
		run := sendWithAHeldPost(t, envoy, slackposttest.BrokerScript)
		if len(run.leaks) != 0 {
			t.Errorf("the token is in the argument list of %q", run.leaks)
		}
		if run.exit != 0 || strings.Contains(run.stdout, slackposttest.Token) || strings.Contains(run.stderr, slackposttest.Token) {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 0 and no token in either", run.exit, run.stdout, run.stderr)
		}
		reads, calls := run.slack.Reads(), run.slack.Calls()
		if len(reads) != 1 || reads[0].Channel != "C00000000" || run.readsAtPost != 1 || len(calls) != 1 {
			t.Fatalf("Slack got %d conversations.info reads (%d before the post) and %d chat.postMessage calls; want the channel's read and then one post", len(reads), run.readsAtPost, len(calls))
		}
		var body struct {
			Channel  string `json:"channel"`
			ThreadTS string `json:"thread_ts"`
		}
		if err := json.Unmarshal(calls[0].Body, &body); err != nil || body.Channel != "C00000000" || body.ThreadTS != "1700000000.000100" {
			t.Errorf("the post %s (%v); want it in channel C00000000, thread 1700000000.000100, which --thread-ts names", calls[0].Body, err)
		}
	})

	t.Run("control: a broker that gives the token as the poster's first argument", func(t *testing.T) {
		final := `exec env -u "$name" "$variable=` + slackposttest.Token + `" "$@"` + "\n"
		if !strings.HasSuffix(slackposttest.BrokerScript, final) {
			t.Fatalf("UNKNOWN: the fake broker does not end with %q, so the control cannot change its exec form", final)
		}
		leaky := strings.TrimSuffix(slackposttest.BrokerScript, final) +
			`exec env -u "$name" "$variable=` + slackposttest.Token + `" /bin/bash -c 'exec -a "$0" "$@"' "` + slackposttest.Token + `" "$@"` + "\n"
		if run := sendWithAHeldPost(t, envoy, leaky); len(run.leaks) == 0 {
			t.Errorf("control: the read of the live processes %q found no token", run.processes)
		}
	})
}

type slackSend struct {
	exit           int
	stdout, stderr string
	elapsed        time.Duration
	broker         *slackposttest.Broker
	slack          *slackposttest.Slack
}

func sendThroughFakes(t *testing.T, envoy, mode, stdin string, args ...string) slackSend {
	t.Helper()
	run := slackSend{broker: slackposttest.NewBroker(t), slack: slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)}
	cmd := exec.CommandContext(t.Context(), envoy, append([]string{"slack", "message", "send"}, args...)...)
	cmd.Env = append(run.broker.Env(mode, run.slack.URL), "HOME="+t.TempDir(), "TMPDIR="+t.TempDir(), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	run.elapsed = time.Since(start)
	if cmd.ProcessState == nil {
		t.Fatalf("envoy slack message send did not run: %v", err)
	}
	run.exit, run.stdout, run.stderr = cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	return run
}

// The limit and its words are today's slack_post: capture today-captures-r5/04-slack-post.json #13
// refuses a text of 4001 characters, before the broker and Slack, with the problem "text is 1
// characters over the 4000-character limit (4001/4000)"; here the flag that held the text is the
// path. A character is a UTF-16 code unit, the length JavaScript gives the string today's schema
// reads, so 2000 emoji are 4000 characters. Each refusal is compared whole, clikit's "- Allowed
// flags:" line included, as literal text, so that a change in clikit's words fails here too. The
// "- Example:" line is the leaf's own declared example, so only its form is checked.
func TestSlackMessageSendRefusesATextOverFourThousandCharactersBeforeTheBroker(t *testing.T) {
	envoy := cmdtest.Build(t, "envoy")
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	over, emojiOver := strings.Repeat("x", 4001), strings.Repeat("\U0001F600", 2000)+"x"
	example := regexp.MustCompile(`\A- Example: envoy slack message send [^\n]+\n\z`)
	const (
		byMessage = "envoy slack message send was not called: 1 problem\n" +
			"- --message is 1 characters over the 4000-character limit (4001/4000)\n" +
			"- Allowed flags: --channel, --fields, --help, --json, --message, --message-file, --thread-ts\n"
		byFile = "envoy slack message send was not called: 1 problem\n" +
			"- --message-file is 1 characters over the 4000-character limit (4001/4000)\n" +
			"- Allowed flags: --channel, --fields, --help, --json, --message, --message-file, --thread-ts\n"
	)
	for _, tc := range []struct {
		name, stdin, stderr string
		args                []string
	}{
		{"--message", "", byMessage, []string{"--message", over}},
		{"--message-file PATH", "", byFile, []string{"--message-file", file("over.txt", over)}},
		{"--message-file -", over, byFile, []string{"--message-file", "-"}},
		{"4001 characters in 2001 code points", "", byFile, []string{"--message-file", file("emoji-over.txt", emojiOver)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := sendThroughFakes(t, envoy, "granted", tc.stdin, append([]string{"--channel", "C00000000"}, tc.args...)...)
			rest, whole := strings.CutPrefix(run.stderr, tc.stderr)
			if run.exit != 2 || run.stdout != "" || !whole || !example.MatchString(rest) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no stdout and stderr %q, then one line %q", run.exit, run.stdout, run.stderr, tc.stderr, example)
			}
			if calls, reads, posts := run.broker.Calls(t), run.slack.Reads(), run.slack.Calls(); len(calls) != 0 || len(reads) != 0 || len(posts) != 0 {
				t.Errorf("agent-secrets ran %d times and Slack got %d reads and %d posts; want none", len(calls), len(reads), len(posts))
			}
		})
	}
	for _, tc := range []struct{ name, text string }{
		{"4000 characters", strings.Repeat("x", 4000)},
		{"2000 emoji", strings.Repeat("\U0001F600", 2000)},
	} {
		t.Run(tc.name+" post", func(t *testing.T) {
			run := sendThroughFakes(t, envoy, "granted", "", "--channel", "C00000000", "--message-file", file(tc.name+".txt", tc.text))
			if run.exit != 0 || run.stderr != "" {
				t.Fatalf("exit %d, stderr %q; want exit 0 and an empty stderr", run.exit, run.stderr)
			}
			posts := run.slack.Calls()
			var body struct {
				Text string `json:"text"`
			}
			if len(posts) != 1 || json.Unmarshal(posts[0].Body, &body) != nil || body.Text != tc.text {
				t.Errorf("Slack got %d posts; want one that holds the whole text", len(posts))
			}
		})
	}
}

// The words and the 30 s are today's slack-post.ts (ae66beb1fd56): POST_TIMEOUT_MS = 30_000 (line
// 15), and a poster killed at that time gives line 429 before the broker's release line and line 432
// after it. The first posted nothing (exit 1); the second may have posted (exit 75), and envoyops
// adds its line for a post that may have landed after it. The fake broker's retry-timeout mode logs
// one retry line and never releases; timeout-after-inject logs the release line and never runs the
// poster.
func TestSlackMessageSendStopsWaitingAfterThirtySeconds(t *testing.T) {
	t.Parallel()
	envoy := cmdtest.Build(t, "envoy")
	body := filepath.Join(t.TempDir(), "body.txt")
	if err := os.WriteFile(body, []byte("Filed as ACME-12."), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode, stderr string
		exit               int
	}{
		{"the broker releases nothing", "retry-timeout", `BROKER_TIMEOUT: the secrets broker did not release ACME_SLACK_BOT_TOKEN within 30 s (2026/12/21 11:36:20 WARN retrying after HTTP 503 POLICY_STALE operation="request a grant" retry=1 wait=1s); nothing was posted` + "\nApplied: no\n", 1},
		{"the poster gives no answer after the release", "timeout-after-inject", "POSTER_TIMEOUT: slack_post got no answer within 30 s: the message may have been posted, and posting it again may post it twice\nApplied: unknown\nThe post may have landed, and posting again may post it twice. Look in the channel before you post again.\n", 75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := sendThroughFakes(t, envoy, tc.mode, "", "--channel", "C00000000", "--message-file", body)
			if run.exit != tc.exit || run.stdout != "" || run.stderr != tc.stderr {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, no stdout and stderr exactly %q", run.exit, run.stdout, run.stderr, tc.exit, tc.stderr)
			}
			if run.elapsed < 30*time.Second || run.elapsed > 45*time.Second {
				t.Errorf("the command ended after %s; want the 30 s wait and no more than 45 s", run.elapsed)
			}
			if calls, reads, posts := run.broker.Calls(t), run.slack.Reads(), run.slack.Calls(); len(calls) != 1 || len(reads) != 0 || len(posts) != 0 {
				t.Errorf("agent-secrets ran %d times and Slack got %d reads and %d posts; want one broker call and no Slack request", len(calls), len(reads), len(posts))
			}
		})
	}
}
