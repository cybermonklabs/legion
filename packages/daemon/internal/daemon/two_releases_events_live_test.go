//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const twoReleasesEventsCheck = "tr-events"

const twoReleasesEventsDriver = "scripts/e2e/two-releases-events.ts"

var twoReleasesEventsRecorded = regexp.MustCompile(`Recorded (\S+) for check (\S+) of (\S+) at ([0-9a-f]{40}), .*? Result ([0-9a-f-]{36})\.`)

const (
	twoReleasesEventsReady = 20 * time.Second
	twoReleasesEventsWait  = 30 * time.Second
)

type twoReleasesEventsLine struct {
	Kind     string          `json:"kind"`
	Subject  string          `json:"subject"`
	State    *string         `json:"state"`
	Skip     bool            `json:"skip"`
	Card     string          `json:"card"`
	Shown    json.RawMessage `json:"shown"`
	Topic    string          `json:"topic"`
	Topics   []string        `json:"topics"`
	Delivery json.RawMessage `json:"delivery"`
	Plugin   string          `json:"plugin"`
	Reason   string          `json:"reason"`
	Message  string          `json:"message"`
}

type twoReleasesEventsShown struct {
	Envoy struct {
		Dispatch struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		} `json:"dispatch"`
	} `json:"envoy"`
}

func twoReleasesEvents(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Fatalf("%s names no broker for Dispatch and the listener", liveNATSURLEnv)
	}
	root := liveCLICheckout(t)
	proof := &liveProof{t: t}
	var board *handoffDispatch
	var listener *testenvoy.Listener
	proof.check("events-services", func() {
		options := scratchDispatchOptions{root: root, natsURL: natsURL}
		if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
			options.log = evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "dispatch.log"))
		}
		board = &handoffDispatch{scratchDispatch: startScratchDispatchOn(t, options), client: &http.Client{Timeout: 10 * time.Second}}
		testbuild.ProvisionFixtureBuckets(t, natsURL)
		listener = testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), natsURL, testenvoy.Options{MachineID: "two-releases-events"})
		fmt.Printf("   Dispatch %s and the listener %s on %s\n", board.base, listener.BaseURL(), natsURL)
	})

	project := "TR" + randomSuffix(t)[:6]
	var key string
	pull := handoffRecordsPull{}
	proof.check("events-issue", func() {
		board.user(http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Two releases events"}, http.StatusCreated, nil)
		var created struct {
			Key string `json:"key"`
		}
		board.user(http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": "Two releases events", "repo": liveRepo, "force": true}, http.StatusCreated, &created)
		if created.Key == "" {
			t.Fatalf("Dispatch created the issue of project %s with no key", project)
		}
		key = created.Key
		board.approveTesterCheck(key, twoReleasesEventsCheck)
		number, err := strconv.ParseInt(randomSuffix(t)[:5], 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		pull = handoffRecordsPull{number: int(number) + 1, branch: claim.IssueBranch(key),
			head: headCommit(key, "events head"), base: headCommit(key, "events base")}
		fmt.Printf("   %s with the approved before_merge check %s; its pull request #%d will stand at %s\n",
			key, twoReleasesEventsCheck, pull.number, pull.head)
	})

	session := "ses_trevents" + strings.ToLower(randomSuffix(t))
	var lines <-chan twoReleasesEventsLine
	proof.check("events-earlier-follow", func() {
		var ready twoReleasesEventsLine
		lines, ready = r.eventsDriver(root, listener, natsURL, session, key)
		fmt.Printf("   %s (%s) follows %s through the listener's consumer: %s\n", session, ready.Plugin, ready.Topic, ready.Delivery)
	})

	var result string
	proof.check("events-earlier-result", func() {
		board.seedCheckPull(t.Context(), project, key, pull)
		result = r.eventsResult(board, session, key, pull.head)
		fmt.Printf("   the earlier CLI as %s recorded pass for %s of %s at %s: result %s\n", session, twoReleasesEventsCheck, key, pull.head, result)
	})

	var shown twoReleasesEventsLine
	proof.check("events-check-state", func() {
		shown = r.eventsCard(lines, pull.head)
	})

	proof.check("events-earlier-card", func() {
		var card twoReleasesEventsShown
		if err := json.Unmarshal(shown.Shown, &card); err != nil {
			t.Fatalf("decode the earlier plugin's card of check.state_changed at %s: %v: %s", pull.head, err, shown.Card)
		}
		payload := card.Envoy.Dispatch.Payload
		issue, head, state := payload["issue"], payload["head"], payload["state"]
		results, _ := payload["results"].([]any)
		if issue != key || head != pull.head || state != "yes" || !slices.Contains(results, any(result)) {
			t.Fatalf("the earlier plugin's card of check.state_changed shows issue %s, head %s, state %s and results %s, want issue %s, head %s, state yes and the result %s the earlier CLI recorded: %s",
				shownValue(issue), shownValue(head), shownValue(state), shownValue(payload["results"]), key, pull.head, result, shown.Card)
		}
		check, hasChecks := payload["check"], payload["checks"] != nil
		if card.Envoy.Dispatch.Type != "check.state_changed" || check != twoReleasesEventsCheck || hasChecks ||
			!strings.Contains(shown.Card, twoReleasesEventsCheck) {
			t.Fatalf("the earlier plugin's card of check.state_changed at %s shows check %s and checks %s, want check %q by its key and no checks list: %s",
				pull.head, shownValue(check), shownValue(payload["checks"]), twoReleasesEventsCheck, shown.Card)
		}
		r.record(twoReleasesOp{ID: "envoy-check-state-changed", Daemon: "", Outcome: "ok", Detail: fmt.Sprintf("result %s: card %q", result, shown.Card)})
	})
}

func (r *twoReleasesRun) eventsResult(board *handoffDispatch, session, issue, head string) string {
	t := r.t
	t.Helper()
	args := []string{"result", "--issue", issue, "--check", twoReleasesEventsCheck, "--verdict", "pass", "--commit", head,
		"--surface", "cli", "--run", "check implementation", "--observed", "The implementation passes its independent check.",
		"--negative-control", "A broken implementation fails the check."}
	state := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), r.bun, filepath.Join(r.client(), "packages/envoy-client/bin/dispatch.ts"))
	cmd.Args = append(cmd.Args, args...)
	cmd.Dir = state
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + state, "TMPDIR=" + state, "NO_COLOR=1", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_URL=" + board.base, "DISPATCH_TOKEN=" + board.token, "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + session, "DISPATCH_STATE_DIR=" + state}
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	printed := strings.TrimSpace(stdout.String())
	recorded := twoReleasesEventsRecorded.FindStringSubmatch(printed)
	outcome := "ok"
	switch {
	case err != nil:
		outcome = "error " + err.Error()
	case recorded == nil || recorded[1] != "pass" || recorded[2] != twoReleasesEventsCheck || recorded[3] != issue || recorded[4] != head:
		outcome = "error unconfirmed"
	}
	r.record(twoReleasesOp{ID: "dispatch-check-result", Daemon: "", Outcome: outcome, Detail: printed})
	if outcome != "ok" {
		t.Fatalf("the earlier CLI's `dispatch %s` as %s: %s, want it to confirm pass for check %s of %s at %s; stdout %q, stderr %q",
			strings.Join(args, " "), session, outcome, twoReleasesEventsCheck, issue, head, printed, stderr.String())
	}
	return recorded[5]
}

