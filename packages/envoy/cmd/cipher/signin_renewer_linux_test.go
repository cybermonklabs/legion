// packages/envoy/cmd/cipher/signin_renewer_linux_test.go
//
// A person's sign-in on a machine keeps its enrollment while the machine needs it: the built
// agent-secrets against the real broker (ciphertest.NewRig: real handlers, real Postgres) with a
// lease of a few seconds, and the broker's own sweep (enroll.Service.EndLapsed) run by the test.
// Before the sign-in renewer, nothing renewed a sign-in's enrollment, so its lease lapsed after
// BROKER_LEASE_SECONDS whatever it held: the sweep then revoked a grant a person had approved and
// cancelled a request still waiting for one. They skip without BROKER_TEST_DATABASE_URL, as every
// rig test does. Linux-only: each test reads the renewers it started through /proc, each by the pid
// it names in the renewal directory, and stops them by their own pid when it ends.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewalLease is the lease the rig's broker grants, so each test sees several leases pass. 2 s is
// its floor: a command that waits looks for a dead renewer once each renewerWatch (1 s,
// signin_renewer.go), and the renewer has a third of the lease for each renewal call. Under -race on
// a loaded dev box, 3 s once failed TestAPersonApprovedGrantOutlivesTheSignInsLease in about one
// run in ten of these tests together. CI runs these tests without -race:
// //packages/envoy/cmd/cipher:cipher_test, which runs them, sets no race. A test's rows each wait
// several leases on a rig of their own, so they run beside each other, and the test takes about as
// long as its longest row.
//
// The margin: the sign-in's first enrollment holds setupLease until a renewer first renews it, so
// no setup a loaded machine stretches counts against renewalLease. After a failed renewal the
// renewer waits 2 s whatever the lease (internal/cipher/leasetime/leasetime.go), so one failed
// renewal lapses a 2 s lease. The waits (testwait.Until) ask every 10 ms, and several rows read
// the renewers each sign-in records and ask Postgres at that pace at once.
//
// Run 20 times each in one go test on 4 CPUs, and then beside envoy-go leg 2's packages as CI ran
// them, these tests failed twice at 2 s: in one run in 20 the request_cancelled row lapsed its first
// lease before the renewer's first renewal, and in one run in 20 of TestCommandsAtOnceKeepOneRenewer
// a round of eight commands outlasted the half lease left, so the renewer stopped as unused (that
// row now holds a grant, grantNow). So the lease is 3 s.
const renewalLease = 3 * time.Second

// idleLease is the lease of the idle row of TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment,
// whose bound is two leases from the row's use plus a slack of a third of a lease for the last
// renewal's own call. At 5 s that slack is about 1.7 s; at renewalLease it would be 1 s.
const idleLease = 5 * time.Second

// setupLease is the first lease of the sign-in's enrollment, which newRenewalRig gives it, until a
// renewer has renewed it. A renewalLease that runs from the enrollment's making counts all that
// comes before that renewal: the first commands, the start of the two-process renewer and the
// waits for it. A loaded machine stretches that past renewalLease: the first command then finds
// the enrollment ended, or the renewer's first renewal is refused for good, the renewer exits 76,
// and the wait for it gives up at the test binary's deadline. No setup outlasts an hour, the
// lease InsertSession itself writes. A row that relies on the lease lapsing without a renewer
// waits for the renewer's renewal first (waitRenewed), which gives the rig's lease, so from then
// on only the renewer keeps it live. A row that kills the renewer (killRenewer) or holds it
// (holdProcess) gives it again, so the kill, the next start or the hold counts against no lease.
const setupLease = time.Hour

// heldGrant is the lifetime of the grants holdGrant and useSecret take, and of the request of
// TestAPersonApprovedGrantOutlivesTheSignInsLease, and the longest a use command of useSecret waits
// for its person: longer than any run of a test binary, so none ends inside a run.
const heldGrant = "1h"

// renewalSecretValue is the value the rig's human-tier TEST_SECRET holds; the use command's child
// prints its length, so no test output carries it.
const renewalSecretValue = "test-secret-v1"

