//go:build multiprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	topologyapply "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	hubtopology "github.com/sjawhar/envoy/topology"
)

const (
	outageOwner          = "acme"
	outageRepoName       = "widgets"
	outageRepo           = outageOwner + "/" + outageRepoName
	outageRepoPath       = "/repos/" + outageRepo
	outageRepoID         = 7001
	outageInstallation   = 101
	outageStatusApp      = "4242"
	outageSecret         = "ci-copy-outage-webhook-secret"
	outageCopyAge        = time.Second
	outageReceiptAge     = 5 * time.Minute
	outageRetainedAge    = time.Minute
	outageDispatchUser   = "dispatch"
	outageReconcileLease = "delivery-reconcile"
	outageListenerUser   = "ci-copy-outage"
	outageRunsSuite      = 82000
	outageRunSuite       = 82002
	outageScanLine       = `msg="dispatch ci loss recovery: scan"`
)

var outageLeaseAudit = []string{
	`create schema outage_test`,
	`create table outage_test.lease_changes (
		id bigserial primary key, name text not null, holder text, previous_holder text,
		previous_expires timestamptz, token_write text, at timestamptz not null default clock_timestamp())`,
	`create function outage_test.lease_change() returns trigger language plpgsql as $$
	begin
		if tg_op = 'INSERT' then
			insert into outage_test.lease_changes (name, holder, token_write) values (new.name, new.holder::text, new.token_write::text);
		elsif tg_op = 'DELETE' then
			insert into outage_test.lease_changes (name, previous_holder, previous_expires) values (old.name, old.holder::text, old.expires_at);
			return old;
		elsif new.holder is distinct from old.holder or new.expires_at < old.expires_at or new.token_write is distinct from old.token_write then
			insert into outage_test.lease_changes (name, holder, previous_holder, previous_expires, token_write)
			values (new.name, new.holder::text, old.holder::text, old.expires_at, new.token_write::text);
		end if;
		return new;
	end $$`,
	`create trigger outage_lease_change after insert or update or delete on duty_holds
		for each row execute function outage_test.lease_change()`,
	`create table outage_test.lease_attempts (
		id bigserial primary key, name text not null, holder text not null, token_write text,
		contested_holder text, contested_expires timestamptz, decided_at timestamptz not null,
		at timestamptz not null default clock_timestamp())`,
	`create function outage_test.lease_attempt() returns trigger language plpgsql as $$
	declare
		contested duty_holds%rowtype;
	begin
		select * into contested from duty_holds where name = new.name for update;
		insert into outage_test.lease_attempts (name, holder, token_write, contested_holder, contested_expires, decided_at)
		values (new.name, new.holder::text, new.token_write::text, contested.holder::text, contested.expires_at, now());
		return new;
	end $$`,
	`create trigger outage_lease_attempt before insert on duty_holds
		for each row execute function outage_test.lease_attempt()`,
}

const outageStatusQuery = `query($owner:String!,$name:String!,$oid:GitObjectID!,$context:String!){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{status{context(name:$context){context state description targetUrl createdAt}}}}}}`

const outageStatusList = "status list"

var outageHead = strings.Repeat("c1", 20)

var outageObjectPath = regexp.MustCompile(`^` + outageRepoPath + `/(check-runs|check-suites|actions/runs|actions/jobs)/(\d+)(/attempts/\d+)?$`)

var outageKinds = map[string]string{
	"check-runs": contracts.GithubCheckRun, "check-suites": contracts.GithubCheckSuite,
	"actions/runs": contracts.GithubWorkflowRun, "actions/jobs": contracts.GithubWorkflowJob,
}

// Dispatch is stopped for longer than ENVOY_CI_COPIES' MaxAge and well inside ENVOY_CI_RECEIPTS'
// MaxAge, both shortened, on a three-node hub the declared topology builds, with Dispatch and the
// listener under their grants, while the real listener takes signed deliveries. The boot after the
// outage must record the gap, and each missed object must reach the record from exactly one
// ci_repair read of it at the fake GitHub, read from its receipt alone, a missed status, whose
// receipt names its version, from one read of the commit's REST status list, which names each
// status's id, and none through GraphQL; no other caller may read
// the head's CI. A check run and a status read before the outage with no delivery during it, a copy
// that outlived the outage and a delivery after it cost none, the status stored before the gap
// reads whole once the gap's loss range is covered, since every copy is stored after its receipt,
// and neither the repair passes after the reads nor a restart after them reads anything again.
func TestTheServerRepairsACICopyOutagePastTheCopyAgeWithOneReadPerMissedObject(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Parallel()
	r := newOutageRig(t)
	control := r.object("C", contracts.GithubCheckRun, 81001, "", "success")
	earlier := r.object("S0", contracts.GithubStatusKind, 85000, "ci/before", "success")
	queue := r.mergeGroupRun("Q", 83000)
	updated := r.object("M1", contracts.GithubCheckRun, 81002, "", "failure")
	twice := r.object("M2", contracts.GithubCheckRun, 81003, "", "success")
	suite := r.object("M3", contracts.GithubCheckSuite, 82001, "", "success")
	workflowRun := r.object("M4", contracts.GithubWorkflowRun, 83001, "", "success")
	job := r.object("M5", contracts.GithubWorkflowJob, 84001, "", "success")
	status := r.object("M6", contracts.GithubStatusKind, 85001, "ci/outage", "success")
	retained := r.object("R", contracts.GithubCheckRun, 81004, "", "success")
	later := r.object("A", contracts.GithubCheckRun, 81005, "", "success")
	missed := []outageObject{updated, twice, suite, workflowRun, job, status}
	unread := []outageObject{control, earlier, queue, retained, later}

	first := r.boot()
	r.send(control, true)
	r.send(queue, true)
	r.send(earlier, true)
	r.send(updated, false)
	r.awaitCopiesApplied("the controls' deliveries and M1's first")
	r.awaitRow(control, false)
	r.awaitRow(queue, false)
	r.awaitRow(earlier, false)
	r.awaitRowState(updated, "in_progress", "", false)
	r.requireStatusWhole(earlier)
	gap := r.outage(first, missed, &retained, func() {
		r.send(updated, true)
		r.send(twice, false)
		r.send(twice, true)
		for _, o := range []outageObject{suite, workflowRun, job, status} {
			r.send(o, true)
		}
	})
	second := r.resume(gap)

	r.awaitReads(missed)
	r.requireLossReady(gap.first, gap.last)
	for _, o := range missed {
		r.awaitRow(o, true)
	}
	r.send(later, true)
	r.awaitCopiesApplied("the delivery after the outage")
	r.awaitRow(later, false)
	r.requireQuietScans(second)
	r.requireReads(missed, unread)
	r.requireSettled(gap.lost, outageObject{})
	r.requireStatusWhole(earlier)
	r.requireStatusWhole(status)
	r.requireCounted(second, 2, true)
	r.phase("the repairing boot's reads, rows, receipts and counter are checked")

	r.awaitStartup()
	second.Terminate(t)
	second.WaitExit(t, "SIGTERM")
	r.stopped()
	third := r.launch("the boot after the repair")
	r.requireQuietScans(third)
	r.awaitStartup()
	third.Terminate(t)
	third.WaitExit(t, "SIGTERM")
	r.stopped()
	r.github.close()
	r.requireReads(missed, unread)
	r.requireCredentials()
	r.requireTraffic()
	r.requireSettled(gap.lost, outageObject{})
	r.phase("the boot after the repair read nothing again")
	t.Logf("the fake GitHub's requests by boot, User-Agent and target:\n%s", r.github.summary())
}

