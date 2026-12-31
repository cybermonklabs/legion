package main

import (
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func startMessageTTLListener(t *testing.T, uri string, settings ...string) *cmdtest.Process {
	t.Helper()
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = append([]string{
		"PORT=0", "ENVOY_MACHINE_ID=ttl-listener", "NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}, settings...)
	return cmdtest.Start(t, "the listener", cmd)
}

func TestTheListenerEnablesMessageTTLWithoutChangingRetention(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listenertest.Provision(t, uri, nil)
	nc := testnats.Connect(t, uri)
	t.Logf("broker version: %s", nc.ConnectedServerVersion())
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info := func() *nats.StreamInfo {
		t.Helper()
		state, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	const subject = "notifications.github.acme.repo.ci.workflow_job.completed"
	publishTTL := func() (*nats.PubAck, error) {
		msg := nats.NewMsg(subject)
		msg.Header.Set("Nats-TTL", "2s")
		return js.PublishMsg(msg)
	}
	const setting = "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL="
	unflagged := startMessageTTLListener(t, uri)
	unflagged.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	before := info()
	if before.Config.AllowMsgTTL || before.Config.Retention != nats.LimitsPolicy {
		t.Fatalf("default start: allow_msg_ttl=%v, retention=%v; want false, limits", before.Config.AllowMsgTTL, before.Config.Retention)
	}
	if _, err := publishTTL(); err == nil {
		t.Fatal("a publish with Nats-TTL succeeded without stream capability")
	} else {
		var apiErr *nats.APIError
		if !errors.As(err, &apiErr) || apiErr.Description != "per-message TTL is disabled" {
			t.Fatalf("publish without capability: %v; want the broker's TTL refusal", err)
		}
		t.Logf("without capability: %v", err)
	}
	unflagged.Terminate(t)
	unflagged.WaitExit(t, "SIGTERM")

	flagged := startMessageTTLListener(t, uri, setting+"true")
	flagged.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	after := info()
	if !after.Config.AllowMsgTTL {
		t.Fatal("the flagged listener did not enable per-message TTL in the broker")
	}
	if after.Config.Retention != nats.LimitsPolicy || after.Config.Replicas != before.Config.Replicas ||
		after.Config.MaxAge != before.Config.MaxAge || after.Config.MaxBytes != before.Config.MaxBytes ||
		after.Config.Discard != before.Config.Discard || after.Config.Duplicates != before.Config.Duplicates ||
		after.Config.Metadata[bus.StreamIDMetadataKey] != before.Config.Metadata[bus.StreamIDMetadataKey] || !after.Created.Equal(before.Created) {
		t.Fatalf("the flagged listener changed other stream settings: before %+v, after %+v", before.Config, after.Config)
	}
	plain, err := js.Publish(subject, []byte("no TTL"))
	if err != nil {
		t.Fatal(err)
	}
	expiring, err := publishTTL()
	if err != nil {
		t.Fatalf("publish after the flagged start: %v", err)
	}
	testwait.Eventually(t, "only the Nats-TTL message to expire", func() bool {
		_, err := js.GetMsg(bus.Stream, expiring.Sequence)
		return errors.Is(err, nats.ErrMsgNotFound)
	})
	if _, err := js.GetMsg(bus.Stream, plain.Sequence); err != nil {
		t.Fatalf("the message without a TTL disappeared: %v", err)
	}
	flagged.Terminate(t)
	flagged.WaitExit(t, "SIGTERM")

	lower := after.Config
	lower.AllowMsgTTL = false
	if _, err := js.UpdateStream(&lower); err == nil || !containsTTLRefusal(err) {
		t.Fatalf("attempt to turn off live capability: %v; want broker refusal", err)
	}
	const newCap = 1000000
	off := startMessageTTLListener(t, uri, setting+"false", "ENVOY_STREAM_MAX_BYTES=1000000")
	off.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	rolledBack := info()
	if !rolledBack.Config.AllowMsgTTL || rolledBack.Config.MaxBytes != newCap {
		t.Fatalf("after the off writer: allow_msg_ttl=%t, max_bytes=%d; want true, %d", rolledBack.Config.AllowMsgTTL, rolledBack.Config.MaxBytes, newCap)
	}
}

func containsTTLRefusal(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr) && apiErr.Description == "message TTL status can not be disabled"
}

func TestTheListenerRefusesUnsupportedMessageTTLTopology(t *testing.T) {
	t.Parallel()
	const flag = "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true"
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"host", []string{flag, "ENVOY_LISTENER_ROLE=host"}, "requires a shared stream-owning listener"},
		{"edge", []string{flag, "ENVOY_EDGE_PROJECTS=EXAMPLE"}, "requires a shared stream-owning listener"},
		{"interest-setting", []string{flag, "ENVOY_NOTIFICATIONS_RETENTION=interest"}, "requires Limits retention"},
		{"live-interest", []string{flag}, "requires Limits retention"},
		{"invalid", []string{"ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=TRUE"}, "must be true or false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			listenertest.Provision(t, uri, nil)
			nc := testnats.Connect(t, uri)
			js, err := nc.JetStream(nats.MaxWait(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			retention := nats.LimitsPolicy
			if row.name == "live-interest" {
				retention = nats.InterestPolicy
			}
			if _, err := js.AddStream(&nats.StreamConfig{
				Name: bus.Stream, Subjects: []string{"notifications.github.>"}, Retention: retention,
			}); err != nil {
				t.Fatal(err)
			}
			process := startMessageTTLListener(t, uri, row.args...)
			process.WaitForOutput(t, "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL", row.want)
			process.WaitExit(t, "the unsupported TTL configuration")
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("listener exit %d; want 1", code)
			}
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if info.Config.AllowMsgTTL {
				t.Fatal("the listener changed the stream despite refusing the setting")
			}
		})
	}
}
