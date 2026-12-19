package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The delivery hub's two series, which the load test's judge reads by these names: how long a
// view's first dirty mark had waited when its recompute began, and how long the recompute took.
// Neither has a label, since a view's key as a label would make a series for each filter set.
const (
	DeliveryViewDirtyAgeMetric  = "envoy_dispatch_delivery_view_dirty_age_seconds"
	DeliveryViewRecomputeMetric = "envoy_dispatch_delivery_view_recompute_seconds"
)

// The bounds of the two series. They hold the limits the load test holds the hub to: 3 s for the
// dirty age at p99 (viewMaxWait and one recompute at its p99), 0.3 s and 1 s for the recompute at
// p95 and p99.
var (
	DeliveryViewDirtyAgeBuckets  = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 30}
	DeliveryViewRecomputeBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.3, 0.5, 1, 2.5, 5}
)

// deliveryHubSeries are the hub's two histograms; each is nil, and observes nothing, for a hub
// whose server has no registry.
type deliveryHubSeries struct {
	dirtyAge, recompute *metrics.Histogram
}

// registerDeliveryHubSeries adds the hub's two series to registry, and registers none on a nil
// registry.
func registerDeliveryHubSeries(registry *metrics.Registry) deliveryHubSeries {
	if registry == nil {
		return deliveryHubSeries{}
	}
	return deliveryHubSeries{
		dirtyAge: registry.NewHistogram(DeliveryViewDirtyAgeMetric,
			"Seconds a delivery view's first dirty mark had waited when its recompute began.", DeliveryViewDirtyAgeBuckets),
		recompute: registry.NewHistogram(DeliveryViewRecomputeMetric,
			"Seconds one recompute of a delivery view took, from its start to its end.", DeliveryViewRecomputeBuckets),
	}
}

func (s deliveryHubSeries) observeDirtyAge(age time.Duration) {
	if s.dirtyAge != nil {
		s.dirtyAge.Observe(age.Seconds())
	}
}

func (s deliveryHubSeries) observeRecompute(took time.Duration) {
	if s.recompute != nil {
		s.recompute.Observe(took.Seconds())
	}
}