// TestAPlainRenewRefusesASignInAndStillRenewsABox: a plain `renew` whose chain's first source is a
// person's live sign-in sends no renewal, exits 1 and names `renew --sign-in`, since only the
// sign-in's renewer trades the person's identity; with a box's key directory first in the chain,
// it still renews the box's own enrollment.
func TestAPlainRenewRefusesASignInAndStillRenewsABox(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	signInLease := rig.leaseExpiry()
	assertSignInLease := func() {
		t.Helper()
		if got := rig.leaseExpiry(); !got.Equal(signInLease) {
			t.Fatalf("plain renew sent a renewal of sign-in enrollment %s: lease expiry changed from %s to %s", rig.enrollmentID, signInLease, got)
		}
	}
	signIn := startCall(t, rig.machine.command("renew"))
	rig.waitFor("plain renew to exit for the sign-in", func() bool {
		if signIn.ended() {
			return true
		}
		assertSignInLease()
		return false
	})
	assertSignInLease()
	want := plainRenewSignInRefusal(rig.broker.Operator)
	if code, stderr := signIn.end(t), signIn.stderr.String(); code != 1 || stderr != want {
		t.Fatalf("plain renew: exit %d, stderr %q; want exit 1 and %q", code, stderr, want)
	}
	// No renewal directory: plain renew neither kept the sign-in nor started a renewer for it,
	// which would have made the directory and taken its lock. A check of the renewers recorded
	// there would pass whatever this command did, since a renewer records itself only once it
	// holds that lock, which it could still be taking as the command exits.
	if _, err := os.Stat(rig.renewalDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the sign-in's renewal directory after plain renew: %v; want it never made, with %v", err, fs.ErrNotExist)
	}

	// The box keeps the hour InsertSession writes until its renew renews it: renewalLease from
	// here would count the start of the renew process and its first renewal, which a loaded
	// machine stretches past it, and a renew that finds its lease lapsed exits 76.
	boxEnrollment, boxKey := rig.broker.NewSession(t, rig.broker.Operator)
	rig.machine.env["AGENT_SECRETS_KEY_DIR"] = writeKeyDir(t, boxKey, boxEnrollment)
	boxLease := rig.enrollmentLeaseExpiry(boxEnrollment)
	box := startCall(t, rig.machine.command("renew"))
	rig.waitFor("plain renew to renew the box's lease", func() bool {
		if box.ended() {
			t.Fatalf("box renew exited %d before renewing its lease: %s", box.cmd.ProcessState.ExitCode(), box.stderr.String())
		}
		return !rig.enrollmentLeaseExpiry(boxEnrollment).Equal(boxLease)
	})
	if err := box.cmd.Process.Kill(); err != nil {
		t.Fatalf("stop box renew: %v", err)
	}
	box.end(t)
	assertSignInLease()
}

