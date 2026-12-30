package proxy

import (
	"context"
	"fmt"
	"net/http"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAHandoffChecksTheLegacyEndAgainAfterItsLastReadWaitsForTheDatabase: a call on a legacy
// owner's connection that presented a Pod proof, whose handoff, once the transport holds the
// connection to the origin, has checked the recipient when a holder takes every connection of the
// broker's pool, so the handoff's last read of the grants finds none (handoffPastAFullPool). The
// legacy owner's hard end passes while the handoff waits for a connection; then the holder lets the
// pool go. The call must send nothing to the origin and answer 407 GRANT_NOT_LIVE: the hard end is
// the proxy's own clock, which no read of the database checks.
func TestAHandoffChecksTheLegacyEndAgainAfterItsLastReadWaitsForTheDatabase(t *testing.T) {
	b, outcome := handoffPastAFullPool(t, true)
	b.requireHandoff(t, outcome, 0, "h2", heldRealValue, http.StatusProxyAuthRequired, codeGrantNotLive)
}

// TestAHandoffChecksTheManagedPodAgainAfterItWaitsForThePool: a managed Pod's call whose handoff,
// once the transport holds the connection to the origin, has checked the recipient when a holder
// takes every connection of the broker's pool, so the handoff's last read of the grants finds none
// (handoffPastAFullPool). The Pod is replaced while the handoff waits for a connection; then the
// holder lets the pool go. The call must send nothing to the origin and answer 403
// MANAGED_POD_UNVERIFIED: the handoff waits for the connection outside its last read and checks the
// recipient again once it has one.
func TestAHandoffChecksTheManagedPodAgainAfterItWaitsForThePool(t *testing.T) {
	b, outcome := handoffPastAFullPool(t, false)
	b.requireHandoff(t, outcome, 0, "h2", heldRealValue, http.StatusForbidden, "MANAGED_POD_UNVERIFIED")
}

const handoffPoolLabel = "handoff"

func handoffPastAFullPool(t *testing.T, legacy bool) (*handoffBroker, called) {
	var b *handoffBroker
	var outcome called
	pprof.Do(t.Context(), pprof.Labels(handoffPoolLabel, t.Name()), func(context.Context) {
		grants := &handoffGrants{managed: !legacy}
		b = newHandoffBroker(t, grants, "h2", "pool_max_conns=3")
		if legacy {
			grants.until = b.clock.Now().Add(time.Second)
		}
		_, password, held := b.grantOf(t, heldName)
		client := clientWithProxyProof(t, b.rig, listenForProxyProof(t, b.rig), password, fixturePodProof)
		t.Cleanup(client.CloseIdleConnections)
		var mu sync.Mutex
		var releases []func()
		letGo := func() {
			mu.Lock()
			defer mu.Unlock()
			for _, release := range releases {
				release()
			}
			releases = nil
		}
		t.Cleanup(letGo)
		took := make(chan error, 1)
		done := b.heldAtTheDial(t, client, held, func() {
			takeThePool := func() {
				pool := b.st.Pool
				for pool.Stat().AcquiredConns() < pool.Stat().MaxConns() {
					conn, err := pool.Acquire(t.Context())
					if err != nil {
						took <- err
						return
					}
					mu.Lock()
					releases = append(releases, conn.Release)
					mu.Unlock()
				}
				took <- nil
			}
			grants.afterRead.Store(&takeThePool)
		})
		var early called
		var err error
		if read := testwait.Until(t, "the handoff to check the recipient after the dial, or the call to answer", func() (bool, bool) {
			select {
			case err = <-took:
				return true, true
			case early = <-done:
				return false, true
			default:
				return false, false
			}
		}); !read {
			t.Fatalf("the call answered %s before its handoff checked the recipient after the dial; want it checked there", outcomeOf(early))
		}
		if err != nil {
			t.Fatalf("take every connection of the broker's pool: %v", err)
		}
		if waiting := testwait.Until(t, "the handoff to wait for a connection of the pool, or the call to answer", func() (bool, bool) {
			select {
			case early = <-done:
				return false, true
			default:
			}
			return true, handoffWaitsForThePool(t, false)
		}); !waiting {
			t.Fatalf("the call answered %s while the broker's pool had no connection for its handoff; want the handoff to wait for one", outcomeOf(early))
		}
		outside := false
		for until := testwait.Now().Add(5 * time.Second); !outside && testwait.Now().Before(until); {
			if outside = handoffWaitsForThePool(t, true); !outside {
				testwait.Pause(10 * time.Millisecond)
			}
		}
		if !outside {
			t.Errorf("the handoff waited for a connection of the broker's pool inside its last read of the grants; want it to wait outside that read, so it checks the recipient again once it has one")
		}
		if legacy {
			b.clock.Advance(time.Second)
		} else {
			grants.replaced.Store(true)
		}
		letGo()
		outcome = testwait.Receive(t, "the call whose handoff waited for the pool", done)
	})
	return b, outcome
}

func handoffWaitsForThePool(t *testing.T, outside bool) bool {
	t.Helper()
	var profile strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		t.Fatalf("read the goroutines' stacks: %v", err)
	}
	label := fmt.Sprintf("%q:%q", handoffPoolLabel, t.Name())
	for _, goroutines := range strings.Split(profile.String(), "\n\n") {
		if strings.Contains(goroutines, label) && strings.Contains(goroutines, "requests.(*Machine).AirlockHandoffLive+") &&
			strings.Contains(goroutines, "pgxpool.(*Pool).Acquire+") && !(outside && strings.Contains(goroutines, "requests.(*Machine).grantsUnheldLive+")) {
			return true
		}
	}
	return false
}

