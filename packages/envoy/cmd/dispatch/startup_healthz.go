package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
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
	client       *bus.Client
	outbox       outboxStatus
	presence     *streamPresence
	roleDelivery string
	access       natsAccesses
}

type fleetPodHealth struct {
	FleetPods      []startup.FleetPod `json:"fleet_pods"`
	FleetPodsAgeMS *int64             `json:"fleet_pods_age_ms"`
}

type outboxStatus interface {
	Status() bus.ReplyPathStatus
}

type outboxBody struct {
	OutboxNATS    *bool   `json:"outbox_nats"`
	OutboxInbox   *string `json:"outbox_inbox"`
	OutboxRefused *string `json:"outbox_inbox_refused"`
	OneAtATime    *bool   `json:"outbox_one_at_a_time"`
}

func outboxProbe(outbox outboxStatus, oneAtATime bool) (ready bool, body outboxBody) {
	if outbox == nil {
		return true, body
	}
	status := outbox.Status()
	up, inbox := status.Up, replyPathStateName(status.State)
	body.OutboxNATS, body.OutboxInbox, body.OneAtATime = &up, &inbox, &oneAtATime
	if refused, ok := status.Settled.(bus.RefusedOutcome); ok {
		body.OutboxRefused = &refused.Reason
	}
	return status.Ready(), body
}

func replyPathStateName(state bus.ReplyPathState) string {
	switch state {
	case bus.ReplyPending:
		return "pending"
	case bus.ReplyConfirmed:
		return "confirmed"
	case bus.ReplyRefused:
		return "refused"
	}
	return "not_subscribed"
}

func dispatchHandler(handler http.Handler, registry *metrics.Registry, database *store.Store, release *readiness.Build, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, documentDeleteFile string) http.Handler {
	mux := http.NewServeMux()
	mountDispatchHandlers(mux, handler, registry, database, release, d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, documentDeleteFile)
	return refuseContentSniffing(routes.ServiceDescLink(mux))
}

func mountDispatchHandlers(mux routing.Mux, handler http.Handler, registry *metrics.Registry, database *store.Store, release *readiness.Build, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, documentDeleteFile string) {
	healthzPath.Handle(mux, healthzHandler(database, clock.Real(), d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, documentDeleteFile))
	readyzPath.HandleFunc(mux, readyzHandler(database, release, nats.outbox, nats.access))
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
	cause := githubreads.PublicCause(row.Cause)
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
	issuers issuers, reads *gitHubReads, documentDeleteFile string) http.HandlerFunc {
	var reportedCommit *string
	if commit != "" {
		reportedCommit = &commit
	}
	notificationStream := []string{notificationStreamName}
	if probeClock == nil {
		probeClock = clock.Real()
	}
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
		var roster *fleetPodHealth
		var rosterStarted time.Time
		if announcer != nil {
			roster = &fleetPodHealth{}
		}
		probeCtx := req.Context()
		if databaseOK && roster != nil {
			bounded, cancel := d.WithTimeout(probeClock, probeCtx, store.HealthProbeTimeout)
			defer cancel()
			probeCtx = bounded
		}
		if databaseOK {
			version, err := database.Pool.HealthyOnBy(probeCtx, probeClock, d)
			if err != nil {
				slog.Warn("dispatch: health probe failed", "error", err)
				databaseOK = false
			} else {
				schemaVersion = &version
			}
		}
		if databaseOK && roster != nil {
			rosterStarted = probeClock.Now()
			pods, err := announcer.FleetPods(probeCtx)
			if err != nil {
				slog.Warn("dispatch: live pod roster probe failed", "error", err)
			} else {
				roster.FleetPods = pods
			}
		}
		var natsOK *bool
		if nats.client != nil {
			connected := nats.client.Connected()
			natsOK = &connected
		}
		outboxReady, outbox := outboxProbe(nats.outbox, publisher.OneAtATime())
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
		ok := databaseOK && outboxReady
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
		if roster != nil && roster.FleetPods != nil {
			ageMS := probeClock.Now().Sub(rosterStarted).Milliseconds()
			roster.FleetPodsAgeMS = &ageMS
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(struct {
			OK   bool  `json:"ok"`
			DB   bool  `json:"db"`
			NATS *bool `json:"nats"`
			outboxBody
			MissingStreams     []string             `json:"missing_streams"`
			RoleDelivery       string               `json:"role_delivery"`
			RoleServiceReplies *envoybus.ReplyState `json:"role_service_replies"`
			Files              *bool                `json:"files"`
			SignIn             *bool                `json:"signin"`
			ServiceTokens      *bool                `json:"service_tokens"`
			GitHub             *gitHubReadsMember   `json:"github"`
			Commit             *string              `json:"commit"`
			FleetCommit        *string              `json:"fleet_commit"`
			*fleetPodHealth
			SchemaVersion   *int   `json:"schema_version"`
			OutboxPublisher bool   `json:"outbox_publisher"`
			IdempotencyKeys bool   `json:"idempotency_keys"`
			DocumentDelete  string `json:"document_delete"`
			// kept for one release: decisions-step
			DecisionsStepOwed *int64 `json:"decisions_step_owed,omitempty"`
		}{
			OK: ok, DB: databaseOK, NATS: natsOK, outboxBody: outbox, MissingStreams: missingStreams,
			RoleDelivery: nats.roleDelivery, RoleServiceReplies: nats.access.stateOf(roleServiceReplies),
			Files: filesOK, SignIn: signInOK, ServiceTokens: serviceTokensOK,
			GitHub: reads.member(), Commit: reportedCommit, FleetCommit: announcer.FleetCommit(), fleetPodHealth: roster, SchemaVersion: schemaVersion,
			OutboxPublisher: publisher.Publishing(), IdempotencyKeys: true,
			DocumentDelete: deleteflag.Read(documentDeleteFile).Mode(),
			// kept for one release: decisions-step
			DecisionsStepOwed: decisions.OwedTotal(),
		})
	}
}
