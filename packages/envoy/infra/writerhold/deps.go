package writerhold

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/infra/authreplicas"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ErrNoKeyStore is a `hold keygen` run whose Deps name no key store.
var ErrNoKeyStore = errors.New("no key store: Deps.Keys is nil")

// Deps are what the held commands, `envoy-infra hold`, `envoy-infra streams` but its check,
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
	// Retired is the retired stream inventory, or topology.Retired when nil.
	Retired []topology.RetiredStream
	// BarrierDeny reads whether the static users of the hub h names and the auth service, at authFloor
	// or a later commit, refuse every client but the held operator the hold barrier's subject on
	// ENVOY_NOTIFICATIONS. A missing read leaves the capture refused.
	BarrierDeny func(ctx context.Context, h HubFlags, authFloor string) error
	// ValidateAuth checks this operation's declared auth routes before opening the broker or hub.
	ValidateAuth func(h HubFlags) error
	// AuthBuilds supplies the ReplicaSet reader and release for input's declared inventory.
	AuthBuilds func(ctx context.Context, h HubFlags, input string) (authreplicas.Reader, authreplicas.Release, error)
	// LaneDeny reads the static users' and deployed auth services' deny of lanes at authFloor or
	// later, including the applied accounts layout proof. A missing read leaves the lanes owed.
	LaneDeny func(ctx context.Context, h HubFlags, authFloor string, lanes []string) error
	// HeldGrant supplies the inventory-filtered held grant. RealDeps leaves it nil because this
	// build has no protected-consumer inventory, so held-delete refuses before opening the hub.
	HeldGrant func() (natsgrant.Permissions, error)
}

// ErrNoLaneDenyRead is an update given --lanes in a build with no read of the lanes' deny.
var ErrNoLaneDenyRead = errors.New("this build has no read of the deployed auth services' deny of the lanes, so it captures none")

func (d Deps) laneDeny(h HubFlags, authFloor string) func(context.Context, []string) error {
	return func(ctx context.Context, lanes []string) error {
		if d.LaneDeny == nil {
			return ErrNoLaneDenyRead
		}
		return d.LaneDeny(ctx, h, authFloor, lanes)
	}
}

// ErrNoConsumerInventory is a held-delete run with no inventory-filtered grant.
var ErrNoConsumerInventory = errors.New("this build has no inventory of the protected consumers, so it cannot tell whether the hub takes the delete of one")

// A refused request is answered on the connection alone. Only the exact inventory-approved row
// proves this delete is admitted; the generic consumer wildcard does not.
func (d Deps) mayDelete(stream, consumer string) error {
	if d.HeldGrant == nil {
		return ErrNoConsumerInventory
	}
	grant, err := d.HeldGrant()
	if err != nil {
		return fmt.Errorf("the held operator's grant: %w", err)
	}
	subject := consumerDeleteSubject(stream, consumer)
	covers := func(entry string) bool { return bus.SubjectContains(entry, subject) }
	if !slices.Contains(grant.Publish, subject) || slices.ContainsFunc(grant.PublishDeny, covers) {
		return refusef(StepPreflight, "the held operator's grant does not admit %s, so the hub would refuse the delete", subject)
	}
	return nil
}

// RealDeps composes the hold routes, hub and serving-broker reads with explicit auth routing,
// ReplicaSet builds and barrier deny reads. It leaves the census readers nil.
func RealDeps() Deps {
	d := NewDeps(openKeys, openOperator, InClusterRoute().Read)
	d.ValidateAuth = func(h HubFlags) error {
		if len(h.authInputs) == 0 {
			return nil
		}
		return h.validateAuthRoutes()
	}
	d.AuthBuilds = openAuthBuilds
	d.BarrierDeny = readBarrierDeny
	return d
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
