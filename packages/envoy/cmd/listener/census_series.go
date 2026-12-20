package main

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// censusSeries is the traffic counted at registration admission, deregistration's first final
// status and role-send entry. Native session lifecycle counts belong to the session registry.
type censusSeries struct {
	registrations   *metrics.WholeCounter
	deregistrations *metrics.FixedCounter
	topics          *metrics.FixedHistogram
	roleSends       *metrics.FixedCounter
	plugins         *metrics.LabelBound
}

// The bound on the plugin and plugin_version a registration names, which every series that
// carries them shares (pluginLabels): at most pluginPairLimit pairs, each value of at most
// pluginValueBytes. pluginPairLimit is well above the builds one listener's lifetime sees, since a
// plugin can release many versions a week and a version can be a commit hash, so a new build keeps
// its name.
const (
	pluginPairLimit  = 1024
	pluginValueBytes = 64
)

// pluginLabels is met's bound on plugin and plugin_version, the one bound envoy_registrations_total
// and envoy_live_sessions share, so a client that registers again and again under new values
// grows neither series past pluginPairLimit pairs.
func pluginLabels(met *metrics.Registry) *metrics.LabelBound {
	return met.LabelBound(pluginPairLimit,
		metrics.BoundLabel{Name: "plugin", Form: pluginValue},
		metrics.BoundLabel{Name: "plugin_version", Form: pluginValue})
}

// pluginValue reports whether value is a plugin or version the series may keep: empty, as a client
// that predates the plugin fields names, or printable ASCII of at most pluginValueBytes.
func pluginValue(value string) bool {
	if len(value) > pluginValueBytes {
		return false
	}
	for i := range len(value) {
		if value[i] < ' ' || value[i] > '~' {
			return false
		}
	}
	return true
}

func newCensusSeries(met *metrics.Registry) *censusSeries {
	return &censusSeries{
		registrations: met.NewWholeCounter(
			"envoy_registrations_total",
			"Admitted registrations including renewals, by plugin, version and presence of delivery.resume",
			metrics.WholeLabels{
				Whole: []string{"plugin", "plugin_version"},
				Fixed: []metrics.Label{{Name: "resume", Values: []string{"yes", "no"}}},
			}),
		deregistrations: met.NewFixedCounter(
			"envoy_session_deregistrations_total",
			"Deregistration requests at their first final status, by result and admitted caller",
			metrics.Label{Name: "result", Values: []string{"deleted", "kept_another_instance", "kept_later_registration", "kept_lost_race", "refused", "unavailable", "abandoned"}},
			metrics.Label{Name: "caller", Values: []string{"daemon_clean_stop", "session"}}),
		topics: met.NewFixedHistogramWithMax(
			"envoy_session_topics",
			"Stored interest topics at each admitted registration, including the session's agent subject",
			[]float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256}, nil),
		roleSends: met.NewFixedCounter(
			"envoy_role_sends_total", "Role sends by entry path and caller class",
			metrics.Label{Name: "path", Values: []string{"publish", "send_mark", "core_lane"}},
			metrics.Label{Name: "caller", Values: []string{"session", "daemon", "dispatch", "service", "shared_token", "core_unverified"}}),
		plugins: pluginLabels(met),
	}
}

func (c *censusSeries) registered(body *listenerwire.SubscribeRequest, topics int) {
	if c == nil {
		return
	}
	resume := "no"
	if body.Delivery != nil && body.Delivery.Resume != nil {
		resume = "yes"
	}
	pair := c.plugins.Admit("envoy_registrations_total", strings.TrimSpace(body.Plugin), strings.TrimSpace(body.PluginVersion))
	c.registrations.Inc(pair[0], pair[1], resume)
	c.topics.Observe(float64(topics))
}

// deregistrationWriter counts at the first final status, never on handler return or consumer
// cleanup. Its caller and successful outcome are set only by the route's actual decisions.
type deregistrationWriter struct {
	http.ResponseWriter
	request   *http.Request
	series    *censusSeries
	caller    string
	result    string
	committed bool
}

func (w *deregistrationWriter) commit(status int) {
	if w.committed || status < http.StatusOK {
		return
	}
	w.committed = true
	result := metrics.Other
	switch {
	// A deregistration is carried out after its caller goes (stopOutlivesItsCaller), so its own
	// context does not end with the caller's request.
	case callerContext(w.request).Err() != nil:
		result = "abandoned"
	case status >= 400 && status < 500:
		result = "refused"
	case status >= 500 && status < 600:
		result = "unavailable"
	case status == http.StatusOK:
		result = w.result
	}
	if w.series != nil {
		w.series.deregistrations.Inc(result, w.caller)
	}
}

func (w *deregistrationWriter) WriteHeader(status int) {
	w.commit(status)
	w.ResponseWriter.WriteHeader(status)
}

