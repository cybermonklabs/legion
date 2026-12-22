// Package metrics owns the daemon's Prometheus registry.
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

type BuildInfo struct{ Version, Commit string }

type Sets struct {
	OutboxKinds, Phases, Roles, Routes, FrameClasses, ClaimStates, GitHubCallers, Apps []string
}

type vector struct {
	family    Family
	counter   *prometheus.CounterVec
	gauge     *prometheus.GaugeVec
	histogram *prometheus.HistogramVec
}

type Registry struct {
	registry          *prometheus.Registry
	project           string
	families          map[string]*vector
	sets              Sets
	build             BuildInfo
	refused           sync.Map
	waitMu            sync.Mutex
	waits             map[*pendingLockWait]struct{}
	installationMu    sync.Mutex
	installations     map[Installation]struct{}
	installationLimit int
	pool              *poolCollector
	classes           *classCollector
	claims            *claimCollector
	unreadable        *unreadableCollector
	pods              *podCollector
	stepClock         atomic.Pointer[stepClockCell]
}

type contextKey struct{}

var noOpRegistry = &Registry{}

func (r *Registry) Project() string {
	if r == nil {
		return ""
	}
	return r.project
}

func With(ctx context.Context, r *Registry) context.Context {
	return context.WithValue(ctx, contextKey{}, r)
}
func From(ctx context.Context) *Registry {
	if r, ok := ctx.Value(contextKey{}).(*Registry); ok && r != nil {
		return r
	}
	return noOpRegistry
}

func (r *Registry) validLabel(label Label, value string) bool {
	if label.Name == "route" {
		for part := range strings.SplitSeq(value, "/") {
			if claim.IsIssueKey(part) {
				r.refuseLabel(label.Name, value)
				return false
			}
		}
	}
	if len(value) > 64 || claim.IsIssueKey(value) || (label.Name != "route" && strings.Contains(value, "/")) {
		r.refuseLabel(label.Name, value)
		return false
	}
	return true
}

func (r *Registry) refuseLabel(name, value string) {
	if _, loaded := r.refused.LoadOrStore(name+"\x00"+value, struct{}{}); !loaded {
		slog.Warn("metric label value refused", "label", name, "value", value)
	}
}

func (s Sets) values(l Label, build BuildInfo) []string {
	if len(l.Values) != 0 {
		return l.Values
	}
	switch l.FromSet {
	case "outbox":
		return s.OutboxKinds
	case "unreadable_kind":
		return append(slices.Clone(s.OutboxKinds), "unknown")
	case "phase":
		return s.Phases
	case "role":
		return s.Roles
	case "route":
		return s.Routes
	case "frame":
		return s.FrameClasses
	case "claim_state":
		return s.ClaimStates
	case "caller":
		return s.GitHubCallers
	case "app":
		return s.Apps
	case "version":
		return []string{build.Version}
	case "commit":
		return []string{build.Commit}
	default:
		return nil
	}
}

type catalogueLimits struct {
	outbox, phase, role, route, frame, claimState, caller, app, installation int
}

func limitsOf(catalogue []Family) catalogueLimits {
	var limits catalogueLimits
	for _, family := range catalogue {
		for _, label := range family.Labels {
			var target *int
			switch label.FromSet {
			case "outbox":
				target = &limits.outbox
			case "phase":
				target = &limits.phase
			case "role":
				target = &limits.role
			case "route":
				target = &limits.route
			case "frame":
				target = &limits.frame
			case "claim_state":
				target = &limits.claimState
			case "caller":
				target = &limits.caller
			case "app":
				target = &limits.app
			case "installation":
				target = &limits.installation
			}
			if target == nil {
				continue
			}
			if label.Bound <= 0 || (*target != 0 && *target != label.Bound) {
				panic("inconsistent owned metric label bounds")
			}
			*target = label.Bound
		}
	}
	if limits.outbox == 0 || limits.phase == 0 || limits.role == 0 || limits.route == 0 ||
		limits.frame == 0 || limits.claimState == 0 || limits.caller == 0 || limits.app == 0 || limits.installation < 2 {
		panic("missing owned metric label bound")
	}
	return limits
}

func New(project string, build BuildInfo, sets Sets) *Registry {
	return newRegistry(project, build, sets, Catalogue())
}

