//go:build multiprocess

package main

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The conversion is the one moment this deployment's policy moves from its profiles file into the
// policy store. It commits with the activation of the generation that opts into it
// (store.ActivatePolicy), and a process that dies in it leaves the fleet in one of two states:
// before its commit, where nothing of it exists, or after, where the revision stands and the
// process that wrote it is gone. Both are states a pod can be killed into by a node that goes away,
// so both must leave a fleet that decides.
//
// The witness is the database, never a log line: policy_conversions is written in the commit's
// own transaction, so another connection sees that row exactly when the commit is durable
// (crashConverted reads pg_xact_status of its xmin). The stop point before the commit is made
// with the test's own transaction, which lets everybody read policy_conversions and nobody write
// it, so the activating process waits inside its transaction, its revision written and not
// committed. Nothing is injected into the broker and no policy of the fleet's is changed.
const (
	crashApp = "CRASH_APP"
	// crashPlain is a secret that is no GitHub App, so it is served from the first generation
	// on, whatever the conversion does: it is what the processes that served before a killed
	// conversion are asked for.
	crashPlain = "CRASH_PLAIN"
	crashRead  = "CRASH_READ"
	crashOther = "CRASH_OTHER"
	// crashOtherRequester is the one person CRASH_OTHER's profile admits, which is nobody this
	// test signs in as: a request for it is refused by the policy on the recovered revision,
	// which is what tells a fleet deciding from one that answers POLICY_STALE to everybody.
	crashOtherRequester = "bob@example.com"
	crashAccount        = "acme"
	// crashPod is the pod whose process activates, and starts again after each kill.
	crashPod = "crash-pod"
)

// crashProfilesAt is the deployment's profiles file at generation. At 1, the generation of the
// revision the fleet starts from, it names no profile of the App and a load converts nothing; at 2
// it names both, so the activation of it converts the App and moves its two profiles into the
// policy store.
func crashProfilesAt(t *testing.T, generation int64) string {
	t.Helper()
	entries := ""
	if generation > 1 {
		entries = `{"name": "` + crashRead + `", "source": "` + crashApp + `",
			"github": {"accounts": ["` + crashAccount + `"], "permissions": {"metadata": "read"}, "value": "token"}},
			{"name": "` + crashOther + `", "source": "` + crashApp + `", "requesters": ["` + crashOtherRequester + `"],
			"github": {"accounts": ["` + crashAccount + `"], "permissions": {"metadata": "read"}, "value": "token"}}`
	}
	file := atGeneration(t, `{"profiles": [`+entries+`]}`, generation)
	if generation > 1 {
		// The raised file opts into the conversion of its one App: a raise converts nothing by
		// itself, and the seeding file at generation 1 must not convert.
		file = policytest.PolicyStore(file, crashApp)
	}
	return "BROKER_PROFILES_FILE=" + profilesFile(t, file)
}

// crashHoldConversions keeps every other transaction from writing policy_conversions, in a
// transaction of the test's own, and answers the release. An activation that converts then waits at
// that write, inside its transaction, which is where a kill must leave no trace of it.
func crashHoldConversions(t *testing.T, conn *pgx.Conn) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the conversion record: %v", err)
	}
	if _, err := tx.Exec(ctx, `lock table policy_conversions in share mode`); err != nil {
		t.Fatalf("hold the conversion record: %v", err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			_ = tx.Rollback(ctx)
		}
	})
	return func() {
		released = true
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("release the conversion record: %v", err)
		}
	}
}