func (w *deregistrationWriter) Write(body []byte) (int, error) {
	w.commit(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

func (w *deregistrationWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// roleRequest uses only verified caller/principal plumbing for credential classes. The source
// session of a shared-token or open request is explicitly not verified by that credential.
func (c *censusSeries) roleRequest(logger *logging.Logger, r *http.Request, dispatch, path, sourceSession string) {
	class, caller := metrics.Other, sourceSession
	switch {
	case daemonCaller(r):
		class = "daemon"
		verified, _ := brokerCaller(r)
		caller = verified.Session
	default:
		if verified, ok := brokerCaller(r); ok {
			class, caller = "session", verified.Session
		} else if principal := verifiedPrincipal(r); principal != "" {
			class, caller = "service", principal
			if principal == dispatch {
				class = "dispatch"
			}
		} else if record := requestRecordOf(r); record != nil && record.credential == credentialSharedToken {
			class = "shared_token"
		}
	}
	c.roleSend(logger, path, class, caller)
}

func (c *censusSeries) roleSend(logger *logging.Logger, path, class, caller string) {
	if c == nil {
		return
	}
	c.roleSends.Inc(path, class)
	logger.Info("listener role send caller", slog.String("path", path), slog.String("caller_class", class), slog.String("caller", caller))
}

// bindingContributions reads the existing relay ownership and holder. The context is published
// before /v1 opens; expiry only omits metric samples and never writes ownership or sends a request.
type bindingContributions struct {
	relays   atomic.Pointer[sessionRelays]
	stopping atomic.Pointer[context.Context]
}

func (c *bindingContributions) current() *sessionRelays {
	if stopping := c.stopping.Load(); stopping != nil && (*stopping).Err() != nil {
		return nil
	}
	m := c.relays.Load()
	if m == nil || !m.holdsBinding() || !m.bindings.metricFresh() || m.sessions.Servable() != nil {
		return nil
	}
	return m
}

func (c *bindingContributions) liveSessions() []metrics.GaugeSample {
	m := c.current()
	if m == nil {
		return nil
	}
	entries, err := m.sessions.List()
	if err != nil {
		return nil
	}
	type pluginVersion struct{ plugin, version string }
	counts := make(map[pluginVersion]int64)
	for _, entry := range entries {
		if entry.MachineID == m.machineID && entry.State == session.Live {
			counts[pluginVersion{entry.Plugin, entry.PluginVersion}]++
		}
	}
	samples := make([]metrics.GaugeSample, 0, len(counts))
	for labels, count := range counts {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"plugin", labels.plugin}, {"plugin_version", labels.version}}, Value: count})
	}
	return samples
}

func (c *bindingContributions) rolesHeld() (int64, bool) {
	m := c.current()
	if m == nil {
		return 0, false
	}
	entries, err := m.sessions.List()
	if err != nil {
		return 0, false
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.MachineID == m.machineID && entry.State == session.Live {
			ids = append(ids, entry.SessionID)
		}
	}
	held, err := m.registry.RolesOf(ids)
	if err != nil {
		return 0, false
	}
	var count int64
	for _, roles := range held {
		count += int64(len(roles))
	}
	return count, true
}

// registerBindingContributions registers envoy_live_sessions, live's samples with their plugin and
// version within the bound envoy_registrations_total shares (pluginLabels), and envoy_roles_held.
func registerBindingContributions(met *metrics.Registry, live func() []metrics.GaugeSample, roles func() (int64, bool)) {
	plugins := pluginLabels(met)
	met.NewGaugeSetFunc("envoy_live_sessions", "This machine's live sessions while binding ownership and positive evidence are current",
		func() []metrics.GaugeSample { return boundPlugins(plugins, live()) })
	met.NewOptionalGaugeFunc("envoy_roles_held", "Roles held by this machine's live sessions while binding ownership and positive evidence are current", roles)
}

// boundPlugins is samples, each labelled by plugin and plugin_version, with each pair as plugins
// admits it, the samples of one admitted pair summed into one, since a gauge set answers each label
// set once.
func boundPlugins(plugins *metrics.LabelBound, samples []metrics.GaugeSample) []metrics.GaugeSample {
	if len(samples) == 0 {
		return nil
	}
	counts := make(map[[2]string]int64, len(samples))
	for _, sample := range samples {
		var pair [2]string
		for _, label := range sample.Labels {
			switch label[0] {
			case "plugin":
				pair[0] = label[1]
			case "plugin_version":
				pair[1] = label[1]
			}
		}
		plugins.Admit("envoy_live_sessions", pair[:]...)
		counts[pair] += sample.Value
	}
	bounded := make([]metrics.GaugeSample, 0, len(counts))
	for pair, count := range counts {
		bounded = append(bounded, metrics.GaugeSample{Labels: [][2]string{{"plugin", pair[0]}, {"plugin_version", pair[1]}}, Value: count})
	}
	return bounded
}