// The same outage as TestTheServerRepairsACICopyOutagePastTheCopyAgeWithOneReadPerMissedObject,
// with two missed check runs, and the repairing boot killed the moment the repair's read of the
// first of them reaches the fake GitHub, while that request is live, the boot holds all three CI
// intake leases and has applied and acknowledged the copy that outlived the outage. A third check
// run's copy then expires while only the killed boot's leases exist, and a fourth's is retained.
// The next boot starts while those leases are still live, is refused each of them, and takes each
// over no earlier than its expiry, by the database's record of each attempt and holder change.
// Then its copy lane records the second gap, its receipt lane stores the third check run's exact
// receipt, and its repair reads that check run once and applies the answers. The cut object is not
// read again after the restart: its row keeps its state from before the outage, its lost delivery
// stays uncovered and the record reports ci_copy_not_applied. The missed object whose copy came
// after it is read once, by the next boot, and that boot's repair passes after the reads add none.
func TestTheServerReadsNoCIObjectTwiceWhenKilledDuringItsOutageRepair(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Parallel()
	r := newOutageRig(t)
	control := r.object("C", contracts.GithubCheckRun, 81001, "", "success")
	cut := r.object("M7", contracts.GithubCheckRun, 81006, "", "success")
	after := r.object("M8", contracts.GithubCheckRun, 81007, "", "failure")
	later := r.object("B", contracts.GithubCheckRun, 81008, "", "success")
	retained := r.object("R", contracts.GithubCheckRun, 81004, "", "success")
	fresh := r.object("A", contracts.GithubCheckRun, 81005, "", "success")
	missed := []outageObject{cut, after, later}
	unread := []outageObject{control, retained, fresh}

	first := r.boot()
	r.send(control, true)
	r.send(cut, false)
	r.awaitCopiesApplied("the control's delivery and M7's first")
	r.awaitRow(control, false)
	r.awaitRowState(cut, "in_progress", "", false)
	gap := r.outage(first, missed[:2], &retained, func() {
		r.send(cut, true)
		r.send(after, true)
	})
	r.down = false
	releaseReconcile := r.holdReconcile()
	second := r.launch("the boot after the outage")
	holders := r.awaitLeases("the repairing boot")
	r.awaitRow(retained, false)
	r.awaitCopiesApplied("the copy that outlived the outage")
	r.awaitStartup()
	r.github.armCut(cut.name(), r.killRunning)
	releaseReconcile()
	if outcome := testwait.Receive(t, "the repair's read of "+cut.label+" to reach the fake GitHub and kill the repairing boot", r.github.cutDone); outcome != nil {
		t.Fatalf("the cut of %s's read failed: %v", cut.label, outcome)
	}
	second.WaitExit(t, "SIGKILL")
	r.stopped()
	r.awaitGap(second, gap.first, gap.first, gap.last, false)
	firstClosed := r.gapClosed(gap.first, gap.last)
	r.phase(fmt.Sprintf("the first gap over copies %d to %d is closed %t as the repairing boot died", gap.first, gap.last, firstClosed))
	killed, killedAt := r.heldBy(holders)
	r.phase(fmt.Sprintf("Dispatch was killed while the repair's read of %s (%s) was in flight", cut.label, cut.name()))
	secondLoss := r.loseWhileKilled(later)
	r.send(fresh, true)
	r.onlyCopy(r.receipts(), fresh)

	third := r.launch("the boot after the kill")
	attempts := r.awaitAttempts(holders, killedAt)
	r.phase("each lane of the boot after the kill was refused its CI intake lease while the killed boot's lease was live")
	r.requireTakeover(holders, killed, killedAt, attempts)
	gapFirst := gap.first
	if firstClosed {
		gapFirst = secondLoss.RawSequence
	}
	r.awaitGap(third, gapFirst, secondLoss.RawSequence, secondLoss.RawSequence, false)
	r.requireDebt(later, secondLoss)
	r.awaitRow(fresh, false)
	r.awaitReads(missed)
	r.awaitRow(after, true)
	r.awaitRow(later, true)
	r.requireQuietScans(third)
	r.awaitStartup()
	third.Terminate(t)
	third.WaitExit(t, "SIGTERM")
	r.stopped()
	r.github.close()
	r.requireReads(missed, unread)
	r.requireCredentials()
	r.requireTraffic()
	r.requireSettled(append(slices.Clone(gap.lost), secondLoss), cut)
	r.requireCut(cut, gap.lost)
	for _, o := range []outageObject{after, later} {
		if boot := r.github.readBoot(o.name()); boot != 3 {
			t.Errorf("%s (%s) was read by boot %d, want the boot after the kill", o.label, o.name(), boot)
		}
	}
	r.phase("the reads, rows, receipts and takeover are checked")
	t.Logf("the fake GitHub's requests by boot, User-Agent and target:\n%s", r.github.summary())
}

func (r *outageRig) boot() *dispatchProcess {
	r.t.Helper()
	awaitListener := r.listen()
	first := r.start("the first boot")
	awaitListener()
	return first
}

type outageGap struct {
	lost                  []contracts.GitHubCIReceipt
	first, last, retained uint64
	retainedObject        *outageObject
}

func (r *outageRig) outage(first *dispatchProcess, missed []outageObject, retained *outageObject, during func()) outageGap {
	r.t.Helper()
	r.awaitReceiptsAcked()
	applied := r.copyPosition()
	r.awaitStartup()
	first.Terminate(r.t)
	first.WaitExit(r.t, "SIGTERM")
	r.stopped()
	for name, lease := range r.leases() {
		if lease.expires.After(lease.now) {
			r.t.Fatalf("the stopped boot still holds the lease %s as %s until %s", name, lease.holder, lease.expires)
		}
	}
	downAt := time.Now()
	r.down = true
	r.phase(fmt.Sprintf("Dispatch is stopped, its copy intake applied to copy %d", applied))
	r.setMaxAge(cievidence.ReceiptsStream, outageReceiptAge)
	during()
	r.sendUnrelated()
	lost := r.missedCopies(r.receipts(), missed, applied)
	r.setMaxAge(cievidence.CopiesStream, outageCopyAge)
	gap := outageGap{lost: lost, first: lost[0].RawSequence, last: lost[len(lost)-1].RawSequence, retainedObject: retained}
	if gap.first != applied+1 {
		r.t.Fatalf("the outage's first lost copy is %d, want the one after the applied copy %d", gap.first, applied)
	}
	r.awaitExpired(gap.last)
	r.setMaxAge(cievidence.CopiesStream, outageRetainedAge)
	if retained != nil {
		r.send(*retained, true)
		gap.retained = r.onlyCopy(r.receipts(), *retained)
	}
	r.requireDownOutage(lost, applied, gap.retained, downAt)
	return gap
}

func (r *outageRig) resume(gap outageGap) *dispatchProcess {
	r.t.Helper()
	r.down = false
	process := r.start("the boot after the outage")
	r.awaitGap(process, gap.first, gap.first, gap.last, true)
	if gap.retainedObject != nil {
		r.awaitRow(*gap.retainedObject, false)
	}
	return process
}

func (r *outageRig) awaitReceiptsAcked() {
	r.t.Helper()
	testwait.Until(r.t, "the receipt intake to acknowledge every receipt before the outage", func() (string, bool) {
		state, err := r.js.StreamInfo(cievidence.ReceiptsStream)
		if err != nil {
			return err.Error(), false
		}
		info, err := r.js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s to %d, %s acknowledged to %d with %d pending and %d unacknowledged",
				cievidence.ReceiptsStream, state.State.LastSeq, cievidence.ReceiptsDurable, info.AckFloor.Stream, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= state.State.LastSeq
	})
}

func (r *outageRig) stopped() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running = nil
}

func (r *outageRig) killRunning(read context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running == nil {
		return errors.New("no Dispatch process runs")
	}
	if err := read.Err(); err != nil {
		return fmt.Errorf("the read was no longer live when the kill could run: %w", err)
	}
	return r.running.Cmd.Process.Kill()
}

var outageIntakeLeases = []string{
	"delivery-intake-" + bus.DispatchCICopiesPosition,
	"delivery-intake-" + cievidence.ReceiptsDurable,
	"delivery-intake-" + bus.DispatchCINotificationsDurable,
}

type outageLease struct {
	holder       string
	expires, now time.Time
}

func (r *outageRig) leases() map[string]outageLease {
	r.t.Helper()
	rows, err := r.database.Pool.Query(testwait.Context(r.t), `select name, holder::text, expires_at, now() from duty_holds where name = any($1)`, outageIntakeLeases)
	if err != nil {
		r.t.Fatalf("read the CI intake leases: %v", err)
	}
	defer rows.Close()
	leases := map[string]outageLease{}
	for rows.Next() {
		var name string
		var lease outageLease
		if err := rows.Scan(&name, &lease.holder, &lease.expires, &lease.now); err != nil {
			r.t.Fatalf("read a CI intake lease: %v", err)
		}
		leases[name] = lease
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the CI intake leases: %v", err)
	}
	return leases
}

func (r *outageRig) awaitLeases(who string) map[string]string {
	r.t.Helper()
	holders := testwait.Until(r.t, who+" to hold all three CI intake leases", func() (map[string]string, bool) {
		leases, holders := r.leases(), map[string]string{}
		for _, name := range outageIntakeLeases {
			lease, held := leases[name]
			if !held || !lease.expires.After(lease.now) {
				return holders, false
			}
			holders[name] = lease.holder
		}
		return holders, true
	})
	r.phase(fmt.Sprintf("%s holds all three CI intake leases: %v", who, holders))
	return holders
}

func (r *outageRig) heldBy(holders map[string]string) (map[string]time.Time, time.Time) {
	r.t.Helper()
	leases := r.leases()
	expiry := map[string]time.Time{}
	var now time.Time
	for _, name := range outageIntakeLeases {
		lease, held := leases[name]
		if !held || lease.holder != holders[name] || !lease.expires.After(lease.now) {
			r.t.Fatalf("the lease %s is %+v (held %t), want it live and held by the killed boot's %s", name, lease, held, holders[name])
		}
		expiry[name], now = lease.expires, lease.now
	}
	return expiry, now
}

type outageLeaseChange struct {
	name, holder, previous string
	previousExpires, at    time.Time
}

func (r *outageRig) leaseChanges(after time.Time) []outageLeaseChange {
	r.t.Helper()
	rows, err := r.database.Pool.Query(testwait.Context(r.t), `select name, coalesce(holder, ''), coalesce(previous_holder, ''),
			coalesce(previous_expires, 'epoch'), at
		from outage_test.lease_changes where name = any($1) and at > $2 order by at, id`, outageIntakeLeases, after)
	if err != nil {
		r.t.Fatalf("read the CI intake lease changes: %v", err)
	}
	defer rows.Close()
	var changes []outageLeaseChange
	for rows.Next() {
		var c outageLeaseChange
		if err := rows.Scan(&c.name, &c.holder, &c.previous, &c.previousExpires, &c.at); err != nil {
			r.t.Fatalf("read a CI intake lease change: %v", err)
		}
		changes = append(changes, c)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the CI intake lease changes: %v", err)
	}
	return changes
}

