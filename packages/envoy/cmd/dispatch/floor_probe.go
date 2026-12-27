package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
)

const floorProbeInterval = 5 * time.Minute

const admittedFloorProbesMetric = "envoy_dispatch_listener_floor_probes_admitted_total"

type floorProbe struct {
	database    *store.Store
	urls        []string
	environment func(string) (string, bool)
	hub         string
	admitted    *metrics.Counter
}

func (state *startupState) startFloorProbe() {
	if state.natsClient == nil || !presentsServiceToken(state.env.lookup) {
		return
	}
	urls := state.envoyConfig.Envoy.NatsURLs
	probe := &floorProbe{
		database: state.database, urls: urls, environment: state.env.lookup, hub: natsHub(urls),
		admitted: state.met.NewCounter(admittedFloorProbesMetric,
			"Connections below the listener protocol floor that the NATS hub admitted from this process's floor probe, by hub: the host and port of the first server NATS_URLS names"),
	}
	probe.admitted.Declare([2]string{"hub", probe.hub})
	go probe.run(state.ctx, cmp.Or(state.boot.FloorProbeInterval, floorProbeInterval))
}

func presentsServiceToken(environment func(string) (string, bool)) bool {
	_, file := environment(natscred.ServiceTokenFileEnvVar)
	_, google := environment(natscred.ServiceGoogleAudienceEnvVar)
	return file || google
}

func natsHub(urls []string) string {
	server := "nats://127.0.0.1:4222"
	if len(urls) > 0 {
		server = urls[0]
	}
	if !strings.Contains(server, "://") {
		server = "nats://" + server
	}
	parsed, err := url.Parse(server)
	if err != nil {
		return "unreadable"
	}
	return parsed.Host
}

func (p *floorProbe) run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		p.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *floorProbe) pass(ctx context.Context) {
	armed, err := release1Armed(ctx, p.database)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the listener floor was not probed; the next pass tries again", "error", err)
		}
		return
	}
	if !armed {
		return
	}
	admitted, err := envoybus.ProbeListenerFloor("dispatch-floor-probe", p.urls, p.environment)
	if admitted {
		p.admitted.Inc([2]string{"hub", p.hub})
		slog.Warn("dispatch: the NATS hub admitted a connection below the listener protocol floor", "hub", p.hub)
		return
	}
	slog.Info("dispatch: the NATS hub did not admit the listener floor probe", "hub", p.hub, "error", err)
}

func release1Armed(ctx context.Context, database *store.Store) (bool, error) {
	installed, err := database.HasTable(ctx, database.Pool, "mirror_carry_armed")
	if err != nil || !installed {
		return false, err
	}
	var armed bool
	if err := database.Pool.QueryRow(ctx, `select coalesce((select armed from public.mirror_carry_armed), false)`).Scan(&armed); err != nil {
		return false, fmt.Errorf("read the later release's activation: %w", err)
	}
	return armed, nil
}
