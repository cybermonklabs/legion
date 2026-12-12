package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// TestGrantLogPrincipalPageBuckets checks one take per page, burst twenty, five pages per second,
// and two subjects sharing the same policy name. Unconfigured identities never reach a bucket.
func TestGrantLogPrincipalPageBuckets(t *testing.T) {
	t.Parallel()
	first := identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:example:review-one"}
	second := identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:example:review-two"}
	otherKind := identity.Account{Kind: google.Kind, Address: first.Address}
	listed, ok := AccountFor("access-review")
	if !ok {
		t.Fatal("the access-review policy is not configured")
	}
	pages := newGrantLogAccountPages(map[identity.Account]Account{first: listed, second: listed, otherKind: listed})
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	spend := func(principal identity.Account, now time.Time, n int) {
		t.Helper()
		for i := range n {
			if !pages.takeAt(principal, now) {
				t.Fatalf("page %d of %d for %+v at %s was refused", i+1, n, principal, now)
			}
		}
		if pages.takeAt(principal, now) {
			t.Fatalf("page %d for %+v at %s passed its bucket", n+1, principal, now)
		}
	}
	spend(first, at, 20)
	spend(second, at, 20)
	spend(otherKind, at, 20)
	if pages.takeAt(first, at.Add(199*time.Millisecond)) {
		t.Fatal("a spent bucket refilled before one fifth of a second")
	}
	spend(first, at.Add(time.Second), 5)
	spend(second, at.Add(time.Second), 5)
	spend(first, at.Add(time.Minute), 20)
	for i := range 1000 {
		unknown := identity.Account{Kind: kubernetes.Kind, Address: fmt.Sprintf("system:serviceaccount:example:unlisted-%d", i)}
		if pages.takeAt(unknown, at) {
			t.Fatalf("unconfigured principal %+v got a bucket", unknown)
		}
	}
	if len(pages.keys) != 3 {
		t.Fatalf("the bucket key map holds %d accounts, want only the three configured accounts", len(pages.keys))
	}
	if empty := newGrantLogAccountPages(nil); empty.takeAt(first, at) || len(empty.keys) != 0 {
		t.Fatal("an empty configured-account list allocated a principal bucket")
	}
}

// TestGrantLogPrincipalPageBucketRefillsOnElapsedTime is the wall-clock control of the rate:
// the production take uses the same keyed token bucket as the controlled-time row above. Its
// bucket is its own, and a load that lengthens its sleep only refills more pages, up to the burst.
func TestGrantLogPrincipalPageBucketRefillsOnElapsedTime(t *testing.T) {
	t.Parallel()
	principal := identity.Account{Kind: kubernetes.Kind, Address: "system:serviceaccount:example:review"}
	pages := newGrantLogAccountPages(map[identity.Account]Account{principal: {}})
	at := time.Now()
	for range 20 {
		if !pages.takeAt(principal, at) {
			t.Fatal("the fresh bucket refused its burst")
		}
	}
	if pages.takeAt(principal, at) {
		t.Fatal("the spent bucket admitted request 21")
	}
	time.Sleep(time.Second)
	at = time.Now()
	for range 5 {
		if !pages.takeAt(principal, at) {
			t.Fatal("a second of elapsed time did not restore five pages")
		}
	}
}
