package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireRegistrationMemory fails the row unless the memory of full registrations of rig's
// listener holds want sessions now (registrationMemorySize).
func requireRegistrationMemory(t *testing.T, rig *causeRig, want int, what string) {
	t.Helper()
	if got := rig.deps.registrationMemorySize(); got != want {
		t.Errorf("%s: the listener's memory of full registrations holds %d sessions, want %d", what, got, want)
	}
}

// awaitRegistrationMemory waits until the memory of full registrations of rig's listener holds want
// sessions: a drop a session's leave makes runs where the registry tells the listener of the change
// (session.SessionRegistry.OnChange), off the goroutine that made it.
func awaitRegistrationMemory(t *testing.T, rig *causeRig, want int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener's memory of full registrations to hold %d sessions once %s", want, what), func() (int, bool) {
		got := rig.deps.registrationMemorySize()
		return got, got == want
	})
}

// errEntryWritePlanted is what a planted failure of an entry write answers.
var errEntryWritePlanted = errors.New("an entry write the row planted to fail")

// memoryRow is one row of TestTheRegistrationMemoryDropsEachSessionThatLeaves: rig A answers the
// session's heartbeats and holds its machine's durable binding, its session handle sees each write
// it sends (entries), its routes are on a fake the row moves (bounds), and it keeps the session.
type memoryRow struct {
	*causeCase
	s       *causeSession
	entries *bucketWriteProbe
	bounds  *routeBounds
}

// unansweredEntryWrite sends the session's registration of body on rig A with its next entry write
// held until the route's budget has ended on the route's fake, so bus.BoundedOn answers the write
// unanswered, and then failed before it is sent, so nothing lands; want is required of it by
// registerOnWire's two oracles.
func (r *memoryRow) unansweredEntryWrite(t *testing.T, body causeBody, what string, want causeWant) {
	t.Helper()
	reached, released := make(chan struct{}), make(chan struct{})
	var armed, held atomic.Bool
	armed.Store(true)
	writesBefore := r.entries.writes.Load()
	bound := testwait.Context(t)
	r.entries.beforeUpdate = func(key string) {
		if key == r.s.id && armed.CompareAndSwap(true, false) {
			held.Store(true)
			close(reached)
			select {
			case <-released:
			case <-bound.Done():
			}
		}
	}
	r.entries.beforeSend = func(_, key string) error {
		if key == r.s.id && held.CompareAndSwap(true, false) {
			return errEntryWritePlanted
		}
		return nil
	}
	defer func() { r.entries.beforeUpdate, r.entries.beforeSend = nil, nil }()
	started := r.bounds.Now()
	encoded := r.s.encoded(t, body)
	registerOnWire(t, r.wire, r.a.sessionConsumerRig, r.a.met, r.s, what, want, func() *httptest.ResponseRecorder {
		call := sendAsync(r.a, http.MethodPost, "/v1/interests/subscribe", encoded)
		if closedFirst(t, "the registration's entry write to be held", reached, call.done) {
			r.bounds.Set(started.Add(listenerSendRequestBudget))
		} else {
			t.Errorf("the plant did not take: %s sent no entry write", what)
		}
		close(released)
		testwait.Receive(t, what+" to be answered", call.done)
		return call.recorder
	})
	testwait.Eventually(t, "the held entry write to return before its callbacks are changed", func() bool {
		return r.entries.writes.Load() > writesBefore
	})
}

// guardSession is a session of TestAnUnchangedEntryWriteFailureKeepsTheRoleGrantGuard: one whose
// process holds role, through registrations that each name that process.
type guardSession struct {
	*causeSession
	role string
}

// claimFor has s's process claim its role on rig A, and waits for the role claim copy to name s.
func claimFor(t *testing.T, c *causeCase, s guardSession) {
	t.Helper()
	c.a.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, s.id, s.role, holdingProcess))
	testwait.Until(t, fmt.Sprintf("the claim of %s to reach the role claim copy", s.role), func() (string, bool) {
		held, err := c.a.harness.registry.RolesHeldBy(s.id)
		return fmt.Sprintf("%s holds %v (%v)", s.id, held, err), err == nil && slices.Contains(held, store.RoleClaimKeyOf(s.role))
	})
}

// ageRoleClaimBy stamps role's claim as claimed and renewed age before now, the moment the
// registry's clock reads (the wall clock in a cause rig), so the claim's own renewal keeps it no
// longer and only the grant guard does.
func ageRoleClaimBy(t *testing.T, client *bus.Client, role string, age time.Duration) {
	t.Helper()
	roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	key := store.RoleClaimKeyOf(role)
	entry, err := roles.Get(key)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		t.Fatalf("decode %s's claim: %v", role, err)
	}
	aged := time.Now().Add(-age).UnixMilli()
	claim.ClaimedAt, claim.RenewedAt = aged, aged
	record, err := json.Marshal(claim)
	if err != nil {
		t.Fatalf("encode %s's aged claim: %v", role, err)
	}
	if _, err := roles.Update(key, record, entry.Revision()); err != nil {
		t.Fatalf("store %s's aged claim: %v", role, err)
	}
}