func shownValue(value any) string {
	if value == nil {
		return "(none)"
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

func (r *twoReleasesRun) eventsDriver(root string, listener *testenvoy.Listener, natsURL, session, issue string) (<-chan twoReleasesEventsLine, twoReleasesEventsLine) {
	t := r.t
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"root": r.client(), "listener": listener.BaseURL(), "token": listener.Token(), "nats": natsURL,
		"session": session, "issue": issue, "directory": t.TempDir(),
		"seconds": int((twoReleasesEventsReady + twoReleasesEventsWait).Seconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), r.bun, filepath.Join(root, twoReleasesEventsDriver))
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "NO_COLOR=1",
		"TWO_RELEASES_EVENTS_REQUEST=" + string(request)}
	cmd.WaitDelay = time.Second
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start bun %s: %v", twoReleasesEventsDriver, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("bun %s printed on stderr:\n%s", twoReleasesEventsDriver, stderr.String())
		}
	})
	lines := make(chan twoReleasesEventsLine, 16)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for scanner.Scan() {
			var line twoReleasesEventsLine
			if json.Unmarshal(scanner.Bytes(), &line) != nil {
				line = twoReleasesEventsLine{Kind: "unreadable", Message: scanner.Text()}
			}
			lines <- line
		}
	}()
	deadline := time.After(twoReleasesEventsReady)
	for {
		select {
		case line, open := <-lines:
			switch {
			case !open:
				t.Fatalf("bun %s ended before the listener registered %s: %s", twoReleasesEventsDriver, session, stderr.String())
			case line.Kind == "ready":
				if !strings.Contains(string(line.Delivery), `"mode":"consumer"`) {
					t.Fatalf("the listener registered %s with delivery %s, want a consumer", session, line.Delivery)
				}
				return lines, line
			case line.Kind == "dropped":
				t.Fatalf("the listener refused %v for %s: %s", line.Topics, session, line.Reason)
			}
		case <-deadline:
			t.Fatalf("bun %s did not register %s with the listener within %s: %s", twoReleasesEventsDriver, session, twoReleasesEventsReady, stderr.String())
		}
	}
}

func (r *twoReleasesRun) eventsCard(lines <-chan twoReleasesEventsLine, head string) twoReleasesEventsLine {
	t := r.t
	t.Helper()
	deadline := time.After(twoReleasesEventsWait)
	var seen []string
	for {
		select {
		case line, open := <-lines:
			if !open {
				t.Fatalf("bun %s ended with no check.state_changed of state yes at %s; it saw %v", twoReleasesEventsDriver, head, seen)
			}
			state := "(none)"
			if line.State != nil {
				state = *line.State
			}
			seen = append(seen, line.Kind+" "+state)
			switch {
			case line.Kind == "card" && state == "yes" && line.Skip:
				t.Fatalf("the earlier plugin skipped the check.state_changed of state yes at %s on %s", head, line.Subject)
			case line.Kind == "card" && state == "yes":
				fmt.Printf("   the listener delivered check.state_changed on %s; the earlier plugin's card:\n%s\n", line.Subject, line.Card)
				return line
			case line.Kind == "timeout":
				t.Fatalf("no check.state_changed of state yes at %s reached the earlier plugin; it saw %v", head, seen)
			}
		case <-deadline:
			t.Fatalf("no check.state_changed of state yes at %s reached the earlier plugin within %s; it saw %v", head, twoReleasesEventsWait, seen)
		}
	}
}