func (r *outageRig) requireTakeover(holders map[string]string, killed map[string]time.Time, killedAt time.Time, attempts map[string]outageLeaseAttempt) {
	r.t.Helper()
	successors := testwait.Until(r.t, "the boot after the kill to take over each CI intake lease", func() (map[string]outageLeaseChange, bool) {
		successors := map[string]outageLeaseChange{}
		for _, c := range r.leaseChanges(killedAt) {
			if _, done := successors[c.name]; done {
				continue
			}
			if c.previous == holders[c.name] && (c.at.Before(killed[c.name]) || c.at.Before(c.previousExpires)) {
				r.t.Fatalf("the killed boot's lease %s, live until %s by the snapshot and %s by the row, was replaced, cut or removed at %s: %+v",
					c.name, killed[c.name].Format(time.RFC3339Nano), c.previousExpires.Format(time.RFC3339Nano), c.at.Format(time.RFC3339Nano), c)
			}
			if c.holder != "" && c.holder != holders[c.name] {
				successors[c.name] = c
			}
		}
		return successors, len(successors) == len(killed)
	})
	leases := r.leases()
	for name, c := range successors {
		if c.at.Before(killed[name]) {
			r.t.Errorf("the lease %s passed to %s at %s, before the killed boot's lease expired at %s",
				name, c.holder, c.at.Format(time.RFC3339Nano), killed[name].Format(time.RFC3339Nano))
		}
		if c.holder != attempts[name].holder {
			r.t.Errorf("the lease %s passed to %s, want the lane %s that tried it while it was live", name, c.holder, attempts[name].holder)
		}
		if lease := leases[name]; lease.holder != c.holder || !lease.expires.After(lease.now) {
			r.t.Errorf("the lease %s is %+v, want it live and held by its successor %s", name, lease, c.holder)
		}
		r.t.Logf("the lease %s passed from %s to %s at %s, %s after the killed boot's lease expired",
			name, holders[name], c.holder, c.at.Format(time.RFC3339Nano), c.at.Sub(killed[name]).Round(time.Millisecond))
	}
}

func (r *outageRig) holdReconcile() (release func()) {
	r.t.Helper()
	leases := storetest.RawLeases(r.t, r.database.Pool)
	taken, done, free := make(chan struct{}), make(chan bool, 1), make(chan struct{})
	once := sync.OnceFunc(func() { close(free) })
	r.t.Cleanup(once)
	go func() {
		done <- duty.Exclusive(context.Background(), nil, leases, outageReconcileLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-free
		})
	}()
	testwait.Receive(r.t, "the test to take the delivery reconcile's lease", taken)
	return func() {
		r.t.Helper()
		once()
		if !testwait.Receive(r.t, "the test to free the delivery reconcile's lease", done) {
			r.t.Fatal("the test never held the delivery reconcile's lease")
		}
		r.phase("the test freed the delivery reconcile's lease, so the repair may run")
	}
}

func (r *outageRig) loseWhileKilled(o outageObject) contracts.GitHubCIReceipt {
	r.t.Helper()
	r.setMaxAge(cievidence.CopiesStream, outageCopyAge)
	r.send(o, true)
	held := r.receipts()[o.name()]
	at := outageLastReceipt(held, r.lastDelivery(o))
	if at < 0 || held[at].RawStream != cievidence.CopiesStream {
		r.t.Fatalf("%s holds receipts %+v of %s, want one naming its copy on %s", cievidence.ReceiptsStream, held, o.label, cievidence.CopiesStream)
	}
	receipt := held[at]
	r.awaitExpired(receipt.RawSequence)
	r.setMaxAge(cievidence.CopiesStream, outageRetainedAge)
	r.phase(fmt.Sprintf("%s's copy %d expired while only the killed boot's leases exist", o.label, receipt.RawSequence))
	return receipt
}

func (r *outageRig) requireDebt(o outageObject, receipt contracts.GitHubCIReceipt) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the receipt intake to store %s's receipt of delivery %s, copy %d", o.label, receipt.DeliveryGUID, receipt.RawSequence), func() (string, bool) {
		var stored int
		err := r.database.Pool.QueryRow(testwait.Context(r.t), `select count(*) from ci_receipt_debts
			where raw_stream = $1 and stream_epoch = $2 and raw_seq = $3 and delivery_guid = $4 and object_id = $5`,
			cievidence.CopiesStream, receipt.RawEpoch, int64(receipt.RawSequence), receipt.DeliveryGUID, o.id).Scan(&stored)
		return fmt.Sprintf("%d stored (%v)", stored, err), err == nil && stored == 1
	})
}

var outageScanRange = regexp.MustCompile(` first_seq=(\d+) last_seq=(\d+) scanned=(\d+) `)

