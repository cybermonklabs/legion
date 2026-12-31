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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/internal/buildversion"
)

const envPrefix = "ENVOY_INTAKE_BACKLOG_"

var (
	projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	pubsubID  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_~.%+\-]{2,254}$`)
)

type config struct {
	project, subscription, bucket, object, port string
	lanes                                       [laneCount]nativeIDs
}

func readConfig(env func(string) string) (config, error) {
	cfg := config{
		project:      env(envPrefix + "PROJECT"),
		subscription: env(envPrefix + "SUBSCRIPTION"),
		bucket:       env(envPrefix + "BUCKET"),
		object:       env(envPrefix + "OBJECT"),
		port:         env("PORT"),
		lanes: [laneCount]nativeIDs{
			{env(envPrefix + "CI_TOPIC"), env(envPrefix + "CI_SUBSCRIPTION")},
			{env(envPrefix + "OTHER_TOPIC"), env(envPrefix + "OTHER_SUBSCRIPTION")},
		},
	}
	if cfg.port == "" {
		cfg.port = "8080"
	}
	port, err := strconv.Atoi(cfg.port)
	if err != nil || port < 1 || port > 65535 {
		return config{}, errors.New("PORT must name a TCP port")
	}
	if !projectID.MatchString(cfg.project) {
		return config{}, fmt.Errorf("%sPROJECT must name the Google Cloud project", envPrefix)
	}
	name, sameProject := strings.CutPrefix(cfg.subscription, "projects/"+cfg.project+"/subscriptions/")
	if !sameProject || !pubsubID.MatchString(name) {
		return config{}, fmt.Errorf("%sSUBSCRIPTION must name the dedicated subscription in the configured project", envPrefix)
	}
	if cfg.bucket == "" || cfg.object != "checkpoint.json" {
		return config{}, fmt.Errorf("configure %sBUCKET and set %sOBJECT to checkpoint.json", envPrefix, envPrefix)
	}
	for _, ids := range cfg.lanes {
		if !pubsubID.MatchString(ids.topic) || !pubsubID.MatchString(ids.subscription) || name == ids.subscription {
			return config{}, errors.New("configure physical work topic and subscription IDs distinct from the count subscription")
		}
	}
	if cfg.lanes[ci].topic == cfg.lanes[other].topic || cfg.lanes[ci].subscription == cfg.lanes[other].subscription {
		return config{}, errors.New("the two work lanes must have distinct topics and subscriptions")
	}
	return cfg, nil
}

func main() {
	started := time.Now().UTC()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("started_at", started)
	logger.Info("intake backlog evaluator starting", "build", buildversion.ConnectionBuild())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := readConfig(os.Getenv)
	if err == nil {
		err = serve(ctx, cfg, logger)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("intake backlog evaluator stopped", "error", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, cfg config, logger *slog.Logger) error {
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
	workerErr := evaluateService(ctx, cfg, logger, &health)
	select {
	case httpErr := <-httpResult:
		if !errors.Is(httpErr, http.ErrServerClosed) {
			return httpErr
		}
	default:
	}
	return workerErr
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
	pubsubClient, err := pubsub.NewService(startup, option.WithScopes(pubsub.PubsubScope))
	if err != nil {
		return fmt.Errorf("open count subscription client: %w", err)
	}
	metricClient, err := monitoring.NewService(startup, option.WithScopes(monitoring.MonitoringReadScope))
	if err != nil {
		return fmt.Errorf("open Monitoring read client: %w", err)
	}
	source := countSubscription{pubsubClient, cfg.project, cfg.subscription}
	monitor := monitorReader{metricClient, cfg.project, cfg.lanes}
	output := json.NewEncoder(os.Stdout)
	worker := evaluator{
		store:      object,
		generation: generation,
		state:      state,
		ack:        source.ack,
		emit:       func(r reading) error { return output.Encode(r) },
		logger:     logger,
	}
	return worker.run(ctx, source, monitor, health)
}
