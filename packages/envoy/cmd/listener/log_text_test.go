package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

//nolint:paralleltest // logtest.SetDefault and eventlinetest.Install change the process.
func TestNoLineOfTheListenersWebhooksHoldsTheTextOfADelivery(t *testing.T) {
	const (
		delivery, redelivery = "log-text-delivery-1", "log-text-delivery-2"
		pullRequest          = "notifications.github.scrubbed-login-1.Hello-World.pr.2"
	)
	defaults, events := parttest.CaptureLogs(t)
	url := testnats.URL(t)
	client, bodies := parttest.ConnectOwning(t, url, append(eventPublisherBounds(t), parttest.AnsweredRequests(t))...), bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	github := webhook.GitHubHandler(parttest.WebhookSecret, "", "", client, noCI{}, bodies, webhook.WithBodies(true))
	deliver := func(handler http.Handler, request *http.Request) int {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code
	}

	opened := string(bytes.ReplaceAll(recordedDelivery(t, "pull_request-opened"), []byte("Update the README with new information."), []byte(parttest.LogTextWords)))
	if status := deliver(github, parttest.GitHubDelivery("pull_request", delivery, opened)); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a GitHub delivery was answered %d, want 200: %s", status, defaults.String())
	}
	stored, err := client.JS().GetLastMsg(bus.Stream, pullRequest)
	if err != nil {
		t.Fatalf("read the delivery's stored message: %v", err)
	}
	var next contracts.Envelope
	if err := json.Unmarshal(stored.Data, &next); err != nil || !strings.Contains(next.PayloadSummary, parttest.LogTextWords) || next.SourceEventID != delivery {
		t.Fatalf("UNKNOWN: the delivery's stored message is %.600s (%v), want a summary with a mark and the delivery's own id", stored.Data, err)
	}
	next.SourceEventID, next.DedupeKey = redelivery, strings.Replace(next.DedupeKey, delivery, redelivery, 1)
	if _, err := client.JS().Publish(pullRequest, parttest.LogTextUnreadable(pullRequest, `"issued_at":`+parttest.LogTextNumber), natsgo.MsgId(bus.StoredMsgID(next))); err != nil {
		t.Fatalf("store the next delivery's unreadable copy: %v", err)
	}
	if status := deliver(github, parttest.GitHubDelivery("pull_request", redelivery, opened)); status == http.StatusOK || !strings.Contains(defaults.String(), "decode sequence") {
		t.Fatalf("UNKNOWN: a GitHub delivery whose stored copy does not decode was answered %d, want it failed for that copy: %s", status, defaults.String())
	}

	words := map[string]any{"text": parttest.LogTextWords}
	for _, row := range []struct {
		event, recorded, delivery, line string
		mark                            func(body map[string]any)
	}{
		{"issue_comment", "issue_comment-created", "log-text-sender", "github sender login=<non-string login: map[string]interface {}> ",
			func(body map[string]any) { body["sender"].(map[string]any)["login"] = words }},
		{contracts.GithubCheckSuite, "check_suite-completed", "log-text-suite", "whose App cannot hold a head suite=not-a-number app_id=not-a-number ",
			func(body map[string]any) {
				suite := body["check_suite"].(map[string]any)
				suite["id"], suite["app"].(map[string]any)["id"] = words, parttest.LogTextWords
			}},
		{"issue_comment", "issue_comment-created", "log-text-mention", `github mention detected delivery=\"log-text-mention\" `,
			func(body map[string]any) {
				body["comment"].(map[string]any)["body"] = "@legion " + parttest.LogTextWords
			}},
	} {
		var body map[string]any
		if err := json.Unmarshal(recordedDelivery(t, row.recorded), &body); err != nil {
			t.Fatal(err)
		}
		row.mark(body)
		deliver(github, parttest.GitHubDelivery(row.event, row.delivery, string(mustJSON(t, body))))
		if !strings.Contains(defaults.String(), row.line) {
			t.Errorf("no line of the marked delivery %s holds %q: %s", row.delivery, row.line, defaults.String())
		}
	}

	slackBody := string(mustJSON(t, map[string]any{"type": "event_callback", "team_id": "TLOGTEXT", "event_id": "EvLogText", "event": map[string]any{
		"type": "app_mention", "channel": "CLOGTEXT", "user": "ULOGTEXT", "text": parttest.LogTextWords, "ts": "2.0", "thread_ts": "1.0"}}))
	mention := func(publisher webhook.Publisher) int {
		return deliver(webhook.SlackHandler(parttest.WebhookSecret, publisher, bodies, webhook.WithSlackAnswerClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))), slackDelivery(time.Now(), slackBody))
	}
	if status := mention(client); status != http.StatusOK {
		t.Fatalf("UNKNOWN: a Slack message was answered %d, want 200: %s", status, defaults.String())
	}
	if stored, err := client.JS().GetLastMsg(bus.Stream, contracts.SlackThreadSubject("TLOGTEXT", "CLOGTEXT", "1.0", "mention")); err != nil || !strings.Contains(string(stored.Data), parttest.LogTextWords) {
		t.Fatalf("UNKNOWN: the Slack message's stored copy is %v (%v), want one with a mark", stored, err)
	}
	closed := parttest.ConnectOwning(t, url, parttest.AnsweredRequests(t))
	closed.Close()
	if status := mention(closed); status == http.StatusOK || !strings.Contains(defaults.String(), "slack publish failed") {
		t.Fatalf("UNKNOWN: a Slack message that the bus did not take was answered %d, want it failed with its line: %s", status, defaults.String())
	}
	parttest.RequireNoLogText(t, map[string]string{"default logger": defaults.String(), "event lines": string(events.Bytes())})
}