func (r *outageRig) requireQuietScans(process *dispatchProcess) {
	r.t.Helper()
	rows, err := r.database.Pool.Query(testwait.Context(r.t), `select first_seq || '-' || last_seq from ci_loss_recovery where phase in ('waiting', 'ready')`)
	if err != nil {
		r.t.Fatalf("read the open loss ranges: %v", err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(open) == 0 {
		r.t.Fatalf("read the open loss ranges %v: %v; want at least one the repair still scans", open, err)
	}
	before := len(r.scans(process))
	scans := testwait.Until(r.t, fmt.Sprintf("a repair scan of each open loss range %v that scans nothing, then two more of it", open), func() (map[string][]int, bool) {
		scans := map[string][]int{}
		for _, line := range r.scans(process)[before:] {
			if match := outageScanRange.FindStringSubmatch(line); match != nil {
				scanned, _ := strconv.Atoi(match[3])
				scans[match[1]+"-"+match[2]] = append(scans[match[1]+"-"+match[2]], scanned)
			}
		}
		for _, key := range open {
			zero := slices.Index(scans[key], 0)
			if zero < 0 || len(scans[key]) < zero+3 {
				return scans, false
			}
		}
		return scans, true
	})
	for _, key := range open {
		zero := slices.Index(scans[key], 0)
		for _, scanned := range scans[key][zero+1:] {
			if scanned != 0 {
				r.t.Errorf("a repair scan of the loss range %s scanned %d receipts after one that scanned none: %v", key, scanned, scans[key])
			}
		}
	}
}

func (r *outageRig) scans(process *dispatchProcess) []string {
	return slices.Collect(strings.Lines(process.Output.Lines(outageScanLine)))
}

type outageLeaseAttempt struct {
	holder        string
	at, contested time.Time
}

func (r *outageRig) awaitAttempts(holders map[string]string, killedAt time.Time) map[string]outageLeaseAttempt {
	r.t.Helper()
	attempts := testwait.Until(r.t, "the boot after the kill to be refused each CI intake lease while the killed boot's lease is live", func() (map[string]outageLeaseAttempt, bool) {
		rows, err := r.database.Pool.Query(testwait.Context(r.t), `select a.name, a.holder, a.decided_at, a.contested_expires from outage_test.lease_attempts a
			where a.name = any($1) and a.at > $2 and a.contested_holder = $3::jsonb ->> a.name and a.holder <> a.contested_holder
				and a.decided_at < a.contested_expires
				and not exists (select from outage_test.lease_changes c where c.token_write = a.token_write)
			order by a.at, a.id`, outageIntakeLeases, killedAt, holders)
		if err != nil {
			r.t.Fatalf("read the CI intake lease attempts: %v", err)
		}
		defer rows.Close()
		attempts := map[string]outageLeaseAttempt{}
		for rows.Next() {
			var name string
			var attempt outageLeaseAttempt
			if err := rows.Scan(&name, &attempt.holder, &attempt.at, &attempt.contested); err != nil {
				r.t.Fatalf("read a CI intake lease attempt: %v", err)
			}
			if _, seen := attempts[name]; !seen {
				attempts[name] = attempt
			}
		}
		return attempts, rows.Err() == nil && len(attempts) == len(holders)
	})
	for name, attempt := range attempts {
		r.t.Logf("%s was refused the lease %s at %s, %s before the killed boot's lease expired",
			attempt.holder, name, attempt.at.Format(time.RFC3339Nano), attempt.contested.Sub(attempt.at).Round(time.Millisecond))
	}
	return attempts
}

func (r *outageRig) requireCounted(process *dispatchProcess, boot int, read bool) {
	r.t.Helper()
	if calls, reads := outageRepairCalls(r.metrics(process)), r.github.repairReadsIn(boot); read && reads == 0 || calls != float64(reads) {
		r.t.Errorf("boot %d counts %v installation calls under %s for the %d object reads the fake took from it, want one for each (reads expected: %t)",
			boot, calls, cievents.RepairCaller, reads, read)
	}
}

type outageObject struct {
	label, kind, context string
	id                   int64
	conclusion, event    string
}

func (o outageObject) name() string {
	if o.kind == contracts.GithubStatusKind {
		return "status " + o.context
	}
	return fmt.Sprintf("%s %d", o.kind, o.id)
}

type outageRig struct {
	t            *testing.T
	start0       time.Time
	database     *store.Store
	databaseURL  string
	natsURL      string
	dispatchSeed string
	listenerSeed string
	js           nats.JetStreamContext
	github       *outageGitHub
	binary       string
	env          map[string]string
	base         time.Time
	listener     string
	sent         int
	deliveries   map[string][]string
	down         bool
	during       map[string]bool
	mu           sync.Mutex
	running      *dispatchProcess
}

func newOutageRig(t *testing.T) *outageRig {
	t.Helper()
	r := &outageRig{t: t, start0: time.Now(), database: storetest.Open(t), deliveries: map[string][]string{}, during: map[string]bool{},
		base: time.Now().UTC().Truncate(time.Second).Add(-20 * time.Minute)}
	r.databaseURL = databaseURLOf(t, r.database)
	cieventstest.ActivateLongAgo(t, r.database.Pool)
	for _, statement := range outageLeaseAudit {
		if _, err := r.database.Pool.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("record the CI intake lease changes: %v", err)
		}
	}
	r.phase("the database is ready")
	adminSeed, adminKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	r.dispatchSeed, r.listenerSeed = dispatchSeed, listenerSeed
	dispatchGrant, listenerGrant := natsgrant.Dispatch(outageDispatchUser), natsgrant.WebhookListener(outageListenerUser)
	startCluster := testnats.LargeFileStoreLimit.StartClusterWithCallout
	if runtime.GOOS == "linux" {
		startCluster = testnats.LargeFileStoreLimit.StartClusterWithCalloutOnMemoryFilesystem
	}
	cluster := startCluster(t, 3, testnats.NewCalloutKeys(t),
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: dispatchKey, Publish: dispatchGrant.Publish, Subscribe: dispatchGrant.Subscribe},
		testnats.StaticUser{NKey: listenerKey, Publish: listenerGrant.Publish, Subscribe: listenerGrant.Subscribe})
	r.natsURL = cluster.Servers[0].URL()
	r.phase("the three-node hub is up")
	bustest.ProvisionURL(t, r.natsURL, 3, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	r.phase("the hub's buckets are provisioned")
	conn, err := testnats.ConnectSeed(t, r.natsURL, adminSeed)
	if err != nil {
		t.Fatalf("connect as the hub's operator: %v", err)
	}
	t.Cleanup(conn.Close)
	changes, err := topologyapply.Apply(testwait.Context(t), conn, hubtopology.Declared())
	if err != nil {
		t.Fatalf("apply the hub's declared topology: %v", err)
	}
	r.phase(fmt.Sprintf("the hub's declared topology is applied: %d changes", len(changes)))
	bustest.ProvisionStream(t, []string{r.natsURL}, testnatsstream.Settings{Environment: testnats.SeedOnly(adminSeed)})
	r.phase("the hub's notification stream is provisioned")
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.js = js
	for _, stream := range []string{cievidence.CopiesStream, cievidence.ReceiptsStream} {
		info, err := js.StreamInfo(stream)
		if err != nil || info.Config.Replicas != 3 {
			t.Fatalf("the declared topology made %s %+v (%v), want three replicas", stream, info, err)
		}
	}
	r.github = newOutageGitHub(t)
	r.env = githubAppEnv(t, "")
	r.env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
	r.env[bus.NkeySeedEnvVar] = r.dispatchSeed
	r.env[bus.ReplicasEnvVar] = "3"
	r.binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	return r
}

func (r *outageRig) phase(what string) {
	r.t.Logf("%6.1fs: %s", time.Since(r.start0).Seconds(), what)
}

func (r *outageRig) object(label, kind string, id int64, context, conclusion string) outageObject {
	o := outageObject{label: label, kind: kind, id: id, context: context, conclusion: conclusion, event: "pull_request"}
	r.answer(o)
	return o
}

func (r *outageRig) mergeGroupRun(label string, id int64) outageObject {
	o := outageObject{label: label, kind: contracts.GithubWorkflowRun, id: id, conclusion: "success", event: "merge_group"}
	r.answer(o)
	return o
}

func (r *outageRig) answer(o outageObject) {
	if o.kind == contracts.GithubStatusKind {
		r.github.setStatus(o.context, map[string]any{"context": o.context, "state": strings.ToUpper(o.conclusion),
			"description": o.conclusion + " " + o.context, "targetUrl": "https://ci.example/" + o.context, "createdAt": outageTime(r.base.Add(3 * time.Minute))},
			r.githubObject(o, true))
		return
	}
	path := map[string]string{
		contracts.GithubCheckRun:    "/check-runs/",
		contracts.GithubCheckSuite:  "/check-suites/",
		contracts.GithubWorkflowRun: "/actions/runs/",
		contracts.GithubWorkflowJob: "/actions/jobs/",
	}[o.kind] + strconv.FormatInt(o.id, 10)
	if o.kind == contracts.GithubWorkflowRun {
		path += "/attempts/1"
	}
	r.github.setObject(outageRepoPath+path, r.githubObject(o, true))
}

func (r *outageRig) launch(label string) *dispatchProcess {
	r.t.Helper()
	r.env["DISPATCH_GITHUB_API_BASE"] = r.github.nextBoot()
	process := func() *dispatchProcess {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.running = startDispatchProcessWith(r.t, r.databaseURL, dispatchOptions{NATSURL: r.natsURL, SkipProvision: true, Env: r.env, Binary: r.binary})
		return r.running
	}()
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("the output of envoy-dispatch, %s:\n%s", label, process.Output.String())
		}
	})
	r.phase(label + " starts")
	return process
}

func (r *outageRig) start(label string) *dispatchProcess {
	r.t.Helper()
	process := r.launch(label)
	process.waitHealthy(r.t)
	testwait.Until(r.t, "the copy, receipt and repair intakes' positions", func() (string, bool) {
		var count int
		err := r.database.Pool.QueryRow(testwait.Context(r.t), `select count(*) from ci_event_positions where worker = 0 and durable = any($1)`,
			[]string{bus.DispatchCICopiesPosition, cievidence.ReceiptsDurable, bus.DispatchCINotificationsDurable}).Scan(&count)
		return fmt.Sprintf("%d of 3 positions, error %v", count, err), err == nil && count == 3
	})
	r.phase(label + " serves")
	return process
}

func (r *outageRig) listen() (await func()) {
	r.t.Helper()
	listener := listenertest.Start(r.t, listenertest.Options{NATSURL: r.natsURL, MachineID: outageListenerUser, Token: "ci-copy-outage-listener", Unprovisioned: true, Env: []string{
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + outageSecret, "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_GITHUB_CI_COPIES=on", "ENVOY_MERGE_WINDOW_APP_ID=" + outageStatusApp, "ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true",
		bus.NkeySeedEnvVar + "=" + r.listenerSeed, bus.ReplicasEnvVar + "=3",
	}})
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("the output of the listener:\n%s", listener.Output.String())
		}
	})
	r.listener = listener.URL
	return func() {
		r.t.Helper()
		testwait.Until(r.t, "the listener to take a ping delivery", func() (string, bool) {
			select {
			case <-listener.Exited:
				r.t.Fatalf("the listener exited during its start:\n%s", listener.Output.String())
			default:
			}
			_, status, answer, err := r.post("ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
			return fmt.Sprintf("%d %s %v", status, answer, err), err == nil && status >= 200 && status <= 299
		})
		r.phase("the listener takes deliveries")
	}
}

func (r *outageRig) post(event string, payload map[string]any) (delivery string, status int, answer string, err error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", 0, "", err
	}
	mac := hmac.New(sha256.New, []byte(outageSecret))
	mac.Write(body)
	r.sent++
	delivery = fmt.Sprintf("ci-copy-outage-%s-%d", event, r.sent)
	request, err := http.NewRequestWithContext(testwait.Context(r.t), http.MethodPost, r.listener+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		return delivery, 0, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", outageStatusApp)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return delivery, 0, "", err
	}
	defer response.Body.Close()
	read, _ := io.ReadAll(response.Body)
	return delivery, response.StatusCode, strings.TrimSpace(string(read)), nil
}

func (r *outageRig) send(o outageObject, final bool) {
	r.t.Helper()
	event, payload := o.kind, map[string]any{
		"repository":   outageRepository(),
		"installation": map[string]any{"id": outageInstallation},
		"sender":       map[string]any{"login": "legion-ci[bot]", "id": 4242, "type": "Bot"},
	}
	object := r.githubObject(o, final)
	switch o.kind {
	case contracts.GithubStatusKind:
		maps.Copy(payload, object)
	case contracts.GithubCheckRun:
		payload["action"], payload["check_run"] = "created", object
		if final {
			payload["action"] = "completed"
		}
	default:
		payload["action"], payload[o.kind] = "completed", object
	}
	delivery, status, answer, err := r.post(event, payload)
	if err != nil || status < 200 || status > 299 {
		r.t.Fatalf("the listener answered %s's %s delivery %d %s (%v), want 2xx", o.label, event, status, answer, err)
	}
	r.deliveries[o.name()] = append(r.deliveries[o.name()], delivery)
	r.during[delivery] = r.down
}

func (r *outageRig) sendUnrelated() {
	r.t.Helper()
	_, status, answer, err := r.post("watch", map[string]any{"action": "started", "repository": outageRepository(),
		"installation": map[string]any{"id": outageInstallation}, "sender": map[string]any{"login": "octocat", "id": 1, "type": "User"}})
	if err != nil || status < 200 || status > 299 {
		r.t.Fatalf("the listener answered a watch delivery %d %s (%v), want 2xx", status, answer, err)
	}
}

