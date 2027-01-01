package main

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

//nolint:paralleltest // It swaps the default logger and reads cleanup goroutine stacks.
func TestDispatchAgentStreamCleanupPathsShareObservedJoin(t *testing.T) {
	for _, first := range []string{"pre-pool", "deferred"} {
		t.Run(first+" first", func(t *testing.T) {
			_, url := testnats.Start(t)
			envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
			env := bootEnvironment(map[string]string{"NATS_URLS": url})
			boot, err := resolveBootConfig(env)
			if err != nil {
				t.Fatalf("resolve boot config: %v", err)
			}
			cfg, err := loadEnvoyConfig(env, config.LoadOptions{CWD: t.TempDir(), HomeDir: t.TempDir()})
			if err != nil {
				t.Fatalf("load envoy config: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: boot.Roles}, env: env, boot: boot, met: metrics.New(), envoyConfig: cfg}
			closeStream, closeNATS := state.connectMessageBus()
			t.Cleanup(closeNATS)
			t.Cleanup(closeStream)
			source, ok := state.agentStream.(*agentstream.NATS)
			if !ok || source == nil {
				t.Fatalf("connectMessageBus source = %T, want a live NATS source", state.agentStream)
			}
			connField := reflect.ValueOf(source).Elem().FieldByName("conn")
			if !connField.IsValid() || connField.Type() != reflect.TypeFor[*natsgo.Conn]() || connField.IsNil() {
				t.Fatal("agent-stream NATS source no longer holds its dedicated conn *nats.Conn")
			}
			conn := reflect.NewAt(connField.Type(), connField.Addr().UnsafePointer()).Elem().Interface().(*natsgo.Conn)
			testwait.Eventually(t, "connectMessageBus's dedicated source transport to connect", conn.IsConnected)

			entered, release, delivered := make(chan struct{}), make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			t.Cleanup(finish)
			const session = "ses_cleanup_paths"
			if _, err := source.Subscribe(session, func(frame agentstream.Frame) {
				defer close(delivered)
				if string(frame) != "held-frame" {
					t.Errorf("delivered frame = %q, want held-frame", frame)
				}
				close(entered)
				<-release
			}); err != nil {
				t.Fatalf("subscribe through connectMessageBus's source: %v", err)
			}
			if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the source subscription: %v", err)
			}
			publisher := testnats.Connect(t, url)
			t.Cleanup(publisher.Close)
			if err := publisher.Publish(contracts.AgentStreamFramesSubject(session), []byte("held-frame")); err != nil {
				t.Fatalf("publish the source frame: %v", err)
			}
			testwait.Receive(t, "the actual source callback to admit its delivery", entered)

			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			lock := testnats.ConnLock(t, conn)
			testwait.Eventually(t, "the fixture to take the source transport's connection lock", lock.TryLock)
			thaw := sync.OnceFunc(lock.Unlock)
			t.Cleanup(thaw)
			paths := []struct {
				name  string
				close func()
			}{
				{"pre-pool", state.closeAgentStream},
				{"deferred", closeStream},
			}
			if first == "deferred" {
				paths[0], paths[1] = paths[1], paths[0]
			}
			began := time.Now()
			calls := []agentStreamCleanupPathCall{startAgentStreamCleanupPath(t, paths[0].close)}
			rawClose := testwait.Until(t, "the "+paths[0].name+" cleanup's raw nats.go Close to block on the held transport", func() (uint64, bool) {
				for _, id := range goroutinetest.Running(".(*NATS).CloseTransport(") {
					trace, live := goroutinetest.Trace(id)
					ours := id == calls[0].id || strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", calls[0].id))
					if !live || !ours || !strings.Contains(trace, ".(*Conn).Close(") {
						continue
					}
					if !strings.Contains(trace, ".closeNATSOnExit.func1(") {
						t.Fatalf("the %s cleanup closed the raw transport outside the bounded Close observer:\n%s", paths[0].name, trace)
					}
					return id, true
				}
				return 0, false
			})
			warning := testwait.Until(t, "the original source Close's two-second warning", func() (slog.Record, bool) {
				warnings := agentStreamCleanupPathWarnings(&logged)
				if len(warnings) > 1 {
					t.Fatalf("one source cleanup produced duplicate Close warnings: %v", warnings)
				}
				if len(warnings) == 1 {
					return warnings[0], true
				}
				return slog.Record{}, false
			})
			if elapsed := warning.Time.Sub(began); elapsed < natsExitCloseBound {
				t.Fatalf("source Close warned after %s, before its %s observation bound", elapsed, natsExitCloseBound)
			}
			fields := map[string]slog.Value{}
			warning.Attrs(func(attr slog.Attr) bool {
				fields[attr.Key] = attr.Value
				return true
			})
			if fields["client"].String() != "agent-stream" || fields["bound"].Duration() != natsExitCloseBound {
				t.Fatalf("source Close warning attributes = %v, want client=agent-stream and bound=%s", fields, natsExitCloseBound)
			}
			if trace, live := goroutinetest.Trace(rawClose); !live || !strings.Contains(trace, ".(*Conn).Close(") {
				t.Fatalf("observed raw Close no longer held the transport at its warning:\n%s", trace)
			}
			awaitAgentStreamCleanupPathBlocked(t, paths[0].name, calls[0], &logged, "sync.(*Once).doSlow(")
			for _, path := range []int{1, 0, 1} {
				call := startAgentStreamCleanupPath(t, paths[path].close)
				calls = append(calls, call)
				awaitAgentStreamCleanupPathBlocked(t, paths[path].name, call, &logged, "sync.(*Once).doSlow(")
			}

			thaw()
			testwait.Eventually(t, "the raw source transport to close", conn.IsClosed)
			testwait.Eventually(t, "the observed raw Close invocation to finish before source delivery", func() bool {
				return !goroutinetest.Live(rawClose)
			})
			awaitAgentStreamCleanupPathBlocked(t, paths[0].name, calls[0], &logged, "/agentstream.(*admittedWork).wait(")
			for _, call := range calls[1:] {
				awaitAgentStreamCleanupPathBlocked(t, "concurrent source cleanup", call, &logged, "sync.(*Once).doSlow(")
			}
			finish()
			for _, call := range calls {
				testwait.Receive(t, "source cleanup to join the actual callback", call.returned)
				select {
				case <-delivered:
				default:
					t.Fatal("source cleanup returned before the admitted callback finished")
				}
			}
			for _, path := range paths {
				testwait.Returns(t, "completed "+path.name+" cleanup to remain joined", path.close)
			}
			if warnings := agentStreamCleanupPathWarnings(&logged); len(warnings) != 1 {
				t.Fatalf("repeated production cleanup entries logged %v, want only the original outstanding Close warning", warnings)
			}
		})
	}
}

type agentStreamCleanupPathCall struct {
	id       uint64
	returned <-chan struct{}
}

func startAgentStreamCleanupPath(t *testing.T, cleanup func()) agentStreamCleanupPathCall {
	t.Helper()
	ids, returned := make(chan uint64, 1), make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		defer close(returned)
		cleanup()
	}()
	return agentStreamCleanupPathCall{id: testwait.Receive(t, "the production cleanup caller to start", ids), returned: returned}
}