func newRegistry(project string, build BuildInfo, sets Sets, catalogue []Family) *Registry {
	limits := limitsOf(catalogue)
	if build.Version == "" {
		build.Version = "dev"
	}
	if build.Commit == "" {
		build.Commit = "unknown"
	}
	r := &Registry{registry: prometheus.NewRegistry(), project: project, families: make(map[string]*vector), installationLimit: limits.installation - 2}
	if !r.validLabel(Label{Name: "project"}, project) {
		panic("unsafe metrics project label")
	}
	if !r.validLabel(Label{Name: "version"}, build.Version) {
		build.Version = "dev"
	}
	if !r.validLabel(Label{Name: "commit"}, build.Commit) {
		build.Commit = "unknown"
	}
	r.build = build
	clean := func(name string, values []string, bound int, fallback string) []string {
		result := make([]string, 0, min(len(values)+1, bound))
		if fallback != "" {
			result = append(result, fallback)
		}
		for _, value := range values {
			if !r.validLabel(Label{Name: name}, value) || slices.Contains(result, value) {
				continue
			}
			if len(result) == bound {
				r.refuseLabel(name, value)
				continue
			}
			result = append(result, value)
		}
		return result
	}
	sets.OutboxKinds = clean("kind", sets.OutboxKinds, limits.outbox, "")
	sets.Phases = clean("phase", sets.Phases, limits.phase, "")
	sets.Roles = clean("role", sets.Roles, limits.role, "")
	sets.Routes = clean("route", sets.Routes, limits.route, "")
	sets.FrameClasses = clean("class", sets.FrameClasses, limits.frame, "raw")
	sets.ClaimStates = clean("state", sets.ClaimStates, limits.claimState, "")
	sets.GitHubCallers = clean("caller", sets.GitHubCallers, limits.caller, "other")
	sets.Apps = clean("app", sets.Apps, limits.app, "other")
	r.sets = sets
	reg := prometheus.WrapRegistererWith(prometheus.Labels{"project": project}, r.registry)
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	classes := &classCollector{}
	claims := &claimCollector{registry: r}
	for _, family := range catalogue {
		labels := make([]string, len(family.Labels))
		for i, label := range family.Labels {
			labels[i] = label.Name
		}
		v := &vector{family: family}
		switch family.Kind {
		case Counter:
			v.counter = prometheus.NewCounterVec(prometheus.CounterOpts{Name: family.Name, Help: family.Help}, labels)
			reg.MustRegister(v.counter)
		case Gauge:
			switch family.Name {
			case "legion_db_pool_connections":
				r.pool = newPoolCollector(family.Name, family.Help)
				reg.MustRegister(r.pool)
			case "legion_db_connections_in_use":
				classes.inUse = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_live_claims":
				claims.live = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_turns_active":
				claims.turns = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_supervisor_machines":
				claims.machines = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_live_claim_plugin_contract_min":
				claims.contractMin = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_live_claim_plugin_contract_max":
				claims.contractMax = prometheus.NewDesc(family.Name, family.Help, labels, nil)
			case "legion_outbox_unreadable_rows":
				r.unreadable = &unreadableCollector{desc: prometheus.NewDesc(family.Name, family.Help, labels, nil), kinds: sets.OutboxKinds}
				reg.MustRegister(r.unreadable)
			case "legion_pods":
				r.pods = newPodCollector(family.Name, family.Help)
				reg.MustRegister(r.pods)
			default:
				v.gauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: family.Name, Help: family.Help}, labels)
				reg.MustRegister(v.gauge)
			}
		case Histogram:
			if family.Name == "legion_db_connection_wait_seconds" {
				classes.wait = prometheus.NewDesc(family.Name, family.Help, labels, nil)
				break
			}
			v.histogram = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: family.Name, Help: family.Help, Buckets: family.Buckets}, labels)
			reg.MustRegister(v.histogram)
		}
		r.families[family.Name] = v
		if family.Class == Eager {
			var create func(int, []string)
			create = func(i int, values []string) {
				if i == len(family.Labels) {
					v.initialize(values)
					return
				}
				for _, value := range sets.values(family.Labels[i], build) {
					if r.validLabel(family.Labels[i], value) {
						create(i+1, append(values, value))
					}
				}
			}
			create(0, nil)
		}
	}
	if classes.inUse != nil || classes.wait != nil {
		r.classes = classes
		reg.MustRegister(classes)
	}
	if claims.live != nil || claims.turns != nil || claims.machines != nil || claims.contractMin != nil || claims.contractMax != nil {
		r.claims = claims
		reg.MustRegister(claims)
	}
	r.families["legion_build_info"].gauge.WithLabelValues(build.Version, build.Commit).Set(1)
	return r
}

func (v *vector) initialize(values []string) {
	switch {
	case v.counter != nil:
		v.counter.WithLabelValues(values...)
	case v.gauge != nil:
		v.gauge.WithLabelValues(values...)
	case v.histogram != nil:
		v.histogram.WithLabelValues(values...)
	}
}

func (r *Registry) Handler() http.Handler {
	if r == nil || r.registry == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		})
	}
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{})
}

type LockObserver = lockobserve.Observer

func (r *Registry) LockObserver() LockObserver { return r }
func (r *Registry) LockWaited(label string, wait time.Duration, took bool) {
	if r == nil || r.registry == nil {
		return
	}
	if !slices.Contains(r.families["legion_lock_wait_seconds_total"].family.Labels[0].Values, label) {
		r.refuseLabel("lock", label)
		return
	}
	if took {
		r.families["legion_lock_wait_seconds_total"].counter.WithLabelValues(label).Add(wait.Seconds())
		r.families["legion_lock_takes_total"].counter.WithLabelValues(label).Inc()
	} else {
		r.families["legion_lock_refusals_total"].counter.WithLabelValues(label).Inc()
	}
}
func (r *Registry) LockHeld(label string, held time.Duration) {
	if r == nil || r.registry == nil {
		return
	}
	if !slices.Contains(r.families["legion_lock_hold_seconds_total"].family.Labels[0].Values, label) {
		r.refuseLabel("lock", label)
		return
	}
	r.families["legion_lock_hold_seconds_total"].counter.WithLabelValues(label).Add(held.Seconds())
}

func (r *Registry) StatementObserver() func(context.Context, string, time.Duration, error) {
	return func(_ context.Context, _ string, took time.Duration, _ error) {
		if r != nil && r.registry != nil {
			r.families["legion_db_statement_seconds_total"].counter.WithLabelValues().Add(took.Seconds())
		}
	}
}
