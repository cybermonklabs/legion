package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNativeObservationClocksAdvanceAndRunTimers(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := listenertest.Binary(t, listenertest.Build{
		Tags: []string{listenertest.ObservationTag},
		X: []string{
			"main.presenceIntervalBuild=100ms",
			"main.censusPinnedTTLBuild=" + bus.CensusMinPinnedTTL.String(),
		},
	})
	listener := listenertest.Start(t, listenertest.Options{
		Binary: binary, NATSURL: uri, MachineID: "native-observation-timers", Token: listenerTestToken, Observe: true,
		Env: []string{"ENVOY_OBSERVATION_CLOCK=native", config.StreamCensusListIntervalEnvVar + "=100ms"},
	})
	listener.WaitForOutput(t, readyLine)
	beforeSchedule, beforeMetric := readNativeObservationClocks(t, listener)
	reads := testwait.Until(t, "the census to finish its first consumer-list read", func() (float64, bool) {
		got, served := listener.Sample(t, listenertest.CensusListReadsSeries)
		return got, served && got >= 1
	})

	const sessionID = "ses_native_observation_presence"
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Nothing)
	postListener(t, listener.Port, "/v1/interests/subscribe", `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"native-clock"}}`)
	publisher := connectPublisher(t, uri)
	seq := storeFor(t, publisher, contracts.LegacyAgentSubject(sessionID), "native-clock presence removal")
	frame := standIn.Next(t)
	if got := frame.Msg.Header.Get(relayHeaderStreamSeq); got != fmt.Sprint(seq) {
		t.Fatalf("the stand-in received sequence %s, want the stored message %d", got, seq)
	}
	listener.AwaitSample(t, awaitingReceiptMetric, 1)
	if err := publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	listener.AwaitSample(t, expirySeries(expiryStreamRemoved), 1)
	listener.AwaitSample(t, awaitingReceiptMetric, 0)
	testwait.Until(t, "the census timer to cause another consumer-list read without a clock mutation", func() (float64, bool) {
		got, _ := listener.Sample(t, listenertest.CensusListReadsSeries)
		return got, got > reads
	})
	afterSchedule, afterMetric := readNativeObservationClocks(t, listener)
	if !afterSchedule.Now.After(beforeSchedule.Now) || !afterMetric.Now.After(beforeMetric.Now) {
		t.Fatalf("native clocks did not advance: schedule %s -> %s, metric %s -> %s", beforeSchedule.Now, afterSchedule.Now, beforeMetric.Now, afterMetric.Now)
	}
}

func readNativeObservationClocks(t *testing.T, listener *listenertest.Listener) (listenertest.Clock, listenertest.Clock) {
	t.Helper()
	before := time.Now()
	schedule, metric := listener.Control.Clock(t), listener.Control.MetricClock(t)
	after := time.Now()
	for name, clk := range map[string]listenertest.Clock{"presence/census": schedule, "binding metrics": metric} {
		if clk.Now.Before(before) || clk.Now.After(after) {
			t.Fatalf("the %s clock read %s outside its native request bracket [%s, %s]", name, clk.Now, before, after)
		}
		if len(clk.Armed) != 0 {
			t.Fatalf("the native %s clock reported controlled deadlines: %v", name, clk.Armed)
		}
	}
	return schedule, metric
}

func TestNativeObservationClockRejectsMutations(t *testing.T) {
	t.Parallel()
	listener := listenertest.Start(t, listenertest.Options{
		Binary:  listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}}),
		NATSURL: testnats.URL(t), MachineID: "native-observation-mutations", Token: listenerTestToken, Observe: true,
		Env: []string{"ENVOY_OBSERVATION_CLOCK=native"},
	})
	listener.WaitForOutput(t, readyLine)
	lines := linesIn(listener.Output.String(), listenertest.ControlListeningLine, nil)
	if len(lines) != 1 {
		t.Fatalf("the listener reported %d control addresses, want one: %v", len(lines), lines)
	}
	addr, ok := lines[0]["addr"].(string)
	if !ok || addr == "" {
		t.Fatalf("the listener reported no control address: %v", lines[0])
	}
	client := newListenerTestHTTPClient(t)
	for _, row := range []struct{ path, body string }{
		{"/test/clock", `{"advance":"1m"}`},
		{"/test/clock", `{"set":"2000-01-01T00:00:00Z"}`},
		{"/test/metric-clock", `{"advance":"1m"}`},
	} {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://"+addr+row.path, strings.NewReader(row.body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var refusal struct {
			Error string `json:"error"`
		}
		if response.StatusCode != http.StatusConflict || json.Unmarshal(raw, &refusal) != nil || !strings.Contains(refusal.Error, "native") {
			t.Errorf("POST %s %s answered %d %s, want a native-clock refusal with status 409", row.path, row.body, response.StatusCode, raw)
		}
		readNativeObservationClocks(t, listener)
	}
}

