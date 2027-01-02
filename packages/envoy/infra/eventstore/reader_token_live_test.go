//go:build clickhouselive

package eventstore_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	readerPhaseBound = time.Minute
	readerStopBound  = 10 * time.Second
)

type readerLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *readerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *readerLog) holds(secret string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Contains(l.buf.Bytes(), []byte(secret))
}

func (l *readerLog) text(secret string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.ReplaceAll(l.buf.String(), secret, "<the token>")
}

func redpandaConnect(t *testing.T) string {
	t.Helper()
	runfile := os.Getenv("EVENTSTORE_READER_RUNFILE")
	require.NotEmpty(t, runfile, "EVENTSTORE_READER_RUNFILE names the Redpanda Connect of the test's bazel target")
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	require.NotEmpty(t, root, "runfiles root for the declared Redpanda Connect")
	return filepath.Join(root, filepath.FromSlash(runfile))
}

func startTokenReader(t *testing.T, binary, hubURL, password string) (*readerLog, func()) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "redpanda-connect.yaml")
	require.NoError(t, os.WriteFile(config, []byte(eventstore.ReaderTokenConfig()), 0o600))
	env, err := eventstore.ReaderTokenEnv([]string{hubURL}, testport.Refused(t))
	require.NoError(t, err)
	variables := []string{
		eventstore.ReaderNATSPasswordEnv + "=" + password,
		eventstore.ReaderPasswordEnv + "=unused-clickhouse-password",
		"LEGION_READER_HTTP_ADDRESS=127.0.0.1:0",
	}
	for _, v := range env {
		variables = append(variables, v.Name+"="+v.Value)
	}
	ctx, cancel := context.WithCancel(context.Background())
	args := eventstore.ReaderArgs()
	reader := exec.CommandContext(ctx, binary, args[0], config)
	reader.Env = variables
	reader.WaitDelay = readerStopBound
	log := &readerLog{}
	reader.Stdout, reader.Stderr = log, log
	require.NoError(t, reader.Start())
	stop := sync.OnceFunc(func() {
		cancel()
		_ = reader.Wait()
	})
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("the reader's log:\n%s", log.text(password))
		}
	})
	return log, stop
}

func (l *readerLog) refusedEach(secret string, labels ...string) bool {
	for _, label := range labels {
		refused := false
		for line := range strings.Lines(l.text(secret)) {
			if strings.Contains(strings.ToLower(line), "authorization violation") && strings.Contains(line, "label="+label+" ") {
				refused = true
				break
			}
		}
		if !refused {
			return false
		}
	}
	return true
}

func TestRedpandaConnectReadsBothDurablesWithTheTokenReadersConfigurationAndEnvironment(t *testing.T) {
	t.Parallel()
	binary := redpandaConnect(t)
	token := "reader-token-" + rand.Text()
	grant := core.ClickHousePermissions()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ClickHouseUser, Password: token, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish.Allow, Deny: grant.Publish.Deny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe.Allow, Deny: grant.Subscribe.Deny},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	durables := map[string]string{"ENVOY_NOTIFICATIONS": "clickhouse-notifications", "ENVOY_CI_EVENTS": "clickhouse-ci"}
	for stream, durable := range durables {
		subject := strings.ToLower(stream)
		_, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject + ".>"}})
		require.NoError(t, err)
		_, err = js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: subject + ".>", AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err)
		_, err = js.Publish(subject+".one", []byte(`{}`))
		require.NoError(t, err)
	}
	delivered := func() map[string]uint64 {
		counts := map[string]uint64{}
		for stream, durable := range durables {
			info, err := js.ConsumerInfo(stream, durable)
			require.NoError(t, err)
			counts[durable] = info.Delivered.Consumer
		}
		return counts
	}

	refused := "refused-token-" + rand.Text()
	refusedLog, stopRefused := startTokenReader(t, binary, hub.URL(), refused)
	testwait.WithinPolling(t, readerPhaseBound, testwait.Poll, "the hub's refusal of each of the reader's two inputs with a token it does not hold, in the reader's log", func() bool {
		return refusedLog.refusedEach(refused, "clickhouse_notifications", "clickhouse_ci")
	})
	stopRefused()
	require.Equal(t, map[string]uint64{"clickhouse-notifications": 0, "clickhouse-ci": 0}, delivered(), "control: a refused reader read a durable")
	require.False(t, refusedLog.holds(refused), "the refused reader's log holds its token")

	_, _ = startTokenReader(t, binary, hub.URL(), token)
	testwait.WithinPolling(t, readerPhaseBound, testwait.Poll, "a delivery to each of the reader's two durables", func() bool {
		counts := delivered()
		return counts["clickhouse-notifications"] > 0 && counts["clickhouse-ci"] > 0
	})
}
