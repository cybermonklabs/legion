package main

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

// stampKeys are the keys every line of the receiver's Log carries besides those of its kind.
var stampKeys = []string{"time", "severity", "message", "event", "program", "replica", "lifetime_id", "lifetime_start", "line"}

// eventLinesMarkEvery is the mark interval of the receiver's line build (main.eventMarkIntervalBuild;
// cmd/intake-receiver/BUILD.bazel declares the same build as intake_receiver_test_event_lines).
const eventLinesMarkEvery = 500 * time.Millisecond

// eventLinesBinary is that build.
func eventLinesBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-intake-receiver-event-lines", Flags: []string{
		"-ldflags", "-X main.eventMarkIntervalBuild=" + eventLinesMarkEvery.String(),
	}})
}

func TestTheReceiverWritesOneLineForEachSignedDelivery(t *testing.T) {
	t.Run("a delivery with each result and one with a bad signature", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		intaketest.MakeStores(t, testnats.Connect(t, url))
		process, public, observations := receiverProcessOf(t, eventLinesBinary(t), url, false)
		awaitCLIHealth(t, process, observations, "/readyz", 200)

		const hookURL = "https://hooks.example.test/receiver-lines"
		github := func(event, delivery, hook string, body []byte) *http.Request {
			return intaketest.GitHubRequest(t, public+"/webhook/github", event, delivery, body, map[string]string{"X-GitHub-Hook-ID": hook})
		}
		slack := func(body []byte) *http.Request {
			return intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
		}
		stored := []byte(`{"action":"opened","hook":{"config":{"url":"` + hookURL + `"}},"note":"lines-body-stored"}`)
		checkRun := []byte(`{"action":"completed","check_run":{"name":"lines-body-check-run"}}`)
		mention := []byte(`{"type":"event_callback","event_id":"Ev-lines-mention","event":{"type":"app_mention","text":"lines-body-mention"}}`)
		challenge := []byte(`{"type":"url_verification","challenge":"lines-body-challenge"}`)
		notAnObject := []byte(`["lines-body-not-an-object"]`)
		badSignature := github("issues", "lines-bad-signature", "700000666", []byte(`{"action":"edited","note":"lines-body-bad-signature"}`))
		badSignature.Header.Set("X-Hub-Signature-256", intaketest.GitHubSignature("not-the-webhook-secret", []byte(`{"action":"edited","note":"lines-body-bad-signature"}`)))

		require.Equal(t, 200, intaketest.Send(t, github("pull_request", "lines-stored", "700000001", stored)))
		require.Equal(t, 200, intaketest.Send(t, github("check_run", "lines-check-run", "700000002", checkRun)))
		require.Equal(t, 200, intaketest.Send(t, github("check_run", "lines-check-run", "700000002", checkRun)))
		require.Equal(t, 200, intaketest.Send(t, slack(mention)))
		require.Equal(t, 200, intaketest.Send(t, slack(challenge)))
		require.Equal(t, 400, intaketest.Send(t, slack(notAnObject)))
		require.Equal(t, 401, intaketest.Send(t, badSignature))
		// The Log marks every eventLinesMarkEvery, so a mark names the last line within one
		// interval of it; twenty intervals leave a loaded pod room to schedule the mark, its write
		// and this read, and a receiver that writes no mark fails here in seconds.
		if !testwait.Holds(testwait.Bounded(t, 20*eventLinesMarkEvery, testwait.Margin), testwait.Poll, func() bool {
			return aMarkNamesTheLastLine(process.Output.String())
		}) {
			t.Fatalf("no mark within %s of the receiver's last line names that line's number: %s", 20*eventLinesMarkEvery, process.Output.String())
		}
		process.Terminate(t)
		process.WaitExit(t, "the deliveries")

		lines := receiverLines(t, process)
		var webhooks []map[string]any
		for _, line := range lines {
			if line["event"] == "envoy.webhook" {
				require.ElementsMatch(t, append(slices.Clone(stampKeys), "route", "webhook_event", "action", "hook", "result", "body_bytes"), keysOf(line), "the keys of %v", line)
				webhooks = append(webhooks, map[string]any{
					"route": line["route"], "webhook_event": line["webhook_event"], "action": line["action"],
					"hook": line["hook"], "result": line["result"], "body_bytes": line["body_bytes"],
				})
			}
			text, err := json.Marshal(line)
			require.NoError(t, err)
			require.NotContains(t, string(text), "lines-body-", "a line holds a delivery's body")
			require.NotContains(t, string(text), hookURL, "a line holds a hook URL")
		}
		// The bad signature's delivery, hook 700000666, has no line among these.
		require.ElementsMatch(t, []map[string]any{
			{"route": "github", "webhook_event": "pull_request", "action": "opened", "hook": "700000001", "result": "stored", "body_bytes": float64(len(stored))},
			{"route": "github", "webhook_event": "check_run", "action": "completed", "hook": "700000002", "result": "stored", "body_bytes": float64(len(checkRun))},
			{"route": "github", "webhook_event": "check_run", "action": "completed", "hook": "700000002", "result": "duplicate", "body_bytes": float64(len(checkRun))},
			{"route": "slack", "webhook_event": "mention", "action": "", "hook": "", "result": "stored", "body_bytes": float64(len(mention))},
			{"route": "slack", "webhook_event": "message", "action": "", "hook": "", "result": "ignored", "body_bytes": float64(len(challenge))},
			{"route": "slack", "webhook_event": "message", "action": "", "hook": "", "result": "refused", "body_bytes": float64(len(notAnObject))},
		}, webhooks)
		requireOneLifetimeWithNoGap(t, lines)
	})

	// stores.Check refuses a start with a durable missing, so the receiver exits after its
	// CONSUMER.INFO answers 10014.
	t.Run("a CONSUMER.INFO of a missing durable", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		conn := testnats.Connect(t, url)
		intaketest.MakeStores(t, conn)
		js, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		require.NoError(t, js.DeleteConsumer(bus.IntakeDeliveriesStream, bus.IntakeGitHubDurable))
		process, _, _ := receiverProcess(t, url)
		process.WaitExit(t, "the missing durable's refusal")
		require.Equal(t, 1, process.Cmd.ProcessState.ExitCode(), process.Output.String())

		lines := receiverLines(t, process)
		var apiErrors []map[string]any
		for _, line := range lines {
			if line["event"] == "envoy.jetstream_api_error" {
				require.ElementsMatch(t, append(slices.Clone(stampKeys), "family", "code", "caller"), keysOf(line), "the keys of %v", line)
				apiErrors = append(apiErrors, map[string]any{"family": line["family"], "code": line["code"], "caller": line["caller"]})
			}
		}
		require.Equal(t, []map[string]any{{"family": "CONSUMER.INFO", "code": float64(10014), "caller": "Check"}}, apiErrors)
		requireOneLifetimeWithNoGap(t, lines)
	})
}

