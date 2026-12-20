package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const labelBoundWarning = "envoy metric label values counted as other"

// labelBlocks is the samples of metric that body serves, summed by the label text before cut: the
// counts of each tuple of the metric's bounded labels.
func labelBlocks(t *testing.T, body, metric, cut string) map[string]float64 {
	t.Helper()
	blocks := map[string]float64{}
	for labels, value := range seriesOf(t, body, metric) {
		block, _, _ := strings.Cut(labels, cut)
		blocks[block] += value
	}
	return blocks
}

func deliveryCell(route, event, hook, action string) string {
	return fmt.Sprintf("route=%q,event=%q,hook=%q,action=%q", route, event, hook, action)
}

func registrationPair(plugin, version string) string {
	return fmt.Sprintf("plugin=%q,plugin_version=%q", plugin, version)
}

// blockChanges is each block whose count differs from before to after, other than want's change,
// written as block: got, want.
func blockChanges(before, after, want map[string]float64) []string {
	var wrong []string
	for _, block := range slices.Sorted(maps.Keys(after)) {
		if got := after[block] - before[block]; got != want[block] {
			wrong = append(wrong, fmt.Sprintf("%s: %v, want %v", block, got, want[block]))
		}
	}
	for _, block := range slices.Sorted(maps.Keys(want)) {
		if _, served := after[block]; !served {
			wrong = append(wrong, fmt.Sprintf("%s: not served, want %v", block, want[block]))
		}
	}
	return wrong
}

