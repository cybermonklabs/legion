package quotametrics

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/metrics"
)

func Handler(quota *githubrate.QuotaObserver) http.Handler {
	registry := metrics.New()
	Register(registry, quota)
	scrape := registry.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" || r.URL.EscapedPath() != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		scrape.ServeHTTP(w, r)
	})
}

func Register(registry *metrics.Registry, quota *githubrate.QuotaObserver) {
	const prefix = "github_api_rate_limit_"
	const (
		used = iota
		remaining
		limit
		reset
		ratio
		observed
		latest
		refusal
		refusals
		overflow
	)
	families := []metrics.GaugeFamily{
		used:      {Name: prefix + "used", Help: "Used quota in the observed response with peak utilization"},
		remaining: {Name: prefix + "remaining", Help: "Remaining quota from the same peak response"},
		limit:     {Name: prefix + "limit", Help: "Quota limit from the same peak response"},
		reset:     {Name: prefix + "reset_timestamp_seconds", Help: "Unix time of the reset in the same peak response"},
		ratio:     {Name: prefix + "utilization_ratio", Help: "Peak used quota divided by the limit from the same response"},
		observed:  {Name: prefix + "observed_timestamp_seconds", Help: "Unix time when the peak response arrived"},
		latest:    {Name: prefix + "latest_response_timestamp_seconds", Help: "Unix time of the latest usable response for the same reset, even if it was below the peak"},
		refusal:   {Name: prefix + "last_refusal_timestamp_seconds", Help: "Unix time of the latest actual upstream rate-limit refusal by class"},
		refusals:  {Name: prefix + "refusals_total", Help: "Actual upstream rate-limit refusals by class since the process started", Counter: true},
		overflow:  {Name: prefix + "window_overflow", Help: "1 when an observed reset did not fit the retained window slots and coverage is incomplete"},
	}
	registry.NewGaugeGroupFunc(families, func() [][]metrics.GaugeSample {
		snapshot := quota.Snapshot()
		samples := make([][]metrics.GaugeSample, len(families))
		n := len(snapshot.Windows)
		windows := samples[:latest+1]
		backing := make([]metrics.GaugeSample, len(windows)*n)
		for i := range windows {
			windows[i] = backing[:n:n]
			backing = backing[n:]
		}
		samples[refusal] = make([]metrics.GaugeSample, 0, len(snapshot.Refusals))
		samples[refusals] = make([]metrics.GaugeSample, 0, 2*len(snapshot.Sources))
		samples[overflow] = make([]metrics.GaugeSample, 0, len(snapshot.Overflow))
		for i, window := range snapshot.Windows {
			labels := quotaLabels(window.QuotaSource, [2]string{"window_slot", strconv.Itoa(window.Slot)})
			samples[used][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Used)}
			samples[remaining][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Remaining)}
			samples[limit][i] = metrics.GaugeSample{Labels: labels, Value: int64(window.Limit)}
			samples[reset][i] = metrics.GaugeSample{Labels: labels, Value: window.Reset.Unix()}
			samples[ratio][i] = metrics.GaugeSample{Labels: labels, FloatValue: window.Utilization}
			samples[observed][i] = metrics.GaugeSample{Labels: labels, Value: window.ObservedAt.Unix()}
			samples[latest][i] = metrics.GaugeSample{Labels: labels, Value: window.LatestAt.Unix()}
		}
		counted := make(map[refusalSeries]bool, len(snapshot.Refusals))
		for _, event := range snapshot.Refusals {
			labels := quotaLabels(event.QuotaSource, [2]string{"class", event.Class})
			samples[refusal] = append(samples[refusal], metrics.GaugeSample{Labels: labels, Value: event.At.Unix()})
			samples[refusals] = append(samples[refusals], metrics.GaugeSample{Labels: labels, Value: event.Count})
			counted[refusalSeries{event.QuotaSource, event.Class}] = true
		}
		// A counter's first sample is its baseline to a reader of increase(), so each source's
		// count is served at 0 from its first observed answer: a refusal after a scrape read that 0
		// then counts, though one before it still starts the series above 0.
		for _, source := range snapshot.Sources {
			for _, kind := range [...]githubrate.LimitKind{githubrate.PrimaryLimit, githubrate.SecondaryLimit} {
				if class := kind.RefusalClass(); !counted[refusalSeries{source, class}] {
					samples[refusals] = append(samples[refusals], metrics.GaugeSample{Labels: quotaLabels(source, [2]string{"class", class})})
				}
			}
		}
		for _, source := range snapshot.Overflow {
			samples[overflow] = append(samples[overflow], metrics.GaugeSample{Labels: quotaLabels(source, [2]string{}), Value: 1})
		}
		return samples
	})
}

type refusalSeries struct {
	source githubrate.QuotaSource
	class  string
}

func quotaLabels(source githubrate.QuotaSource, extra [2]string) [][2]string {
	labels := make([][2]string, 0, 4)
	if source.Installation != "" {
		labels = append(labels, [2]string{"installation", source.Installation})
	}
	labels = append(labels, [2]string{"resource", source.Resource}, [2]string{"source", "response"})
	if extra[0] != "" {
		labels = append(labels, extra)
	}
	return labels
}
