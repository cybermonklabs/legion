package bus

import (
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

// ErrStoreFull is wrapped by the error of every write a store refused because it holds its byte
// limit or its message limit: a publish to the full stream (ErrStreamFull) and a put, create,
// update, delete or purge on a full bucket. It is no ErrRefused: the same write is taken once the
// store has room. FullStoreName names the store.
var ErrStoreFull = errors.New("store is full")

// StoreFullPrefix opens the error of every 503 the listener answers for an ErrStoreFull, on its /v1
// routes and its webhook routes.
const StoreFullPrefix = "envoy: the message bus refused the message because its stream is full"

type fullStore struct{ store, text string }

func (f fullStore) Error() string { return f.text }

func (f fullStore) Is(target error) bool { return target == ErrStoreFull }

// FullStoreName answers the JetStream stream of the store whose refusal err carries, Stream for
// ErrStreamFull and KV_<bucket> for a bucket, and false when err is no ErrStoreFull. It is the
// name the hub's stream series carry as stream_name, and the store label of
// envoy_store_full_refusals_total.
func FullStoreName(err error) (string, bool) {
	var full fullStore
	if !errors.As(err, &full) {
		return "", false
	}
	return full.store, true
}

// ErrStreamFull is the ErrStoreFull of a publish the notification stream refused because it is
// full. A publish another full stream refused names that stream in the same words.
var ErrStreamFull error = fullStore{store: Stream, text: "stream " + Stream + " is full"}

// StoreFullRefusalsMetric counts each write a full store refused, once, where the client names the
// refusal ErrStoreFull (RegisterStoreFullRefusals).
const StoreFullRefusalsMetric = "envoy_store_full_refusals_total"

// StoreFullRefusalsGauge serves each series of StoreFullRefusalsMetric at its count as a gauge
// (RegisterStoreFullRefusals): Managed Prometheus keeps the first sample it scrapes of a gauge
// series, where it drops a counter's.
const StoreFullRefusalsGauge = "envoy_store_full_refusals"

const (
	storeWritePublish       = "publish"
	storeWriteWindowPublish = "window_publish"
	storeWriteWindowRequest = "window_request"
	storeWritePut           = "put"
	storeWriteCreate        = "create"
	storeWriteUpdate        = "update"
	storeWriteDelete        = "delete"
	storeWritePurge         = "purge"
)

var (
	streamWrites = []string{storeWritePublish, storeWriteWindowPublish, storeWriteWindowRequest}
	bucketWrites = []string{storeWritePut, storeWriteCreate, storeWriteUpdate, storeWriteDelete, storeWritePurge}
)

// RegisterStoreFullRefusals registers envoy_store_full_refusals_total on registry, which a client
// counts on (WithStoreFullRefusals): each write a full store refused, by store, as FullStoreName
// names it, and by method. Each stream the topology declares carries a series at 0 for each
// publish method and each bucket one for each bucket write, the session consumers' bucket that it
// keeps beside its rows (topology.SessionConsumersInput) among them, so the first refusal of each
// is an increase. Beside it, it registers StoreFullRefusalsGauge, which serves at every scrape each
// series the counter holds, at its count, and no other. A nil registry registers nothing.
func RegisterStoreFullRefusals(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter(StoreFullRefusalsMetric,
		"Writes a full store refused (bus.ErrStoreFull), once each, by store, its stream as the hub's stream series name it (ENVOY_NOTIFICATIONS, KV_<bucket>), and by method, the client's write it refused (publish, window_publish, window_request, put, create, update, delete, purge); no delivery and no other refusal is counted here")
	for _, store := range append(topology.Declared(), topology.SessionConsumersInput()) {
		methods := streamWrites
		switch {
		case store.Bucket != nil:
			methods = bucketWrites
		case store.Stream == nil:
			continue
		}
		for _, method := range methods {
			counter.Declare([2]string{"store", store.Name()}, [2]string{"method", method})
		}
	}
	registry.NewGaugeSetFunc(StoreFullRefusalsGauge,
		"Each series of envoy_store_full_refusals_total at its count, read at each scrape: a gauge, whose first scraped sample Managed Prometheus keeps where it drops a counter's",
		counter.Samples)
	return counter
}

// WithStoreFullRefusals names the process's envoy_store_full_refusals_total counter
// (RegisterStoreFullRefusals). The client counts each write a full store refused on it once: its
// publishes, the writes of every bucket handle opened on its connection and those of its selection
// store (Client.SelectionStore). A client without it counts nothing.
func WithStoreFullRefusals(counter *metrics.Counter) ConnectOption {
	return clientOption(func(o *connectOpts) { o.storeFullRefusals = counter })
}

const (
	jsStreamStoreFailed = 10077
	maxBytesExceeded    = "maximum bytes exceeded"
	maxMsgsExceeded     = "maximum messages exceeded"
)

func storeFullAnswer(err error) bool {
	full := func(code uint16, description string) bool {
		return code == jsStreamStoreFailed && (description == maxBytesExceeded || description == maxMsgsExceeded)
	}
	if legacy, ok := errors.AsType[*nats.APIError](err); ok && full(uint16(legacy.ErrorCode), legacy.Description) {
		return true
	}
	current, ok := errors.AsType[*jetstream.APIError](err)
	return ok && full(uint16(current.ErrorCode), current.Description)
}

func (c *Client) streamFull(stream, method string, err error) error {
	if !storeFullAnswer(err) {
		return err
	}
	c.countStoreFull(stream, method)
	return fmt.Errorf("%w: %w", fullStore{store: stream, text: "stream " + stream + " is full"}, err)
}

func (c *Client) bucketFull(bucket, method string, err error) error {
	if !storeFullAnswer(err) {
		return err
	}
	store := "KV_" + bucket
	c.countStoreFull(store, method)
	return fmt.Errorf("%w: %w", fullStore{store: store, text: "bucket " + bucket + " is full"}, err)
}

// A bucket handle opened on a connection no client serves has no client, and counts nothing.
func (c *Client) countStoreFull(store, method string) {
	if c != nil {
		c.storeFullRefusals.Inc([2]string{"store", store}, [2]string{"method", method})
	}
}
