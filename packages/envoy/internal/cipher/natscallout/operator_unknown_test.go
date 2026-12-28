//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type outcomes struct {
	admitted, refused atomic.Int64
}

func TestAPostgresOutageRefusesOnlyWhileItLasts(t *testing.T) {
	t.Parallel()
	pool, direct, proxy := proxiedHoldPool(t)
	table := holdTable{pool: direct, signer: newHoldSigner(t)}
	a := newSession(t, "ses_a", time.Hour)
	var phase atomic.Int32
	stamped := func(err error) string { return time.Now().UTC().Format(time.RFC3339Nano) + " " + err.Error() }
	var lastFailedRead [3]atomic.Value
	read := func(ctx context.Context) (natshold.Reading, bool, error) {
		started := phase.Load()
		reading, found, err := natshold.Read(ctx, pool, calloutFixtureSchema)
		if ended := phase.Load(); err != nil && ended == started && ended <= 2 {
			lastFailedRead[ended].Store(stamped(err))
		}
		return reading, found, err
	}
	r := startHoldAdmission(t, read, table.signer, a)
	table.write(t, 1, natsgrant.OperatorPhaseReleased, "hold-1")
	awaitHoldPool := func(when string) {
		t.Helper()
		testwait.Until(t, "the hold's pool reaching Postgres "+when, func() (bool, bool) {
			answers := holdPoolAnswers(pool, calloutFixtureSchema)
			return answers, answers
		})
	}
	awaitHoldPool("before the storm")

	var before, during, after outcomes
	var lastRefused [3]atomic.Value
	refusal := func(phase int) string {
		last, _ := lastRefused[phase].Load().(string)
		failed, _ := lastFailedRead[phase].Load().(string)
		return fmt.Sprintf("the last refusal: %q; the last failed read: %q; the replica counted: %s", last, failed, decisionCounts(t, r.registry))
	}
	stop := make(chan struct{})
	var storm sync.WaitGroup
	for worker := range 4 {
		storm.Add(1)
		go func() {
			defer storm.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				started := phase.Load()
				var err error
				if worker%2 == 0 {
					err = r.listen(t)
				} else {
					var nc *nats.Conn
					nc, err = connectSessionOnce(t, r.url, a)
					if err == nil {
						nc.Close()
					}
				}
				ended := phase.Load()
				if started != ended {
					continue
				}
				var counted *outcomes
				switch ended {
				case 0:
					counted = &before
				case 1:
					counted = &during
				case 2:
					counted = &after
				default:
					continue
				}
				if err == nil {
					counted.admitted.Add(1)
				} else {
					counted.refused.Add(1)
					lastRefused[ended].Store(stamped(err))
				}
			}
		}()
	}
	defer func() { close(stop); storm.Wait() }()

	testwait.Until(t, "connections admitted before the outage", func() (int64, bool) {
		admitted := before.admitted.Load()
		return admitted, admitted >= 4
	})
	require.Zero(t, before.refused.Load(), "a client was refused before the outage (%d admitted); %s", before.admitted.Load(), refusal(0))
	proxy.Cut()
	testwait.Until(t, "Postgres unreachable through the cut relay", func() (error, bool) {
		err := postgresAnswers(proxy.URL())
		return err, err != nil
	})
	phase.Store(1)
	seen := r.decisions.count(operatorName)
	require.ErrorIs(t, r.operate(t), nats.ErrAuthorization, "the operator was admitted while the hold's Postgres was down")
	require.Equal(t, seen, r.decisions.count(operatorName), "a decision admitted the operator while the hold's Postgres was down")
	testwait.Until(t, "connections during the outage", func() (int64, bool) {
		ended := during.refused.Load() + during.admitted.Load()
		return ended, ended >= 8
	})
	phase.Store(3)
	require.Zero(t, during.admitted.Load(), "a listener or a session was admitted while the hold's Postgres was down (%d refused); the replica counted: %s", during.refused.Load(), decisionCounts(t, r.registry))
	testwait.Until(t, "a refusal counted hold_unknown", func() (int, bool) {
		refused := refusedFor(t, r.registry, labelHoldUnknown)
		return refused, refused > 0
	})
	require.Equal(t, "1", holdUnknownGauge(t, r.registry), "broker_nats_callout_hold_unknown during the outage")

	proxy.Restore()
	awaitHoldPool("through the restored relay")
	phase.Store(2)
	testwait.Until(t, "connections admitted after the outage", func() (int64, bool) {
		admitted := after.admitted.Load()
		return admitted, admitted >= 8
	})
	phase.Store(3)
	require.Zero(t, after.refused.Load(), "a client was refused after the hold's Postgres answered again (%d admitted); %s", after.admitted.Load(), refusal(2))
	require.Equal(t, "0", holdUnknownGauge(t, r.registry), "broker_nats_callout_hold_unknown after the outage")
	require.NoError(t, r.operate(t), "the operator was refused after the hold's Postgres answered again")
}