func awaitAgentStreamCleanupPathBlocked(t *testing.T, name string, call agentStreamCleanupPathCall, logged *logtest.Recorder, frame string) {
	t.Helper()
	testwait.Until(t, name+" cleanup to block on the shared source join", func() (string, bool) {
		if warnings := agentStreamCleanupPathWarnings(logged); len(warnings) != 1 {
			t.Fatalf("%s cleanup started another Close observation: %v, want only the original warning", name, warnings)
		}
		select {
		case <-call.returned:
			t.Fatalf("%s cleanup returned while the admitted source callback was still held", name)
		default:
		}
		trace, live := goroutinetest.Trace(call.id)
		if !live {
			t.Fatalf("%s cleanup ended while the admitted source callback was still held:\n%s", name, trace)
		}
		header, _, _ := strings.Cut(trace, "\n")
		blocked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return fmt.Sprintf("%s cleanup:\n%s", name, trace), blocked && strings.Contains(trace, frame) && !strings.Contains(trace, ".closeNATSOnExit(")
	})
}

func agentStreamCleanupPathWarnings(logged *logtest.Recorder) []slog.Record {
	var warnings []slog.Record
	for _, record := range logged.Records() {
		if record.Level == slog.LevelWarn && record.Message == exitCloseWarning {
			warnings = append(warnings, record)
		}
	}
	return warnings
}
