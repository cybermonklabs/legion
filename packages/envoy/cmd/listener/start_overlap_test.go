package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/ciruntest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const overlapText = "subjects overlap with an existing stream"

func TestAListenerWhoseStartMeetsAnotherStreamOnItsSubjectsWaitsThenServes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		opens, subject, machineID, line, key string
		env                                  []string
	}{
		{opens: "ENVOY_NOTIFICATIONS", subject: "notifications.agent.>", machineID: "box-stream-overlap", key: "stream",
			line: "notification stream refused because another stream holds its subjects; retrying"},
		{opens: "ENVOY_CI_EVENTS", subject: "notifications.ci.>", machineID: "box-ci-events-overlap", key: "stream",
			line: "CI events stream read or create failed; retrying", env: ciLaneListenerEnv("ENVOY_CI_LANE=on")},
		{opens: bus.DPoPProofBucket, subject: "$KV." + bus.DPoPProofBucket + ".>", machineID: "box-proofs-overlap", key: "bucket",
			line: "spent-proof bucket open failed; retrying", env: brokerProcessEnv(t, ciphertokentest.NewStubBroker(t))},
	} {
		t.Run(row.opens, func(t *testing.T) {
			t.Parallel()
			var uri string
			if row.opens == ciruntest.StreamName {
				hub := ciruntest.StartHub(t)
				uri = hub.URL
			} else {
				uri = testnats.URL(t)
			}
			listenertest.Provision(t, uri, nil)
			js := holdSubjects(t, uri, row.subject)
			listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, row.machineID, row.env...)
			while := "another program's stream held the subjects of " + row.opens
			refusals := func() []map[string]any {
				return parttest.Lines(listener.Output.String(), row.line, map[string]any{"level": "ERROR", row.key: row.opens})
			}
			testwait.WithinPolling(t, testwait.Bounded(t, time.Hour, 30*time.Second), 200*time.Millisecond,
				fmt.Sprintf("the listener to log its second %q while %s", row.line, while), func() bool {
					requireLiveAndStarting(t, listener, while)
					return len(refusals()) >= 2
				})
			for i, wait := range []string{"1s", "2s"} {
				if record := refusals()[i]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), overlapText) {
					t.Fatalf("refusal %d = %v, want retry_in %s and the server's %q", i+1, record, wait, overlapText)
				}
			}
			requireLiveAndStarting(t, listener, while)

			if err := js.DeleteStream(otherProgramStream); err != nil {
				t.Fatalf("remove the other program's stream: %v", err)
			}
			listener.waitHealthy(t)
		})
	}
}

const otherProgramStream = "OTHER_PROGRAM"

func holdSubjects(t *testing.T, uri, subject string) natsgo.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the other program: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: otherProgramStream, Subjects: []string{subject}}); err != nil {
		t.Fatalf("give %s to the other program's stream: %v", subject, err)
	}
	return js
}
