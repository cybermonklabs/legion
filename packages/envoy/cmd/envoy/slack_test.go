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
