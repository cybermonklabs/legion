package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func sessionHealthFields(sessions *session.SessionRegistry) *listenerwire.SessionCache {
	watchError := ""
	if err := sessions.WatchErr(); err != nil {
		watchError = err.Error()
	}
	_, goneHorizon := sessions.Windows()
	return &listenerwire.SessionCache{
		SessionCacheReady:  sessions.CacheReady(),
		SessionCacheSize:   sessions.CacheSize(),
		SessionWatchError:  watchError,
		SessionMaxAge:      sessions.TTL().String(),
		SessionGoneHorizon: goneHorizon.String(),
	}
}

const healthzDeadline = 5 * time.Second

type healthAnswer struct {
	code int
	body listenerwire.Health
}

func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[bus.Client], issuers func(*listenerwire.Health)) http.HandlerFunc {
	var interestsRead atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthzDeadline)
		defer cancel()
		answered := make(chan healthAnswer, 1)
		go func() {
			d := deps.Load()
			if d == nil {
				if names := missing.required(); len(names) > 0 {
					answered <- waitingForBuckets(names)
					return
				}
			}
			answered <- startingHealth(ctx, listenerHealth(ctx, d, missing, &interestsRead), starting)
		}()
		var answer healthAnswer
		select {
		case answer = <-answered:
		case <-ctx.Done():
			answer = healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{
				Status: listenerwire.HealthUnhealthy,
				Error:  "health checks did not finish within " + healthzDeadline.String(),
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		writeHealth(w, answer, issuers)
	}
}

func startingHealth(ctx context.Context, answer healthAnswer, starting *atomic.Pointer[bus.Client]) healthAnswer {
	if answer.body.Status != listenerwire.HealthStarting || starting == nil {
		return answer
	}
	ctx, cancel := context.WithTimeout(ctx, healthzBudget)
	defer cancel()
	if body := startingSelectionHealth(ctx, starting.Load()); body != nil {
		return healthAnswer{http.StatusServiceUnavailable, *body}
	}
	return answer
}

func sessionSelectionHealth(ctx context.Context, d *listenerDeps) error {
	if d.consumers == nil || d.consumers.consumers == nil {
		return nil
	}
	return d.consumers.consumers.SelectionHealth(ctx)
}

func listenerHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets, interestsRead *atomic.Bool) healthAnswer {
	if d == nil || !interestCopyRead(d, interestsRead) {
		return healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthStarting}}
	}
	unhealthy := func(body listenerwire.Health) healthAnswer {
		body.Status = listenerwire.HealthUnhealthy
		return healthAnswer{http.StatusServiceUnavailable, body}
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, storeRequestWaitOr(healthzBudget))
	defer cancel()
	if err := busAnswers(ctx, d); err != nil {
		return unhealthy(listenerwire.Health{Error: "nats unavailable"})
	}
	if roleLaneInactive(d.roleLane) {
		return unhealthy(listenerwire.Health{Error: errRoleLaneInactive.Error()})
	}
	held := missing.list()
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if err := c.cache.WatchErr(); err != nil {
			if len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV watcher", err, true)
		}
	}
	for _, c := range d.caches {
		if c.readsAnyOf(held) {
			continue
		}
		if answered, err := healthzPing(ctx, d.client.Connection(), c.cache); err != nil {
			if answered && errors.Is(err, nats.ErrStreamNotFound) && len(c.buckets) > 0 {
				if gone := readBuckets(ctx, d.client.JS(), c.buckets).missing; len(gone) > 0 {
					held = append(held, gone...)
					continue
				}
			}
			return dependencyHealth(c.name+" KV", err, !answered || c.cache.WatchErr() != nil ||
				errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, bus.ErrRequestLostWithConnection))
		}
	}
	response := listenerwire.Health{Status: listenerwire.HealthHealthy, ConsumerNames: string(d.client.ConsumerNames()), SessionCache: sessionHealthFields(d.sessions)}
	if d.ciStore == nil {
		response.CICache = "not_applicable"
	}
	report := d.receiver.report()
	if report.NoLease {
		response.Lease = listenerwire.LeaseUnavailable
	}
	if report.State != receiveActive {
		response.Role = listenerwire.RoleStandby
		response.ActiveInstance = report.Lease.ActiveInstance
		if report.State != receiveStandby {
			response.Receive = report.State.String()
		}
		if report.Deliverer {
			response.Status = listenerwire.HealthDegraded
		}
		if report.Failing > 0 {
			response.Error = "durable consumer unavailable: " + report.FailingReason
			failing := report.Failing.Milliseconds()
			response.ReceiveFailingMS = &failing
			if report.Stuck || report.Refused {
				return unhealthy(response)
			}
			response.Status = listenerwire.HealthDegraded
		}
		return okAnswer(ctx, response, d, held)
	}
	response.Role = listenerwire.RoleActive
	if !report.SubscriptionValid {
		return unhealthy(listenerwire.Health{Role: listenerwire.RoleActive, Error: "subscription inactive"})
	}
	consumerInfo, err := durableInfo(ctx, d.client, d.receiver.consumer)
	var unknown listenerwire.Health
	if err != nil {
		unknown = listenerwire.Health{ConsumerNames: "UNKNOWN", ConsumerNamesUnknown: fmt.Sprintf(
			"the durable consumer's read failed, so the %s naming mode this process runs is unconfirmed on the server: %v",
			d.client.ConsumerNames(), err)}
		response.ConsumerNames, response.ConsumerNamesUnknown = unknown.ConsumerNames, unknown.ConsumerNamesUnknown
	}
	switch {
	case errors.Is(err, nats.ErrConsumerNotFound):
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil && (ctx.Err() != nil || errors.Is(err, bus.ErrRequestLostWithConnection)):
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil:
		response.Status = listenerwire.HealthDegraded
		response.Error = "durable consumer unavailable: " + err.Error()
	case !report.deliversHere(consumerInfo):
		return dependencyHealth("durable consumer", errDurableUnbound, true)
	default:
		response.DurableLag = &listenerwire.DurableLag{NumAckPending: consumerInfo.NumAckPending, NumPending: consumerInfo.NumPending}
	}
	return okAnswer(ctx, response, d, held)
}

