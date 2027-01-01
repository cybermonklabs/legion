package main

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestZZUse(t *testing.T) {
	database := storetest.Open(t)
	sets := agentstreamtest.StartSets(t, streamedSessionID)
	envoybustest.ProvisionStream(t, []string{sets[0].AdminURL}, testnatsstream.Settings{})
	binary := cmdtest.BuildStamped(t, "envoy-dispatch-use", natsDownCommit, serverTag)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: sets[0].URL(), SkipProvision: true, Binary: binary,
		Env: map[string]string{"NATS_NKEY_SEED": sets[0].DispatchSeed, "DISPATCH_NATIVE_NATS_URLS": sets[1].URL(), "DISPATCH_ROLES": "api"},
	})
	waitReadyz(t, process)
	_, health := process.health(t)
	t.Logf("USE healthz ok=%v nats=%v", health.OK, *health.NATS)
	nobody := process.startAgentView(t)
	frame := process.nextAgentViewFrame(t, nobody)
	t.Logf("USE nobody serves, both sets up: %s %s %s", frame.Type, frame.Event, frame.Data)
	_ = nobody.Close()

	sets[1].StandIn(t, streamedSessionID, "turn")
	page := process.startAgentView(t)
	for range 3 {
		frame := process.nextAgentViewFrame(t, page)
		t.Logf("USE page, agent on the second set: %s %s %s", frame.Type, frame.Event, frame.Data)
	}
	path := "/api/v2/agents/" + streamedSessionID + "/"
	answer := process.call(t, http.MethodGet, path+"stream/history?before=probe", "", http.StatusOK)
	t.Logf("USE history: %s", answer)
	answer = process.call(t, http.MethodPost, path+"interrupts", `{"turn_id":"turn"}`, http.StatusOK)
	t.Logf("USE interrupt: %s", answer)
	sets[0].Stop(t)
	lost := time.Now()
	for range 2 {
		frame := process.nextAgentViewFrame(t, page)
		t.Logf("USE same page %s after the first set is lost: %s %s %s", time.Since(lost).Round(time.Second), frame.Type, frame.Event, frame.Data)
	}
	for _, line := range strings.Split(process.Output.String(), "\n") {
		if strings.Contains(line, "nats") {
			t.Logf("USE log: %s", line)
		}
	}

	for _, value := range []string{"", "nats://one.example:4222,,nats://two.example:4222", "nats://one.example:port", "nats://one.example:4222"} {
		for _, args := range [][]string{{"config", "check"}, nil} {
			command := exec.Command(binary, args...)
			command.Env = append(os.Environ(), "HOME="+t.TempDir(), "DATABASE_URL="+database.Pool.Config().ConnString(), "DISPATCH_AGENT_TOKEN="+dispatchTestAgentToken,
				"DISPATCH_SERVER_URL=http://127.0.0.1:1", "NATS_URLS="+sets[0].URL(), "DISPATCH_NATIVE_NATS_URLS="+value)
			done := time.AfterFunc(20*time.Second, func() { _ = command.Process.Kill() })
			out, err := command.CombinedOutput()
			done.Stop()
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if strings.Contains(line, "NATIVE") || strings.Contains(line, "ENVOY_ALLOW") {
					t.Logf("USE %q %v: %v: %s", value, args, err, line)
				}
			}
			t.Logf("USE %q %v ended: %v", value, args, err)
		}
	}
}