// TestAHandoffWaitsForNoLockInItsLastReadOfTheGrants: a call on a legacy owner's connection that
// presented a Pod proof, whose handoff, once the transport holds the connection to the origin, has
// checked the recipient when a holder locks the grants table in EXCLUSIVE mode, which every take of
// a grant's row for share waits for. The handoff's last read of the grants must not wait for that
// lock: it must go back to its wait for the writers of the grants (handoffWait), so it checks the
// recipient again once the lock is let go. The legacy owner's hard end passes while it waits; then
// the holder lets go, and the call must send nothing to the origin and answer 407 GRANT_NOT_LIVE.
func TestAHandoffWaitsForNoLockInItsLastReadOfTheGrants(t *testing.T) {
	grants := &handoffGrants{}
	b := newHandoffBroker(t, grants, "h2")
	grants.until = b.clock.Now().Add(time.Second)
	_, password, held := b.grantOf(t, heldName)
	client := clientWithProxyProof(t, b.rig, listenForProxyProof(t, b.rig), password, fixturePodProof)
	t.Cleanup(client.CloseIdleConnections)
	var mu sync.Mutex
	var holder uint32
	unlock := func() error { return nil }
	letGo := func() error {
		mu.Lock()
		defer mu.Unlock()
		return unlock()
	}
	t.Cleanup(func() { _ = letGo() })
	locked := make(chan error, 1)
	done := b.heldAtTheDial(t, client, held, func() {
		lockTheGrants := func() {
			tx, err := b.st.Pool.Begin(t.Context())
			if err != nil {
				locked <- err
				return
			}
			mu.Lock()
			holder, unlock = tx.Conn().PgConn().PID(), func() error { return tx.Rollback(context.Background()) }
			mu.Unlock()
			_, err = tx.Exec(t.Context(), `lock table grants in exclusive mode`)
			locked <- err
		}
		grants.afterRead.Store(&lockTheGrants)
	})
	var early called
	var err error
	if read := testwait.Until(t, "the handoff to check the recipient after the dial, or the call to answer", func() (bool, bool) {
		select {
		case err = <-locked:
			return true, true
		case early = <-done:
			return false, true
		default:
			return false, false
		}
	}); !read {
		t.Fatalf("the call answered %s before its handoff checked the recipient after the dial; want it checked there", outcomeOf(early))
	}
	if err != nil {
		t.Fatalf("lock the grants table: %v", err)
	}
	answered := false
	query := testwait.Until(t, "a backend to wait a second behind the lock of the grants table, or the call to answer", func() (string, bool) {
		select {
		case early = <-done:
			answered = true
			return "", true
		default:
		}
		var waiting string
		err := b.st.Pool.QueryRow(t.Context(), `select a.query from pg_stat_activity a join pg_locks l on l.pid = a.pid and not l.granted
			where $1 = any(pg_blocking_pids(a.pid)) and clock_timestamp() - l.waitstart > interval '1 second' limit 1`, int32(holder)).Scan(&waiting)
		return waiting, err == nil
	})
	if answered {
		t.Fatalf("the call answered %s while the grants table was locked; want its handoff to wait for the lock", outcomeOf(early))
	}
	if query != handoffWait {
		t.Fatalf("the handoff waited a second behind the lock of the grants table in %q; want it back in its wait for the grants' writers, %q, which comes before its recipient check", query, handoffWait)
	}
	b.clock.Advance(time.Second)
	if err := letGo(); err != nil {
		t.Fatalf("let the grants table go: %v", err)
	}
	outcome := testwait.Receive(t, "the call whose handoff waited for the lock", done)
	b.requireHandoff(t, outcome, 0, "h2", heldRealValue, http.StatusProxyAuthRequired, codeGrantNotLive)
}