func (r *outageRig) githubObject(o outageObject, final bool) map[string]any {
	started, completed := r.base, r.base.Add(2*time.Minute)
	switch o.kind {
	case contracts.GithubCheckRun:
		run := map[string]any{
			"id": o.id, "name": o.label, "head_sha": outageHead, "status": "in_progress", "conclusion": nil,
			"started_at": outageTime(started), "completed_at": nil, "external_id": "",
			"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", outageRepo, o.id), "app": outageActions(),
			"check_suite":   map[string]any{"id": outageRunsSuite, "head_branch": "feature", "head_sha": outageHead, "created_at": outageTime(started)},
			"output":        map[string]any{"title": o.label, "summary": "", "text": nil, "annotations_count": 0},
			"pull_requests": []any{},
		}
		if final {
			run["status"], run["conclusion"], run["completed_at"] = "completed", o.conclusion, outageTime(completed)
		}
		return run
	case contracts.GithubCheckSuite:
		return map[string]any{
			"id": o.id, "head_sha": outageHead, "head_branch": "feature", "status": "completed", "conclusion": o.conclusion,
			"app": outageActions(), "latest_check_runs_count": 1, "pull_requests": []any{},
			"created_at": outageTime(started), "updated_at": outageTime(completed),
		}
	case contracts.GithubWorkflowRun:
		return map[string]any{
			"id": o.id, "name": "CI", "path": ".github/workflows/ci.yaml", "run_attempt": 1, "check_suite_id": outageRunSuite + 100*(o.id-83001),
			"head_sha": outageHead, "head_branch": "feature", "event": o.event, "status": "completed", "conclusion": o.conclusion,
			"run_started_at": outageTime(started), "updated_at": outageTime(completed), "pull_requests": []any{},
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", outageRepo, o.id),
		}
	case contracts.GithubWorkflowJob:
		return map[string]any{
			"id": o.id, "run_id": 83001, "run_attempt": 1, "name": o.label, "workflow_name": "ci.yaml", "head_sha": outageHead,
			"status": "completed", "conclusion": o.conclusion, "started_at": outageTime(started), "completed_at": outageTime(completed),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/83001/job/%d", outageRepo, o.id),
		}
	default:
		created := r.base.Add(3 * time.Minute)
		return map[string]any{
			"id": o.id, "sha": outageHead, "name": outageRepo, "context": o.context, "state": o.conclusion,
			"description": o.conclusion + " " + o.context, "target_url": "https://ci.example/" + o.context,
			"created_at": outageTime(created), "updated_at": outageTime(created), "branches": []any{}, "commit": map[string]any{"sha": outageHead},
		}
	}
}

func outageTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func outageActions() map[string]any {
	return map[string]any{"id": cieventstest.GitHubActionsApp, "slug": cieventstest.GitHubActionsAppSlug, "name": "GitHub Actions"}
}

func outageRepository() map[string]any {
	return map[string]any{"id": outageRepoID, "name": outageRepoName, "full_name": outageRepo, "owner": map[string]any{"login": outageOwner},
		"default_branch": "main", "private": false}
}

func (r *outageRig) awaitCopiesApplied(what string) {
	r.t.Helper()
	r.awaitDrained("the copy intake to apply "+what, cievidence.CopiesStream, bus.DispatchCIDurable, bus.DispatchCICopiesPosition)
}

func (r *outageRig) awaitDrained(what, stream, durable, position string) {
	r.t.Helper()
	testwait.Until(r.t, what, func() (string, bool) {
		state, err := r.js.StreamInfo(stream)
		if err != nil {
			return err.Error(), false
		}
		info, err := r.js.ConsumerInfo(stream, durable)
		if err != nil {
			return err.Error(), false
		}
		var applied int64
		if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select last_applied_seq from ci_event_positions
			where durable = $1 and worker = 0`, position).Scan(&applied); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s to %d, %s acknowledged to %d with %d pending and %d unacknowledged, position %d",
				stream, state.State.LastSeq, durable, info.AckFloor.Stream, info.NumPending, info.NumAckPending, applied),
			info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= state.State.LastSeq && uint64(applied) >= state.State.LastSeq
	})
}

func (r *outageRig) copyPosition() uint64 {
	r.t.Helper()
	return r.position(bus.DispatchCICopiesPosition)
}

func (r *outageRig) position(durable string) uint64 {
	r.t.Helper()
	var applied int64
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select last_applied_seq from ci_event_positions
		where durable = $1 and worker = 0`, durable).Scan(&applied); err != nil {
		r.t.Fatalf("read %s's position: %v", durable, err)
	}
	return uint64(applied)
}

type outageRow struct {
	found                                    bool
	repo, head, status, conclusion, delivery string
}

func (r *outageRig) row(o outageObject) (outageRow, error) {
	query, args := "", []any{o.id}
	switch o.kind {
	case contracts.GithubCheckRun:
		query = `select repo, head_sha, status, conclusion, delivery from ci_check_runs where check_run_id = $1`
	case contracts.GithubCheckSuite:
		query = `select repo, head_sha, status, conclusion, delivery from ci_check_suites where check_suite_id = $1`
	case contracts.GithubWorkflowRun:
		query = `select repo, head_sha, status, conclusion, delivery from ci_workflow_runs where run_id = $1 and run_attempt = 1`
	case contracts.GithubWorkflowJob:
		query = `select repo, head_sha, status, conclusion, delivery from ci_workflow_jobs where job_id = $1 and run_id = 83001 and run_attempt = 1`
	default:
		query, args = `select repo, head_sha, 'completed', coalesce(state, ''), delivery from ci_commit_statuses
			where repo = $1 and head_sha = $2 and context = $3`, []any{outageRepo, outageHead, o.context}
	}
	var row outageRow
	err := r.database.Pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&row.repo, &row.head, &row.status, &row.conclusion, &row.delivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

func (r *outageRig) lastDelivery(o outageObject) string {
	sent := r.deliveries[o.name()]
	if len(sent) == 0 {
		return ""
	}
	return sent[len(sent)-1]
}

func (r *outageRig) awaitRow(o outageObject, repaired bool) {
	r.t.Helper()
	r.awaitRowState(o, "completed", o.conclusion, repaired)
}

func (r *outageRig) awaitRowState(o outageObject, status, conclusion string, repaired bool) {
	r.t.Helper()
	source := "its webhook copy " + r.lastDelivery(o)
	if repaired {
		source = "a repair answer"
	}
	row := testwait.Until(r.t, fmt.Sprintf("the record to hold %s (%s) at %s %s %s from %s", o.label, o.name(), outageHead, status, conclusion, source), func() (outageRow, bool) {
		row, err := r.row(o)
		if err != nil {
			r.t.Fatalf("read %s's row: %v", o.name(), err)
		}
		from := row.delivery == r.lastDelivery(o)
		if repaired {
			from = strings.HasPrefix(row.delivery, "repair:")
		}
		return row, row.found && row.repo == outageRepo && row.head == outageHead && row.status == status && row.conclusion == conclusion && from
	})
	r.t.Logf("the record holds %s (%s) as %s %s from %s", o.label, o.name(), row.status, row.conclusion, row.delivery)
}

func (r *outageRig) requireBeforeGap(o outageObject) {
	r.t.Helper()
	head, err := cievents.Read(testwait.Context(r.t), r.database.Pool, outageRepo, outageHead)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", outageHead, err)
	}
	if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
		return gap.Name == o.context && gap.Reason == cievents.GapStatusBeforeLaneGap
	}) {
		r.t.Errorf("the record's gaps at %s are %+v, want %s, stored before the gap, read as %s", outageHead, head.Missing, o.context, cievents.GapStatusBeforeLaneGap)
	}
}

func (r *outageRig) requireStatusWhole(o outageObject) {
	r.t.Helper()
	head, err := cievents.Read(testwait.Context(r.t), r.database.Pool, outageRepo, outageHead)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", outageHead, err)
	}
	held := slices.ContainsFunc(head.Statuses, func(s cievidence.Status) bool { return s.Context == o.context && string(s.State) == o.conclusion })
	gapped := slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool { return gap.Name == o.context })
	if !held || gapped {
		r.t.Fatalf("the record at %s holds statuses %+v and gaps %+v, want %s %s with no gap", outageHead, head.Statuses, head.Missing, o.context, o.conclusion)
	}
}

func (r *outageRig) setMaxAge(stream string, age time.Duration) {
	r.t.Helper()
	info, err := r.js.StreamInfo(stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	config := info.Config
	config.MaxAge, config.Duplicates = age, min(config.Duplicates, age)
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatalf("shorten %s's MaxAge to %s: %v", stream, age, err)
	}
}

func (r *outageRig) receipts() map[string][]contracts.GitHubCIReceipt {
	r.t.Helper()
	info, err := r.js.StreamInfo(cievidence.ReceiptsStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", cievidence.ReceiptsStream, err)
	}
	if info.State.FirstSeq != 1 {
		r.t.Fatalf("%s holds receipts from %d: a receipt left the stream, which this outage must not reach", cievidence.ReceiptsStream, info.State.FirstSeq)
	}
	receipts := map[string][]contracts.GitHubCIReceipt{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(cievidence.ReceiptsStream, seq)
		if err != nil {
			r.t.Fatalf("read receipt %d: %v", seq, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			r.t.Fatalf("decode receipt %d: %v", seq, err)
		}
		receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelope)
		if err != nil {
			r.t.Fatalf("decode receipt %d: %v", seq, err)
		}
		name := fmt.Sprintf("%s %d", receipt.Kind, receipt.ObjectID)
		if receipt.Kind == contracts.GithubStatusKind {
			name = "status " + receipt.Context
		}
		receipts[name] = append(receipts[name], receipt)
	}
	return receipts
}

