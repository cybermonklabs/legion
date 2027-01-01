package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
)

const overlapText = "subjects overlap with an existing stream"

func TestAStartStepWhoseSubjectsAnotherStreamHoldsWaitsAndNamesWhatItOpens(t *testing.T) {
	t.Parallel()
	const connectLine = "notification stream refused because another stream holds its subjects; retrying"
	overlap := &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10065, Description: overlapText}
	ciOverlap := &reconcile.APIError{Code: http.StatusBadRequest, ErrCode: 10065, Description: overlapText}
	store := func(what string, buckets ...string) func(*logging.Logger) startStep {
		return func(logger *logging.Logger) startStep {
			return startStoreStep(logger, listenerGrant, what, buckets, 1, &storeTry{})
		}
	}
	for _, row := range []struct {
		opens      string
		step       func(*logging.Logger) startStep
		answer     error
		class      startClass
		line       string
		key, named string
	}{
		{opens: "ENVOY_NOTIFICATIONS", step: func(logger *logging.Logger) startStep {
			return connectListenerStep(config.Service{NATSReplicas: 1}, nil, logger, newNATSStart(time.Minute))
		}, answer: overlap, class: classSubjectsOverlap, line: connectLine, key: "stream", named: "ENVOY_NOTIFICATIONS"},
		{opens: "ENVOY_CI_EVENTS", step: func(logger *logging.Logger) startStep { return ciEventsStreamStep(logger, 3) },
			answer: ciOverlap, class: classOther, line: "CI events stream read or create failed; retrying", key: "stream", named: "ENVOY_CI_EVENTS"},
		{opens: "KV_envoy_ci_state", step: store("CI store", bus.CIStateBucket), answer: overlap, class: classSubjectsOverlap,
			line: "CI store open failed; retrying", key: "buckets", named: "envoy_ci_state"},
		{opens: "KV_envoy_interests", step: store("interest registry", bus.InterestBucket, bus.RoleClaimBucket), answer: overlap, class: classSubjectsOverlap,
			line: "interest registry open failed; retrying", key: "buckets", named: "envoy_interests,envoy_roles"},
		{opens: "KV_envoy_roles", step: store("interest registry", bus.InterestBucket, bus.RoleClaimBucket), answer: overlap, class: classSubjectsOverlap,
			line: "interest registry open failed; retrying", key: "buckets", named: "envoy_interests,envoy_roles"},
		{opens: "KV_envoy_sessions", step: store("session registry", bus.SessionBucket), answer: overlap, class: classSubjectsOverlap,
			line: "session registry open failed; retrying", key: "buckets", named: "envoy_sessions"},
		{opens: "KV_envoy_dpop_proofs", step: func(logger *logging.Logger) startStep {
			return spentProofStep(logger, listenerGrant, 1, &stepConn{})
		}, answer: overlap, class: classSubjectsOverlap, line: "spent-proof bucket open failed; retrying", key: "bucket", named: "envoy_dpop_proofs"},
		{opens: "KV_envoy_listener", step: func(logger *logging.Logger) startStep {
			return deliveryLeaseStep(1, logger, newNATSStart(time.Minute), &stepConn{})
		}, answer: overlap, class: classSubjectsOverlap, line: "listener state bucket open failed; retrying", key: "bucket", named: "envoy_listener"},
	} {
		t.Run(row.opens, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			step := row.step(logging.NewWithWriter("test", logs))
			refusal := fmt.Errorf("%s create: %w", row.opens, row.answer)
			if got := step.classify(refusal).class; got != row.class {
				t.Fatalf("classify(%v) = %d, want %d", refusal, got, row.class)
			}
			fake := clocktest.New(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
			fake.MoveAtEachArm(t)
			waits := []string{"1s", "2s", "4s", "8s", "16s", "30s", "30s"}
			tries := 0
			opened := runStartStepOn(fake, step, func() (string, error) {
				tries++
				if tries <= len(waits) {
					return "", refusal
				}
				return "opened", nil
			})
			if opened != "opened" || tries != len(waits)+1 {
				t.Fatalf("the start returned %q after %d tries, want what try %d opened", opened, tries, len(waits)+1)
			}
			refusals := linesIn(logs.String(), row.line, map[string]any{"level": "ERROR", row.key: row.named})
			if len(refusals) != len(waits) {
				t.Fatalf("the start logged %d %q lines at ERROR naming %s for %d refusals, want one each:\n%s", len(refusals), row.line, row.named, len(waits), logs.String())
			}
			for i, wait := range waits {
				text := fmt.Sprint(refusals[i]["error"])
				if refusals[i]["retry_in"] != wait || !strings.Contains(text, row.opens) || !strings.Contains(text, overlapText) {
					t.Fatalf("refusal %d = %v, want retry_in %s and an error that names %s and the server's text", i+1, refusals[i], wait, row.opens)
				}
			}
		})
	}
}

func TestAConnectAnsweredThatAnotherStreamHoldsItsSubjectsReportsNoRefusedCredential(t *testing.T) {
	t.Parallel()
	start := newNATSStart(time.Minute)
	start.refused(errors.New("nats: Authorization Violation"))
	fake := clocktest.New(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	step := connectListenerStep(config.Service{NATSReplicas: 1}, nil, logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), start)
	tries := 0
	runStartStepOn(fake, step, func() (struct{}, error) {
		tries++
		if tries == 1 {
			return struct{}{}, &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10065, Description: overlapText}
		}
		if refusal := start.refusal.Load(); refusal != nil {
			t.Errorf("after an answer from the stream the start still reports the refused credential %q", *refusal)
		}
		return struct{}{}, nil
	})
}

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
			line: "spent-proof bucket open failed; retrying"},
		{opens: bus.ListenerStateBucket, subject: "$KV." + bus.ListenerStateBucket + ".>", machineID: "box-lease-overlap", key: "bucket",
			line: "listener state bucket open failed; retrying"},
	} {
		t.Run(row.opens, func(t *testing.T) {
			t.Parallel()
			var uri string
			if row.opens == ciLaneStreamName {
				hub := startCILaneHub(t)
				uri = hub.url
			} else {
				uri = testnats.URL(t)
			}
			listenertest.Provision(t, uri, nil)
			js := holdSubjects(t, uri, row.subject)
			listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, row.machineID, row.env...)
			while := "another program's stream held the subjects of " + row.opens
			refusals := func() []map[string]any {
				return linesIn(listener.Output.String(), row.line, map[string]any{"level": "ERROR", row.key: row.opens})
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
