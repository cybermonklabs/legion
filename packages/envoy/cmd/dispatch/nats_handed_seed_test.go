package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acprelay"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDispatchConnectsAsTheSeedItReadThroughItsTable(t *testing.T) {
	t.Parallel()
	seedA, pubA := testnats.User(t)
	seedB, _ := testnats.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, pubA)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{Environment: bootEnvironment(map[string]string{"NATS_NKEY_SEED": seedA}).lookup})

	connectAllThree := func(t *testing.T, env settingValues, boot bootConfig) {
		t.Helper()
		urls := []string{natsURL}

		pubLog := &cmdtest.LockedBuffer{}
		pubOpts, err := dispatchPublisherOptions(boot, env)
		if err != nil {
			t.Fatalf("publisher options: %v", err)
		}
		publisher, err := bus.Connect(urls, append(pubOpts, bus.WithLogger(slog.New(slog.NewJSONHandler(pubLog, nil))))...)
		if err != nil {
			t.Fatalf("connect publisher: %v", err)
		}
		t.Cleanup(publisher.Close)
		testwait.Until(t, "publisher to connect and read the stream as user A", func() (string, bool) {
			if !publisher.Connected() {
				return fmt.Sprintf("connected=%t log=%s", publisher.Connected(), pubLog.String()), false
			}
			_, err := publisher.JS().StreamInfo(bus.Stream)
			return fmt.Sprintf("StreamInfo err=%v", err), err == nil
		})

		relayLog := &cmdtest.LockedBuffer{}
		relayOpts, err := dispatchRelayOptions(boot)
		if err != nil {
			t.Fatalf("relay options: %v", err)
		}
		relay, err := bus.Dial("dispatch-agent-stream", urls, env.lookup, append(relayOpts, bus.WithLogger(slog.New(slog.NewJSONHandler(relayLog, nil))))...)
		if err != nil {
			t.Fatalf("dial agent relay: %v", err)
		}
		t.Cleanup(relay.Close)
		testwait.Until(t, "agent relay to connect as user A", func() (string, bool) {
			return fmt.Sprintf("connected=%t log=%s", relay.IsConnected(), relayLog.String()), relay.IsConnected()
		})
		if err := relay.Flush(); err != nil {
			t.Fatalf("agent relay flush: %v", err)
		}

		views, err := dispatchViews(boot, urls, env)
		if err != nil {
			t.Fatalf("views: %v", err)
		}
		t.Cleanup(views.Close)
		if _, err := views.Dial(testnats.Context(t), "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a90"); !errors.Is(err, acprelay.ErrNobody) {
			t.Errorf("a view as user A of an agent that nobody serves answered %v, want %v", err, acprelay.ErrNobody)
		}

		intakeLog := &cmdtest.LockedBuffer{}
		intakeOpts, err := dispatchIntakeOptions(boot, env, "dispatch-test-intake")
		if err != nil {
			t.Fatalf("intake options: %v", err)
		}
		intake, err := bus.Connect(urls, append(intakeOpts, bus.WithLogger(slog.New(slog.NewJSONHandler(intakeLog, nil))))...)
		if err != nil {
			t.Fatalf("connect intake: %v", err)
		}
		t.Cleanup(intake.Close)
		testwait.Until(t, "intake to connect and read the stream as user A", func() (string, bool) {
			if !intake.Connected() {
				return fmt.Sprintf("connected=%t log=%s", intake.Connected(), intakeLog.String()), false
			}
			_, err := intake.JS().StreamInfo(bus.Stream)
			return fmt.Sprintf("StreamInfo err=%v", err), err == nil
		})
	}

	t.Run("user A connects on publisher, relay and intake", func(t *testing.T) {
		seedFile := writeFile(t, "user-a.seed", "  "+seedA+"\n")
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": seedFile})
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolveBootConfig: %v", err)
		}
		connectAllThree(t, env, boot)
	})

	t.Run("user B is refused", func(t *testing.T) {
		seedFile := writeFile(t, "user-b.seed", seedB+"\n")
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": seedFile})
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolveBootConfig: %v", err)
		}
		logged := &cmdtest.LockedBuffer{}
		pubOpts, err := dispatchPublisherOptions(boot, env)
		if err != nil {
			t.Fatalf("publisher options: %v", err)
		}
		publisher, err := bus.Connect([]string{natsURL}, append(pubOpts, bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))...)
		if err != nil {
			t.Fatalf("connect publisher in background: %v", err)
		}
		t.Cleanup(publisher.Close)
		testwait.Until(t, "server to refuse user B's credential", func() (string, bool) {
			text := logged.String()
			return text, strings.Contains(text, "envoy nats authorization refused")
		})
		if publisher.Connected() {
			t.Fatal("publisher connected as user B, whom the server does not admit")
		}
	})

	t.Run("rewriting file from user A to user B after start read still connects as user A", func(t *testing.T) {
		seedFile := writeFile(t, "rotating.seed", seedA+"\n")
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": seedFile})
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolveBootConfig: %v", err)
		}
		if err := os.WriteFile(seedFile, []byte(seedB+"\n"), 0o600); err != nil {
			t.Fatalf("overwrite seed file with user B: %v", err)
		}
		connectAllThree(t, env, boot)
	})

	t.Run("FIFO written once and closed connects publisher, relay and intake", func(t *testing.T) {
		fifoPath := filepath.Join(t.TempDir(), "server-seed.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		writeErr := make(chan error, 1)
		go func() {
			f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
			if err != nil {
				writeErr <- err
				return
			}
			_, err = f.WriteString(seedA + "\n")
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			writeErr <- err
		}()
		t.Cleanup(func() {
			if r, err := os.OpenFile(fifoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = r.Close()
			}
		})

		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": fifoPath})
		type bootResult struct {
			boot bootConfig
			err  error
		}
		resolved := make(chan bootResult, 1)
		go func() {
			boot, err := resolveBootConfig(env)
			resolved <- bootResult{boot: boot, err: err}
		}()
		res := testwait.Receive(t, "resolveBootConfig to read the seed FIFO once", resolved)
		if err := testwait.Receive(t, "FIFO writer to finish", writeErr); err != nil {
			t.Fatalf("write seed to FIFO: %v", err)
		}
		if res.err != nil {
			t.Fatalf("resolveBootConfig over FIFO: %v", res.err)
		}
		connectAllThree(t, env, res.boot)
	})
}

