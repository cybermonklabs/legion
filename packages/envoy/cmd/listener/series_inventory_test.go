package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/metrics/metricstest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/webhook"
)

// censusSeriesNames are the census's series of docs/architecture.md's "Delivery and traffic
// series", by the names its catalogue gives them.
var censusSeriesNames = []string{
	"envoy_stream_messages_stored_total",
	"envoy_stream_message_recipients",
	"envoy_stream_message_recipients_max",
	"envoy_stream_message_size_bytes",
	"envoy_stream_message_size_bytes_max",
	"envoy_stream_messages_uncounted_total",
	"envoy_stream_census_baseline_sequence",
	"envoy_stream_census_baseline_timestamp_seconds",
	"envoy_stream_census_resets_total",
	"envoy_stream_census_pending",
	"envoy_stream_census_list_reads_total",
}

// serviceDurableSeriesNames are the listener's service-durable series of the same catalogue: the
// answers its machine durable's handler sends that settle a message (bus.DurableAcks), and the
// floor counting's committed totals, pending count and position (registerFloorSeries).
var serviceDurableSeriesNames = []string{
	"envoy_service_durable_acknowledgements_total",
	"envoy_service_durable_floor_passed_messages_total",
	"envoy_service_durable_floor_epoch_start_seconds",
	"envoy_service_durable_uncounted_total",
	"envoy_service_durable_pending_sequences",
	"envoy_service_durable_ack_floor",
}

// webhookSeriesRows are the webhook routes' series of the same catalogue, each with the labels its
// row keeps whole: the route, a delivery's event and its hook ("Labels kept whole"), and the check
// observations the CI record folds.
var webhookSeriesRows = []metricstest.Row{
	{Name: "envoy_webhook_deliveries_total", Whole: []string{"route", "event", "hook"}},
	{Name: "envoy_webhook_refused_total", Whole: []string{"route"}},
	{Name: "envoy_webhook_body_bytes", Whole: []string{"route"}},
	{Name: "envoy_webhook_body_bytes_max", Whole: []string{"route"}},
	{Name: "envoy_ci_observations_total"},
}

// censusTrafficSeriesRows are the registrations', sessions', topics' and role sends' series of the
// same catalogue, each with the labels its row keeps whole: a registration's plugin and its version
// ("Labels kept whole"), and the live sessions by the same two.
var censusTrafficSeriesRows = []metricstest.Row{
	{Name: "envoy_registrations_total", Whole: []string{"plugin", "plugin_version"}},
	{Name: "envoy_session_deregistrations_total"},
	{Name: "envoy_live_sessions", Whole: []string{"plugin", "plugin_version"}},
	{Name: "envoy_roles_held"},
	{Name: "envoy_session_starts_total"},
	{Name: "envoy_session_ends_total"},
	{Name: "envoy_session_unanswered_writes_total"},
	{Name: "envoy_session_topics"},
	{Name: "envoy_session_topics_max"},
	{Name: "envoy_role_sends_total"},
}

// listenerInventoryRegistry is a registry holding the listener's series that the inventories below
// hold to their rules, each registered by the function the listener registers it through: the
// census's (registerStreamCensusSeries) and the floor counting's (registerFloorSeries), over a
// census store on a connection of the test's, the machine durable's acknowledgements
// (bus.NewDurableAcks), the census records' sequence (registerCensusRecordSequence) beside the
// process lifetime it is read with (metrics.RegisterProcessLifetime), as main registers both, and
// the webhook routes' series (webhook.NewSeries), and the relay delivery series (newDeliveryOutcomes).
// The process's JetStream API bank (bus.NewJetStreamAPIBank) and logical-publication counters
// (bus.NewPublishes) use that same registry.
func listenerInventoryRegistry(t *testing.T) *metrics.Registry {
	t.Helper()
	store, err := censusstate.New(testnats.Connect(t, testnats.URL(t)))
	if err != nil {
		t.Fatalf("build the census store: %v", err)
	}
	met := metrics.New()
	registerStreamCensusSeries(met, store)
	registerFloorSeries(met, store)
	bus.NewDurableAcks(met)
	process := metrics.NewProcessIdentity()
	metrics.RegisterProcessLifetime(met, process)
	bus.NewJetStreamAPIBank(process).Register(met)
	registerCensusRecordSequence(met, process)
	webhook.NewSeries(met)
	bus.NewPublishes(met)
	newDeliveryOutcomes(met)
	newCensusSeries(met)
	session.NewLifecycleCounts(met)
	registerBindingContributions(met, func() []metrics.GaugeSample {
		return []metrics.GaugeSample{{Labels: [][2]string{{"plugin", "inventory-plugin"}, {"plugin_version", "inventory-version"}}, Value: 1}}
	}, func() (int64, bool) { return 0, true })
	return met
}

// censusRecordSeriesNames are the census records' sequence (registerCensusRecordSequence) and the
// process lifetime it is read with (metrics.RegisterProcessLifetime).
var censusRecordSeriesNames = []string{censusRecordSequenceMetric, metrics.LifetimeIDMetric, metrics.LifetimeStartMetric}

// jetStreamProgramSeriesNames are the API bank's series beside the process lifetime above.
var jetStreamProgramSeriesNames = []string{
	bus.JetStreamAPIAttemptsMetric,
	bus.JetStreamAPIAnswersMetric,
	bus.JetStreamAPIRawRefusalsMetric,
	bus.JetStreamOperationOutcomesMetric,
	bus.JetStreamAPIBalanceMetric,
	bus.JetStreamAPICutTimestampMetric,
	bus.JetStreamAPICutValidMetric,
}

// Every new series of the listener takes each of its labels from a list in code that holds other,
// or keeps it whole where its row says so, and is served once (metricstest.CheckLabels).
func TestEveryNewListenerSeriesTakesItsLabelsFromAListOrKeepsThemWhole(t *testing.T) {
	t.Parallel()
	names := slices.Concat(censusSeriesNames, serviceDurableSeriesNames, censusRecordSeriesNames, jetStreamProgramSeriesNames)
	rows := make([]metricstest.Row, 0, len(names)+len(webhookSeriesRows))
	for _, name := range names {
		rows = append(rows, metricstest.Row{Name: name})
	}
	rows = append(rows, webhookSeriesRows...)
	rows = append(rows,
		metricstest.Row{Name: bus.LogicalPublishesMetric},
		metricstest.Row{Name: bus.LogicalPublishRecordsMetric},
		metricstest.Row{Name: bus.LogicalPublishRetriesMetric},
	)
	rows = append(rows, metricstest.Row{Name: "envoy_relay_replies_total"})
	rows = append(rows, censusTrafficSeriesRows...)
	if err := metricstest.CheckLabels(listenerInventoryRegistry(t), rows...); err != nil {
		t.Fatalf("the listener's new series break the label inventory:\n%v", err)
	}
}

// Every traffic histogram of the listener carries its maximum gauge, <name>_max over the same
// labels and values (metricstest.CheckMaxGauges): the census's recipients and stored sizes, the
// webhook routes' body sizes and the registrations' topic counts.
func TestEveryTrafficHistogramHasItsMaxGauge(t *testing.T) {
	t.Parallel()
	if err := metricstest.CheckMaxGauges(listenerInventoryRegistry(t), "envoy_stream_message_recipients", "envoy_stream_message_size_bytes", "envoy_webhook_body_bytes", "envoy_session_topics"); err != nil {
		t.Fatalf("a traffic histogram of the listener lacks its maximum gauge:\n%v", err)
	}
}