// receiverLines is each line of the receiver's Log in its output, which also holds the receiver's
// own log lines, each a JSON object with no event key.
func receiverLines(t *testing.T, process *cmdtest.Process) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, text := range strings.Split(strings.TrimSpace(process.Output.String()), "\n") {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &line), text)
		if _, ok := line["event"]; ok {
			lines = append(lines, line)
		}
	}
	return lines
}

// aMarkNamesTheLastLine says whether output's whole lines hold a mark whose last_line is the
// number of the receiver's last line that is no mark.
func aMarkNamesTheLastLine(output string) bool {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return false
	}
	var last float64
	var named []float64
	for _, text := range strings.Split(output[:end], "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(text), &line) != nil {
			continue
		}
		switch event, _ := line["event"].(string); event {
		case "":
		case "envoy.mark":
			if lastLine, ok := line["last_line"].(float64); ok {
				named = append(named, lastLine)
			}
		default:
			if number, ok := line["line"].(float64); ok {
				last = max(last, number)
			}
		}
	}
	return last > 0 && slices.Contains(named, last)
}

func keysOf(line map[string]any) []string {
	keys := make([]string, 0, len(line))
	for key := range line {
		keys = append(keys, key)
	}
	return keys
}

var lifetimeID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// requireOneLifetimeWithNoGap holds that lines carry the receiver's stamp, one lifetime's, and
// number 1 to their count, each once.
func requireOneLifetimeWithNoGap(t *testing.T, lines []map[string]any) {
	t.Helper()
	require.NotEmpty(t, lines, "the receiver wrote no line")
	host, err := os.Hostname()
	require.NoError(t, err)
	var numbers []int
	for _, line := range lines {
		require.Equal(t, "intake-receiver", line["program"], line)
		require.Equal(t, host, line["replica"], line)
		require.Equal(t, "INFO", line["severity"], line)
		require.Equal(t, line["event"], line["message"], line)
		require.Regexp(t, lifetimeID, line["lifetime_id"], line)
		require.Equal(t, lines[0]["lifetime_id"], line["lifetime_id"], line)
		require.Equal(t, lines[0]["lifetime_start"], line["lifetime_start"], line)
		_, err := time.Parse(time.RFC3339, line["lifetime_start"].(string))
		require.NoError(t, err, line)
		number, ok := line["line"].(float64)
		require.True(t, ok, line)
		numbers = append(numbers, int(number))
	}
	slices.Sort(numbers)
	for i, number := range numbers {
		require.Equal(t, i+1, number, "the line numbers %v have a gap or a repeat", numbers)
	}
}
