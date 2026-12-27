//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
)

const notificationStreamName = bus.Stream

type natsHealth struct {
	client      *bus.Client
	inboxPrefix string
	presence    *streamPresence
}

func dispatchHandler(handler http.Handler, registry *metrics.Registry, database *store.Store, release *readiness.Build, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, latch *api.Latch) http.Handler {
	mux := http.NewServeMux()
	mountDispatchHandlers(mux, handler, registry, database, release, d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, latch)
	return refuseContentSniffing(routes.ServiceDescLink(mux))
}

func mountDispatchHandlers(mux routing.Mux, handler http.Handler, registry *metrics.Registry, database *store.Store, release *readiness.Build, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, latch *api.Latch) {
	healthzPath.Handle(mux, healthzHandler(database, clock.Real(), d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, latch))
	readyzPath.HandleFunc(mux, readyzHandler(database, release))
	livezPath.HandleFunc(mux, livez)
	metricsPath.Handle(mux, registry.Handler())
	routerPath.Handle(mux, handler)
}

func registerStreamMetric(registry *metrics.Registry, presence *streamPresence) {
	if presence == nil {
		return
	}
	labels := [][2]string{{"stream", notificationStreamName}}
	samples := []metrics.GaugeSample{{Labels: labels}, {Labels: labels, Value: 1}}
	registry.NewGaugeSetFunc("envoy_dispatch_nats_stream_missing", "Whether the last read found the NATS stream missing", func() []metrics.GaugeSample {
		switch presence.state() {
		case streamPresent:
			return samples[:1]
		case streamMissing:
			return samples[1:]
		default:
			return nil
		}
	})
}

func refuseContentSniffing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

type issuers struct {
	signIn        *oidc.CodeFlow
	serviceTokens *oidc.VerifierSet
}

type gitHubReads struct {
	runs              map[githubreads.Read]bool
	ciReconcileActive func() bool
	recordCopy        *githubreads.Copy
}

type gitHubReadState string

const (
	gitHubReadSucceeded gitHubReadState = "succeeded"
	gitHubReadFailed    gitHubReadState = "failed"
	gitHubReadNoAttempt gitHubReadState = "no_attempt"
	gitHubReadUnknown   gitHubReadState = "unknown"
	gitHubReadOff       gitHubReadState = "off"
)

type gitHubReadEntry struct {
	State gitHubReadState `json:"state"`
	At    *time.Time      `json:"at"`
	Cause *string         `json:"cause"`
}

func gitHubReadEntryOf(read githubreads.Read, runs, loaded bool, rows map[githubreads.Read]githubreads.Recorded) gitHubReadEntry {
	if !runs {
		return gitHubReadEntry{State: gitHubReadOff}
	}
	if !loaded {
		return gitHubReadEntry{State: gitHubReadUnknown}
	}
	row, recorded := rows[read]
	if !recorded {
		return gitHubReadEntry{State: gitHubReadNoAttempt}
	}
	at := row.At.UTC()
	if row.Succeeded {
		return gitHubReadEntry{State: gitHubReadSucceeded, At: &at}
	}
	cause := row.Cause
	return gitHubReadEntry{State: gitHubReadFailed, At: &at, Cause: &cause}
}

type gitHubReadsMember struct {
	WebhookRedelivery  gitHubReadEntry `json:"webhook_redelivery"`
	ArchitectureImport gitHubReadEntry `json:"architecture_import"`
	DeliveryReconcile  gitHubReadEntry `json:"delivery_reconcile"`
	CIReconcile        gitHubReadEntry `json:"ci_reconcile"`
}

func (g *gitHubReads) member() *gitHubReadsMember {
	if g == nil {
		return nil
	}
	rows, loaded := g.recordCopy.Rows()
	entry := func(read githubreads.Read) gitHubReadEntry {
		runs := g.runs[read]
		if read == githubreads.CIReconcile && g.ciReconcileActive != nil {
			runs = g.ciReconcileActive()
		}
		return gitHubReadEntryOf(read, runs, loaded, rows)
	}
	return &gitHubReadsMember{
		WebhookRedelivery:  entry(githubreads.WebhookRedelivery),
		ArchitectureImport: entry(githubreads.ArchitectureImport),
		DeliveryReconcile:  entry(githubreads.DeliveryReconcile),
		CIReconcile:        entry(githubreads.CIReconcile),
	}
}

