package main

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The envoy-listener binary, started as the session listener with ENVOY_NOTIFICATIONS_RETENTION,
// holds the stream's retention durable either way, and switches the stream to interest retention
// only when the setting asks for it. The same listener holds clickhouse-notifications, which
// covers notifications.github.>: under interest retention a GitHub CI copy stays while that
// durable has not acknowledged it and leaves once it has, while a review stays (the retention
// durable holds it). Under limits retention the CI copy stays after the acknowledgement.
func TestTheListenerBinaryHoldsTheRetentionDurableAndSwitchesWhenAsked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setting string
		want          nats.RetentionPolicy
	}{
		{"interest", "interest", nats.InterestPolicy},
		{"limits", "limits", nats.LimitsPolicy},
		{"unset", "", nats.LimitsPolicy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			listenertest.Provision(t, uri, nil)
			cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
			cmd.Env = []string{
				"PORT=0",
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=retention-" + row.name,
				"NATS_URLS=" + uri,
				"ENVOY_API_TOKEN=" + listenerTestToken,
			}
			if row.setting != "" {
				cmd.Env = append(cmd.Env, "ENVOY_NOTIFICATIONS_RETENTION="+row.setting)
			}
			process := cmdtest.Start(t, "the listener", cmd)
			process.WaitForOutput(t, "envoy-listener ready (NATS connected)")
			nc := testnats.Connect(t, uri)
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the retention durable "+bus.RetentionDurable+" and the stream's retention", func() (string, bool) {
				info, err := js.StreamInfo(bus.Stream)
				if err != nil {
					return err.Error(), false
				}
				if _, err := js.ConsumerInfo(bus.Stream, bus.RetentionDurable); err != nil {
					return err.Error(), false
				}
				return info.Config.Retention.String(), info.Config.Retention == row.want
			})
			ci, err := js.Publish("notifications.github.example.repo.ci.workflow_job.completed", []byte("ci"))
			if err != nil {
				t.Fatal(err)
			}
			review, err := js.Publish("notifications.github.example.repo.pr.7.review", []byte("review"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.GetMsg(bus.Stream, review.Sequence); err != nil {
				t.Fatalf("the review is not stored: %v", err)
			}
			if _, err := js.GetMsg(bus.Stream, ci.Sequence); err != nil {
				t.Fatalf("the CI copy before %s acknowledged it: %v; want it stored", bus.ClickHouseDurable, err)
			}
			sub, err := js.PullSubscribe("", bus.ClickHouseDurable, nats.Bind(bus.Stream, bus.ClickHouseDurable))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			acked := false
			for !acked {
				msgs, err := sub.Fetch(16, nats.Context(testwait.Context(t)))
				if err != nil {
					t.Fatalf("read %s: %v", bus.ClickHouseDurable, err)
				}
				for _, msg := range msgs {
					if err := msg.AckSync(); err != nil {
						t.Fatal(err)
					}
					meta, err := msg.Metadata()
					if err != nil {
						t.Fatal(err)
					}
					acked = acked || meta.Sequence.Stream >= ci.Sequence
				}
			}
			if row.want == nats.InterestPolicy {
				testwait.Eventually(t, "the CI copy to leave once "+bus.ClickHouseDurable+" acknowledged it", func() bool {
					_, err := js.GetMsg(bus.Stream, ci.Sequence)
					return errors.Is(err, nats.ErrMsgNotFound)
				})
			} else if _, err := js.GetMsg(bus.Stream, ci.Sequence); err != nil {
				t.Fatalf("the CI copy under limits retention after %s acknowledged it: %v; want it stored", bus.ClickHouseDurable, err)
			}
			if _, err := js.GetMsg(bus.Stream, review.Sequence); err != nil {
				t.Fatalf("the review after %s acknowledged it: %v; want it kept by %s", bus.ClickHouseDurable, err, bus.RetentionDurable)
			}
		})
	}
}

// A value other than limits or interest refuses the listener's start and names the variable.
func TestTheListenerBinaryRefusesAnUnknownRetention(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=0",
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=retention-unknown",
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
		"ENVOY_NOTIFICATIONS_RETENTION=workqueue",
	}
	process := cmdtest.Start(t, "the listener", cmd)
	process.WaitForOutput(t, "ENVOY_NOTIFICATIONS_RETENTION must be limits or interest")
	process.WaitExit(t, "an unknown ENVOY_NOTIFICATIONS_RETENTION")
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Fatalf("the listener exited %d with an unknown ENVOY_NOTIFICATIONS_RETENTION; want a refused start:\n%s", code, process.Output.String())
	}
}
