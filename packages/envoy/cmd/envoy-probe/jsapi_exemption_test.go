package main

import (
	"testing"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Only the probe uses the default _INBOX root. Its listener's HTTP work uses a different
// prefix and must not be mistaken for requests the probe sent. Both receipt paths and the
// probe's orderly exit complete the run before the recorder flush; no quiet interval is used.
// The server is provisioned before the recorder starts, since the provisioning connection's
// requests use the default _INBOX root too.
func TestTheProbeMakesNoJetStreamAPIRequest(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	listenertest.Provision(t, uri, nil)
	recorder := testnats.RecordJSAPI(t, uri, "_INBOX", "_INBOX_jsapi_probe_listener")
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: uri, MachineID: "probe-jsapi", Token: token,
		Env: []string{"ENVOY_INBOX_PREFIX=_INBOX_jsapi_probe_listener"}, Unprovisioned: true,
	})
	listener.WaitForOutput(t, listenerReady)
	stack := &stack{server: server, natsURL: uri, listener: listener, token: token, client: newProbeHTTPClient(t)}
	p := startProbe(t, stack.probeOn(t, probeBinary(t, true), "ses_probe_jsapi", true))
	t.Logf("probe inbox prefix _INBOX; served metrics %s", p.metrics)
	p.await(t, "that it is ready", func(line probeLine) bool { return line.Event == "ready" })
	p.step(t, p.clock(t).Now.Add(probe.DefaultInterval))
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		p.await(t, "the receipt of "+path, received(path, 1))
	}
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM after both receipt paths")
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if subjects := recorder.Subjects()["_INBOX"]; len(subjects) != 0 {
		t.Fatalf("the probe sent JetStream API requests under its connection's inbox prefix: %v", subjects)
	}
}