// crashWaitingInCommit waits until a backend of this database is blocked writing the conversion
// record, which only an activation does, and only inside its transaction.
func crashWaitingInCommit(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	testwait.Until(t, "an activation to wait on the conversion record this test holds", func() (int, bool) {
		var waiting int
		if err := conn.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like 'insert into policy_conversions%'`).
			Scan(&waiting); err != nil {
			t.Fatalf("read which backends wait: %v", err)
		}
		return waiting, waiting > 0
	})
}

// crashConverted is how many conversions this database records, read from a connection that is
// not the committing one, and whether the transaction that wrote the row is committed: a row
// another connection can read whose xmin reads "committed" is a conversion that survived its
// process, which is the only witness this test takes for the commit.
func crashConverted(t *testing.T, conn *pgx.Conn) (int, bool) {
	t.Helper()
	var rows int
	var committed bool
	if err := conn.QueryRow(context.Background(),
		`select count(*), coalesce(bool_and(pg_xact_status(xmin::text::xid8) = 'committed'), false) from policy_conversions`).
		Scan(&rows, &committed); err != nil {
		t.Fatalf("read the conversion record: %v", err)
	}
	return rows, committed
}

// crashRevisions is how many revisions the database holds, which a refused conversion must not
// move.
func crashRevisions(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var revisions int
	if err := conn.QueryRow(context.Background(), `select count(*) from policy_revisions`).Scan(&revisions); err != nil {
		t.Fatalf("count the revisions: %v", err)
	}
	return revisions
}

// crashFleet is the deployment a conversion starts from: a store that has not converted, which holds
// one GitHub App credential no profile names yet, a process at each of two addresses, and a sign-in
// for ada at each. Those two processes hold the converting generation prepared.
type crashFleet struct {
	f              *fleet
	secrets        []fleetSecret
	next           *rollout
	locks          string // crashPod's BROKER_PROCESS_LOCK_DIR
	oldA, oldB     *fleetProcess
	loginA, loginB fleetLogin
	asks           int
}

// newCrashFleet is a crashFleet whose two processes read the rollout's activation request, once a test
// writes it, unless env names them another file.
func newCrashFleet(t *testing.T, env ...string) *crashFleet {
	t.Helper()
	stand, _, _ := policyGateGitHubStand(t, http.StatusNoContent)
	secrets := []fleetSecret{{
		name: crashApp, owner: ada, tier: policy.TierAgent, value: policytest.TypeValue(policy.TypeGitHubApp),
		tags: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: crashAccount},
	}, {
		name: crashPlain, owner: ada, tier: policy.TierAgent, value: "crash-plain-value",
	}}
	f := newFleet(t, buildBroker(t), secrets,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+stand.Base,
		"BROKER_POLICY_GATE_PERSONS="+bootGatePersons,
		gateOwnerTableEnv(t, map[string]string{crashApp: ada}))
	// The first load of an empty database, from a file without the opt-in, writes the revision a
	// deployment stands at before its conversion, which a load of its own generation serves.
	seedUnconverted(t, append(slices.Clone(f.env), crashProfilesAt(t, 1)))
	c := &crashFleet{f: f, secrets: secrets, locks: t.TempDir(), next: f.rollout(t, []string{fleetPublicURL, otherPublicURL}, crashProfilesAt(t, 2))}
	holding := slices.Concat(c.next.Env, []string{crashProfilesAt(t, 1)}, env)
	c.oldA = f.serving(t, f.launchAt(t, fleetPublicURL, holding...), fleetPublicURL)
	c.oldB = f.serving(t, f.launchAt(t, otherPublicURL, holding...), otherPublicURL)
	c.loginA, c.loginB = f.login(t, c.oldA, ada), f.login(t, c.oldB, ada)
	return c
}

// activating launches crashPod's process at A's address: it serves the committed generation, holds
// the converting one, and commits the published activation request once every process recorded holds
// that generation too.
func (c *crashFleet) activating(t *testing.T) *fleetProcess {
	t.Helper()
	return c.f.launchAt(t, fleetPublicURL, append(slices.Clone(c.next.Env), crashProfilesAt(t, 1), "HOSTNAME="+crashPod, "BROKER_PROCESS_LOCK_DIR="+c.locks)...)
}

// kill ends p where a node that goes away ends one: at once, with nothing run on the way out.
func (c *crashFleet) kill(t *testing.T, p *fleetProcess) time.Time {
	t.Helper()
	killed := time.Now()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the broker at %s: %v", p.Addr, err)
	}
	_ = p.AwaitExit(t)
	return killed
}

// silence makes the row the killed process left as old as it is once its live_for has passed, so the
// pod's next process retires it at once rather than after that wait.
func (c *crashFleet) silence(t *testing.T) {
	t.Helper()
	aged, err := c.f.conn.Exec(testwait.Context(t), `update policy_replicas set seen_at = clock_timestamp() - live_for - interval '1 second' where pod = $1`, crashPod)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the row %s's killed process left: %d rows, %v; want one", crashPod, aged.RowsAffected(), err)
	}
}

// ask is one request for name by ada's session at p.
func (c *crashFleet) ask(t *testing.T, p *fleetProcess, login fleetLogin, name string) fleetAsk {
	t.Helper()
	c.asks++
	return p.ask(t, login.session(t, p, fmt.Sprintf("crash-%d", c.asks)), name, nil)
}

// TestAKilledConversionLeavesTheFleetDeciding: a process killed in the activation that converts
// leaves the fleet in a state it decides from, whichever side of the commit it died on.
//
//   - killed inside its transaction, with the test holding the conversion record it writes there: no
//     conversion is recorded and no revision is written, so the processes that served the
//     generation before it go on granting;
//   - killed after the commit, with the row readable from another connection and its transaction
//     committed: the one conversion and the one revision stand, the killed process starts again
//     on the same settings and converts nothing a second time, and the recovered revision
//     decides — a request the policy permits is granted, and its neighbour, whose profile admits
//     one other person, is refused by that policy and not by POLICY_STALE.
//
// Each case records the time from the kill to the first decision that followed it.
func TestAKilledConversionLeavesTheFleetDeciding(t *testing.T) {
	t.Parallel()
	// The two serving processes are given no activation request, so crashPod's is the one that commits.
	c := newCrashFleet(t, "BROKER_POLICY_ACTIVATION_FILE="+filepath.Join(t.TempDir(), "no-request.json"))
	c.next.publish(t)
	conn := connectToBroker(t, c.f.databaseURL)
	if rows, _ := crashConverted(t, conn); rows != 0 {
		t.Fatalf("this deployment records %d conversions before anything converted; every case below rests on starting from none", rows)
	}
	before := crashRevisions(t, conn)

	t.Run("killed before its commit", func(t *testing.T) {
		release := crashHoldConversions(t, connectToBroker(t, c.f.databaseURL))
		activating := c.activating(t)
		crashWaitingInCommit(t, conn)
		killed := c.kill(t, activating)
		release()
		if rows, _ := crashConverted(t, conn); rows != 0 {
			t.Errorf("a conversion killed before its commit recorded %d; the row is written in the commit's own transaction, so a process that died before it leaves none", rows)
		}
		c.ask(t, c.oldA, c.loginA, crashPlain).granted(t, "an ask at the process that served before the killed conversion")
		c.ask(t, c.oldB, c.loginB, crashPlain).granted(t, "an ask at the other address, whose process the killed one counted")
		t.Logf("killed before the commit: the fleet's first decision came %s after the kill", time.Since(killed).Round(time.Millisecond))
		if now := crashRevisions(t, conn); now != before {
			t.Errorf("a conversion killed before its commit left %d revisions, where there were %d; nothing of it may stand", now, before)
		}
		c.silence(t)
	})

	t.Run("killed after its commit", func(t *testing.T) {
		activating := c.f.serving(t, c.activating(t), fleetPublicURL)
		testwait.Until(t, "the conversion's own row to be readable from another connection, committed", func() (int, bool) {
			rows, committed := crashConverted(t, conn)
			return rows, rows == 1 && committed
		})
		killed := c.kill(t, activating)
		revision := c.f.head(t).revision
		if revisions := crashRevisions(t, conn); revisions != before+1 {
			t.Fatalf("the conversion left %d revisions, where there were %d; one conversion writes one", revisions, before)
		}
		restarted := c.f.serving(t, c.activating(t), fleetPublicURL)
		adopted(t, restarted, revision)
		if rows, committed := crashConverted(t, conn); rows != 1 || !committed {
			t.Errorf("after the killed process started again this database records %d conversions (committed %t); it converts once and reads that record afterwards", rows, committed)
		}
		if lines := recordsWith(restarted.Log(), policy.PolicyConversionMessage, nil); len(lines) != 0 {
			t.Errorf("the restarted process logged %d conversions of its own; want none", len(lines))
		}
		if revisions := crashRevisions(t, conn); revisions != before+1 {
			t.Errorf("the restarted process left %d revisions, where the conversion left %d; it must adopt the revision it finds", revisions, before+1)
		}
		granted := c.ask(t, restarted, c.f.login(t, restarted, ada), crashRead)
		granted.granted(t, "a request the recovered revision's policy permits, at the restarted process")
		t.Logf("killed after the commit: the first decision came %s after the kill, on revision %d", time.Since(killed).Round(time.Millisecond), revision)
		refused := c.ask(t, restarted, c.f.login(t, restarted, ada), crashOther)
		// A policy's denial is an answer, 200 with state denied; POLICY_STALE is a 503 with none.
		if refused.Status != http.StatusOK || refused.State != "denied" || refused.GrantID != nil {
			t.Errorf("a request for %s, whose profile admits %s alone, = %d %s; want it denied by the policy of revision %d",
				crashOther, crashOtherRequester, refused.Status, refused.Body, revision)
		}
		c.ask(t, c.oldB, c.f.login(t, c.oldB, ada), crashRead).granted(t, "a request at the other address once its neighbour was killed")
	})
}