// TestAPersonApprovedGrantOutlivesTheSignInsLease: a person approves a sign-in's request for a
// human-tier secret, for heldGrant, and no command runs for four leases after it. The grant is
// still live then, on the same enrollment, so the same session's next use of the secret is served
// by that grant at once and asks nobody again. In the second row the renewer is killed after the
// approval and one command of the sign-in starts a renewer again. Before the renewer, the sweep
// revoked the grant with the enrollment one lease after the enrollment was made, as a dev box
// showed on 2026-11-24. The four leases start at a renewal (waitRenewed), so a renewer that
// stopped renewing lets the lease lapse within them; in the second row the enrollment holds
// setupLease from the kill until the new renewer renews it.
func TestAPersonApprovedGrantOutlivesTheSignInsLease(t *testing.T) {
	t.Parallel()
	for _, kill := range []bool{false, true} {
		t.Run(map[bool]string{false: "renewed", true: "renewer killed"}[kill], func(t *testing.T) {
			t.Parallel()
			rig := newRenewalRig(t, renewalLease)
			setup := rig.leaseExpiry()
			code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", heldGrant, "--json")
			if code != exitPending {
				t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d, waiting for the secret's person", code, stdout, stderr, exitPending)
			}
			var asked RequestResult
			if err := json.Unmarshal([]byte(stdout), &asked); err != nil || asked.RecordID == nil {
				t.Fatalf("request --json printed %q (%v); want the pending request with its record", stdout, err)
			}
			rig.waitRenewed(setup)
			rig.broker.Decide(t, *asked.RecordID, true)
			grantID, _, live := rig.grantOf(asked.RequestID)
			if !live {
				t.Fatalf("request %s made no live grant once its person approved it", asked.RequestID)
			}
			if kill {
				killed, setup := rig.killRenewer()
				if code, stdout, stderr := rig.machine.run("self"); code != 0 {
					t.Fatalf("self after the renewer was killed: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
				}
				rig.waitRenewed(setup)
				rig.waitFor("a renewer that the command started again", func() bool {
					pids := rig.renewerPIDs()
					return len(pids) == 1 && pids[0] != killed
				})
			}

			rig.waitLeases(4)

			if _, revokedBy, live := rig.grantOf(asked.RequestID); !live || !rig.enrollmentLive() {
				t.Fatalf("after four leases with no command: the grant %s is live %v (revoked by %q) and the enrollment is live %v; want both live (renewer log %q)",
					grantID, live, revokedBy, rig.enrollmentLive(), rig.renewerLog())
			}
			code, stdout, stderr = rig.machine.run(rig.useSecret("0s")...)
			if code != 0 || strings.TrimSpace(stdout) != strconv.Itoa(len(renewalSecretValue)) {
				t.Fatalf("the next use: exit %d, stdout %q, stderr %q; want the value from the live grant", code, stdout, stderr)
			}
			if requests := rig.requests(); len(requests) != 1 {
				t.Fatalf("the enrollment holds requests %+v; want the one the person approved, its grant reused", requests)
			}
			rig.assertRenewalModes()
		})
	}
}

// TestAPendingRequestWaitsAcrossTheSignInsLease: a request for a human-tier secret waits for its
// person, who answers four leases later, and it is still pending when they answer. Rows: a use
// command waits for it and then runs with the value; the same, with its renewer killed once while
// the command waits, after the command has recorded the request and every start of a renewer it
// decided on has had its bound, so that only the waiting command's watch starts one again; and a
// `request` that left it pending with no command running after it. Before the renewer, the sweep
// cancelled the request one lease after the enrollment was made, "the requesting enrollment ended:
// its lease lapsed", while the command still waited. The four leases start at a renewal
// (waitRenewed); in the second row the enrollment holds setupLease from the kill until the renewer
// the watch starts again has renewed it, with the command held meanwhile
// (killRenewerOncePending), so the time a loaded machine takes over the kill and the next start
// counts against no lease, and a watch that starts none still fails. The use command waits
// heldGrant: the second row's span and four leases come before the person answers, and a loaded
// machine adds its waits to them.
func TestAPendingRequestWaitsAcrossTheSignInsLease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		waits, killed bool
	}{
		{name: "the use command waits", waits: true},
		{name: "renewer killed while the use command waits", waits: true, killed: true},
		{name: "request left pending", waits: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRenewalRig(t, renewalLease)
			setup := rig.leaseExpiry()
			var cmd *exec.Cmd
			var stdout, stderr bytes.Buffer
			var waited sync.WaitGroup
			if row.waits {
				cmd = rig.machine.command(rig.useSecret(heldGrant)...)
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				waited.Add(1)
				go func() { defer waited.Done(); _ = cmd.Wait() }()
				defer func() { _ = cmd.Process.Kill(); waited.Wait() }()
			} else if code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m"); code != exitPending {
				t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
			}
			pending := testwait.Until(t, "the request to wait for its person", func() (requestRow, bool) {
				requests := rig.requests()
				return firstOr(requests), len(requests) == 1 && requests[0].State == "pending"
			})
			rig.waitRenewed(setup)
			killed := 0
			if row.killed {
				killed = rig.killRenewerOncePending(pending.ID, cmd.Process.Pid)
			}

			rig.waitLeases(4)

			if pids := rig.renewerPIDs(); row.killed && (len(pids) != 1 || pids[0] == killed) {
				t.Fatalf("four leases after renewer %d was killed, renewers %v; want one the waiting command started again (renewer log %q)", killed, pids, rig.renewerLog())
			}
			if requests := rig.requests(); len(requests) != 1 || requests[0].State != "pending" || !rig.enrollmentLive() {
				t.Fatalf("after four leases: the enrollment holds requests %+v and is live %v; want the one request still pending (renewer log %q)", requests, rig.enrollmentLive(), rig.renewerLog())
			}
			rig.broker.Decide(t, pending.RecordID, true)
			if !row.waits {
				if _, _, live := rig.grantOf(pending.ID); !live {
					t.Fatalf("request %s made no live grant once its person approved it", pending.ID)
				}
				return
			}
			waited.Wait()
			if code := cmd.ProcessState.ExitCode(); code != 0 || strings.TrimSpace(stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
				t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want the value once its person approved", code, stdout.String(), stderr.String())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
// TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment checks that the renewer keeps the
// enrollment while command use is recent, then stops once no command, pending request or live
// grant needs it.
//
// The idle row's command uses the sign-in while the renewer is held (holdProcess) and every grant
// has ended (endGrants), so each decision the renewer makes after the hold weighs that use alone. A
// grant written before the first command (grantNow) keeps the renewer needed until then, however
// long a loaded machine takes to start it. The row holds the renewer just after a renewal: it then
// sleeps a third of a lease before its next decision, so the hold lands inside none, and no
// decision it began while a grant was live renews after the release. After the hold the row waits
// for a renewal the broker made after the use: its lease ends more than a lease after the use, and
// with no grant left only the use, or a broker read the renewer could not make, can justify it. The
// renewer renews only while the use is less than a lease old, so the lease its last renewal
// recorded ends less than two leases after the use, plus that renewal's own call, for which the
// slack is a third of a lease. The bound reads the lease the broker recorded: the moment the row
// sees it lapse comes later by the row's own polls, which a loaded machine stretches.
func TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment(t *testing.T) {
	t.Parallel()
	t.Run("idle", func(t *testing.T) {
		rig := newRenewalRig(t, idleLease)
		rig.grantNow()
		renewer := rig.useAutoSecret()
		rig.waitRenewed(rig.leaseExpiry())
		release := rig.holdProcess(renewer)
		rig.endGrants()
		rig.setEnrollmentLease(rig.enrollmentID, setupLease)
		if code, stdout, stderr := rig.machine.run("self"); code != 0 {
			t.Fatalf("self: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		used := rig.usedAt()
		// Again, last: a renewal in flight at the stop that the broker answered since would leave a
		// lease that runs through the release.
		rig.setEnrollmentLease(rig.enrollmentID, setupLease)
		held := rig.leaseExpiry()
		release()
		renewedForUse := func() bool {
			got := rig.leaseExpiry()
			return !got.Equal(held) && got.After(used.Add(rig.lease))
		}
		rig.waitFor("a renewal after the use, or the renewer's stop", func() bool {
			return renewedForUse() || strings.Contains(rig.renewerLog(), "stopped:")
		})
		if !renewedForUse() {
			t.Fatalf("after the use the renewer stopped with no renewal the broker made after it: its lease ends %s, the use was at %s; want a lease past %s (renewer log %q)", rig.leaseExpiry(), used, used.Add(rig.lease), rig.renewerLog())
		}
		rig.holdLeasesLive()
		rig.requireRenewalEnds("stopped: nothing has used it")
		if ends := rig.leaseExpiry().Sub(used); ends > 2*rig.lease+rig.lease/3 {
			t.Fatalf("the idle enrollment's last lease ends %s after the use, want two leases at most, %s, and a third of a lease (renewer log %q)", ends, 2*rig.lease, rig.renewerLog())
		}
	})
}

// TestASignInsRenewerStopsWhenItsRequestOrRecordOrEnrollmentEnds checks that renewal stops and
// the lease ends after the last pending request is cancelled, the record is removed or no longer
// names an enrollment, or the broker refuses the enrollment for good.
func TestASignInsRenewerStopsWhenItsRequestOrRecordOrEnrollmentEnds(t *testing.T) {
	t.Parallel()
	t.Run("request cancelled", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease)
		setup := rig.leaseExpiry()
		code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m", "--json")
		if code != exitPending {
			t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
		}
		var asked RequestResult
		if err := json.Unmarshal([]byte(stdout), &asked); err != nil {
			t.Fatal(err)
		}
		rig.waitRenewed(setup)
		rig.waitLeases(3)
		if len(rig.renewerPIDs()) != 1 || !rig.enrollmentLive() {
			t.Fatalf("three leases after the request: renewers %v, enrollment live %v; want the pending request to keep it (renewer log %q)", rig.renewerPIDs(), rig.enrollmentLive(), rig.renewerLog())
		}
		// Once the cancel ends the pending request, nothing needs the enrollment: the row holds it
		// live through the renewer's stop decision.
		rig.holdLeasesLive()
		if code, stdout, stderr := rig.machine.run("cancel", asked.RequestID); code != 0 {
			t.Fatalf("cancel: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		rig.requireRenewalEnds("stopped: nothing has used it")
		if entries, err := os.ReadDir(filepath.Join(rig.renewalDir(), "pending")); err != nil || len(entries) != 0 {
			t.Fatalf("the pending directory holds %v (%v); want the cancelled request's file removed", entries, err)
		}
	})
	t.Run("record removed", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease)
		// useAutoSecret returns once the renewer has renewed, so it holds the lock and has read
		// the record: the record is taken from the renewer that runs, not from one still starting,
		// which would find nobody signed in and exit saying so.
		rig.useAutoSecret()
		if err := os.Remove(cipherclient.SignIns(rig.machine.getenv).Path(rig.broker.Operator)); err != nil {
			t.Fatal(err)
		}
		rig.requireRenewalEnds("stopped: the sign-in is no longer on this machine")
	})
	t.Run("no enrollment", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease)
		rig.useAutoSecret()
		rig.rewriteRecord(func(record *cipherclient.SignInRecord) { record.EnrollmentID = "" })
		rig.requireRenewalEnds("stopped: the sign-in holds no enrollment")
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease)
		rig.useAutoSecret()
		// As a person's revoke of the sign-in ends its enrollment.
		if _, err := rig.broker.Store.Pool.Exec(context.Background(), `update enrollments set revoked_at = now() where id = $1`, rig.enrollmentID); err != nil {
			t.Fatal(err)
		}
		rig.requireRenewalEnds("permanently refused by the broker AGENT_SECRETS_URL names: HTTP 401 ENROLLMENT_NOT_LIVE")
	})
}

