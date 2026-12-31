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
	regionID  = regexp.MustCompile(`^[a-z]+(-[a-z]+)+[0-9]+$`)
	podScopeID = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

type config struct {
	project, subscription, bucket, object, port string
	region, relayTopic                          string
	batched                                     bool
	lanes                                       [laneCount]nativeIDs
	pods                                        countPodScope
}

func readConfig(env func(string) string, relay bool) (config, error) {
	cfg := config{
		project:      env(envPrefix + "PROJECT"),
		subscription: env(envPrefix + "SUBSCRIPTION"),
		bucket:       env(envPrefix + "BUCKET"),
		object:       env(envPrefix + "OBJECT"),
		port:         env("PORT"),
		region:       env(envPrefix + "REGION"),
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
	if cfg.region != "" && !regionID.MatchString(cfg.region) {
		return config{}, fmt.Errorf("%sREGION must name the Google Cloud region", envPrefix)
	}
	if cfg.pods, err = readCountPodScope(env); err != nil {
		return config{}, err
	}
	if relay {
		cfg.relayTopic = env(envPrefix + "RELAY_TOPIC")
		topic, sameProject := strings.CutPrefix(cfg.relayTopic, "projects/"+cfg.project+"/topics/")
		if cfg.region == "" || !sameProject || !pubsubID.MatchString(topic) {
			return config{}, fmt.Errorf("configure %sREGION and a %sRELAY_TOPIC in the same project", envPrefix, envPrefix)
		}
		return cfg, nil
	}
	switch env(envPrefix + "BATCHED") {
	case "":
	case "1":
		cfg.batched = true
		if cfg.region == "" {
			return config{}, fmt.Errorf("%sREGION is required for batched counts", envPrefix)
		}
	default:
		return config{}, fmt.Errorf("%sBATCHED must be 1 when set", envPrefix)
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

func readCountPodScope(env func(string) string) (countPodScope, error) {
	keys := []string{"KUBERNETES_CLUSTER", "KUBERNETES_LOCATION", "KUBERNETES_NAMESPACE", "RECEIVER_CONTAINER", "LISTENER_CONTAINER"}
	var values [5]string
	configured := false
	for i, key := range keys {
		values[i] = env(envPrefix + key)
		configured = configured || values[i] != ""
	}
	if !configured {
		return countPodScope{}, nil
	}
	for i, key := range keys {
		if !podScopeID.MatchString(values[i]) {
			return countPodScope{}, fmt.Errorf("%s%s must name a Kubernetes or GKE resource when a Kubernetes count scope is configured", envPrefix, key)
		}
	}
	if values[3] == values[4] {
		return countPodScope{}, fmt.Errorf("%sRECEIVER_CONTAINER must differ from %sLISTENER_CONTAINER", envPrefix, envPrefix)
	}
	return countPodScope{cluster: values[0], location: values[1], namespace: values[2], receiver: values[3], listener: values[4]}, nil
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
