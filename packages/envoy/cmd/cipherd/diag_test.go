//go:build unix && testhooks

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func (p *reachSession) says(what string, value any) {
	raw, _ := json.Marshal(value)
	println("DIAG", time.Now().Format("15:04:05.000"), p.name, p.instance[:6], what, string(raw[:min(len(raw), 900)]))
}

func (p *reachSession) getsWithin(t *testing.T, want string, within time.Duration) bool {
	t.Helper()
	select {
	case got := <-p.mail:
		t.Logf("DIAG %s got %q, want %q", p.name, got.Envelope.PayloadSummary, want)
		return got.Envelope.PayloadSummary == want
	case <-time.After(within):
		t.Errorf("DIAG %s got nothing in %s, want %q", p.name, within, want)
		return false
	}
}

func (s *reachStand) dump(t *testing.T) {
	t.Helper()
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "KV_envoy_fanout", "KV_envoy_session_records", "KV_envoy_transfers"} {
		js := jetStreamOf(t, s.maker(stream))
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Logf("DIAG %s: %v", stream, err)
			continue
		}
		t.Logf("DIAG %s holds %d to %d, metadata %v", stream, info.State.FirstSeq, info.State.LastSeq, info.Config.Metadata)
		for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
			if msg, err := js.GetMsg(stream, seq); err == nil {
				t.Logf("DIAG %s %d %s %s %v %.900s", stream, seq, msg.Time.Format("15:04:05.000"), msg.Subject, msg.Header, msg.Data)
			}
		}
	}
	for _, address := range diagPrograms {
		answer, err := http.Get("http://" + address + "/metrics")
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(answer.Body)
		answer.Body.Close()
		t.Logf("DIAG metrics of %s\n%s", address, nonZero(string(raw)))
	}
}

func nonZero(metrics string) (out string) {
	for line := range strings.SplitSeq(metrics, "\n") {
		if !strings.HasSuffix(line, " 0") && strings.HasPrefix(line, "envoy_") && !strings.Contains(line, "_bucket") {
			out += line + "\n"
		}
	}
	return out[:min(len(out), 12000)]
}

var diagPrograms []string

func diagBuilds() map[string]cmdtest.Command {
	return map[string]cmdtest.Command{"5s": pathBuild("7s"), "15s": timedBuild("15s", "2s", "17s")}
}
