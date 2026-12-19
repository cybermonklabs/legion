package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// logLine is the line of output, one JSON object a line as the listener writes them, whose msg
// holds text, decoded, or fails t when no line does.
func logLine(t *testing.T, output, text string) map[string]any {
	t.Helper()
	for line := range strings.Lines(output) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if msg, _ := entry["msg"].(string); strings.Contains(msg, text) {
			return entry
		}
	}
	t.Fatalf("the listener logged no line holding %q:\n%s", text, output)
	return nil
}

// A webhook listener raises a held ENVOY_CI_EVENTS whose byte limit is below its row's to the
// row's, and changes nothing else of it. Admitted through the auth callout with the grant the
// deployed service answers its kind with, on a stream held at #10262's 134,836,387,840 bytes with a
// duplicate window of 3 minutes, its start sends one update of the stream, logs the raise and no
// max_bytes difference, and the stream then holds the row's byte limit and the 3-minute window.
// TestAListenerOfAnOlderRowLeavesARaisedStreamAsItIs holds the other side of a rolling update.
func TestAListenerRaisesAHeldCIStreamsByteLimitToItsRow(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-raise"
	hub, credential := startCalloutCILaneHub(t, machineID)
	held := ciEventsRow(t).Config()
	held.MaxBytes, held.Duplicates = heldMaxBytes, 3*time.Minute
	testnats.CreateStreamOn(t, hub.conn, held)
	testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
	updates, err := hub.conn.SubscribeSync(ciStreamUpdateSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)
	info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxBytes != ciLaneMaxBytes || info.Config.Duplicates != 3*time.Minute {
		t.Errorf("%s holds a byte limit of %d and a duplicate window of %s after the listener's start, want the row's %d and the 3m0s it held", ciLaneStreamName, info.Config.MaxBytes, info.Config.Duplicates, int64(ciLaneMaxBytes))
	}
	if err := hub.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := updates.NextMsg(0); err != nil {
		t.Errorf("the listener sent no update of %s", ciLaneStreamName)
	}
	if msg, err := updates.NextMsg(0); err == nil {
		t.Errorf("the listener sent a second update of %s: %s", ciLaneStreamName, msg.Data)
	}
	output := listener.Output.String()
	raised := fmt.Sprintf("github ci lane: raised max_bytes of stream %s from %d to %d as its topology row declares it", ciLaneStreamName, int64(heldMaxBytes), int64(ciLaneMaxBytes))
	if level := logLine(t, output, raised)["level"]; level != "INFO" {
		t.Errorf("the raise is logged at %v, want INFO", level)
	}
	if strings.Contains(output, "max_bytes is ") {
		t.Errorf("the listener logged a max_bytes difference of the stream it raised:\n%s", output)
	}
	if !strings.Contains(output, "stream "+ciLaneStreamName+": duplicate_window is 3m0s, declared 2m0s") {
		t.Errorf("the listener logged no difference of %s's duplicate_window:\n%s", ciLaneStreamName, output)
	}
}

// requireTheHeldLaneServes fails t unless listener's start logged at WARN that the max_bytes of
// ENVOY_CI_EVENTS stays held, not the row's, naming refusal, the hub js reads still holds the
// stream at held, and a workflow_run posted to listener is stored on it under its delivery.
func requireTheHeldLaneServes(t *testing.T, listener *listenerProcess, js natsgo.JetStreamContext, held int64, refusal string) {
	t.Helper()
	output := listener.Output.String()
	warned := logLine(t, output, fmt.Sprintf("github ci lane: max_bytes of stream %s stays %d, not its topology row's %d: the raise failed: ", ciLaneStreamName, held, int64(ciLaneMaxBytes)))
	if msg, _ := warned["msg"].(string); warned["level"] != "WARN" || !strings.Contains(msg, refusal) {
		t.Errorf("the refused raise is logged at %v as %q, want WARN naming %q", warned["level"], msg, refusal)
	}
	info, err := js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != held {
		t.Fatalf("%s after the refused raise is %+v (%v), want its held byte limit %d", ciLaneStreamName, info, err, held)
	}
	delivery := uuid.NewString()
	requireDelivered(t, listener, "workflow_run", delivery, recordedRun(t, "completed"))
	stored := streamMessages(t, js, ciLaneStreamName)
	if len(stored) != 1 || stored[0].Header.Get(natsgo.MsgIdHdr) != delivery {
		t.Fatalf("%s holds %d messages after one run delivery, want the one under %s", ciLaneStreamName, len(stored), delivery)
	}
}

