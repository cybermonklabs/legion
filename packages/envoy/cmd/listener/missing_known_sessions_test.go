package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countLogLines(output, level, msg string) int {
	return countLogLinesWhere(output, level, msg, func(string) bool { return true })
}

func countLogLinesWhere(output, level, msg string, counts func(errorField string) bool) int {
	count := 0
	for line := range strings.SplitSeq(output, "\n") {
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Level == level && entry.Msg == msg && counts(entry.Error) {
			count++
		}
	}
	return count
}

const knownBucketNotOpenLine = "the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket"

func TestAListenerStartsAndServesWithTheKnownSessionBucketMissing(t *testing.T) {
	t.Parallel()
	binary := fastHealthHeldWindowsListenerBinary(t)
	const monitorTicks = 8 * 250 * time.Millisecond
	for _, row := range []struct {
		name, bucket string
		serves       bool
	}{
		{"the known-session bucket missing", bus.KnownSessionBucket, true},
		{"control: the session bucket missing", bus.SessionBucket, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			conn := bustest.Connect(t, uri)
			bustest.ProvisionURL(t, uri, 1)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			if err := js.DeleteKeyValue(row.bucket); err != nil {
				t.Fatalf("delete the %s bucket: %v", row.bucket, err)
			}
			run := id.New()
			registration := consumerRegistrationIn(t, "ses_optional_"+run, "epoch-1", "/work/optional", "notifications.team.optional-"+run)

			proxy := testnats.StartProxy(t, uri)
			listener := startListenerProcess(t, binary, proxy.URL(), "optional-bucket", bus.CopiedBucketRepairEnvVar+"=restore")
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the listener's output:\n%s", listener.Output.String())
				}
			})
			namesTheRecovery := func() {
				t.Helper()
				_, health := callListener(t, listener.port, http.MethodGet, "/healthz", "")
				for what, text := range map[string]string{"/healthz": health, "the log": listener.Output.String()} {
					if !strings.Contains(text, "nats-hub.md#recovery-of-the-hub") || strings.Contains(text, "buckets create") {
						t.Errorf("with %s=restore, %s does not name the recovery alone as the repair:\n%s", bus.CopiedBucketRepairEnvVar, what, text)
					}
				}
			}

			if !row.serves {
				listener.WaitForOutput(t, missingBucketLine)
				if code, status, missing := healthzMissing(t, listener.port); code != http.StatusServiceUnavailable || status != "waiting" || !slices.Equal(missing, []string{row.bucket}) {
					t.Fatalf("control: /healthz of a start with %s missing = %d %q %v, want 503 waiting naming it", row.bucket, code, status, missing)
				}
				if code, answer := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", registration); code != http.StatusServiceUnavailable {
					t.Fatalf("control: a registration while the start waits on %s answered %d %s, want 503", row.bucket, code, answer)
				}
				if n := countLogLines(listener.Output.String(), "ERROR", missingBucketLine); n == 0 {
					t.Fatalf("control: no ERROR %q line for %s, so the count below says nothing", missingBucketLine, row.bucket)
				}
				namesTheRecovery()
				unwatchable, _ := bus.CopiedBucketStreamConfig(row.bucket, 1, conn.ConnectedServerVersion())
				unwatchable.Retention = natsgo.WorkQueuePolicy
				watch := proxy.Withhold("", `"stream_name":"`+unwatchable.Name+`"`)
				if _, err := js.AddStream(&unwatchable); err != nil {
					t.Fatalf("create %s as a stream whose watch the server refuses: %v", unwatchable.Name, err)
				}
				testwait.Receive(t, "the start's first watch of the session bucket to be held", watch.Held())
				if err := js.DeleteKeyValue(row.bucket); err != nil {
					t.Fatalf("delete the %s bucket under the held watch: %v", row.bucket, err)
				}
				watch.Release()
				listener.WaitForOutput(t, `"msg":"durable receiving"`)
				if _, err := js.AddStream(&unwatchable); err != nil {
					t.Fatalf("create %s again once the listener receives: %v", unwatchable.Name, err)
				}
				listener.WaitExit(t, "its self-health monitor found the session copy never read")
				_, afterThreshold, exceeded := strings.Cut(listener.Output.String(), "self-health terminal failure threshold exceeded; terminating for restart")
				beforeSignal, _, signalled := strings.Cut(afterThreshold, shutdownSignalLine)
				if !exceeded || !signalled {
					t.Fatalf("the listener exited with its monitor's threshold logged %t and then its own SIGTERM logged %t, want both", exceeded, signalled)
				}
				alarms := linesIn(beforeSignal, durableTakeoverAlarmLine, map[string]any{"level": "ERROR"})
				if len(alarms) != 1 || !strings.Contains(fmt.Sprint(alarms[0]["reason"]), "session copy") {
					t.Fatalf("between the monitor's threshold and its SIGTERM the listener logged the alarms %v, want one ERROR %q whose reason names the unread session copy", alarms, durableTakeoverAlarmLine)
				}
				return
			}

			deadline := time.Now().Add(60 * time.Second)
			for {
				code, status, missing := healthzMissing(t, listener.port)
				if code == http.StatusOK && status == "degraded" {
					if !slices.Equal(missing, []string{bus.KnownSessionBucket}) {
						t.Fatalf("/healthz = 200 degraded naming %v, want [%s]", missing, bus.KnownSessionBucket)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("/healthz of a start with the known-session bucket missing = %d %q %v after 60 s, want 200 degraded naming %s: the start serves without that bucket", code, status, missing, bus.KnownSessionBucket)
				}
				time.Sleep(200 * time.Millisecond)
			}
			if code, answer := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", registration); code != http.StatusOK {
				t.Fatalf("a registration with the known-session bucket missing answered %d %s, want 200 with no record written", code, answer)
			}
			requireBucketMissing(t, js, bus.KnownSessionBucket, "after the registration")

			time.Sleep(monitorTicks)
			if code, status, missing := healthzMissing(t, listener.port); code != http.StatusOK || status != "degraded" || !slices.Equal(missing, []string{bus.KnownSessionBucket}) {
				t.Fatalf("/healthz after eight monitor ticks = %d %q %v, want 200 degraded naming %s", code, status, missing, bus.KnownSessionBucket)
			}
			requireBucketMissing(t, js, bus.KnownSessionBucket, "after eight monitor ticks")
			output := listener.Output.String()
			for _, line := range []struct {
				level, msg string
				want       int
			}{
				{"WARN", knownBucketNotOpenLine, 1},
				{"WARN", optionalBucketMissingLine, 0},
				{"ERROR", missingBucketLine, 0},
			} {
				if n := countLogLines(output, line.level, line.msg); n != line.want {
					t.Errorf("%d %s lines %q, want %d", n, line.level, line.msg, line.want)
				}
			}
			outsideReconnect := func(errorField string) bool {
				return !strings.Contains(errorField, bus.ErrReconnecting.Error())
			}
			if n := countLogLinesWhere(output, "WARN", "self-health probe failed", outsideReconnect); n != 0 {
				t.Errorf("%d WARN lines %q outside a NATS reconnect, want 0", n, "self-health probe failed")
			}
			namesTheRecovery()
		})
	}
}
