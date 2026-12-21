package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
)

// notificationStreamName is the stream the server reads and names: the start check and the
// presence watcher log it (stream_presence.go), registerStreamMetric labels its sample with it,
// and healthzHandler reports it in missing_streams. startup_healthz.go names it because its
// import of internal/bus is one that .golangci-boundaries.yml excludes, and stream_presence.go
// imports no internal/bus.
const notificationStreamName = bus.Stream

// natsHealth is the connection and notification stream presence reported by /healthz.
// Both are nil when NATS is disabled.
type natsHealth struct {
	client   *bus.Client
	presence *streamPresence
}

// dispatchHandler mounts the three probes the process serves - /healthz, /livez and /metrics -
// above every dashboard and API route, so each is answered whatever the router is doing. Go's
// ServeMux prefers the longer pattern, so "GET /healthz", "GET /livez" and "GET /metrics" win
// over the router's "/", which is also what keeps a scrape of /metrics from falling through to
// the SPA shell the router answers an unknown path with. /livez answers 204 and touches nothing:
// it says only that the process answers, for a liveness or startup probe, which must not wait on
// or fail with Postgres, NATS or the file store. /metrics is unauthenticated like the other two,
// so whoever reaches Dispatch's HTTP port can read it, and registry serves it.
//
// d is the end of the /healthz database probe's bound, armed on clock.Real
// (store.Pool.HealthyOnByThen): main passes the zero value, which keeps store.HealthProbeTimeout, and
// so do the tests of that bound; the other tests that probe a database pass the test's give-up
// (clock.DeadlineAt(testwait.GiveUpAt(t))).
//
// The handler it returns is the server's root handler, so refuseContentSniffing around it holds
// every answer the process writes.
func dispatchHandler(handler http.Handler, registry *metrics.Registry, database *store.Store, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, latch *api.Latch) http.Handler {
	mux := http.NewServeMux()
	mountDispatchHandlers(mux, handler, registry, database, d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, latch)
	return refuseContentSniffing(routes.ServiceDescLink(mux))
}

