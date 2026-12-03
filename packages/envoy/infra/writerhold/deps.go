package writerhold

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/holdrecord"
)

// ErrNoKeyStore is a `hold keygen` run whose Deps name no key store.
var ErrNoKeyStore = errors.New("no key store: Deps.Keys is nil")

// Deps are what the held commands, `envoy-infra hold`, `envoy-infra streams update|census` and
// `envoy-infra buckets`, reach outside the process. RealDeps gives a real run's: the broker's
// routes and the hub that HubFlags names. A test, of this package or of infra/buckets, gives its
// own to Command, StreamsCommand or buckets.Command. The hold's flags are required and checked
// whatever Deps a run takes; a test's functions need not read them.
type Deps struct {
	// Records opens the operator's client of the broker's hold routes h names, with the signing key
	// when signing.
	Records func(ctx context.Context, h HubFlags, signing bool) (*holdrecord.Client, error)
	// Operator is the operator's reach of the hub h names: its Kubernetes objects, its NATS
	// connections and the probe.
	Operator func(ctx context.Context, h HubFlags) (*Operator, error)
	// Keys opens the signing key's store, which `hold keygen` writes; with none, keygen fails with
	// ErrNoKeyStore.
	Keys func(ctx context.Context) (KeyStore, error)
	// Now is the clock the minter report is checked by; time.Now when nil.
	Now func() time.Time
	// Readers are the census's readers. Readers.Stores is the daemon stores' stream-id writer, which
	// hub-restore's abort runs too; nil for none. RealDeps sets none, and cmd/envoy-infra, the one
	// caller that can set them, since their package imports this one, sets none in this build: so
	// the census, and a hub-restore abort with daemon stores to reconcile, are UNKNOWN.
	Readers CensusReaders
	// ServingBroker is the serving broker's read (BrokerRoute.Read), the one read of it that `hold
	// set`'s preflight and `hold broker-check` make: a real run's reads through InClusterRoute, the
	// operator's in-cluster client of the cluster its Job runs in. With none, the read is UNKNOWN.
	ServingBroker func(ctx context.Context, sel BrokerSelection) (BrokerReading, error)
}

// RealDeps are a real run's Deps: the broker's routes with the operator's token and the hold key
// from Secret Manager (openRecords), the hub (openOperator), and the serving broker's read through
// InClusterRoute. They hold no census readers: Readers is for cmd/envoy-infra to set.
func RealDeps() Deps {
	return Deps{
		Records: func(ctx context.Context, h HubFlags, signing bool) (*holdrecord.Client, error) {
			return openRecords(ctx, h, signing, openKeys)
		},
		Operator:      openOperator,
		Keys:          openKeys,
		Now:           time.Now,
		ServingBroker: InClusterRoute().Read,
	}
}

// Clock is d.Now, or time.Now when nil.
func (d Deps) Clock() func() time.Time {
	if d.Now == nil {
		return time.Now
	}
	return d.Now
}

// keyStore opens d's key store, or answers ErrNoKeyStore when it names none.
func (d Deps) keyStore(ctx context.Context) (KeyStore, error) {
	if d.Keys == nil {
		return nil, ErrNoKeyStore
	}
	return d.Keys(ctx)
}

// servingBroker reads the serving broker sel selects through d.ServingBroker, or answers UNKNOWN
// when d names no read.
func (d Deps) servingBroker(ctx context.Context, sel BrokerSelection) (BrokerReading, error) {
	if d.ServingBroker == nil {
		return BrokerReading{}, unknownf(StepPreflight, nil, "the serving broker's %s has no read route: Deps.ServingBroker is nil", sel)
	}
	return d.ServingBroker(ctx, sel)
}
