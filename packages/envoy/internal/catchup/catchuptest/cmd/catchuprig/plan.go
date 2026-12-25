//go:build natslive && unix

package main

import (
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// plan is what a rig in another process needs to run the service on a cluster it starts itself,
// each part taken from what the service's own live tests make their cluster with: the auth
// callout's keys, through which the service's two store-account users are admitted as testnats'
// callout admits them (startCallout); the stores catchuptest.CreateStores makes, in its order, each
// with its consumers; the stream that takes atomic batches and the head source of epoch 1, which
// catchuptest.Create sets once the context records' stream exists; fan-out's readiness entry,
// which catchuptest.FanoutOwned stores; Dispatch's /healthz body that reports the native removal
// step on, which catchuptest.DispatchStepOn serves; the subjects of the work queue, where the
// service stores each queued request; the catch-up identity, the context cap and the settings
// catchuptest.Environ writes; the subjects of the service's endpoints; and the subjects it serves
// the stored reads on once it covers a rate slot (coverSlots).
type plan struct {
	Callout      calloutKeys         `json:"callout"`
	Stores       []store             `json:"stores"`
	AtomicStream string              `json:"atomic_stream"`
	HeadSource   headSource          `json:"head_source"`
	FanoutKey    string              `json:"fanout_key"`
	Fanout       listenerwire.Health `json:"fanout"`
	// DispatchHealthz is a JSON document, carried as it is.
	DispatchHealthz json.RawMessage `json:"dispatch_healthz"`
	QueueSubjects   string          `json:"queue_subjects"`
	Identity        string          `json:"identity"`
	ContextCap      int             `json:"context_cap"`
	Settings        settings        `json:"settings"`
	Endpoints       []string        `json:"endpoints"`
	StoredReads     []string        `json:"stored_reads"`
}

// calloutKeys are the auth callout's keys, drawn for one plan: the service user the callout's
// responders connect as, which the rig's cluster holds as a static nkey user of the store account
// and lists in the callout's auth_users; the issuer account its auth_callout names, which signs
// each user the callout admits; and each one's seed, which the rig gives the program in the
// settings the plan names (calloutServiceSeedSetting, calloutIssuerSeedSetting).
type calloutKeys struct {
	Service     string `json:"service"`
	Issuer      string `json:"issuer"`
	ServiceSeed string `json:"service_seed"`
	IssuerSeed  string `json:"issuer_seed"`
}

type store struct {
	Stream    natsgo.StreamConfig     `json:"stream"`
	Consumers []natsgo.ConsumerConfig `json:"consumers"`
}

// headSource is the durable consumer of Stream through which Target sources Stream's head keys,
// and the source that names it.
type headSource struct {
	Stream   string                   `json:"stream"`
	Consumer jetstream.ConsumerConfig `json:"consumer"`
	Target   string                   `json:"target"`
	Source   jetstream.StreamSource   `json:"source"`
}

// settings are the names of the settings a rig gives the program.
type settings struct {
	URLs              string `json:"urls"`
	Identity          string `json:"identity"`
	TokenFile         string `json:"token_file"`
	ContextCap        string `json:"context_cap"`
	DispatchHealthURL string `json:"dispatch_health_url"`
	DrainLimit        string `json:"drain_limit"`
	CalloutService    string `json:"callout_service_seed"`
	CalloutIssuer     string `json:"callout_issuer_seed"`
}

func writePlan(w io.Writer) error {
	healthz, err := stepOnHealthz()
	if err != nil {
		return err
	}
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return err
	}
	p := plan{
		Callout: calloutKeys{
			Service:     keys.ServicePublic,
			Issuer:      keys.IssuerPublic,
			ServiceSeed: keys.ServiceSeed,
			IssuerSeed:  keys.IssuerSeed,
		},
		AtomicStream:    catchuptest.ContextRecordsStream,
		HeadSource:      headSourceOf(1, 1),
		FanoutKey:       "$KV." + fanoutready.Bucket + "." + fanoutready.Key,
		Fanout:          catchuptest.FanoutReadiness(),
		DispatchHealthz: healthz,
		QueueSubjects:   topology.CatchupRequestsSubjects,
		Identity:        testnats.CatchupIdentity,
		ContextCap:      catchuptest.ContextCap,
		Settings: settings{
			URLs:              catchup.NATSURLsSetting,
			Identity:          catchup.IdentitySetting,
			TokenFile:         catchup.NATSTokenFileSetting,
			ContextCap:        catchup.ContextCapSetting,
			DispatchHealthURL: catchup.DispatchHealthURLSetting,
			DrainLimit:        catchup.DrainLimitSetting,
			CalloutService:    calloutServiceSeedSetting,
			CalloutIssuer:     calloutIssuerSeedSetting,
		},
		Endpoints:   catchuptest.EndpointSubjects(),
		StoredReads: catchuptest.StoredReadSubjects(),
	}
	for _, s := range append(catchuptest.Stores(), testnats.CatchupFanoutStore()) {
		entry := store{Stream: s.Config(), Consumers: []natsgo.ConsumerConfig{}}
		for _, consumer := range s.Consumers {
			entry.Consumers = append(entry.Consumers, consumer.Config)
		}
		p.Stores = append(p.Stores, entry)
	}
	out := json.NewEncoder(w)
	out.SetIndent("", "  ")
	return out.Encode(p)
}

// stepOnHealthz is catchuptest's Dispatch /healthz body that reports the step on.
// catchuptest.DispatchHealthz takes a testing.TB, and testing.Benchmark is how the testing package
// gives a program outside go test a whole one: a *testing.B, each of whose methods behaves as it
// does in a test, however DispatchHealthz uses it. A Fatalf there ends the benchmark with no body.
func stepOnHealthz() (json.RawMessage, error) {
	var body []byte
	testing.Benchmark(func(b *testing.B) {
		body = catchuptest.DispatchHealthz(b, catchuptest.DispatchStepOnState)
	})
	if body == nil {
		return nil, errors.New("catchuptest.DispatchHealthz gave no step-on body")
	}
	return body, nil
}

// headSourceOf is the consumer and the source catchuptest.AttachHeadSource makes for epoch from
// start, whose consumer settings it writes inline and exports nowhere: the plan's test holds this
// copy to it.
func headSourceOf(epoch, start uint64) headSource {
	filters := []string{}
	for _, transform := range catchuptest.HeadSourceTransforms() {
		filters = append(filters, transform.Source)
	}
	return headSource{
		Stream: catchuptest.ContextRecordsStream,
		Consumer: jetstream.ConsumerConfig{
			Durable:        catchuptest.HeadSourceConsumer(epoch),
			DeliverSubject: catchuptest.HeadSourceDeliver(epoch),
			FilterSubjects: filters,
			DeliverPolicy:  jetstream.DeliverByStartSequencePolicy,
			OptStartSeq:    start,
			AckPolicy:      jetstream.AckFlowControlPolicy,
			FlowControl:    true,
			IdleHeartbeat:  time.Second,
			MaxAckPending:  1024,
			MaxDeliver:     -1,
			Replicas:       3,
		},
		Target: bus.Stream,
		Source: jetstream.StreamSource{
			Name:              catchuptest.ContextRecordsStream,
			SubjectTransforms: catchuptest.HeadSourceTransforms(),
			Consumer:          &jetstream.StreamConsumerSource{Name: catchuptest.HeadSourceConsumer(epoch), DeliverSubject: catchuptest.HeadSourceDeliver(epoch)},
		},
	}
}
