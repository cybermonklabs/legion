package oauthstore_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestPrivacyPreparationCountsEveryUnsettledDeliveryPromise(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	first, second := uuid.NewString(), uuid.NewString()
	podA := identity.PodIdentity{IssuerURL: "https://fixture.example", Namespace: "envoy", Account: "system:serviceaccount:envoy:listener", Name: "first", UID: "pod-a"}
	podB := identity.PodIdentity{IssuerURL: podA.IssuerURL, Namespace: podA.Namespace, Account: podA.Account, Name: "second", UID: "pod-b"}
	if err := s.OpenDeliveryPublisher(ctx, first, "listener-a", podA, "listener"); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenDeliveryPublisher(ctx, second, "edge-b", podB, "listener"); err != nil {
		t.Fatal(err)
	}
	handOff := uuid.NewString()
	key := newDeliveryFixtureKey()
	if got, err := s.BeginPublicDelivery(ctx, first, "listener-a", podA, handOff, key(1), map[string]int64{"P": 0, "Q": 2}); err != nil || got != oauthwire.DeliveryAdmitted {
		t.Fatal(err)
	}
	socketWrite := uuid.NewString()
	if got, err := s.BeginPublicDelivery(ctx, second, "edge-b", podB, socketWrite, key(2), map[string]int64{"P": 0}); err != nil || got != oauthwire.DeliveryAdmitted {
		t.Fatal(err)
	}
	check := func(project string, revision int64, want bool) {
		t.Helper()
		ready, err := s.ClosePublicDelivery(ctx, project, revision)
		if err != nil || ready != want {
			t.Fatalf("close %s revision %d: ready = %t, %v; want %t", project, revision, ready, err, want)
		}
	}
	check("P", 1, false)
	if _, err := s.BeginPublicDelivery(ctx, first, "listener-a", podA, uuid.NewString(), key(3), map[string]int64{"P": 0}); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("a stale public decision entered after closure: %v", err)
	}
	if err := s.SettlePublicDelivery(ctx, second, "listener-a", podA, socketWrite, oauthwire.DeliveryAccepted); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("another publisher settled a held write: %v", err)
	}
	if err := s.SettlePublicDelivery(ctx, first, "listener-a", podA, handOff, oauthwire.DeliveryAccepted); err != nil {
		t.Fatal(err)
	}
	check("P", 1, false)
	check("Q", 3, true)
	if err := s.SettlePublicDelivery(ctx, second, "edge-b", podB, socketWrite, oauthwire.DeliveryUnsent); err != nil {
		t.Fatal(err)
	}
	check("P", 1, true)
	if got, err := s.BeginPublicDelivery(ctx, second, "edge-b", podB, uuid.NewString(), key(2), map[string]int64{"P": 2}); err != nil || got != oauthwire.DeliveryAdmitted {
		t.Fatalf("new public revision after cancellation was refused: %v", err)
	}
}

func TestFreshAdmissionBarsReuseWithoutSettlingEarlierPromises(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	pod := identity.PodIdentity{IssuerURL: "https://fixture.example", Namespace: "envoy", Account: "system:serviceaccount:envoy:listener", Name: "listener-dev", UID: "publisher-pod"}
	const owner = "listener"
	first, second, promise := uuid.NewString(), uuid.NewString(), uuid.NewString()
	public := map[string]int64{"P": 0}
	key := newDeliveryFixtureKey()
	if err := s.OpenDeliveryPublisher(ctx, first, owner, pod, "listener"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.BeginPublicDelivery(ctx, first, owner, pod, promise, key(1), public); err != nil || got != oauthwire.DeliveryAdmitted {
		t.Fatal(err)
	}
	if err := s.OpenDeliveryPublisher(ctx, second, owner, pod, "listener"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginPublicDelivery(ctx, first, owner, pod, uuid.NewString(), key(2), public); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("begin with the superseded admission = %v", err)
	}
	if err := s.SettlePublicDelivery(ctx, second, owner, pod, promise, oauthwire.DeliveryAccepted); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("replacement settled predecessor's promise: %v", err)
	}
	var settled bool
	if err := db.QueryRow(ctx, `select settled_at is not null from oauth_delivery_promises where id=$1`, promise).Scan(&settled); err != nil || settled {
		t.Fatalf("supersession settled the earlier promise: settled=%v err=%v", settled, err)
	}
	if got, err := s.BeginPublicDelivery(ctx, second, owner, pod, uuid.NewString(), key(2), public); err != nil || got != oauthwire.DeliveryAdmitted {
		t.Fatalf("current admission cannot begin: %v", err)
	}
	if _, err := db.Exec(ctx, `insert into oauth_delivery_pod_retirements(pod_issuer,pod_uid) values ($1,$2)`, pod.IssuerURL, pod.UID); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenDeliveryPublisher(ctx, uuid.NewString(), owner, pod, "listener"); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("retired Pod reopened admission: %v", err)
	}
	if _, err := s.BeginPublicDelivery(ctx, second, owner, pod, uuid.NewString(), key(3), public); !errors.Is(err, oauthstore.ErrPublicDeliveryClosed) {
		t.Fatalf("retired Pod reused its admission: %v", err)
	}
}

func newDeliveryFixtureKey() func(uint64) oauthwire.DeliveryWriteKey {
	id := uuid.NewString()
	return func(sequence uint64) oauthwire.DeliveryWriteKey {
		return oauthwire.DeliveryWriteKey{Registration: id, Stream: "fixture-stream", Sequence: sequence, Transport: "nats", Variant: "frame"}
	}
}
