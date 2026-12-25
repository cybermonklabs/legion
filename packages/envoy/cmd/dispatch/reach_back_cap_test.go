package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestTheReachBackJobRefusesAPeriodCapUnderOneSecond(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"999ms", "0s", "five seconds"} {
		var out bytes.Buffer
		code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, envGetter(map[string]string{periodCapSetting: value}), &out)
		if code != 2 || !strings.HasPrefix(out.String(), "redeliver-webhooks: "+periodCapSetting+"=") {
			t.Errorf("redeliver-webhooks with %s=%q: exit %d, %q; want 2 and the refusal naming the setting, before anything else", periodCapSetting, value, code, out.String())
		}
	}
}

func TestTheReachBackJobWarnsOfItsPeriodCapBeforeItConnects(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, envGetter(map[string]string{periodCapSetting: "3s"}), &out)
	text := out.String()
	warning, refusal := strings.Index(text, "msg=\"dispatch: "+periodCapSetting+" is set"), strings.Index(text, "DATABASE_URL is required")
	if code != 2 || strings.Count(text, periodCapSetting+" is set") != 1 || !strings.Contains(text, "cap=3s") || warning < 0 || refusal < warning {
		t.Errorf("redeliver-webhooks with %s=3s and no DATABASE_URL: exit %d, %q; want one warning naming the setting and its value, then the refusal of the missing DATABASE_URL", periodCapSetting, code, text)
	}
}

func TestTheReachBackJobsBusRereadsTheStreamAtItsPeriodCap(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := connectReachBack([]string{url}, bootEnvironment(nil), (&bootConfig{PeriodCap: time.Second}).loopPeriods())
	if err != nil {
		t.Fatalf("connect the reach-back Job's bus: %v", err)
	}
	t.Cleanup(client.Close)
	watcher := testnats.Connect(t, url)
	reads, err := watcher.SubscribeSync("$JS.API.STREAM.INFO." + bus.Stream)
	if err != nil {
		t.Fatalf("watch the reads of the stream: %v", err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the watch: %v", err)
	}
	until := time.Now().Add(3500 * time.Millisecond)
	for read := 1; read <= 2; read++ {
		if _, err := reads.NextMsg(time.Until(until)); err != nil {
			t.Fatalf("under a 1s cap the Job's bus reread the stream's subjects %d times in 3.5s, want 2: %v", read-1, err)
		}
	}
}
