package probe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// An intentional release must finish after a claim already in flight, whether the start, a
// heartbeat, a retry or the explicit control sent it. The listener holds the claim before applying
// it; the release either returns (the regression) or waits on the pass. Only then may the claim
// finish. The role's lookup, not the probe's bookkeeping, must then say the role is unclaimed.
func TestRoleControlsSerializeWithRegistrationPasses(t *testing.T) {
	t.Parallel()
	for _, pass := range []string{"start", "heartbeat", "retry", "explicit claim"} {
		t.Run("release after "+pass, func(t *testing.T) {
			t.Parallel()
			r := newStateRig(t)
			ctx := testwait.Context(t)
			r.probe.ctx = ctx
			retries := make(chan func(), 8)
			r.probe.afterRetry = func(_ time.Duration, fire func()) { retries <- fire }
			var retry func()
			switch pass {
			case "heartbeat":
				r.probe.registerAll(ctx)
				r.listener.dropClaim()
			case "retry":
				r.listener.refuseClaims(1)
				r.probe.registerAll(ctx)
				retry = testwait.Receive(t, "the retry of the refused claim", retries)
			case "explicit claim":
				r.probe.registerAll(ctx)
			}

			entered, allow := holdRoleRequest(t, r.listener, true)
			claimed := make(chan error, 1)
			go func() {
				var err error
				switch pass {
				case "retry":
					retry()
				case "explicit claim":
					err = r.probe.ClaimRole()
				default:
					r.probe.registerAll(ctx)
				}
				claimed <- err
			}()
			testwait.Receive(t, "the earlier claim at the listener before it is applied", entered)
			released := startOverlappingRoleControl(t, "ReleaseRole", r.probe.ReleaseRole)
			allow()
			if err := testwait.Receive(t, "the earlier claim's completed pass", claimed); err != nil {
				t.Fatalf("the earlier claim: %v", err)
			}
			if err := testwait.Receive(t, "the intentional release", released); err != nil {
				t.Fatalf("ReleaseRole: %v", err)
			}
			requireRoleState(t, r, "after the overlapping claim and release", false)

			// Drive a real pending retry after the release, not merely a stale callback that
			// returns without registering. Neither that pass nor a heartbeat may reclaim.
			r.listener.refuseRegistrations(1)
			r.probe.registerAll(ctx)
			retry = testwait.Receive(t, "the holder registration's retry after the release", retries)
			retry()
			requireRoleState(t, r, "after the released holder's registration retry", false)
			r.probe.registerAll(ctx)
			requireRoleState(t, r, "after a later heartbeat", false)
			if err := r.probe.ClaimRole(); err != nil {
				t.Fatalf("the later explicit claim: %v", err)
			}
			requireRoleState(t, r, "after the later explicit claim", true)
		})
	}

	// The other order proves ClaimRole also waits through the release's HTTP call and
	// bookkeeping: once both return, the later explicit claim, not the release, must stand.
	t.Run("claim after release", func(t *testing.T) {
		t.Parallel()
		r := newStateRig(t)
		ctx := testwait.Context(t)
		r.probe.ctx = ctx
		r.probe.registerAll(ctx)
		requireRoleState(t, r, "before the overlapping release and claim", true)
		entered, allow := holdRoleRequest(t, r.listener, false)
		released := make(chan error, 1)
		go func() { released <- r.probe.ReleaseRole() }()
		testwait.Receive(t, "the earlier release at the listener before it is applied", entered)
		claimed := startOverlappingRoleControl(t, "ClaimRole", r.probe.ClaimRole)
		allow()
		if err := testwait.Receive(t, "the earlier release", released); err != nil {
			t.Fatalf("ReleaseRole: %v", err)
		}
		if err := testwait.Receive(t, "the later explicit claim", claimed); err != nil {
			t.Fatalf("ClaimRole: %v", err)
		}
		requireRoleState(t, r, "after the overlapping release and explicit claim", true)
		r.probe.registerAll(ctx)
		requireRoleState(t, r, "after the next heartbeat", true)
	})
}

// holdRoleRequest holds the next claim, when claim is true, or release before the listener applies
// it. The returned function lets it finish and is also a cleanup, so a failed row frees its server.
func holdRoleRequest(t *testing.T, listener *stubListener, claim bool) (<-chan struct{}, func()) {
	t.Helper()
	entered, let := make(chan struct{}), make(chan struct{})
	allow := sync.OnceFunc(func() { close(let) })
	t.Cleanup(allow)
	before := sync.OnceFunc(func() {
		close(entered)
		<-let
	})
	listener.mu.Lock()
	if claim {
		listener.beforeClaim = before
	} else {
		listener.beforeRelease = before
	}
	listener.mu.Unlock()
	return entered, allow
}

// startOverlappingRoleControl runs call until it either returns or waits directly in the named
// control's mutex take. A network transport's own lock does not count. The goroutine's own id keeps
// parallel rows separate. This is only a scheduling barrier: even a control that returns early
// proceeds to the role lookup after both operations finish, where the old ordering fails.
func startOverlappingRoleControl(t *testing.T, name string, call func() error) <-chan error {
	t.Helper()
	ids, answered := make(chan uint64, 1), make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		answered <- call()
		close(returned)
	}()
	id := testwait.Receive(t, "the overlapping "+name+"'s goroutine", ids)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	// Match the mutex's immediate caller, as kvwatch's parkedOnTheApplyLock does, rather
	// than a control frame further down the stack of a lock taken by net/http.
	directLock := regexp.MustCompile(`sync\.\(\*Mutex\)\.Lock\([^\n]*\n\t[^\n]*\n[^\n]*probe\.\(\*Probe\)\.` + regexp.QuoteMeta(name) + `\(`)
	testwait.Until(t, name+" to return or wait for the earlier operation", func() (string, bool) {
		select {
		case <-returned:
			return "the control returned", true
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) && directLock.MatchString(trace) {
				return trace, true
			}
		}
		return "the control has neither returned nor waited on its pass", false
	})
	return answered
}

// requireRoleState reads the consumer-facing lookup after each completed operation. A successful
// claim must name this session and instance, and a release must leave an unclaimed-role refusal.
func requireRoleState(t *testing.T, r *stateRig, step string, held bool) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.listener.server.URL+roleRoute+stateRole, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := r.listener.server.Client().Do(request)
	if err != nil {
		t.Fatalf("%s: read the role: %v", step, err)
	}
	defer drain(response)
	if held {
		var holder listenerwire.RoleHolder
		if err := json.NewDecoder(response.Body).Decode(&holder); err != nil {
			t.Fatalf("%s: decode the role holder: %v", step, err)
		}
		if response.StatusCode != http.StatusOK || holder.Holder != stateSession || holder.ClientInstanceID != r.probe.instance || holder.Role != stateRole {
			t.Fatalf("%s: role lookup = %d, %+v; want 200 naming the probe's session, instance and role", step, response.StatusCode, holder)
		}
		return
	}
	var refusal listenerwire.RoleRefusal
	if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
		t.Fatalf("%s: decode the role refusal: %v", step, err)
	}
	if response.StatusCode != http.StatusNotFound || refusal.Reason != "unclaimed" {
		t.Fatalf("%s: role lookup = %d, %+v; want 404 with reason unclaimed: an earlier claim survived the release or a later pass reclaimed it", step, response.StatusCode, refusal)
	}
}