func (r *outageRig) missedCopies(receipts map[string][]contracts.GitHubCIReceipt, missed []outageObject, applied uint64) []contracts.GitHubCIReceipt {
	r.t.Helper()
	info, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", cievidence.CopiesStream, err)
	}
	epoch := bus.StreamEpoch(info.Created)
	copies := map[string]uint64{}
	for seq := applied + 1; seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(cievidence.CopiesStream, seq)
		if err != nil {
			r.t.Fatalf("read copy %d before it expires: %v", seq, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			r.t.Fatalf("decode copy %d: %v", seq, err)
		}
		if held, twice := copies[envelope.SourceEventID]; twice {
			r.t.Fatalf("copies %d and %d both hold delivery %s", held, seq, envelope.SourceEventID)
		}
		copies[envelope.SourceEventID] = seq
	}
	for name, held := range receipts {
		for _, receipt := range held {
			if !slices.Contains(r.deliveries[name], receipt.DeliveryGUID) {
				r.t.Fatalf("%s holds a receipt of %s, delivery %s, that no accepted delivery explains", cievidence.ReceiptsStream, name, receipt.DeliveryGUID)
			}
		}
	}
	var ledger, objects []string
	for _, o := range missed {
		objects = append(objects, o.name())
	}
	var lost []contracts.GitHubCIReceipt
	for name, sent := range r.deliveries {
		held := receipts[name]
		for _, delivery := range sent {
			at := outageLastReceipt(held, delivery)
			if at < 0 {
				r.t.Fatalf("%s holds no receipt of %s's accepted delivery %s", cievidence.ReceiptsStream, name, delivery)
			}
			receipt := held[at]
			if !r.during[delivery] {
				if receipt.RawSequence > applied {
					r.t.Fatalf("the receipt of %s's delivery %s before the outage names copy %d, past the applied copy %d", name, delivery, receipt.RawSequence, applied)
				}
				continue
			}
			seq, stored := copies[delivery]
			if !stored || receipt.RawStream != cievidence.CopiesStream || receipt.RawEpoch != epoch || receipt.RawSequence != seq {
				r.t.Fatalf("the receipt of %s's delivery %s names copy %d of %s epoch %d; the stream holds it at %d (held %t) in epoch %d",
					name, delivery, receipt.RawSequence, receipt.RawStream, receipt.RawEpoch, seq, stored, epoch)
			}
			ledger = append(ledger, delivery)
			lost = append(lost, receipt)
			if !slices.Contains(objects, name) {
				r.t.Fatalf("%s had a delivery during the outage but is not a missed object", name)
			}
		}
	}
	if len(ledger) != len(copies) {
		r.t.Fatalf("the stream holds %d copies past copy %d, want the %d accepted deliveries of the outage", len(copies), applied, len(ledger))
	}
	for _, o := range missed {
		if !slices.ContainsFunc(lost, func(receipt contracts.GitHubCIReceipt) bool {
			return slices.Contains(r.deliveries[o.name()], receipt.DeliveryGUID)
		}) {
			r.t.Fatalf("%s (%s) had no delivery during the outage", o.label, o.name())
		}
	}
	slices.SortFunc(lost, func(a, b contracts.GitHubCIReceipt) int { return cmp.Compare(a.RawSequence, b.RawSequence) })
	return lost
}

func (r *outageRig) onlyCopy(receipts map[string][]contracts.GitHubCIReceipt, o outageObject) uint64 {
	r.t.Helper()
	held, sent := receipts[o.name()], r.deliveries[o.name()]
	if len(sent) != 1 || outageLastReceipt(held, sent[0]) < 0 {
		r.t.Fatalf("%s holds receipts %+v of %s, want one of its one accepted delivery %v", cievidence.ReceiptsStream, held, o.label, sent)
	}
	return held[outageLastReceipt(held, sent[0])].RawSequence
}

func outageLastReceipt(held []contracts.GitHubCIReceipt, delivery string) int {
	for i, receipt := range slices.Backward(held) {
		if receipt.DeliveryGUID == delivery {
			return i
		}
	}
	return -1
}

func (r *outageRig) awaitExpired(last uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("copy %d to pass %s's MaxAge of %s", last, cievidence.CopiesStream, outageCopyAge), func() (string, bool) {
		info, err := r.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("copies %d to %d retained", info.State.FirstSeq, info.State.LastSeq), info.State.FirstSeq > last
	})
	r.phase(fmt.Sprintf("the copies to %d left %s unread", last, cievidence.CopiesStream))
}

func (r *outageRig) requireDownOutage(lost []contracts.GitHubCIReceipt, applied, retained uint64, downAt time.Time) {
	t := r.t
	t.Helper()
	for _, receipt := range lost {
		if _, err := r.js.GetMsg(cievidence.CopiesStream, receipt.RawSequence); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("the copy %d of delivery %s is still readable before Dispatch starts again (%v)", receipt.RawSequence, receipt.DeliveryGUID, err)
		}
	}
	if retained != 0 {
		if _, err := r.js.GetMsg(cievidence.CopiesStream, retained); err != nil {
			t.Fatalf("the copy %d that must outlive the outage is gone before Dispatch starts again: %v", retained, err)
		}
	}
	copies, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil {
		t.Fatal(err)
	}
	if position := r.position(bus.DispatchCICopiesPosition); copies.AckFloor.Stream != applied || position != applied {
		t.Fatalf("%s moved while Dispatch was stopped: acknowledged to %d and applied to %d, %d before the stop",
			bus.DispatchCIDurable, copies.AckFloor.Stream, position, applied)
	}
	if reads := r.github.repairReads(); len(reads) != 0 {
		t.Fatalf("the repair read %v before Dispatch started again", reads)
	}
	guids := make([]string, 0, len(lost))
	for _, receipt := range lost {
		guids = append(guids, receipt.DeliveryGUID)
	}
	var debts int
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select count(*) from ci_receipt_debts where delivery_guid = any($1)`, guids).Scan(&debts); err != nil {
		t.Fatal(err)
	}
	if debts != 0 {
		t.Fatalf("Dispatch stored %d receipts of the outage's deliveries while it was stopped", debts)
	}
	down := time.Since(downAt)
	if down <= outageCopyAge || down >= outageReceiptAge {
		t.Fatalf("Dispatch was stopped %s, want longer than %s's MaxAge of %s and shorter than %s's of %s",
			down, cievidence.CopiesStream, outageCopyAge, cievidence.ReceiptsStream, outageReceiptAge)
	}
	t.Logf("Dispatch was stopped %s (copies' MaxAge %s, receipts' %s); %s acknowledged to %d",
		down.Round(time.Millisecond), outageCopyAge, outageReceiptAge, bus.DispatchCIDurable, copies.AckFloor.Stream)
}

func (r *outageRig) gapClosed(first, last uint64) bool {
	r.t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	var closed bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select closed_at is not null from ci_event_gaps
		where stream_epoch = $1 and first_seq = $2 and last_seq = $3 for update`, bus.StreamEpoch(stream.Created), int64(first), int64(last)).Scan(&closed); err != nil {
		r.t.Fatalf("read the gap row over copies %d to %d: %v", first, last, err)
	}
	return closed
}

func (r *outageRig) awaitGap(process *dispatchProcess, gapFirst, first, last uint64, alert bool) {
	t := r.t
	t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := bus.StreamEpoch(stream.Created)
	gap := testwait.Until(t, fmt.Sprintf("the intake's gap row over copies %d to %d", gapFirst, last), func() (string, bool) {
		var from, to int64
		err := r.database.Pool.QueryRow(testwait.Context(t), `select first_seq, last_seq from ci_event_gaps
			where stream_epoch = $1 and first_seq <= $3 and last_seq >= $2 order by id limit 1`,
			epoch, int64(gapFirst), int64(last)).Scan(&from, &to)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no row yet", false
		}
		exact := err == nil && from == int64(gapFirst) && to == int64(last)
		return fmt.Sprintf("a gap over copies %d to %d of epoch %d, want exactly copies %d to %d (%v)", from, to, epoch, gapFirst, last, err), exact
	})
	line := "the alert is not checked across a kill"
	if alert {
		line = testwait.Until(t, "the intake's ERROR line of the gap", func() (string, bool) {
			lines := process.Output.Lines(`msg="` + cievents.CIIntakeGapAlertMessage + `"`)
			return lines, strings.Contains(lines, "reason=retention_prefix")
		})
	}
	loss := testwait.Until(t, "the intake's loss recovery range", func() (string, bool) {
		var phase, reason string
		err := r.database.Pool.QueryRow(testwait.Context(t), `select phase, coalesce(unknown_reason, '') from ci_loss_recovery
			where stream_epoch = $1 and first_seq = $2 and last_seq = $3`, epoch, int64(first), int64(last)).Scan(&phase, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no range yet", false
		}
		if phase == "unknown" {
			t.Fatalf("the loss recovery of copies %d to %d of epoch %d is unknown: %s", first, last, epoch, reason)
		}
		return fmt.Sprintf("copies %d to %d of epoch %d %s (%v)", first, last, epoch, phase, err), err == nil
	})
	r.phase(fmt.Sprintf("the intake recorded the gap, %s; %s; the loss recovery holds %s", gap, strings.TrimSpace(line), loss))
}