// TestARenewerFollowsTheEnrollmentTheRecordNames: a command that found the enrollment ended
// registers the next one, writes it to the record and asks for its secret again under it, so the
// next enrollment holds a grant with an end. The renewer already running renews that one from its
// next renewal on: the same renewer, by its pid, keeps the new enrollment live, and the commands
// start no other. The record names the next enrollment before the first ends, and the first ends
// only once the renewer has renewed the next: a renewal of the first that the broker refused
// between its end and the record's write would stop the renewer, as it rightly does where the
// record names no other enrollment (endRefused), and the test could not tell that stop from one
// that ignores the record.
//
// The renewer the row follows is the one that renewed the first enrollment (renewerAfter), so it
// holds the lock; a grant written before the first command (grantNow) keeps it from stopping as
// unused meanwhile. It is held (holdProcess) while the record moves and the command takes its
// grant under the next enrollment. As the hold ends, the first enrollment gets an hour again and
// the next one's renewalLease starts, so however long a loaded machine takes over the move, the
// renewer's next look finds all of it, the record, a recent use and the grant, and it renews the
// next enrollment because the record names it, not because the broker refused the first. Unheld,
// a renewer that looked after the record's write and before the command's use, once the last use
// was a lease old, would find nothing that needs the next enrollment and rightly stop (need), and
// the command would then start another. A renewer that ignores the record still fails: the next
// enrollment lapses a lease after the renewer goes on, since a grant renews no lease.
func TestARenewerFollowsTheEnrollmentTheRecordNames(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	setup := rig.leaseExpiry()
	rig.grantNow()
	rig.holdGrant()
	renewer := rig.renewerAfter(setup)
	// The next enrollment of the same box key under the same sign-in, as registerSignInSession
	// makes one once the broker ended the first.
	ended, next := rig.enrollmentID, uuid.NewString()
	if _, err := rig.broker.Store.Pool.Exec(context.Background(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		select $2::text::uuid, kind, 'session-' || $2::text, operator, thumbprint, launcher_credential_id, now() + make_interval(secs => $3) from enrollments where id = $1`,
		ended, next, setupLease.Seconds()); err != nil {
		t.Fatal(err)
	}
	release := rig.holdProcess(renewer)
	rig.rewriteRecord(func(record *cipherclient.SignInRecord) { record.EnrollmentID = next })
	rig.enrollmentID = next
	rig.holdGrant()
	// Last, so that a renewal the renewer sent before the stop, which the broker can still answer
	// during the hold, leaves the first enrollment no 3 s lease that lapses before the next look.
	rig.setEnrollmentLease(ended, setupLease)
	rig.setEnrollmentLease(next, rig.lease)
	made := rig.leaseExpiry()
	release()
	rig.waitFor("the renewer to renew the enrollment the record names", func() bool {
		if !rig.enrollmentLive() {
			t.Fatalf("enrollment %s named in the record lapsed before the renewer renewed it (renewer log %q)", next, rig.renewerLog())
		}
		return rig.leaseExpiry().After(made)
	})
	if _, err := rig.broker.Store.Pool.Exec(context.Background(), `update enrollments set revoked_at = now() where id = $1`, ended); err != nil {
		t.Fatal(err)
	}

	for range 6 {
		if code, stdout, stderr := rig.machine.run("self"); code != 0 {
			t.Fatalf("self: exit %d, stdout %q, stderr %q; want the new enrollment live", code, stdout, stderr)
		}
		rig.waitLeases(0.5)
		if pids := rig.renewerPIDs(); len(pids) != 1 || pids[0] != renewer || !rig.enrollmentLive() {
			t.Fatalf("after the record named enrollment %s: it is live %v with renewers %v; want it renewed by renewer %d (renewer log %q)", next, rig.enrollmentLive(), pids, renewer, rig.renewerLog())
		}
	}
}

// TestACommandThatCannotKeepTheSignInRenewedSaysSoAndGoesOn: where the renewal directory cannot
// be made, the command still runs, and one stderr line says that the sign-in's grants and pending
// requests will end with its lease.
func TestACommandThatCannotKeepTheSignInRenewedSaysSoAndGoesOn(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	// A file where the renewal directory goes.
	if err := os.WriteFile(rig.renewalDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := rig.machine.run("TEST_AUTO_SECRET", "--ttl", "1m", "--wait", "0s", "--", "sh", "-c", "echo ${#TEST_AUTO_SECRET}")
	if code != 0 || strings.TrimSpace(stdout) != strconv.Itoa(len("test-auto-secret-v1")) {
		t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want the value", code, stdout, stderr)
	}
	want := "agent-secrets: " + rig.broker.Operator + "'s sign-in enrollment is not kept renewed ("
	tail := "), so its grants and its requests waiting for a person end when its lease lapses\n"
	if strings.Count(stderr, want) != 1 || !strings.Contains(stderr, tail) {
		t.Fatalf("stderr %q; want one line %q…%q", stderr, want, tail)
	}
	// The renewal directory is still the file this row wrote: the command made nothing beside it
	// and started no renewer, which would need the directory's lock. A renewer records its pid in
	// the directory, so with a file there renewerPIDs could only ever answer none, and a check of
	// it would pass whatever the command did.
	info, err := os.Lstat(rig.renewalDir())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("the renewal path is %v of %d bytes; want the empty file this row wrote, so the command made no renewal directory and started no renewer", info.Mode(), info.Size())
	}
}

// TestCommandsAtOnceKeepOneRenewer: a busy machine runs eight commands of one sign-in at once,
// every half lease for three leases. The first eight, racing to start it, leave exactly one
// renewer, every later round finds it and starts none, so the same renewer runs to the end, and
// the enrollment lives on through it. A grant written before the first round (grantNow) keeps the
// renewer needed however long a round takes, and the row pins the renewer only once the first
// eight's renewer has renewed (renewerAfter), which a first round that left none never does.
func TestCommandsAtOnceKeepOneRenewer(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	setup := rig.leaseExpiry()
	rig.grantNow()
	round := func() {
		t.Helper()
		var started sync.WaitGroup
		failures := make(chan string, 8)
		for range 8 {
			started.Add(1)
			go func() {
				defer started.Done()
				cmd := rig.machine.command("self")
				var out bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &out
				if err := cmd.Run(); err != nil {
					failures <- fmt.Sprintf("self: %v: %s", err, out.String())
				}
			}()
		}
		started.Wait()
		close(failures)
		for failure := range failures {
			t.Fatal(failure)
		}
	}
	round()
	renewer := rig.renewerAfter(setup)
	rig.assertSessionLeader(renewer)
	for end := time.Now().Add(3 * rig.lease); time.Now().Before(end); {
		rig.waitLeases(0.5)
		round()
		if pids := rig.renewerPIDs(); len(pids) != 1 || pids[0] != renewer || !rig.enrollmentLive() {
			t.Fatalf("after a round of eight commands: renewers %v, enrollment live %v; want the one renewer %d and a live enrollment (renewer log %q)",
				pids, rig.enrollmentLive(), renewer, rig.renewerLog())
		}
	}
}