func TestALiveListenerHoldsEachClientChosenLabelToItsBound(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	const secret = "label-bound-test-secret"
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "label-bounds",
		"ENVOY_WEBHOOKS=github,slack", "ENVOY_GITHUB_WEBHOOK_SECRET="+secret,
		"ENVOY_SLACK_SIGNING_SECRET="+secret, "ENVOY_REVIEWER_APP_ID=1")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)
	transport := &http.Transport{}
	client := &http.Client{Transport: transport}
	t.Cleanup(transport.CloseIdleConnections)
	send := func(path, body string, headers map[string]string) (int, string) {
		t.Helper()
		req := listenerRequest(t, ctx, listener.port, http.MethodPost, path, body)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return response.StatusCode, string(answer)
	}
	sendOK := func(path, body string, headers map[string]string) {
		t.Helper()
		if code, answer := send(path, body, headers); code != http.StatusOK {
			t.Fatalf("POST %s answered %d %q", path, code, answer)
		}
	}
	ping := `{"zen":"test"}`
	issue := `{"action":"opened","issue":{"number":43,"title":"a label bound","user":{"login":"octocat"}},"sender":{"login":"octocat","type":"User"},"repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`
	// A delivery counts whatever its route answers, so only a failure of the route itself fails
	// the step.
	github := func(event, hook, body string) {
		t.Helper()
		if code, answer := send("/webhook/github", body, map[string]string{"X-GitHub-Delivery": "label-bounds-replay", "X-GitHub-Event": event, "X-GitHub-Hook-ID": hook, "X-Hub-Signature-256": "sha256=" + hmacHex(secret, body)}); code >= http.StatusInternalServerError {
			t.Fatalf("event %q hook %q answered %d %q", event, hook, code, answer)
		}
	}
	slack := func(body string) {
		sendOK("/webhook/slack", body, slackHeaders(secret, time.Now(), []byte(body)))
	}
	register := func(session, plugin, version string) {
		body, err := json.Marshal(map[string]any{"session_id": session, "self_subscribed": true, "topics": []string{}, "plugin": plugin, "plugin_version": version, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
		if err != nil {
			t.Fatal(err)
		}
		sendOK("/v1/interests/subscribe", string(body), nil)
	}
	warnings := func() (webhook, plugin int) {
		for line := range strings.Lines(listener.Output.String()) {
			if !strings.Contains(line, labelBoundWarning) {
				continue
			}
			if strings.Contains(line, "metric=envoy_webhook_deliveries_total ") {
				webhook++
			} else {
				plugin++
			}
		}
		return webhook, plugin
	}
	type reading struct{ deliveries, registrations map[string]float64 }
	read := func() reading {
		body := processMetrics(listener.port)(t)
		return reading{labelBlocks(t, body, "envoy_webhook_deliveries_total", ",result="), labelBlocks(t, body, "envoy_registrations_total", ",resume=")}
	}
	// step acts and then requires exactly the delivery and registration counts it names to change,
	// by the amounts it names, and each table's WARNs so far.
	step := func(name string, act func(), deliveries, registrations map[string]float64, webhookWarns, pluginWarns int) {
		t.Helper()
		before := read()
		act()
		after := read()
		if wrong := blockChanges(before.deliveries, after.deliveries, deliveries); len(wrong) > 0 {
			t.Errorf("%s: deliveries changed %v", name, wrong)
		}
		if wrong := blockChanges(before.registrations, after.registrations, registrations); len(wrong) > 0 {
			t.Errorf("%s: registrations changed %v", name, wrong)
		}
		waitBindingFact(t, name+": each table's WARNs", func() (string, bool) {
			webhook, plugin := warnings()
			return fmt.Sprintf("webhook %d, plugin %d; want %d, %d", webhook, plugin, webhookWarns, pluginWarns), webhook == webhookWarns && plugin == pluginWarns
		})
	}

	const session, refusedSession = "ses_label_bounds", "ses_label_refused"
	long := strings.Repeat("v", 65)
	// A form failure counts as other in its own label and logs no WARN: each table's one WARN is for
	// its first combination past the cap.
	step("a plugin outside its form", func() { register(session, "bad\x01plugin", "valid") },
		nil, map[string]float64{registrationPair("other", "valid"): 1}, 0, 0)
	step("a version outside its form", func() { register(session, "valid", long) },
		nil, map[string]float64{registrationPair("valid", "other"): 1}, 0, 0)
	step("a pair named other", func() { register(session, "other", "other") },
		nil, map[string]float64{registrationPair("other", "other"): 1}, 0, 0)
	step("a pair wholly outside its forms", func() { register(session, "bad\x01plugin", long) },
		nil, map[string]float64{registrationPair("other", "other"): 1}, 0, 0)
	step("an event outside its form", func() { github("Bad_Event", "1", ping) },
		map[string]float64{deliveryCell("github", "other", "1", "none"): 1}, nil, 0, 0)
	step("an event outside its form, with an action", func() { github("Issues", "1", issue) },
		map[string]float64{deliveryCell("github", "other", "1", "other"): 1}, nil, 0, 0)
	step("a hook outside its form", func() { github("ping", "not_digits", ping) },
		map[string]float64{deliveryCell("github", "ping", "other", "none"): 1}, nil, 0, 0)
	step("an event with digits", func() { github("future_event_2", "none", ping) },
		map[string]float64{deliveryCell("github", "future_event_2", "none", "none"): 1}, nil, 0, 0)
	step("a delivery named other", func() { github("other", "other", ping) },
		map[string]float64{deliveryCell("github", "other", "other", "none"): 1}, nil, 0, 0)
	step("a delivery wholly outside its forms", func() { github("Bad_Event", "not_digits", ping) },
		map[string]float64{deliveryCell("github", "other", "other", "none"): 1}, nil, 0, 0)

	// Slack's two combinations and the three that the form steps admitted hold 5 of the 64 slots.
	filled := map[string]float64{}
	for i := range 59 {
		filled[deliveryCell("github", "ping", fmt.Sprint(100+i), "none")] = 1
	}
	step("the webhook table filled", func() {
		for i := range 59 {
			github("ping", fmt.Sprint(100+i), ping)
		}
	}, filled, nil, 0, 0)
	step("a webhook combination past the cap", func() { github("future_event_3", "159", ping) },
		map[string]float64{deliveryCell("github", "other", "other", "none"): 1}, nil, 1, 0)
	step("a second webhook combination past the cap, with an action its event names", func() { github("issues", "160", issue) },
		map[string]float64{deliveryCell("github", "other", "other", "other"): 1}, nil, 1, 0)
	step("the first refused webhook combination again", func() { github("future_event_3", "159", ping) },
		map[string]float64{deliveryCell("github", "other", "other", "none"): 1}, nil, 1, 0)
	// The two pairs that the form steps admitted hold 2 of the 1,024 slots.
	filled = map[string]float64{}
	for i := range 1022 {
		filled[registrationPair("plugin", fmt.Sprint(i))] = 1
	}
	step("the plugin table filled", func() {
		for i := range 1022 {
			register(session, "plugin", fmt.Sprint(i))
		}
	}, nil, filled, 1, 0)
	step("a plugin pair past the cap", func() { register(refusedSession, "plugin", "1022") },
		nil, map[string]float64{registrationPair("other", "other"): 1}, 1, 1)
	step("a second plugin pair past the cap", func() { register(refusedSession, "second", "refused") },
		nil, map[string]float64{registrationPair("other", "other"): 1}, 1, 1)
	step("the first refused plugin pair again", func() { register(refusedSession, "plugin", "1022") },
		nil, map[string]float64{registrationPair("other", "other"): 1}, 1, 1)
	step("Slack's two kinds after GitHub filled the table", func() {
		slack(`{"type":"url_verification","challenge":"label-bounds"}`)
		slack(`{"type":"event_callback","event_id":"Ev-label-bounds","team_id":"T01234567","event":{"type":"app_mention","channel":"C01234567","user":"U01234567","text":"<@U0BOT> look","ts":"1700000000.000100"}}`)
	}, map[string]float64{deliveryCell("slack", "message", "none", "none"): 1, deliveryCell("slack", "mention", "none", "none"): 1}, nil, 1, 1)
	step("an admitted pair again", func() { register(session, "plugin", "0") },
		nil, map[string]float64{registrationPair("plugin", "0"): 1}, 1, 1)

	var body string
	waitBindingFact(t, "the live-session gauge to name the admitted pair and count the refused pair under other", func() (string, bool) {
		body = processMetrics(listener.port)(t)
		live, _, _ := gaugeSamples(body)
		return fmt.Sprint(live), len(live) == 2 && live[liveSeries("plugin", "0")] == 1 && live[liveSeries("other", "other")] == 1
	})
	if got := len(labelBlocks(t, body, "envoy_webhook_deliveries_total", ",action=")); got != 65 {
		t.Errorf("delivery combinations served = %d, want the 64 admitted and the overflow", got)
	}
	if got := len(labelBlocks(t, body, "envoy_registrations_total", ",resume=")); got != 1025 {
		t.Errorf("plugin pairs served = %d, want the 1,024 admitted and the overflow", got)
	}
	for metric, maximum := range map[string]int{"envoy_webhook_deliveries_total": 8592, "envoy_registrations_total": 3075, "envoy_live_sessions": 1025} {
		if got := len(seriesOf(t, body, metric)); got > maximum {
			t.Errorf("%s has %d series, maximum %d", metric, got, maximum)
		}
	}
	listener.Terminate(t)
	listener.WaitExit(t, "the label bound run")
	var warned []string
	for line := range strings.Lines(listener.Output.String()) {
		if strings.Contains(line, labelBoundWarning) {
			warned = append(warned, line)
		}
	}
	if len(warned) != 2 {
		t.Fatalf("label table WARNs = %q, want one for each table", warned)
	}
	for i, metric := range []string{"envoy_webhook_deliveries_total", "envoy_registrations_total"} {
		if line := warned[i]; !strings.Contains(line, "WARN") || !strings.Contains(line, "metric="+metric+" ") || !strings.Contains(line, "cause=limit") {
			t.Errorf("WARN %d = %q, want a WARN naming %s and its first combination past the cap", i, line, metric)
		}
	}
}