// A second read of the seed FIFO would block because its only writer has closed it.
func TestTheServerStartHandsEveryConnectionTheSeedItReadOnce(t *testing.T) {
	t.Parallel()
	t.Run("seed read once", func(t *testing.T) {
		seedA, pubA := testnats.User(t)
		natsURL := testnats.StartNkeyAuthorized(t, pubA)
		bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{Environment: bootEnvironment(map[string]string{"NATS_NKEY_SEED": seedA}).lookup})
		fifoPath := filepath.Join(t.TempDir(), "server-seed.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		writeErr := make(chan error, 1)
		go func() {
			f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
			if err != nil {
				writeErr <- err
				return
			}
			_, err = f.WriteString(seedA + "\n")
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			writeErr <- err
		}()
		t.Cleanup(func() {
			if r, err := os.OpenFile(fifoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = r.Close()
			}
		})
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL:       natsURL,
			SkipProvision: true,
			Env:           map[string]string{"NATS_NKEY_SEED_FILE": fifoPath},
		})
		if err := testwait.Receive(t, "the FIFO's one writer to finish", writeErr); err != nil {
			t.Fatalf("write the seed to the FIFO: %v", err)
		}
		for _, name := range []string{"dispatch", "dispatch-outbox", "dispatch-agent-stream", "dispatch-rooms", "dispatch-ci-intake", "dispatch-ci-record-watch", "dispatch-legion-intake"} {
			process.awaitLoggedLine(t, logLine("envoy nats connected", "name", name))
		}
		process.awaitLoggedLine(t, logLine("dispatch: listening"))
	})
	t.Run("service token", func(t *testing.T) {
		const account = "system:serviceaccount:example-ns:example-dispatch"
		issued := time.Now().Truncate(time.Second)
		token, file := testnatscallout.ServiceToken(t, account, issued)
		hub := testnatscallout.Start(t, "dispatch/example-dispatch/*="+account,
			func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
				if raw != token {
					return "", false, time.Time{}, time.Time{}, errors.New("unknown test service token")
				}
				return account, false, issued, issued.Add(50 * time.Minute), nil
			})
		admin := hub.Admin(t)
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
		js, err := admin.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
			t.Fatal(err)
		}
		if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
			t.Fatal(err)
		}
		github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
		}))
		t.Cleanup(github.Close)
		environment := githubAppEnv(t, github.URL)
		environment[natscred.ServiceTokenFileEnvVar] = file
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL:       hub.URL(),
			SkipProvision: true,
			Env:           environment,
		})
		for _, name := range []string{"dispatch", "dispatch-outbox", "dispatch-agent-stream", "dispatch-rooms", "dispatch-intake", "dispatch-job-intake", "dispatch-ci-intake", "dispatch-legion-intake", "dispatch-private-projects"} {
			process.awaitLoggedLine(t, logLine("envoy nats connected", "name", name))
		}
		process.waitHealthy(t)
		bucket, err := js.KeyValue(bus.PrivateProjectsBucket)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the private-projects writer to store its completion marker", func() (string, bool) {
			_, err := bucket.Get(bus.PrivateProjectsSyncedKey)
			return fmt.Sprintf("completion marker: %v", err), err == nil
		})
	})
}