func (r *outageRig) requireLossReady(first, last uint64) {
	r.t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	epoch := bus.StreamEpoch(stream.Created)
	var phase string
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select phase from ci_loss_recovery
		where stream_epoch = $1 and first_seq = $2 and last_seq = $3`, epoch, int64(first), int64(last)).Scan(&phase); err != nil || phase != "ready" {
		r.t.Errorf("the loss recovery of copies %d to %d of epoch %d is %q (%v) after the reads, want ready", first, last, epoch, phase, err)
	}
}

func (r *outageRig) awaitReads(missed []outageObject) {
	r.t.Helper()
	reads := testwait.Until(r.t, "one ci_repair read of each missed object", func() (map[string]int, bool) {
		reads := r.github.repairReads()
		lists := 0
		for _, o := range missed {
			if o.kind == contracts.GithubStatusKind {
				lists++
				continue
			}
			if reads[o.name()] == 0 {
				return reads, false
			}
		}
		return reads, reads[outageStatusList] >= lists
	})
	r.phase(fmt.Sprintf("the repair read %v", reads))
}

func (r *outageRig) requireReads(missed, unread []outageObject) {
	t := r.t
	t.Helper()
	reads := r.github.repairReads()
	named := map[string]bool{}
	lists := 0
	for _, o := range missed {
		named[o.name()] = true
		if o.kind == contracts.GithubStatusKind {
			lists++
			if reads[o.name()] != 0 {
				t.Errorf("the repair read %s (%s) %d times through GraphQL, want none: its receipt names its version, so the commit's REST status list answers it", o.label, o.name(), reads[o.name()])
			}
			continue
		}
		if reads[o.name()] != 1 {
			t.Errorf("the repair read %s (%s) %d times, want once", o.label, o.name(), reads[o.name()])
		}
	}
	named[outageStatusList] = true
	if reads[outageStatusList] != lists {
		t.Errorf("the repair read the commit's REST status list %d times, want once for each of the %d missed statuses",
			reads[outageStatusList], lists)
	}
	for _, o := range unread {
		named[o.name()] = true
		if reads[o.name()] != 0 {
			t.Errorf("the repair read %s (%s) %d times, want none: its copy reached the record", o.label, o.name(), reads[o.name()])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		if !named[name] {
			t.Errorf("the repair read %s %d times, which no delivery named", name, reads[name])
		}
	}
	for _, read := range r.github.otherReads() {
		t.Errorf("a CI read that is not the repair's read of one object of the head: %s", read)
	}
}

func (r *outageRig) requireCredentials() {
	t := r.t
	t.Helper()
	lookups, mints := r.github.repairCredentials()
	for boot := 1; boot <= r.github.boots(); boot++ {
		reads := r.github.repairReadsIn(boot)
		if lookups[boot] > 1 || mints[boot] > 1 || reads > 0 && (lookups[boot] != 1 || mints[boot] != 1) {
			t.Errorf("boot %d's repair made %d installation lookups and %d token mints for %d object reads, want at most one of each, and one of each in a boot that read",
				boot, lookups[boot], mints[boot], reads)
		}
	}
}

const outageStartupClient = "go-github"

var outageStartup = []string{
	"GET /app/installations",
	"GET /installation/repositories",
	"GET /rate_limit",
	"GET " + outageRepoPath + "/actions/workflows",
	fmt.Sprintf("POST /app/installations/%d/access_tokens", outageInstallation),
}

const outageSweepListing = "GET /app/hook/deliveries"

func (r *outageRig) awaitStartup() {
	r.t.Helper()
	boot := r.github.boots()
	testwait.Until(r.t, fmt.Sprintf("boot %d's startup to make each of its calls at least once", boot), func() (string, bool) {
		counts := r.github.otherTraffic()[boot]
		var missing []string
		for _, route := range outageStartup {
			if counts[outageStartupClient+" "+route] == 0 {
				missing = append(missing, route)
			}
		}
		return fmt.Sprintf("missing %v", missing), len(missing) == 0
	})
}

func (r *outageRig) requireTraffic() {
	t := r.t
	t.Helper()
	traffic := r.github.otherTraffic()
	for boot := 1; boot <= r.github.boots(); boot++ {
		counts := maps.Clone(traffic[boot])
		for _, route := range outageStartup {
			key := outageStartupClient + " " + route
			if counts[key] != 1 {
				t.Errorf("boot %d's startup made %d requests %s from %s, want exactly one: each boot reads its installations, their repositories, its rate limit and the repository's workflows, and mints one token, once",
					boot, counts[key], route, outageStartupClient)
			}
			delete(counts, key)
		}
		sweep := outageStartupClient + " " + outageSweepListing
		if counts[sweep] > 1 {
			t.Errorf("boot %d made %d requests %s from %s, want at most one: its webhook redelivery sweep lists the hook's deliveries once a period",
				boot, counts[sweep], outageSweepListing, outageStartupClient)
		}
		delete(counts, sweep)
		for _, request := range slices.Sorted(maps.Keys(counts)) {
			t.Errorf("boot %d made %d requests %s outside the repair, which no boot's startup makes", boot, counts[request], request)
		}
	}
}

func (r *outageRig) requireSettled(lost []contracts.GitHubCIReceipt, cut outageObject) {
	t := r.t
	t.Helper()
	for _, receipt := range lost {
		if slices.Contains(r.deliveries[cut.name()], receipt.DeliveryGUID) {
			continue
		}
		var answered bool
		err := r.database.Pool.QueryRow(testwait.Context(t), `select answered_through >= raw_seq from ci_receipt_debts
			where raw_stream = $1 and stream_epoch = $2 and raw_seq = $3 and delivery_guid = $4`,
			cievidence.CopiesStream, receipt.RawEpoch, int64(receipt.RawSequence), receipt.DeliveryGUID).Scan(&answered)
		if err != nil || !answered {
			t.Errorf("the receipt of delivery %s, copy %d of epoch %d, is not answered (%v)", receipt.DeliveryGUID, receipt.RawSequence, receipt.RawEpoch, err)
		}
	}
}

func (r *outageRig) requireCut(cut outageObject, lost []contracts.GitHubCIReceipt) {
	t := r.t
	t.Helper()
	before := r.deliveries[cut.name()][0]
	var during []contracts.GitHubCIReceipt
	for _, receipt := range lost {
		if slices.Contains(r.deliveries[cut.name()], receipt.DeliveryGUID) {
			during = append(during, receipt)
		}
	}
	if len(during) != 1 {
		t.Fatalf("%s's deliveries during the outage have %d lost receipts, want one", cut.label, len(during))
	}
	receipt := during[0]
	var claimed, answered, uncovered bool
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select d.claimed_through >= d.raw_seq, d.answered_through >= d.raw_seq,
			exists (select from ci_receipt_uncovered u where u.raw_stream = d.raw_stream and u.stream_epoch = d.stream_epoch
				and u.raw_seq = d.raw_seq and u.delivery_guid = d.delivery_guid)
		from ci_receipt_debts d where d.raw_stream = $1 and d.stream_epoch = $2 and d.raw_seq = $3 and d.delivery_guid = $4`,
		cievidence.CopiesStream, receipt.RawEpoch, int64(receipt.RawSequence), receipt.DeliveryGUID).Scan(&claimed, &answered, &uncovered); err != nil || !claimed || answered || !uncovered {
		t.Errorf("the receipt of %s's delivery %s, copy %d of epoch %d, is claimed %t, answered %t and uncovered %t (%v), want claimed by the cut read, not answered and uncovered",
			cut.label, receipt.DeliveryGUID, receipt.RawSequence, receipt.RawEpoch, claimed, answered, uncovered, err)
	}
	row, err := r.row(cut)
	if err != nil || !row.found || row.repo != outageRepo || row.head != outageHead || row.status != "in_progress" || row.conclusion != "" || row.delivery != before {
		t.Errorf("%s's row is %+v (%v), want its state from before the outage: in_progress from %s", cut.label, row, err, before)
	}
	head, err := cievents.Read(testwait.Context(t), r.database.Pool, outageRepo, outageHead)
	if err != nil {
		t.Fatalf("read the record of %s: %v", outageHead, err)
	}
	if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool { return gap.Reason == cievents.GapCICopyNotApplied }) {
		t.Errorf("the record's gaps at %s are %+v, want %s for %s, whose read the kill cut", outageHead, head.Missing, cievents.GapCICopyNotApplied, cut.label)
	}
	t.Logf("%s (%s), whose read the kill cut, keeps its row from %s; its delivery %s stays uncovered and the record reads %s",
		cut.label, cut.name(), before, receipt.DeliveryGUID, cievents.GapCICopyNotApplied)
}

func (r *outageRig) metrics(process *dispatchProcess) string {
	return string(process.call(r.t, http.MethodGet, "/metrics", "", http.StatusOK))
}