func mountDispatchHandlers(mux routing.Mux, handler http.Handler, registry *metrics.Registry, database *store.Store, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
	// kept for one release: decisions-step
	decisions *docs.DecisionStep,
	issuers issuers, reads *gitHubReads, latch *api.Latch) {
	healthzPath.Handle(mux, healthzHandler(database, d, nats, publisher, fileStore, commit, announcer,
		// kept for one release: decisions-step
		decisions,
		issuers, reads, latch))
	livezPath.HandleFunc(mux, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	metricsPath.Handle(mux, registry.Handler())
	routerPath.Handle(mux, handler)
}

// registerStreamMetric publishes a sample only when a read determined presence. With NATS
// disabled, the metric family itself is absent.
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

// refuseContentSniffing writes `X-Content-Type-Options: nosniff` on every answer, before the
// handler below it runs, so the header is set whoever writes the answer and whatever it answers:
// a probe, a route of the API table, the 404 of a path no route answers, a sign-in route, the
// GitHub proxy, or a refusal the router gives before any route. A browser that reads a body as a
// type it guessed from the bytes, rather than the type the answer names, can run text a person
// wrote as a page of Dispatch's own origin.
//
// The API table sets the same header on its own answers (api.compressAnswers), for the entry
// points that serve that table without this wrapper; setting the same value twice changes
// nothing.
func refuseContentSniffing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// issuers are the OIDC issuers the process discovers in the background, as /healthz reports them:
// the sign-in issuer's code flow and the service-account token verifiers, each nil when boot
// configures none. service_tokens is true once every service-token issuer is discovered.
type issuers struct {
	signIn        *oidc.CodeFlow
	serviceTokens *oidc.VerifierSet
}

// gitHubReads is what /healthz names the GitHub reads from (githubreads): which of the four this
// process runs, and its copy of the record of each read's newest attempt. main builds it only
// where a GitHub App is configured, and nil names none (`github: null`).
type gitHubReads struct {
	// runs holds true for each read whose loop this process runs.
	runs map[githubreads.Read]bool
	// recordCopy is the copy githubreads.Copy.Run keeps, which a write by any process refreshes.
	recordCopy *githubreads.Copy
}

// gitHubReadState is the state /healthz names for one GitHub read.
type gitHubReadState string

const (
	// gitHubReadSucceeded: the newest recorded attempt sent requests to GitHub and noted no
	// failure.
	gitHubReadSucceeded gitHubReadState = "succeeded"
	// gitHubReadFailed: the newest recorded attempt noted a failure.
	gitHubReadFailed gitHubReadState = "failed"
	// gitHubReadNoAttempt: the record holds no attempt of the read yet.
	gitHubReadNoAttempt gitHubReadState = "no_attempt"
	// gitHubReadUnknown: this process has not read the record yet.
	gitHubReadUnknown gitHubReadState = "unknown"
	// gitHubReadOff: this process does not run the read.
	gitHubReadOff gitHubReadState = "off"
)

// gitHubReadEntry is one read's entry in /healthz's github member. gitHubReadEntryOf alone makes
// one: it sets At only where the state is an attempt the record holds, and Cause only where that
// attempt failed, so no entry says failed without its cause, or names a time or a cause its state
// does not carry.
type gitHubReadEntry struct {
	State gitHubReadState `json:"state"`
	// At is when the newest attempt was recorded, by the database's clock, in UTC.
	At *time.Time `json:"at"`
	// Cause is the newest attempt's first failure, at most githubreads.CauseLimit bytes.
	Cause *string `json:"cause"`
}

// gitHubReadEntryOf is read's entry: off when this process does not run it (runs false), unknown
// before the copy's first load (loaded false), no_attempt when the copy holds no row for it, and
// otherwise the row's own outcome, with its time, and with its cause when it failed.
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

// gitHubReadsMember is /healthz's github member: one entry for each read, in the order
// githubreads.Reads names them. It is a struct and not a map so that the keys keep that order.
type gitHubReadsMember struct {
	WebhookRedelivery  gitHubReadEntry `json:"webhook_redelivery"`
	ArchitectureImport gitHubReadEntry `json:"architecture_import"`
	DeliveryReconcile  gitHubReadEntry `json:"delivery_reconcile"`
	CIReconcile        gitHubReadEntry `json:"ci_reconcile"`
}

// member is the github member of one answer, nil where no App is configured. It reads the copy
// once, so the four entries come from one load, and reads nothing else.
func (g *gitHubReads) member() *gitHubReadsMember {
	if g == nil {
		return nil
	}
	rows, loaded := g.recordCopy.Rows()
	entry := func(read githubreads.Read) gitHubReadEntry {
		return gitHubReadEntryOf(read, g.runs[read], loaded, rows)
	}
	return &gitHubReadsMember{
		WebhookRedelivery:  entry(githubreads.WebhookRedelivery),
		ArchitectureImport: entry(githubreads.ArchitectureImport),
		DeliveryReconcile:  entry(githubreads.DeliveryReconcile),
		CIReconcile:        entry(githubreads.CIReconcile),
	}
}

// healthzHandler answers the readiness probe: 200 while this process can serve requests, which is
// while Postgres answers on the health pool's own connection, and 503 while it does not; `ok` says
// the same. The store's block schema never decides it: a store a newer build migrated is installed
// at this build's own version (pmdoc.Install), and the process keeps serving, so a release that
// ships a type migration takes no process of the previous build out of service. Nothing
// here waits on the shared pool, and each probe bounds its own wait (store.HealthProbeTimeout, or
// the end d gives it, and files.HealthTimeout), which records why a probe that answers late is
// as bad as one that never answers. The database and file-store probes run side by side: each
// takes up to two seconds, and one after the other they would take four, past the three-second
// prober (the compose healthcheck and the deploy script). A probe that fails while the database is
// unreachable is right for readiness and wrong for liveness: a liveness probe on it would restart
// every server process during a database failover.
//
// `nats` reports whether the server's publisher is connected to NATS (null when NATS is disabled),
// and that is all it does: it never decides `ok`. A process serves reads and writes while the bus
// is down or cut, and its outbox publishes what was written once the bus answers again, so a probe
// that failed with the bus would take every server process out of service at once for an outage
// each of them can serve through. The client declares a cut connection lost within seconds even
// when no packet comes back to say so (bus.WithSilentCutDetection), so the field follows the bus
// that closely. A check that needs the bus asserts `nats: true` itself, as the e2e scripts do.
//
// `missing_streams` is [] when the last accepted read found the notification stream,
// ["ENVOY_NOTIFICATIONS"] when it found the stream missing, and null when presence is unknown
// or NATS is disabled. It reads this process's cached answer, adds no bus request, and never
// decides `ok` or the status.
//
// Where a file store is configured, `files` reports whether its bucket answered, and likewise
// never decides `ok`: a bucket outage, a slow HeadBucket or a grant someone changed would
// otherwise take documents, asks and comments down with the files. A deploy check that wants the
// bucket asserts `files: true` itself.
//
// Where a sign-in issuer is configured, `signin` reports whether its discovery document has been
// read, and where a service-account token issuer is, `service_tokens` reports the same of that
// one; each is null when not configured. Neither decides `ok`: a process whose issuer is down
// serves agents and the people whose confirmation stands, answers only what needs the issuer 503,
// and discovers it in the background (oidc.CodeFlow.Run, oidc.LazyVerifier.Run), so failing the
// probe would take that service away for an outage it serves through. A deploy check that needs
// sign-in asserts `signin: true` itself.
//
// Where a GitHub App is configured, `github` names each GitHub read Dispatch makes under a lease
// (githubreads), `webhook_redelivery`, `architecture_import`, `delivery_reconcile` and
// `ci_reconcile` in that order, each with its newest attempt's `state`, `at` and `cause`; with no
// App it is null. The state is `succeeded` when that attempt sent GitHub requests and noted no
// failure, `failed` when it noted one, `no_attempt` while the record holds none, `unknown` before
// this process has read the record, and `off` where this process does not run the read (no App
// private key, or no NATS for the redelivery sweep and the CI reconcile). `at` is when a
// succeeded or failed attempt was recorded, by the database's clock, and `cause` a failed one's
// first failure, cut to githubreads.CauseLimit bytes; each is null where the state carries none.
// It never decides `ok` or the status: a process serves everything but GitHub's own reads while
// GitHub fails, so failing the probe would take every server process out of service for an outage
// each of them serves through. It is read from this process's copy of the record
// (githubreads.Copy), which a write by any process refreshes, so it adds no statement to the
// database and waits on nothing. The delivery intakes read GitHub too, for each webhook event, and
// report through `delivery_reconcile`: the delivery reconcile reads the same pull requests and
// runs with the same App every interval, so a failure of those reads shows there within one pass.
//
// Beside those it reports what is deployed: `commit`, the legion commit this process's binary
// was built from (null when the build did not stamp one), `fleet_commit`, the commit of the latest
// announcement that every live server process serves one build (startup.Announcer.FleetCommit:
// null when there is none, or before this process's announcer has first read the table, and up
// to one announcer interval behind the table, a read the announcer makes anyway, so the probe
// adds no statement to the database), and `schema_version`, the highest migration the database
// has applied, read by the same probe (null when the database did not answer). A deploy check
// compares commit and schema_version with the commit its image pin names and that commit's
// migrations, so neither is ever filled with a guess.
//
// `outbox_publisher` says whether this process publishes the events outbox now: true while it
// holds the outbox's publisher hold and the hold's deadline has not passed, false when it stands
// by, lost the hold, or runs with NATS disabled (publisher nil). One process of a deployment
// publishes at a time, so a healthy process may well report false, and it never decides `ok`.
//
// `idempotency_keys` is true on every build that judges a write's Idempotency-Key (INFRA-258,
// api/request_keys.go): the deploy check reads it (scripts/e2e/lib/dispatch-keyed-comment.ts), since
// an earlier Dispatch ignores the header and would run a retried write again. It is a fact of the
// binary, never of the probe, so it is true whatever the database or NATS answer.
//
// `native_removal` is the native follow-removal step (api.NativeRemovalState, which the latch
// builds, Latch.Healthz): `setting` is DISPATCH_NATIVE_REMOVAL_STEP as the boot read it, which the
// latch alone holds, and `record`, `turned_on_at` and `step` come from one read of the turn-on
// record that this answer's database probe makes, a statement of its own on the probe's connection
// after the schema read (store.Pool.HealthyOnByThen), so the step is reported on exactly while the
// record exists, with no lag. `turn_off_record` comes from a read of the turn-off record, a
// statement of its own after that one. A read that fails, or that never ran because the schema read
// failed, is reported `read_failed`, with the step off where it is the turn-on record's, and its
// error goes to the log alone, since `/healthz` needs no sign-in. Nothing of the object decides
// `db`, `ok` or the status: the readiness probe is a plain read of /healthz, so a 503 for a failed
// read of the record would take every process out of service.
//
// `decisions_step_owed` is one number: the sum of what the decisions step's last pass found the
// restore and the conversion still owe (docs.DecisionStepOwed.Total) - the decisions documents
// still standing, the answered asks whose block left their spec, and the stored lists of gated
// steps that hold `decisions`. The step logs the three parts at each count. A deploy check reads
// the member at zero as the step having nothing left to do. It is absent until a tick of the step
// has counted - the boot's pass counts nothing (docs.DecisionStep.Boot), and
// DISPATCH_TEST_HOLD_DECISIONS_STEP holds the tick for as long as it is set - and it is read from
// the step, so the probe adds no statement to the database. It never decides `ok`.
func healthzHandler(database *store.Store, d clock.Deadline, nats natsHealth, publisher *outbox.Outbox, fileStore files.Store, commit string, announcer *startup.Announcer,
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
			// Request-scoped probe, joined before the response; not a process background loop.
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
			// A 503 that records no reason works against the point of the probe: a closed
			// pool, a deadline on a stalled link, an authentication failure and a refused
			// dial are four incidents with four next steps, and the body distinguishes
			// none of them. One line per failed poll, for as long as the outage lasts.
			version, err := database.Pool.HealthyOnByThen(req.Context(), clock.Real(), d, func(ctx context.Context, q store.Queryer) {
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
			GitHub: reads.member(), Commit: reportedCommit, FleetCommit: announcer.FleetCommit(), SchemaVersion: schemaVersion,
			OutboxPublisher: publisher.Publishing(), IdempotencyKeys: true, NativeRemoval: latch.Healthz(records),
			// kept for one release: decisions-step
			DecisionsStepOwed: decisions.OwedTotal(),
		})
	}
}
