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
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

type dialedConnection struct {
	connected func() bool
	close     func()
}

type dialServerConnection func(urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger envoybustest.DialOption) (dialedConnection, error)

var serverConnections = map[string]dialServerConnection{
	"client": func(urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger envoybustest.DialOption) (dialedConnection, error) {
		options, err := serverClient("dispatch", lookup, credential, logger)
		if err != nil {
			return dialedConnection{}, err
		}
		client, err := envoybustest.Connect(urls, options...)
		if err != nil {
			return dialedConnection{}, err
		}
		return dialedConnection{client.Connected, client.Close}, nil
	},
	"agent stream": func(urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger envoybustest.DialOption) (dialedConnection, error) {
		conn, err := dialAgentStream("dispatch-agent-stream", urls, lookup, credential, logger)
		if err != nil {
			return dialedConnection{}, err
		}
		return dialedConnection{conn.IsConnected, conn.Close}, nil
	},
	"outbox": func(urls []string, lookup func(string) (string, bool), credential natscred.Credential, logger envoybustest.DialOption) (dialedConnection, error) {
		path, err := dialOutbox(urls, lookup, credential, natsgrant.DispatchOutboxInbox("example-dispatch"), unobserved, logger)
		if err != nil {
			return dialedConnection{}, err
		}
		return dialedConnection{path.Connected, path.Close}, nil
	},
}

func TestEachServerConnectionPresentsTheCredentialItIsHanded(t *testing.T) {
	t.Parallel()
	seedA, pubA := testnats.User(t)
	seedB, _ := testnats.User(t)
	urls := []string{testnats.StartNkeyAuthorized(t, pubA)}

	dialEach := func(t *testing.T, env settingValues, credential natscred.Credential, settled func(t *testing.T, connection dialedConnection, logged string) bool) {
		t.Helper()
		for name, dial := range serverConnections {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				logged := &cmdtest.LockedBuffer{}
				connection, err := dial(urls, env.lookup, credential, envoybustest.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(connection.close)
				testwait.Until(t, "the server to answer the connection", func() (string, bool) {
					return logged.String(), settled(t, connection, logged.String())
				})
			})
		}
	}
	connects := func(_ *testing.T, connection dialedConnection, _ string) bool { return connection.connected() }
	refused := func(t *testing.T, connection dialedConnection, logged string) bool {
		if connection.connected() {
			t.Fatal("connected, though the credential it was handed names no user of the server")
		}
		return strings.Contains(logged, "envoy nats authorization refused")
	}
	resolve := func(t *testing.T, env settingValues) natscred.Credential {
		t.Helper()
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolveBootConfig: %v", err)
		}
		return boot.NATSCredential
	}

	t.Run("the server's user", func(t *testing.T) {
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": writeFile(t, "user-a.seed", "  "+seedA+"\n")})
		dialEach(t, env, resolve(t, env), connects)
	})
	t.Run("another user", func(t *testing.T) {
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": writeFile(t, "user-b.seed", seedB+"\n")})
		dialEach(t, env, resolve(t, env), refused)
	})
	t.Run("none, beside an environment that names the server's user", func(t *testing.T) {
		dialEach(t, bootEnvironment(map[string]string{"NATS_NKEY_SEED": seedA}), natscred.Credential{}, refused)
	})
	t.Run("the server's user, whose file names another since the start", func(t *testing.T) {
		seedFile := writeFile(t, "rotating.seed", seedA+"\n")
		env := bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": seedFile})
		credential := resolve(t, env)
		if err := os.WriteFile(seedFile, []byte(seedB+"\n"), 0o600); err != nil {
			t.Fatalf("overwrite the seed file: %v", err)
		}
		dialEach(t, env, credential, connects)

		views, err := dispatchViews("dispatch-views", bootConfig{NATSCredential: credential}, urls, env, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("views: %v", err)
		}
		t.Cleanup(views.Close)
		if _, err := views.Dial(testnats.Context(t), "3b1f8b52-5a7e-4f0e-8f4f-0b6c5d1f2a90"); !errors.Is(err, acprelay.ErrNobody) {
			t.Errorf("a view as user A of an agent that nobody serves answered %v, want %v", err, acprelay.ErrNobody)
		}
	})
}

// A second read of the seed FIFO would block because its only writer has closed it.
func TestTheServerStartHandsEveryConnectionTheSeedItReadOnce(t *testing.T) {
	t.Parallel()
	t.Run("seed read once", func(t *testing.T) {
		seedA, pubA := testnats.User(t)
		natsURL := testnats.StartNkeyAuthorized(t, pubA)
		envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{Environment: bootEnvironment(map[string]string{"NATS_NKEY_SEED": seedA}).lookup})
		fifoPath, written := fifoWrittenOnce(t, seedA+"\n")
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL:       natsURL,
			SkipProvision: true,
			Env: map[string]string{
				"NATS_NKEY_SEED_FILE": fifoPath, roleDeliverySetting: roleDeliveryService, sessionDeliverySetting: sessionDeliveryEnvoy, machineIDSetting: "example-dispatch",
			},
		})
		written()
		for _, name := range []string{clientConnectionName, outboxConnectionName, agentStreamConnectionName, roomsConnectionName,
			delivery.CIIntakeConnectionName, delivery.CIRecordWatchConnectionName, legion.IntakeConnectionName, roleServiceConnection,
			sessionsConnection, sessionSendsConnection} {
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
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}})
		js, err := admin.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		provisionStreamsBesideNotifications(t, js)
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
		for _, name := range []string{clientConnectionName, outboxConnectionName, agentStreamConnectionName, roomsConnectionName,
			delivery.IntakeConnectionName, delivery.CIIntakeConnectionName, legion.IntakeConnectionName, privateProjectsConnectionName} {
			process.awaitLoggedLine(t, logLine("envoy nats connected", "name", name))
		}
		process.waitHealthy(t)
		bucket, err := js.KeyValue(topology.PrivateProjectsBucket)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the private-projects writer to store its completion marker", func() (string, bool) {
			_, err := bucket.Get(envoybustest.PrivateProjectsSyncedKey)
			return fmt.Sprintf("completion marker: %v", err), err == nil
		})
	})
}

func fifoWrittenOnce(t *testing.T, contents string) (path string, written func()) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "seed.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	wrote := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			wrote <- err
			return
		}
		_, err = f.WriteString(contents)
		wrote <- errors.Join(err, f.Close())
	}()
	t.Cleanup(func() {
		if r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
	})
	return path, func() {
		t.Helper()
		if err := testwait.Receive(t, "the FIFO's one write", wrote); err != nil {
			t.Fatalf("write the FIFO: %v", err)
		}
	}
}
