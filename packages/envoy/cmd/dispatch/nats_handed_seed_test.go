package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// Dispatch resolves NATS_NKEY_SEED_FILE once at start through its settings table and hands that
// credential to every NATS connection path (publisher, agent relay Dial, and intakes):
//   - a file holding user A's seed connects all three paths to a server admitting user A alone;
//   - a file holding user B's seed is refused by that server;
//   - rewriting the file from user A to user B after resolveBootConfig still connects all three
//     paths as user A (none re-reads the file);
//   - a FIFO written once with user A's seed and closed connects all three paths without blocking
//     on a second read.
func TestDispatchConnectsAsTheSeedItReadThroughItsTable(t *testing.T) {
	t.Parallel()
	seedA, pubA := testnats.User(t)
	seedB, _ := testnats.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, pubA)
	// The listener provisions the notification stream in a deployment; here a fixture connection
	// as user A, from the bare seed, so no subtest's seed file or FIFO is read by it.
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{Environment: bootEnvironment(map[string]string{"NATS_NKEY_SEED": seedA}).lookup})

	connectAllThree := func(t *testing.T, env settingValues, boot bootConfig) {
		t.Helper()
		urls := []string{natsURL}

		// 1. Publisher (Connect via dispatchPublisherOptions).
		pubLog := &cmdtest.LockedBuffer{}
		publisher, err := bus.Connect(urls, append(dispatchPublisherOptions(boot, env), bus.WithLogger(slog.New(slog.NewJSONHandler(pubLog, nil))))...)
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

		// 2. Agent relay (Dial via dispatchRelayOptions).
		relayLog := &cmdtest.LockedBuffer{}
		relayOpts := append(dispatchRelayOptions(boot), bus.WithLogger(slog.New(slog.NewJSONHandler(relayLog, nil))))
		relay, err := bus.Dial("dispatch-agent-stream", urls, env.lookup, relayOpts...)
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

		// 3. Intake (Connect via dispatchIntakeOptions).
		intakeLog := &cmdtest.LockedBuffer{}
		intakeOpts := append(dispatchIntakeOptions(boot, env, "dispatch-test-intake"), bus.WithLogger(slog.New(slog.NewJSONHandler(intakeLog, nil))))
		intake, err := bus.Connect(urls, intakeOpts...)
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
		publisher, err := bus.Connect([]string{natsURL}, append(dispatchPublisherOptions(boot, env), bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))...)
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
		// Overwrite the seed file on disk with user B (whom the server refuses) before any bus
		// connection opens. Every path must still connect as user A from boot.NATSCredential.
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

// TestTheServerStartHandsEveryConnectionTheSeedItReadOnce: the built server, given
// NATS_NKEY_SEED_FILE as a FIFO that is written once with user A's seed and closed, connects each
// of its NATS clients to a server that admits user A alone: the publisher, the agent relay, the CI
// intake, and, through the intakes' options, the CI record watch and the Legion state intake (with
// no GitHub App key the two delivery intakes stay idle). A client that opened the file again
// would block on the FIFO, and one started without the credential the start read would be
// refused, so a start that left bus.WithCredential out of one connect fails here.
func TestTheServerStartHandsEveryConnectionTheSeedItReadOnce(t *testing.T) {
	t.Parallel()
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
	for _, name := range []string{"dispatch", "dispatch-agent-stream", "dispatch-ci-intake", "dispatch-ci-record-watch", "dispatch-legion-intake"} {
		process.awaitLog(t, logLine("envoy nats connected", "name", name))
	}
	// A connection started after the others can still block the start on a second read of the
	// FIFO, so the start must also reach its listening line.
	process.awaitLog(t, logLine("dispatch: listening"))
}
