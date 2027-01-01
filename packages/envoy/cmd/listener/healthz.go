package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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

func healthzHandler(deps *atomic.Pointer[listenerDeps], missing *missingBuckets, starting *atomic.Pointer[startingListener], issuers func(*listenerwire.Health)) http.HandlerFunc {
	var ready firstReadiness
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthzDeadline)
		defer cancel()
		answered := make(chan healthAnswer, 1)
		go func() {
			if d := deps.Load(); d != nil {
				answered <- listenerHealth(ctx, d, missing, &ready)
				return
			}
			if names := missing.required(); len(names) > 0 {
				answered <- waitingForBuckets(missing.finding(names))
				return
			}
			answered <- startingHealth(ctx, starting)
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

func startingHealth(ctx context.Context, starting *atomic.Pointer[startingListener]) healthAnswer {
	if starting != nil {
		ctx, cancel := context.WithTimeout(ctx, healthzBudget)
		defer cancel()
		if refused := startingSelectionHealth(ctx, starting.Load()); refused != nil {
			return healthAnswer{http.StatusServiceUnavailable, *refused}
		}
	}
	return healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthStarting}}
}

func sessionSelectionHealth(ctx context.Context, d *listenerDeps) error {
	if d.consumers == nil || d.consumers.consumers == nil {
		return nil
	}
	return d.consumers.consumers.SelectionHealth(ctx)
}

func sessionNamingMode(d *listenerDeps) consumernames.Mode {
	if d.consumers != nil && d.consumers.consumers != nil && d.consumers.consumers.Fresh() {
		return consumernames.ModeFresh
	}
	return consumernames.ModeFixed
}

type firstReadiness struct {
	interests, sessions, lease, selection atomic.Bool
}

func latched(fact *atomic.Bool, proven func() bool) bool {
	if fact.Load() {
		return true
	}
	if !proven() {
		return false
	}
	fact.Store(true)
	return true
}

func (f *firstReadiness) hold(ctx context.Context, d *listenerDeps, answer healthAnswer) healthAnswer {
	copies := f.unreadCopies(d.registry, d.sessions) == nil
	lease := latched(&f.lease, func() bool {
		report := d.receiver.report()
		return report.NoLease || report.Lease.Ready
	})
	held := listenerwire.Health{Status: listenerwire.HealthStarting}
	selection := latched(&f.selection, func() bool {
		unadmitted := selectionUnadmitted(ctx, d)
		if unadmitted != nil {
			held = *unadmitted
		}
		return unadmitted == nil
	})
	if copies && lease && selection {
		return answer
	}
	switch reported := answer.body.Error; {
	case strings.Contains(reported, held.Error):
		held.Error = reported
	case reported != "":
		held.Error += "; " + reported
	}
	held.MissingBuckets, held.ReceiveFailingMS = answer.body.MissingBuckets, answer.body.ReceiveFailingMS
	return healthAnswer{http.StatusServiceUnavailable, held}
}

func selectionUnadmitted(ctx context.Context, d *listenerDeps) *listenerwire.Health {
	if sessionNamingMode(d) != consumernames.ModeFresh {
		return nil
	}
	state, err := d.consumers.consumers.SelectionState(ctx)
	if refused := selectionStateHealth(state, err); refused != nil {
		return refused
	}
	if err == nil {
		return nil
	}
	return &listenerwire.Health{
		Status: listenerwire.HealthStarting,
		Error:  dependencyUnavailable("session consumer selection bucket "+consumernames.SessionBucket, err),
	}
}

func unhealthy(body listenerwire.Health) healthAnswer {
	body.Status = listenerwire.HealthUnhealthy
	return healthAnswer{http.StatusServiceUnavailable, body}
}

func listenerHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets, ready *firstReadiness) healthAnswer {
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, storeRequestWaitOr(healthzBudget))
	defer cancel()
	answer := runningHealth(ctx, d, missing)
	if answer.code != http.StatusOK {
		return answer
	}
	if d.receiver != nil && d.receiver.undecided != nil {
		ready = d.receiver.undecided.copies
	}
	return ready.hold(ctx, d, answer)
}

func runningHealth(ctx context.Context, d *listenerDeps, missing *missingBuckets) healthAnswer {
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
	response := listenerwire.Health{Status: listenerwire.HealthHealthy, ConsumerNames: string(sessionNamingMode(d)), SessionCache: sessionHealthFields(d.sessions)}
	if d.ciStore == nil {
		response.CICache = "not_applicable"
	}
	return receiveHealth(ctx, response, d, missing, held)
}