// A webhook listener whose raise of a held ENVOY_CI_EVENTS is refused still opens its webhooks on
// the stream at its held byte limit: its start logs the refusal and both byte limits at WARN, and a
// workflow_run delivery is stored on the stream. Two refusals: a grant without the stream's update,
// this release's grant (natsgrant.WebhookListener) less that update alone, which no released
// broker answers but which proves a denied raise never ends the start; and a hub whose file store
// cannot reserve the row's byte limit, the refusal a deployed hub can answer.
// TestAListenerUnderAnOlderBrokersGrantEndsItsStartAtDispatchCI holds a real older broker's grant.
func TestAListenerWhoseRaiseIsRefusedStartsTheLaneOnTheHeldStream(t *testing.T) {
	t.Parallel()
	const held = 1 << 30
	t.Run("a grant without the update", func(t *testing.T) {
		t.Parallel()
		const machineID = "ci-lane-raise-denied"
		grant := natsgrant.WebhookListener(machineID)
		grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return entry == ciStreamUpdateSubject })
		listener, js := startGrantedCILaneListener(t, machineID, grant, held)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("the listener's output:\n%s", listener.Output.String())
			}
		})
		listener.waitHealthy(t)
		requireTheHeldLaneServes(t, listener, js, held, ciStreamUpdateSubject)
	})
	t.Run("a file store that cannot reserve the row's byte limit", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.FileStoreLimit(64<<30).StartCluster(t, 3)
		url := cluster.Servers[0].URL()
		conn := testnats.Connect(t, url)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		config := ciEventsRow(t).Config()
		config.MaxBytes = held
		testnats.CreateStreamOn(t, conn, config)
		testnats.AwaitStreamCopies(t, js, ciLaneStreamName, 3)
		listener := startCILaneListener(t, url, "ci-lane-raise-store", true, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)
		requireTheHeldLaneServes(t, listener, js, held, "insufficient storage resources")
	})
}

// A webhook listener of this release started under the grant of #10262's release, which an older
// broker answers and which holds neither Dispatch's durable's calls nor the stream's update, ends
// its start at the refused read of dispatch-ci, naming it, as #10262's start ends on any refused
// read or create. It tries no raise, so it logs no refused one and the held stream keeps its byte
// limit, and it logs no line that it uses the held stream, since it serves none. The old pod keeps
// serving in a rolling update, and the first start after the broker lands succeeds.
func TestAListenerUnderAnOlderBrokersGrantEndsItsStartAtDispatchCI(t *testing.T) {
	t.Parallel()
	const machineID = "ci-lane-older-broker"
	grant := natsgrant.WebhookListener(machineID)
	older := map[string]bool{
		ciStreamUpdateSubject: true,
		"$JS.API.CONSUMER.INFO." + ciLaneStreamName + "." + dispatchDurable:          true,
		"$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + dispatchDurable:        true,
		"$JS.API.CONSUMER.CREATE." + ciLaneStreamName + "." + dispatchDurable + ".>": true,
	}
	before := len(grant.Publish)
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return older[entry] })
	if removed := before - len(grant.Publish); removed != len(older) {
		t.Fatalf("this release's grant holds %d of the %d entries #10262's grant lacks, want all of them", removed, len(older))
	}
	listener, js := startGrantedCILaneListener(t, machineID, grant, heldMaxBytes)
	output := requireTheStartEnds(t, listener, dispatchDurable)
	ended := "ENVOY_CI_LANE=on: the CI events stream cannot be read or made: read consumer " + dispatchDurable + " on stream " + ciLaneStreamName
	if line := logLine(t, output, ended); line["level"] != "ERROR" || !strings.Contains(fmt.Sprint(line["msg"]), "$JS.API.CONSUMER.INFO."+ciLaneStreamName+"."+dispatchDurable) {
		t.Errorf("the start ended with %v at %v, want ERROR naming $JS.API.CONSUMER.INFO.%s.%s", line["msg"], line["level"], ciLaneStreamName, dispatchDurable)
	}
	for _, wrong := range []string{"the raise failed", "the raise of the stream's byte limit failed", "the listener uses it as the hub holds it"} {
		if strings.Contains(output, wrong) {
			t.Errorf("the ended start logged a line holding %q:\n%s", wrong, output)
		}
	}
	info, err := js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != heldMaxBytes {
		t.Fatalf("%s after the ended start is %+v (%v), want its held byte limit %d", ciLaneStreamName, info, err, int64(heldMaxBytes))
	}
}