func postgresAnswers(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return conn.Ping(ctx)
}

func holdPoolAnswers(pool *pgxpool.Pool, schema string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	size := pool.Config().MaxConns
	conns := make([]*pgxpool.Conn, 0, size)
	release := func() {
		for _, conn := range conns {
			conn.Release()
		}
		conns = nil
	}
	defer release()
	for range size {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return false
		}
		conns = append(conns, conn)
	}
	for _, conn := range conns {
		if conn.Ping(ctx) != nil {
			return false
		}
	}
	release()
	_, found, err := natshold.Read(ctx, pool, schema)
	return err == nil && found
}

func connectSessionOnce(t *testing.T, url string, s *session) (*nats.Conn, error) {
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(proof), err
	}
	return nats.Connect(url, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(s.token),
		nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
}

func TestAMissingHoldRowFailsClosed(t *testing.T) {
	t.Parallel()
	pool, _ := holdPool(t)
	table := holdTable{pool: pool, signer: newHoldSigner(t)}
	read := func(ctx context.Context) (natshold.Reading, bool, error) {
		return natshold.Read(ctx, pool, calloutFixtureSchema)
	}
	r := startHoldAdmission(t, read, table.signer)
	table.write(t, 1, natsgrant.OperatorPhaseReleased, "hold-1")
	table.write(t, 2, natsgrant.OperatorPhasePrepare, "hold-1")
	table.write(t, 3, natsgrant.OperatorPhaseHeld, "hold-1")
	require.ErrorIs(t, r.listen(t), nats.ErrAuthorization, "a listener was admitted under held; the replica counted: %s", decisionCounts(t, r.registry))
	require.Equal(t, 1, refusedFor(t, r.registry, labelHeld))

	table.admin(t, `delete from nats_hold`)
	require.ErrorIs(t, r.listen(t), nats.ErrAuthorization, "the listener %s was admitted after the row was deleted", listenerAccount)
	refused := testwait.Until(t, "the listener's refusal counted hold_unknown", func() (int, bool) {
		count := refusedFor(t, r.registry, labelHoldUnknown)
		return count, count >= 1
	})
	require.Equal(t, 1, refused, "the replica counted: %s", decisionCounts(t, r.registry))
	seen := r.decisions.count(operatorName)
	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseReleased)

	table.write(t, 4, natsgrant.OperatorPhaseHeld, "hold-1")
	seen = r.decisions.count(operatorName)
	operator.reconnect(t)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseHeld)

	table.write(t, 5, natsgrant.OperatorPhaseReleased, "hold-1")
	require.NoError(t, r.listen(t), "the listener was refused after the operator wrote released; the replica counted: %s", decisionCounts(t, r.registry))
	require.Equal(t, 1, refusedFor(t, r.registry, labelHoldUnknown), "the replica counted: %s", decisionCounts(t, r.registry))
}

func startHoldAdmission(t *testing.T, read func(context.Context) (natshold.Reading, bool, error), signer holdSigner, sessions ...*session) *operatorAdmission {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(testnats.CalloutAuthorization(keys)), 0o600))

	var members [3]*natsserver.Server
	urls := make([]string, 0, len(members))
	var routes []*url.URL
	for i := range members {
		name := fmt.Sprintf("n%d", i+1)
		var opts natsserver.Options
		require.NoError(t, opts.ProcessConfigFile(path))
		opts.ServerName = name
		opts.Host, opts.Port = "127.0.0.1", -1
		opts.Cluster.Name, opts.Cluster.Host, opts.Cluster.Port = "envoy-test", opts.Host, -1
		opts.Cluster.NoAdvertise = true
		opts.Routes = append(opts.Routes, routes...)
		opts.NoSigs = true
		opts.DisableShortFirstPing = true
		member, err := natsserver.NewServer(&opts)
		require.NoError(t, err, "create member %s", name)
		t.Cleanup(func() {
			member.Shutdown()
			member.WaitForShutdown()
		})
		testwait.Returns(t, "NATS member "+name+" to start", member.Start)
		route := testwait.Until(t, "NATS member "+name+" to listen for clients and routes", func() (string, bool) {
			addr := member.ClusterAddr()
			if addr == nil || member.Addr() == nil {
				return "", false
			}
			return addr.String(), true
		})
		nc, err := testnats.ConnectSeed(t, member.ClientURL(), keys.ServiceSeed)
		require.NoError(t, err, "member %s did not admit the auth service's user", name)
		nc.Close()
		members[i] = member
		urls = append(urls, member.ClientURL())
		routes = append(routes, &url.URL{Scheme: "nats-route", Host: route})
	}
	return startOperatorAdmission(t, urls, func(subject string) []string {
		var without []string
		for i, member := range members {
			if !member.GlobalAccount().SubscriptionInterest(subject) {
				without = append(without, fmt.Sprintf("n%d", i+1))
			}
		}
		return without
	}, keys, read, signer, sessions...)
}