func carryLease(response *listenerwire.Health, report receiveReport) {
	if report.NoLease {
		response.Lease = listenerwire.LeaseUnavailable
	}
	if report.Lease.FailingReason != "" {
		carryReport(response, "delivery lease", errors.New(report.Lease.FailingReason))
		failing := report.Lease.Failing.Milliseconds()
		response.ReceiveFailingMS = &failing
	}
}

func standbyHealth(ctx context.Context, response listenerwire.Health, report receiveReport, d *listenerDeps, missing *missingBuckets, held []string) healthAnswer {
	response.Role = listenerwire.RoleStandby
	response.ActiveInstance = report.Lease.ActiveInstance
	if report.State != receiveStandby {
		response.Receive = report.State.String()
	}
	if report.Deliverer {
		response.Status = listenerwire.HealthDegraded
	}
	carryLease(&response, report)
	if report.Failing > 0 {
		carryReport(&response, "durable consumer", errors.New(report.FailingReason))
		failing := max(report.Failing, report.Lease.Failing).Milliseconds()
		response.ReceiveFailingMS = &failing
		if report.Stuck || report.Refused {
			return unhealthy(response)
		}
	}
	return okAnswer(ctx, response, d, missing, held)
}

func boundHere(report receiveReport, info *nats.ConsumerInfo) bool {
	return report.SubscriptionValid && info.PushBound && report.deliversHere(info)
}

func receiveHealth(ctx context.Context, response listenerwire.Health, d *listenerDeps, missing *missingBuckets, held []string) healthAnswer {
	report := d.receiver.report()
	if report.State != receiveActive {
		return standbyHealth(ctx, response, report, d, missing, held)
	}
	if !report.SubscriptionValid {
		inactive := listenerwire.Health{Role: listenerwire.RoleActive, Error: "subscription inactive"}
		if report.FailingReason != "" {
			carryReport(&inactive, "durable consumer", errors.New(report.FailingReason))
			failing := report.Failing.Milliseconds()
			inactive.ReceiveFailingMS = &failing
		}
		return unhealthy(inactive)
	}
	consumerInfo, counting, err := durableInfoCounted(ctx, d.client, d.receiver.consumer)
	if err == nil && !boundHere(report, consumerInfo) {
		if waitErr := d.clk().Sleep(ctx, durableProbeConfirm); waitErr != nil {
			return dependencyHealth("durable consumer", waitErr, true)
		}
		consumerInfo, counting, err = durableInfoCounted(ctx, d.client, d.receiver.consumer)
	}
	if report = d.receiver.report(); report.State != receiveActive {
		return standbyHealth(ctx, response, report, d, missing, held)
	}
	response.Role = listenerwire.RoleActive
	carryLease(&response, report)
	if report.FailingReason != "" {
		carryReport(&response, "durable consumer", errors.New(report.FailingReason))
		failing := max(report.Failing, report.Lease.Failing).Milliseconds()
		response.ReceiveFailingMS = &failing
	}
	var unknown listenerwire.Health
	if err != nil {
		unknown = listenerwire.Health{ConsumerNames: "UNKNOWN", ConsumerNamesUnknown: fmt.Sprintf(
			"the durable consumer's read failed; this process runs %s session consumer names: %v",
			sessionNamingMode(d), err)}
		response.ConsumerNames, response.ConsumerNamesUnknown = unknown.ConsumerNames, unknown.ConsumerNamesUnknown
	}
	switch {
	case errors.Is(err, nats.ErrConsumerNotFound):
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil && (ctx.Err() != nil || errors.Is(err, bus.ErrRequestLostWithConnection)):
		return dependencyHealthWith("durable consumer", err, true, unknown)
	case err != nil:
		carryReport(&response, "durable consumer", err)
	case !boundHere(report, consumerInfo):
		return dependencyHealth("durable consumer", errDurableUnbound, true)
	case !counting:
		response.DurableLag = &listenerwire.DurableLag{NumAckPending: consumerInfo.NumAckPending, NumPending: consumerInfo.NumPending}
	}
	return okAnswer(ctx, response, d, missing, held)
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

func okAnswer(ctx context.Context, response listenerwire.Health, d *listenerDeps, missing *missingBuckets, held []string) healthAnswer {
	if len(held) > 0 {
		slices.Sort(held)
		return missingBucketHealth(missing.finding(held))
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
	if stall, hookErr := d.client.HookStall(); stall >= bus.RepairGrace {
		carryReport(&response, "KV watch rebuild", hookStallError("rebuild", stall, hookErr))
	}
	if d.consumers != nil && d.consumers.consumers != nil {
		if stall, readErr := d.consumers.consumers.MarkerStall(); stall >= bus.RepairGrace {
			carryReport(&response, "cutover marker read", hookStallError("read", stall, readErr))
			response.Bucket, response.Key = consumernames.SessionBucket, consumernames.SentinelKey
		}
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
