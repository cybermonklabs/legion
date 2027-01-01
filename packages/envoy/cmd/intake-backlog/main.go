package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/internal/buildversion"
	backlogconfig "github.com/sjawhar/envoy/internal/intake/backlog/config"
)

type config struct {
	project, subscription, bucket, object, port string
	region, relayTopic                          string
	batched                                     bool
	lanes                                       [laneCount]nativeIDs
	pods                                        countPodScope
}

func readConfig(env func(string) string, relay bool) (config, error) {
	cfg, err := backlogconfig.Read(env, relay)
	if err != nil {
		return config{}, err
	}
	return config{
		project:      cfg.Project,
		subscription: cfg.Subscription,
		bucket:       cfg.Bucket,
		object:       cfg.Object,
		port:         cfg.Port,
		region:       cfg.Region,
		relayTopic:   cfg.RelayTopic,
		batched:      cfg.Batched,
		lanes: [laneCount]nativeIDs{
			ci:    {topic: cfg.CI.Topic, subscription: cfg.CI.Subscription},
			other: {topic: cfg.Other.Topic, subscription: cfg.Other.Subscription},
		},
		pods: countPodScope{
			cluster:   cfg.Pods.Cluster,
			location:  cfg.Pods.Location,
			namespace: cfg.Pods.Namespace,
			receiver:  cfg.Pods.Receiver,
			listener:  cfg.Pods.Listener,
		},
	}, nil
}

func main() {
	started := time.Now().UTC()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("started_at", started)
	relay := len(os.Args) == 2 && os.Args[1] == "relay"
	if len(os.Args) != 1 && !relay {
		logger.Error("usage: envoy-intake-backlog [relay]")
		os.Exit(1)
	}
	service := evaluateService
	role := "evaluator"
	if relay {
		service = relayService
		role = "relay"
	}
	logger.Info("intake backlog "+role+" starting", "build", buildversion.ConnectionBuild())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := readConfig(os.Getenv, relay)
	if err == nil {
		err = serve(ctx, cfg, logger, service)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("intake backlog "+role+" stopped", "error", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, cfg config, logger *slog.Logger, run func(context.Context, config, *slog.Logger, *serviceHealth) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var health serviceHealth
	listener, err := net.Listen("tcp", ":"+cfg.port)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: health.handler(), ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	httpResult := make(chan error, 1)
	go func() {
		httpResult <- server.Serve(listener)
		cancel()
	}()
	workerErr := run(ctx, cfg, logger, &health)
	select {
	case httpErr := <-httpResult:
		if !errors.Is(httpErr, http.ErrServerClosed) {
			return httpErr
		}
	default:
	}
	return workerErr
}

func openCountSubscription(ctx context.Context, cfg config) (countSubscription, error) {
	options := []option.ClientOption{option.WithScopes(pubsub.PubsubScope)}
	if cfg.region != "" {
		options = append(options, option.WithEndpoint("https://"+cfg.region+"-pubsub.googleapis.com/"))
	}
	client, err := pubsub.NewService(ctx, options...)
	if err != nil {
		return countSubscription{}, fmt.Errorf("open count subscription client: %w", err)
	}
	return countSubscription{service: client, project: cfg.project, name: cfg.subscription, pods: cfg.pods}, nil
}

func evaluateService(ctx context.Context, cfg config, logger *slog.Logger, health *serviceHealth) error {
	startup, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	storageClient, err := storage.NewClient(startup, storage.WithJSONReads(), option.WithScopes(storage.ScopeReadWrite))
	if err != nil {
		return fmt.Errorf("open checkpoint client: %w", err)
	}
	defer storageClient.Close()
	object := checkpointObject{storageClient.Bucket(cfg.bucket).Object(cfg.object)}
	state, generation, err := object.load(startup)
	if err != nil {
		return err
	}
	source, err := openCountSubscription(startup, cfg)
	if err != nil {
		return err
	}
	metricClient, err := monitoring.NewService(startup, option.WithScopes(monitoring.MonitoringReadScope))
	if err != nil {
		return fmt.Errorf("open Monitoring read client: %w", err)
	}
	monitor := monitorReader{metricClient, cfg.project, cfg.lanes}
	output := json.NewEncoder(os.Stdout)
	worker := evaluator{
		store:         object,
		generation:    generation,
		state:         state,
		ack:           source.ack,
		emit:          func(r reading) error { return output.Encode(r) },
		logger:        logger,
		relayRequired: cfg.batched,
	}
	return worker.run(ctx, source, monitor, health)
}
