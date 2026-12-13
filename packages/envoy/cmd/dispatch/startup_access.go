package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/privatebucket"
)

// preparePrivateBucket builds the access writer after migrations and before any boot access
// write. With NATS disabled no listener reads a bus of this process, so no access write writes it.
// A seed-authenticated connection asks for no bucket and refuses writes that need one.
func (startup *startupState) preparePrivateBucket() {
	bucket := access.NoBucket()
	if startup.natsClient == nil {
		slog.Info("dispatch: NATS disabled, so no access write writes the bucket " + privatebucket.Bucket)
	} else {
		if startup.natsClient.ConnectsBySeed() {
			slog.Info("dispatch: NATS connects by an nkey seed, so the hub holds no private project and Dispatch asks for no bucket " + privatebucket.Bucket)
		}
		client := privatebucket.NewClient(startup.natsClient)
		bucket = access.NewBucket(func(context.Context) (access.BusClient, error) { return client, nil }, startup.boot.NATSReplicas, startup.database.Pool)
	}
	startup.privateBucket = bucket
}

// reconcilePrivateBucket runs the reconcile of the bucket envoy_private_projects
// (access.ReconcilePrivateBucketEvery) once client is connected, waiting for that while the rest of
// the start goes on: at once, and then every privatebucket.ReconcileEvery until ctx ends, so a
// bucket the hub lost comes back within that period. A run that fails stops nothing and is logged
// once for each run of failures; the next run, or the bucket's next write of a key, repairs what it
// did not write.
func reconcilePrivateBucket(ctx context.Context, client *bus.Client, bucket *access.Bucket) {
	for {
		changed := client.ConnectionChanged()
		if client.Connected() {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
	access.ReconcilePrivateBucketEvery(ctx, bucket, privatebucket.ReconcileEvery)
}

// commandBucket is the bucket envoy_private_projects as command, an envoy-dispatch command that
// makes an access write (project-owner, member-kind), writes it through pool's transactions. With
// DISPATCH_NATS_DISABLED=1 it is access.NoBucket, as the server's is. Otherwise it writes through a
// client of the server's own bus settings (NATS_URLS or envoy.natsUrls, the NATS credential, the
// reach settings and ENVOY_NATS_REPLICAS), wrapped for the bucket's calls alone
// (privatebucket.NewClient), which it dials only once a write needs the bucket; a client that
// connects by an nkey seed asks the hub for no bucket and refuses the write, and with no NATS
// server configured, such a write is refused naming the bus. closeBus closes the client it
// dialled, once the command is done with it.
func commandBucket(command string, env settingValues, pool access.Beginner) (bucket *access.Bucket, closeBus func(), err error) {
	if env.get("DISPATCH_NATS_DISABLED") == "1" {
		return access.NoBucket(), func() {}, nil
	}
	replicas, err := bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar))
	if err != nil {
		return nil, nil, err
	}
	var client *bus.Client
	var bucketClient *privatebucket.Client
	connect := func(context.Context) (access.BusClient, error) {
		if bucketClient != nil {
			return bucketClient, nil
		}
		envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
		if err != nil {
			return nil, fmt.Errorf("read the NATS settings: %w", err)
		}
		if len(envoyConfig.Envoy.NatsURLs) == 0 {
			return nil, errors.New("this write changes the bucket " + privatebucket.Bucket + " on NATS, and no NATS server is configured: " +
				"set NATS_URLS (or envoy.natsUrls) and the NATS credential as the server has them, or DISPATCH_NATS_DISABLED=1 where the server runs without NATS")
		}
		dialled, err := bus.Connect(envoyConfig.Envoy.NatsURLs, bus.WithEnvironment(env.lookup), bus.WithName("dispatch-"+command))
		if err != nil {
			return nil, fmt.Errorf("connect NATS: %w", err)
		}
		client, bucketClient = dialled, privatebucket.NewClient(dialled)
		return bucketClient, nil
	}
	closeBus = func() {
		if client != nil {
			client.Close()
		}
	}
	return access.NewBucket(connect, replicas, pool), closeBus, nil
}

// sessionProjectsFillRetry is how long the fill of session_projects waits after a try that failed
// before it tries again.
const sessionProjectsFillRetry = time.Minute

// fillSessionProjects fills session_projects from the stored session acts and writes
// session_projects_filled's row (access.FillSessionProjects) in one transaction on pool, the
// system pool: the server's own work. It logs the pairs it recorded at INFO, or that the row was
// written already, by an earlier boot or another process. A try that fails is logged at WARN and
// made again after retry, until one commits or ctx ends.
func fillSessionProjects(ctx context.Context, pool *store.Pool, retry time.Duration) {
	for {
		pairs, alreadyFilled, err := fillSessionProjectsOnce(ctx, pool)
		switch {
		case err == nil && alreadyFilled:
			slog.Info("dispatch: session_projects is filled already; the fill wrote nothing")
			return
		case err == nil:
			slog.Info("dispatch: filled session_projects from the stored session acts", "pairs", pairs)
			return
		case ctx.Err() != nil:
			return
		}
		slog.Warn("dispatch: fill session_projects from the stored session acts; trying again", "error", err, "after", retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// fillSessionProjectsOnce is one try of fillSessionProjects: a transaction on pool that the fill
// runs in and that commits once it has, rolled back where either fails.
func fillSessionProjectsOnce(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, alreadyFilled, err := access.FillSessionProjects(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit: %w", err)
	}
	return pairs, alreadyFilled, nil
}