func outageRepairCalls(text string) float64 {
	var total float64
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		name, rest, labelled := strings.Cut(line, "{")
		if !labelled || name != "envoy_dispatch_github_requests_total" || !strings.Contains(rest, `caller="`+cievents.RepairCaller+`"`) ||
			strings.Contains(rest, `installation="app-`) {
			continue
		}
		if value, err := strconv.ParseFloat(line[strings.LastIndexByte(line, ' ')+1:], 64); err == nil {
			total += value
		}
	}
	return total
}

type outageRequest struct {
	boot                        int
	method, path, agent, object string
	ci                          bool
}

var outageJobs = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/(jobs/\d+|runs/\d+(/attempts/\d+)?/jobs)$`)

type outageGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	objects   map[string]any
	statuses  map[string]any
	listed    map[string]map[string]any
	requests  []outageRequest
	boot      int
	server    *httptest.Server
	cutObject string
	kill      func(context.Context) error
	cutDone   chan error
	release   chan struct{}
	cutTaken  bool
}

func newOutageGitHub(t *testing.T) *outageGitHub {
	return &outageGitHub{t: t, objects: map[string]any{}, statuses: map[string]any{}, listed: map[string]map[string]any{}}
}

func (g *outageGitHub) nextBoot() string {
	g.t.Helper()
	g.close()
	g.mu.Lock()
	g.boot++
	boot := g.boot
	g.mu.Unlock()
	server := githubtest.Serve(g.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { g.serve(boot, w, r) }})
	g.mu.Lock()
	g.server = server
	g.mu.Unlock()
	return server.URL
}

func (g *outageGitHub) close() {
	g.mu.Lock()
	server := g.server
	g.server = nil
	g.mu.Unlock()
	if server != nil {
		server.Close()
	}
}

func (g *outageGitHub) boots() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.boot
}

func (g *outageGitHub) armCut(object string, kill func(context.Context) error) {
	release := make(chan struct{})
	g.t.Cleanup(func() { close(release) })
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cutObject, g.kill, g.cutDone, g.release = object, kill, make(chan error, 1), release
}

func (g *outageGitHub) setObject(path string, value any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.objects[path] = value
}

func (g *outageGitHub) setStatus(context string, value any, listed map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[context] = value
	g.listed[context] = listed
}

func (g *outageGitHub) serve(boot int, w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Remaining", "4999")
	header.Set("X-RateLimit-Used", "1")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", "core")
	kind, err := githubtest.KindOf(r)
	if err != nil {
		g.t.Errorf("read a request to the fake GitHub: %v", err)
	}
	body, _ := io.ReadAll(r.Body)
	var query struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	object := ""
	if match := outageObjectPath.FindStringSubmatch(r.URL.Path); match != nil && r.Method == http.MethodGet {
		object = outageKinds[match[1]] + " " + match[2]
	} else if r.Method == http.MethodPost && r.URL.Path == "/graphql" && json.Unmarshal(body, &query) == nil && query.Query == outageStatusQuery {
		object = fmt.Sprintf("status %v", query.Variables["context"])
		if query.Variables["owner"] != outageOwner || query.Variables["name"] != outageRepoName || query.Variables["oid"] != outageHead {
			object = fmt.Sprintf("status %v of %v/%v at %v", query.Variables["context"], query.Variables["owner"], query.Variables["name"], query.Variables["oid"])
		}
	} else if r.Method == http.MethodGet && r.URL.Path == outageRepoPath+"/commits/"+outageHead+"/statuses" {
		object = outageStatusList
	}
	g.mu.Lock()
	g.requests = append(g.requests, outageRequest{boot: boot, method: r.Method, path: r.URL.Path, agent: r.UserAgent(), object: object,
		ci: kind != githubtest.Other || outageJobs.MatchString(r.URL.Path) || r.URL.Path == "/graphql" && object == ""})
	answer, held := g.objects[r.URL.Path]
	status := g.statuses[fmt.Sprint(query.Variables["context"])]
	listed := slices.SortedFunc(maps.Values(g.listed), func(a, b map[string]any) int { return cmp.Compare(b["id"].(int64), a["id"].(int64)) })
	cut := g.cutObject != "" && !g.cutTaken && r.UserAgent() == ciRepairUserAgent && object == g.cutObject
	g.cutTaken = g.cutTaken || cut
	kill, done, release := g.kill, g.cutDone, g.release
	g.mu.Unlock()
	if cut {
		if err := kill(r.Context()); err != nil {
			done <- fmt.Errorf("kill Dispatch during the read of %s: %w", object, err)
			return
		}
		done <- nil
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return
	}
	installation := map[string]any{"id": outageInstallation, "app_id": 4242, "app_slug": "multiprocess", "account": map[string]any{"login": outageOwner},
		"repository_selection": "selected", "permissions": map[string]any{"actions": "read", "checks": "read", "metadata": "read", "statuses": "read"}}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		outageWrite(w, http.StatusOK, map[string]any{"id": 4242, "slug": "multiprocess", "name": "Dispatch"})
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			outageWrite(w, http.StatusOK, []any{})
			return
		}
		outageWrite(w, http.StatusOK, []any{installation})
	case r.Method == http.MethodGet && (r.URL.Path == fmt.Sprintf("/app/installations/%d", outageInstallation) || r.URL.Path == outageRepoPath+"/installation"):
		outageWrite(w, http.StatusOK, installation)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		outageWrite(w, http.StatusCreated, map[string]any{"token": "ghs_ci_copy_outage", "expires_at": outageTime(time.Now().Add(time.Hour)),
			"repository_selection": "selected", "repositories": []any{outageRepository()}})
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		outageWrite(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{outageRepository()}})
	case r.Method == http.MethodGet && r.URL.Path == outageRepoPath:
		outageWrite(w, http.StatusOK, outageRepository())
	case r.Method == http.MethodGet && r.URL.Path == "/rate_limit":
		bucket := map[string]any{"limit": 5000, "used": 1, "remaining": 4999, "reset": time.Now().Add(time.Hour).Unix()}
		outageWrite(w, http.StatusOK, map[string]any{"resources": map[string]any{"core": bucket, "graphql": bucket}, "rate": bucket})
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		outageWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodPost && r.URL.Path == "/graphql" && strings.HasPrefix(object, "status "):
		var found any
		if !strings.Contains(object, " of ") {
			found = status
		}
		outageWrite(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"status": map[string]any{"context": found}}}}})
	case r.Method == http.MethodGet && object == outageStatusList:
		outageWrite(w, http.StatusOK, listed)
	case r.Method == http.MethodGet && held:
		outageWrite(w, http.StatusOK, answer)
	default:
		outageWrite(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func outageWrite(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (g *outageGitHub) repairReads() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := map[string]int{}
	for _, request := range g.requests {
		if request.agent != ciRepairUserAgent || outageCredential(request) {
			continue
		}
		object := request.object
		if object == "" {
			object = request.method + " " + request.path
		}
		reads[object]++
	}
	return reads
}

func outageCredential(r outageRequest) bool {
	return outageLookup(r) || outageMint(r)
}

func outageLookup(r outageRequest) bool {
	return r.method == http.MethodGet && r.path == outageRepoPath+"/installation"
}

func outageMint(r outageRequest) bool {
	return r.method == http.MethodPost && r.path == fmt.Sprintf("/app/installations/%d/access_tokens", outageInstallation)
}

func (g *outageGitHub) otherReads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var reads []string
	for _, request := range g.requests {
		single := request.agent == ciRepairUserAgent && request.object != "" && !strings.Contains(request.object, " of ")
		if (request.ci || request.object != "") && !single {
			reads = append(reads, fmt.Sprintf("boot %d, %s: %s %s", request.boot, request.agent, request.method, request.path))
		}
	}
	return reads
}

func (g *outageGitHub) readBoot(object string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, request := range g.requests {
		if request.agent == ciRepairUserAgent && request.object == object {
			return request.boot
		}
	}
	return 0
}

func (g *outageGitHub) repairReadsIn(boot int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := 0
	for _, request := range g.requests {
		if request.boot == boot && request.agent == ciRepairUserAgent && request.object != "" {
			reads++
		}
	}
	return reads
}

func (g *outageGitHub) repairCredentials() (lookups, mints map[int]int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	lookups, mints = map[int]int{}, map[int]int{}
	for _, request := range g.requests {
		switch {
		case request.agent != ciRepairUserAgent:
		case outageLookup(request):
			lookups[request.boot]++
		case outageMint(request):
			mints[request.boot]++
		}
	}
	return lookups, mints
}

func (g *outageGitHub) otherTraffic() map[int]map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	traffic := map[int]map[string]int{}
	for _, request := range g.requests {
		if request.agent == ciRepairUserAgent {
			continue
		}
		if traffic[request.boot] == nil {
			traffic[request.boot] = map[string]int{}
		}
		client, _, _ := strings.Cut(request.agent, "/")
		traffic[request.boot][client+" "+request.method+" "+request.path]++
	}
	return traffic
}

func (g *outageGitHub) summary() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := map[string]int{}
	for _, request := range g.requests {
		counts[fmt.Sprintf("boot %d, %s: %s %s", request.boot, request.agent, request.method, request.path)]++
	}
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		lines = append(lines, fmt.Sprintf("%4d %s", counts[key], key))
	}
	if len(lines) == 0 {
		return "UNKNOWN: the fake took no request"
	}
	return strings.Join(lines, "\n")
}
