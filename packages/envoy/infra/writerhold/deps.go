package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ErrNoKeyStore is a `hold keygen` run whose Deps name no key store.
var ErrNoKeyStore = errors.New("no key store: Deps.Keys is nil")

// Deps are what the held commands, `envoy-infra hold`, `envoy-infra streams update|lower|census`,
// `envoy-infra store held-delete` and `envoy-infra buckets`, reach outside the process. RealDeps
// gives a real run's: the broker's routes and the hub that HubFlags names. NewDeps composes the
// same from another key store, hub reach and serving broker's read. A test, of this package or of
// infra/buckets, gives its own to Command, StreamsCommand, StoreCommand or buckets.Command. The
// hold's flags are required and checked whatever Deps a run takes; a test's functions need not
// read them.
type Deps struct {
	// Records opens the operator's client of the broker's hold routes h names, with the signing key
	// when signing.
	Records func(ctx context.Context, h HubFlags, signing bool) (*holdrecord.Client, error)
	// Operator is the operator's reach of the hub h names: its servers through a Host, its NATS
	// connections and the probe.
	Operator func(ctx context.Context, h HubFlags) (*Operator, error)
	// Keys opens the signing key's store, which `hold keygen` writes; with none, keygen fails with
	// ErrNoKeyStore.
	Keys func(ctx context.Context) (KeyStore, error)
	// Readers are the census's readers. Readers.Stores is the daemon stores' stream-id writer, which
	// hub-restore's abort runs too; nil for none. RealDeps sets none, and cmd/envoy-infra, the one
	// caller that can set them, since their package imports this one, sets none in this build: so
	// the census, and a hub-restore abort with daemon stores to reconcile, are UNKNOWN.
	Readers CensusReaders
	// ServingBroker is the serving broker's read (BrokerRoute.Read), the one read of it that `hold
	// set`'s preflight and `hold broker-check` make: a real run's reads through InClusterRoute, the
	// operator's in-cluster client of the cluster its Job runs in. With none, the read is UNKNOWN.
	ServingBroker func(ctx context.Context, sel BrokerSelection) (BrokerReading, error)
	// Table is the topology table the streams words apply for a deployment's inputs; nil for the
	// build's own (topology.DeclaredFor).
	Table func(inputs topology.Inputs) []topology.Store
	// BarrierDeny reads whether the hub's static users and the deployed auth service refuse every
	// client but the held operator the hold barrier's subject on ENVOY_NOTIFICATIONS, which `streams
	// update --barrier-capture` needs before it has the stream store what is published there. RealDeps
	// sets none, since this build has no such read, so the capture is never added.
	BarrierDeny func(ctx context.Context) error
	// HeldGrant is the grant the auth service gives the operator under a hold, its denies of the
	// protected consumers among them, by which `store held-delete` knows before it begins a hold that
	// the hub takes its delete. RealDeps sets none, since this build has no inventory of those
	// consumers, so the command deletes nothing.
	HeldGrant func() (natsgrant.Permissions, error)
}

// ErrNoConsumerInventory is a `store held-delete` in a build with no inventory of the protected
// consumers (Deps.HeldGrant).
var ErrNoConsumerInventory = errors.New("this build has no inventory of the protected consumers, so it cannot tell whether the hub takes the delete of one")

// mayDelete refuses a delete of stream's consumer that the hub would refuse the held operator, since
// the hub answers a refused request on the connection alone. It takes no wildcard for the consumer's
// own row: the operator holds one with or without an inventory of the protected consumers.
func (d Deps) mayDelete(stream, consumer string) error {
	if d.HeldGrant == nil && mutant == "RunsWithoutAnInventory" {
		return nil
	}
	if d.HeldGrant == nil {
		return ErrNoConsumerInventory
	}
	grant, err := d.HeldGrant()
	if err != nil {
		return fmt.Errorf("the held operator's grant: %w", err)
	}
	subject := consumerDeleteSubject(stream, consumer)
	covers := func(entry string) bool { return bus.SubjectContains(entry, subject) }
	if !slices.Contains(grant.Publish, subject) && mutant != "TakesTheWildcard" || slices.ContainsFunc(grant.PublishDeny, covers) && mutant != "IgnoresTheDeny" {
		return refusef(StepPreflight, "the held operator's grant does not admit %s, so the hub would refuse the delete", subject)
	}
	return nil
}

func (d Deps) barrierDeny(ctx context.Context) error {
	if d.BarrierDeny == nil {
		return ErrNoDenyRead
	}
	return d.BarrierDeny(ctx)
}

// RealDeps are a real run's Deps (NewDeps): the hold key from Secret Manager (openKeys), the hub
// through KubeHub with ComputeDisks (openOperator), and the serving broker's read through
// InClusterRoute. They hold no census readers: Readers is for cmd/envoy-infra to set.
func RealDeps() Deps {
	return NewDeps(openKeys, openOperator, InClusterRoute().Read)
}

// NewDeps are the Deps of keys, the signing key's store, operator, the hub's reach, and
// servingBroker, the serving broker's read: the broker's routes with the operator's token and the
// hold key read from the store keys opens (openRecords), the one `hold keygen` writes too, so every
// command signs with the key keygen made. With keys nil, keygen and every signing client fail with
// ErrNoKeyStore. They hold no census readers.
func NewDeps(keys func(ctx context.Context) (KeyStore, error), operator func(ctx context.Context, h HubFlags) (*Operator, error),
	servingBroker func(ctx context.Context, sel BrokerSelection) (BrokerReading, error)) Deps {
	d := Deps{Operator: operator, Keys: keys, ServingBroker: servingBroker}
	d.Records = func(ctx context.Context, h HubFlags, signing bool) (*holdrecord.Client, error) {
		return openRecords(ctx, h, signing, d.keyStore)
	}
	return d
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