func healthzHandler(database *store.Store, probeClock clock.Clock, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, latch *api.Latch) http.HandlerFunc {
	var reportedCommit *string
	if commit != "" {
		reportedCommit = &commit
	}
	notificationStream := []string{notificationStreamName}
	return func(w http.ResponseWriter, req *http.Request) {
		var filesOK *bool
		filesProbed := make(chan struct{})
		if fileStore != nil {
			go func() {
				defer close(filesProbed)
				reachable := true
				if err := fileStore.Healthy(req.Context()); err != nil {
					slog.Warn("dispatch: file store probe failed", "error", err)
					reachable = false
				}
				filesOK = &reachable
			}()
		} else {
			close(filesProbed)
		}
		databaseOK := database != nil && database.Pool != nil
		var schemaVersion *int
		var records api.RecordRead
		if databaseOK {
			version, err := database.Pool.HealthyOnByThen(req.Context(), probeClock, d, func(ctx context.Context, q store.Queryer) {
				if state, err := api.ReadTurnOnRecord(ctx, q); err != nil {
					slog.Warn("dispatch: health probe could not read the native removal step's turn-on record", "error", err)
				} else {
					records.State, records.Read = state, true
				}
				if turnOff, err := api.ReadTurnOffRecord(ctx, q); err != nil {
					slog.Warn("dispatch: health probe could not read the native removal step's turn-off record", "error", err)
				} else {
					records.TurnOff, records.TurnOffRead = turnOff, true
				}
			})
			if err != nil {
				slog.Warn("dispatch: health probe failed", "error", err)
				databaseOK = false
			} else {
				schemaVersion = &version
			}
		}
		var natsOK *bool
		if nats.client != nil {
			connected := nats.client.Connected()
			natsOK = &connected
		}
		var signInOK, serviceTokensOK *bool
		if issuers.signIn != nil {
			discovered := issuers.signIn.Discovered()
			signInOK = &discovered
		}
		if issuers.serviceTokens != nil {
			discovered := issuers.serviceTokens.Discovered()
			serviceTokensOK = &discovered
		}
		<-filesProbed
		ok := databaseOK
		status := http.StatusOK
		if !ok {
			status = http.StatusServiceUnavailable
		}
		var missingStreams []string
		switch nats.presence.state() {
		case streamPresent:
			missingStreams = []string{}
		case streamMissing:
			missingStreams = notificationStream
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(struct {
			OK              bool                   `json:"ok"`
			DB              bool                   `json:"db"`
			NATS            *bool                  `json:"nats"`
			MissingStreams  []string               `json:"missing_streams"`
			Files           *bool                  `json:"files"`
			SignIn          *bool                  `json:"signin"`
			ServiceTokens   *bool                  `json:"service_tokens"`
			InboxPrefix     string                 `json:"inbox_prefix"`
			GitHub          *gitHubReadsMember     `json:"github"`
			Commit          *string                `json:"commit"`
			FleetCommit     *string                `json:"fleet_commit"`
			SchemaVersion   *int                   `json:"schema_version"`
			OutboxPublisher bool                   `json:"outbox_publisher"`
			IdempotencyKeys bool                   `json:"idempotency_keys"`
			NativeRemoval   api.NativeRemovalState `json:"native_removal"`
			// kept for one release: decisions-step
			DecisionsStepOwed *int64 `json:"decisions_step_owed,omitempty"`
		}{
			OK: ok, DB: databaseOK, NATS: natsOK, MissingStreams: missingStreams, Files: filesOK, SignIn: signInOK, ServiceTokens: serviceTokensOK,
			GitHub: reads.member(), Commit: reportedCommit, InboxPrefix: cmp.Or(nats.inboxPrefix, "_INBOX"), FleetCommit: announcer.FleetCommit(), SchemaVersion: schemaVersion,
			OutboxPublisher: publisher.Publishing(), IdempotencyKeys: true, NativeRemoval: latch.Healthz(records),
			// kept for one release: decisions-step
			DecisionsStepOwed: decisions.OwedTotal(),
		})
	}
}