func interestCopyRead(d *listenerDeps, read *atomic.Bool) bool {
	if read.Load() {
		return true
	}
	if d.registry != nil && d.registry.Servable() != nil {
		return false
	}
	read.Store(true)
	return true
}

func roleClaimRepairHealthOf(report store.RoleClaimRepairReport) *listenerwire.RoleClaimRepair {
	health := &listenerwire.RoleClaimRepair{
		BoundSeconds: store.RoleClaimRepairBound.Seconds(),
		PutBack:      report.PutBack,
		TookOut:      report.TookOut,
	}
	if report.Completed > 0 {
		completedAt := report.CompletedAt.UTC().Format(time.RFC3339Nano)
		age := report.Age.Round(time.Millisecond).Seconds()
		health.CompletedAt, health.AgeSeconds = &completedAt, &age
	}
	return health
}

const healthzBudget = 3 * time.Second

func busAnswers(ctx context.Context, d *listenerDeps) error {
	conn := d.client.Connection()
	_, _, err := bus.Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, conn.FlushWithContext(ctx) })
	return err
}

func healthzPing(ctx context.Context, conn *nats.Conn, cache kvCache) (answered bool, err error) {
	_, answered, err = bus.Bounded(ctx, conn, func() (struct{}, error) { return struct{}{}, cache.Ping() })
	return answered, err
}

func dependencyHealth(dependency string, err error, terminal bool) healthAnswer {
	return dependencyHealthWith(dependency, err, terminal, listenerwire.Health{})
}

func dependencyHealthWith(dependency string, err error, terminal bool, extra listenerwire.Health) healthAnswer {
	statusCode := http.StatusOK
	status := listenerwire.HealthDegraded
	if terminal {
		statusCode = http.StatusServiceUnavailable
		status = listenerwire.HealthUnhealthy
	}
	extra.Status, extra.Error = status, dependencyUnavailable(dependency, err)
	return healthAnswer{statusCode, extra}
}

func okAnswer(ctx context.Context, response listenerwire.Health, d *listenerDeps, held []string) healthAnswer {
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(held)
	}
	for _, c := range d.caches {
		if c.readsReportedApart {
			continue
		}
		if err := c.cache.ReadErr(); err != nil {
			carryReport(&response, c.name+" KV read", err)
		}
	}
	if err := d.known.ReadErr(); err != nil {
		carryReport(&response, "known session KV read", err)
	}
	viewErr := d.registry.RoleViewErr()
	repair := d.registry.RoleClaimRepair()
	response.RoleClaimRepair = roleClaimRepairHealthOf(repair)
	if viewErr != nil {
		carryReport(&response, "role claim view", viewErr)
	} else if err := repair.Err(); err != nil {
		carryReport(&response, "role claim repair", err)
	} else if err := sessionSelectionHealth(ctx, d); err != nil {
		carryReport(&response, "session consumer selection bucket "+consumernames.SessionBucket, err)
	}
	stall, hookErr := d.client.HookStall()
	if stall < bus.RepairGrace {
		return healthAnswer{http.StatusOK, response}
	}
	dependency, stalled, extra := hookStallHealth(stall, hookErr)
	carryReport(&response, dependency, stalled)
	if extra.Bucket != "" {
		response.Bucket, response.Key = extra.Bucket, extra.Key
	}
	return healthAnswer{http.StatusOK, response}
}

func carryReport(response *listenerwire.Health, dependency string, err error) {
	reported := dependencyUnavailable(dependency, err)
	if response.Error != "" {
		reported = response.Error + "; " + reported
	}
	response.Status = listenerwire.HealthDegraded
	response.Error = reported
}

func writeHealth(w http.ResponseWriter, answer healthAnswer, issuers func(*listenerwire.Health)) {
	if issuers != nil {
		issuers(&answer.body)
	}
	w.WriteHeader(answer.code)
	_ = json.NewEncoder(w).Encode(answer.body)
}

func dependencyUnavailable(dependency string, err error) string {
	return dependency + " unavailable: " + err.Error()
}