func TestNativeBindingEvidenceExpiresWithoutClockMutations(t *testing.T) {
	t.Parallel()
	listener := listenertest.Start(t, listenertest.Options{
		Binary:  listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}}),
		NATSURL: testnats.URL(t), MachineID: "native-observation-expiry", Token: listenerTestToken, Observe: true,
		Holds: []string{listenertest.BarrierListenerBeforeHealthCheck},
		Env:   []string{"ENVOY_OBSERVATION_CLOCK=native", relayLogOn},
	})
	listener.WaitForOutput(t, readyLine)
	const sessionID = "ses_native_observation_expiry"
	const registration = `{"session_id":"` + sessionID + `","self_subscribed":true,"topics":[],"plugin":"@sjawhar/pi-envoy","plugin_version":"11.0.0","delivery":{"consumer":true,"epoch":"native-clock"}}`
	postListener(t, listener.Port, "/v1/interests/subscribe", registration)
	postListener(t, listener.Port, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"native-clock-role"}`)
	startPacedBeat(t, time.Second).set(sessionID, listener.Port, registration)
	listener.AwaitSample(t, liveSeries("@sjawhar/pi-envoy", "11.0.0"), 1)
	listener.AwaitSample(t, "envoy_roles_held", 1)

	bind := awaitLogRecords(t, listener, relayEventBind, nil, 1)[0]
	before := time.Now()
	report := positiveBindingRead(t, listener)
	after := time.Now()
	if report.Generation == "" || report.Generation != bind["bind_id"] {
		t.Fatalf("the native binding read names generation %q, want the actual bind's id %v", report.Generation, bind["bind_id"])
	}
	if report.Started.Before(before) || report.Started.After(after) {
		t.Fatalf("the binding read started at %s outside its native request bracket [%s, %s]", report.Started, before, after)
	}
	if report.Subject == "" {
		t.Fatal("the native binding read named no subscription subject")
	}
	seq := listener.Control.Seq(t)
	timer := time.NewTimer(time.Until(report.Started.Add(45 * time.Second)))
	defer timer.Stop()
	testwait.Receive(t, "45 native seconds after the last positive binding read", timer.C)
	readNativeObservationClocks(t, listener)
	listener.Control.Events(t, 0)
	listener.AwaitSample(t, liveSeries("@sjawhar/pi-envoy", "11.0.0"), 1)
	listener.AwaitSample(t, "envoy_roles_held", 1)

	timer.Reset(time.Until(report.Started.Add(90 * time.Second)))
	testwait.Receive(t, "the native 90-second binding freshness boundary", timer.C)
	listener.Control.Events(t, 0)
	readNativeObservationClocks(t, listener)
	requireNoGauges(t, listener.Metrics(t), "90 native seconds after the last positive binding read")
	if active, served := listener.Sample(t, "envoy_active_sessions"); !served || active != 1 {
		t.Fatalf("the session cache serves %g active sessions (served %t), want one after metric evidence expires", active, served)
	}
	for _, event := range listener.Control.Events(t, seq) {
		if event.Kind == listenertest.EventBindingReadSettled {
			t.Fatalf("a report read caused another binding read while the health check was held: %+v", event)
		}
	}
	if lines := linesIn(listener.Output.String(), "session relays follow the durable binding", nil); len(lines) != 1 || lines[0]["relaying"] != true {
		t.Fatalf("native evidence expiry changed delivery ownership: %v", lines)
	}
}

func TestObservationClockRejectsUnknownValues(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	for _, value := range []string{"", "controlled", "invalid"} {
		t.Run(fmt.Sprintf("value=%q", value), func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"ENVOY_MACHINE_ID=observation-clock-refused",
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
				"ENVOY_OBSERVATION_CLOCK=" + value,
			}
			process := refusedStart(t, cmd)
			if output := process.Output.String(); !strings.Contains(output, "ENVOY_OBSERVATION_CLOCK") || !strings.Contains(output, fmt.Sprintf("%q", value)) {
				t.Fatalf("the observation build did not refuse the clock setting and value %q:\n%s", value, output)
			}
			if output := process.Output.Lines(listenertest.ControlListeningLine); output != "" {
				t.Fatalf("the observation build served control routes despite refusing its clock setting:\n%s", output)
			}
		})
	}
}
