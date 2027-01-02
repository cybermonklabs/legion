package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

const (
	logTextWords  = "words-of-a-message-that-no-line-holds"
	logTextNumber = "7316529480137.25"
	logTextRune   = "Ж"
)

func logTextMessage(topic string) contracts.Envelope {
	return listenerTestEnvelope(topic, "log-text-"+id.New())
}

func logTextUnreadable(topic, field string) []byte {
	return logTextUnreadableAs(id.New(), topic, field)
}

func logTextUnreadableAs(eventID, topic, field string) []byte {
	return fmt.Appendf(nil, `{"event_id":%q,"source":"agent","topic":%q,"payload_summary":%q,"payload":%q,%s}`,
		eventID, topic, logTextWords, logTextWords, field)
}

func captureLogs(t *testing.T) (*cmdtest.LockedBuffer, *eventlinetest.Lines) {
	t.Helper()
	defaults := &cmdtest.LockedBuffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(defaults, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return defaults, eventlinetest.Install(t, eventline.Listener, "log-text", time.Hour)
}

func requireNoLogText(t *testing.T, logs map[string]string) {
	t.Helper()
	for log, text := range logs {
		for line := range strings.Lines(text) {
			for _, mark := range []string{logTextWords, logTextNumber, logTextRune} {
				if strings.Contains(line, mark) {
					t.Errorf("the listener's %s holds %q of a message: %s", log, mark, line)
				}
			}
		}
	}
}

func requireReason(t *testing.T, line map[string]any, want string) {
	t.Helper()
	if reason, _ := line["error"].(string); !strings.HasSuffix(reason, want) || want == "" && reason != "" {
		t.Errorf("the error of the line %v says %q, want it to end with %q, or no error where that is empty", line, reason, want)
	}
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersWebhooksHoldsTheTextOfADelivery(t *testing.T) {
	const (
		delivery, redelivery = "log-text-delivery-1", "log-text-delivery-2"
		pullRequest          = "notifications.github.scrubbed-login-1.Hello-World.pr.2"
	)
	defaults, events := captureLogs(t)
	url := testnats.URL(t)
	client, bodies := connectWebhookBus(t, url, append(eventPublisherBounds(t), parttest.AnsweredRequests(t))...), bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	github := webhook.GitHubHandler(webhookSecret, "", "", client, noCI{}, bodies, webhook.WithBodies(true))
	deliver := func(handler http.Handler, request *http.Request) int {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}

	opened := string(bytes.ReplaceAll(recordedDelivery(t, "pull_request-opened"), []byte("Update the README with new information."), []byte(logTextWords)))
	if status := deliver(github, githubDelivery("pull_request", delivery, opened)); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a GitHub delivery was answered %d, want 200: %s", status, defaults.String())
	}
	stored, err := client.JS().GetLastMsg(bus.Stream, pullRequest)
	if err != nil {
		t.Fatalf("read the delivery's stored message: %v", err)
	}
	var next contracts.Envelope
	if err := json.Unmarshal(stored.Data, &next); err != nil || !strings.Contains(next.PayloadSummary, logTextWords) || next.SourceEventID != delivery {
		t.Fatalf("UNKNOWN: the delivery's stored message is %.600s (%v), want a summary with a mark and the delivery's own id", stored.Data, err)
	}
	next.SourceEventID, next.DedupeKey = redelivery, strings.Replace(next.DedupeKey, delivery, redelivery, 1)
	if _, err := client.JS().Publish(pullRequest, logTextUnreadable(pullRequest, `"issued_at":`+logTextNumber), natsgo.MsgId(bus.StoredMsgID(next))); err != nil {
		t.Fatalf("store the next delivery's unreadable copy: %v", err)
	}
	if status := deliver(github, githubDelivery("pull_request", redelivery, opened)); status == http.StatusOK || !strings.Contains(defaults.String(), "decode sequence") {
		t.Fatalf("UNKNOWN: a GitHub delivery whose stored copy does not decode was answered %d, want it failed for that copy: %s", status, defaults.String())
	}

	words := map[string]any{"text": logTextWords}
	for _, row := range []struct {
		event, recorded, delivery, line string
		mark                            func(body map[string]any)
	}{
		{"issue_comment", "issue_comment-created", "log-text-sender", "github sender login=<non-string login: map[string]interface {}> ",
			func(body map[string]any) { body["sender"].(map[string]any)["login"] = words }},
		{contracts.GithubCheckSuite, "check_suite-completed", "log-text-suite", "whose App cannot hold a head suite=not-a-number app_id=not-a-number ",
			func(body map[string]any) {
				suite := body["check_suite"].(map[string]any)
				suite["id"], suite["app"].(map[string]any)["id"] = words, logTextWords
			}},
		{"issue_comment", "issue_comment-created", "log-text-mention", `github mention detected delivery=\"log-text-mention\" `,
			func(body map[string]any) { body["comment"].(map[string]any)["body"] = "@legion " + logTextWords }},
	} {
		var body map[string]any
		if err := json.Unmarshal(recordedDelivery(t, row.recorded), &body); err != nil {
			t.Fatal(err)
		}
		row.mark(body)
		deliver(github, githubDelivery(row.event, row.delivery, string(mustJSON(t, body))))
		if !strings.Contains(defaults.String(), row.line) {
			t.Errorf("no line of the marked delivery %s holds %q: %s", row.delivery, row.line, defaults.String())
		}
	}

	slackBody := string(mustJSON(t, map[string]any{"type": "event_callback", "team_id": "TLOGTEXT", "event_id": "EvLogText", "event": map[string]any{
		"type": "app_mention", "channel": "CLOGTEXT", "user": "ULOGTEXT", "text": logTextWords, "ts": "2.0", "thread_ts": "1.0"}}))
	mention := func(publisher webhook.Publisher) int {
		return deliver(webhook.SlackHandler(webhookSecret, publisher, bodies, webhook.WithSlackAnswerClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))), slackDelivery(time.Now(), slackBody))
	}
	if status := mention(client); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a Slack message was answered %d, want 200: %s", status, defaults.String())
	}
	if stored, err := client.JS().GetLastMsg(bus.Stream, contracts.SlackThreadSubject("TLOGTEXT", "CLOGTEXT", "1.0", "mention")); err != nil || !strings.Contains(string(stored.Data), logTextWords) {
		t.Fatalf("UNKNOWN: the Slack message's stored copy is %v (%v), want one with a mark", stored, err)
	}
	closed := connectWebhookBus(t, url, parttest.AnsweredRequests(t))
	closed.Close()
	if status := mention(closed); status == http.StatusOK || !strings.Contains(defaults.String(), "slack publish failed") {
		t.Fatalf("UNKNOWN: a Slack message that the bus did not take was answered %d, want it failed with its line: %s", status, defaults.String())
	}
	requireNoLogText(t, map[string]string{"default logger": defaults.String(), "event lines": string(events.Bytes())})
}

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersCIRepairsHoldsTheTextOfAnAnswer(t *testing.T) {
	defaults, events := captureLogs(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug))
	_, uri := testnats.Start(t)
	client, repairTopic := connectWebhookBus(t, uri, parttest.AnsweredRequests(t)), contracts.GithubCIRepairSubject("acme", "widgets")
	repair := func(payload string) []byte {
		item := logTextMessage(repairTopic)
		item.Payload = payload
		return marshalListenerEnvelope(t, item)
	}
	read := func(kind, field string) []byte {
		return repair(`{"repair":true,"kind":"` + kind + `","repo":"acme/widgets","reason":"overdue",` + field + `}`)
	}
	commit := strings.Repeat("ab", 20)
	pastEveryFloat := `{"id":` + logTextNumber + `e999}`
	answers := []struct {
		data    []byte
		outcome eventline.AckOutcome
		error   string
		kind    any
		head    any
		object  any
	}{
		{logTextUnreadable(repairTopic, `"issued_at":`+logTextNumber), eventline.AckGiveUp, "is no int64", nil, nil, nil},
		{repair(logTextRune), eventline.AckGiveUp, "the JSON is malformed at byte 2", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"` + logTextWords + `"}`), eventline.AckGiveUp, "its repo names no owner", nil, nil, nil},
		{repair(`{"repair":true,"kind":"check_run","repo":"acme/widgets","reason":"` + logTextWords + `"}`), eventline.AckGiveUp, "it was read for no reason a repair has", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"read_at":"`+logTextWords+`"`), eventline.AckGiveUp, "the JSON holds a value that its field does not take", nil, nil, nil},
		{read(contracts.GithubCheckRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubWorkflowRun, `"body":`+pastEveryFloat), eventline.AckGiveUp, "is no float64", contracts.GithubWorkflowRun, nil, ""},
		{read(contracts.GithubStatusKind, `"body":{"statuses":[`+pastEveryFloat+`]}`), eventline.AckGiveUp, "is no float64", contracts.GithubStatusKind, nil, ""},
		{read(contracts.GithubCheckRun, `"body":{"head_sha":"abc","id":{"text":"`+logTextWords+`"}}`), eventline.AckAck, "", contracts.GithubCheckRun, nil, ""},
		{read(contracts.GithubLaneStartCoverKind, `"head_sha":"`+commit+`","object_name":"`+logTextWords+`","body":{}`), eventline.AckAck, "", contracts.GithubLaneStartCoverKind, commit, nil},
		{read(contracts.GithubStatusKind, `"head_sha":"`+logTextWords+`","object_name":"build"`), eventline.AckAck, "", contracts.GithubStatusKind, nil, "build"},
		{read(logTextWords, `"object_name":"`+logTextWords+`","body":{}`), eventline.AckAck, "", "unknown", nil, nil},
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	stopped := startCIRepairs(ctx, client, nil, "", logger.Slog())
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, "the listener to create its durable for the CI repairs", func(*natsgo.ConsumerInfo) bool { return true })
	last, want := uint64(0), map[float64]string{}
	for _, answer := range answers {
		ack, err := client.JS().Publish(repairTopic, answer.data)
		if err != nil {
			t.Fatalf("publish the CI repair answer %s: %v", answer.data, err)
		}
		last, want[float64(ack.Sequence)] = ack.Sequence, string(answer.outcome)
	}
	awaitDurable(t, client, bus.ListenerCIRepairsDurable, fmt.Sprintf("the durable to have acknowledged through %d", last), func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= last
	})
	cancel()
	testwait.Receive(t, "the repairs fold to stop", stopped)

	settled := map[float64]string{}
	for _, line := range linesOf(events.Entries(t), "envoy.durable_ack", nil) {
		settled[line["stream_seq"].(float64)] = line["outcome"].(string)
	}
	if !maps.Equal(settled, want) {
		t.Fatalf("UNKNOWN: the event lines settle the answers %v, want %v", settled, want)
	}
	for _, answer := range answers {
		var sent struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(answer.data, &sent); err != nil || sent.EventID == "" {
			t.Fatalf("read the event id of the CI repair answer %s: %v", answer.data, err)
		}
		lines := parttest.Lines(logs.String(), "listener ci repairs: acknowledged an answer unread", map[string]any{"topic": repairTopic, "event_id": sent.EventID})
		if len(lines) == 0 {
			t.Errorf("no line says that the CI repair answer %s was acknowledged unread and names its topic and its event: %s", answer.data, logs.String())
		}
		for _, line := range lines {
			requireReason(t, line, answer.error)
			for key, want := range map[string]any{"kind": answer.kind, "head_sha": answer.head, "object_name": answer.object} {
				if got, present := line[key]; got != want || present != (want != nil) {
					t.Errorf("the line of the CI repair answer %s gives the %s %#v (present: %t), want %#v", answer.data, key, got, present, want)
				}
			}
		}
	}
	if !strings.Contains(defaults.String(), "github ci check run skipped") {
		t.Fatalf("UNKNOWN: no line says that a check run without a usable id was left out: %s", defaults.String())
	}
	requireNoLogText(t, map[string]string{"own logger": logs.String(), "default logger": defaults.String(), "event lines": string(events.Bytes())})
}
