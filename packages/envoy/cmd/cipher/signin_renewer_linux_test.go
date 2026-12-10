// packages/envoy/cmd/cipher/signin_renewer_linux_test.go
//
// A person's sign-in on a machine keeps its enrollment while the machine needs it: the built
// agent-secrets against the real broker (ciphertest.NewRig: real handlers, real Postgres) with a
// lease of a few seconds, and the broker's own sweep (enroll.Service.EndLapsed), which the test
// runs on a cadence of its own while it waits (waitLeases, waitRenewals) rather than at each poll
// of a wait.
// Before the sign-in renewer, nothing renewed a sign-in's enrollment, so its lease lapsed after
// BROKER_LEASE_SECONDS whatever it held: the sweep then revoked a grant a person had approved and
// cancelled a request still waiting for one. They skip without BROKER_TEST_DATABASE_URL, as every
// rig test does. Linux-only: each test finds the renewers it started through /proc, and stops them
// by their own pid when it ends.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewalLease is the lease the rig's broker grants in every row but the idle one (idleLease) and
// those that wait for renewals (waitedLease). The renewer has a third of the lease for each
// renewal call. After a failed renewal it waits 2 s whatever the lease
// (internal/cipher/leasetime/leasetime.go), so one failed renewal lapses a 2 s lease.
//
// The sign-in's first enrollment holds a minute (newRenewalRig), so the first command and the
// two-process renewer's startup need not fit in the broker's short lease.
//
// Each row has its own rig and runs beside the others. The waits (testwait.Until) ask every 10 ms,
// and several rows scan /proc and ask Postgres at that pace at once.
const renewalLease = 3 * time.Second

// waitedLease is the lease of the rows that wait for renewals (waitRenewals). Under the stress
// runs' load (three loops of the package's own tests beside these rows), a command's next use and
// one renewer cycle can each come more than 3 s late, so at renewalLease the renewer stops as
// unused or the lease lapses; 6 s doubles each margin. A waiting command checks for a dead
// renewer each renewerWatch (1 s, signin_renewer.go), and the renewer has a third of the lease
// for each renewal call.
//
// From the first renewal on, these rows count changes to that lease (waitRenewals). Aging used's
// mtime (ageUse) makes pending requests and grants, rather than recent use, keep it renewed. The
// busy-machine test starts each round after a renewal, so the wait spends a renewal cycle rather
// than half a lease of the renewer's recent-use window. A renewal wait's ask is one read of the
// enrollment; the sweep runs only at the wait's start, at each renewal, and once each half lease
// between (waitRenewals).
const waitedLease = 6 * time.Second

// idleLease is the lease of the idle row of TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment,
// whose bound is two leases plus a slack of a third of a lease, one renewer cycle. 5 s is the lease
// at which this bound has held under load, in CI and in the stress runs beside the other rows,
// with a slack of about 1.7 s. At renewalLease the slack would be 1 s, at a lease no run has
// measured.
const idleLease = 5 * time.Second

// renewalSecretValue is the value the rig's human-tier TEST_SECRET holds; the use command's child
// prints its length, so no test output carries it.
const renewalSecretValue = "test-secret-v1"

// renewalRig is one machine with a person's sign-in on it: the chainRig's own home, runtime and
// state directories, and a sign-in record naming an enrollment the rig's broker holds under that
// person, with the sign-in's box key as the enrollment's key.
type renewalRig struct {
	t            *testing.T
	ctx          context.Context
	broker       *ciphertest.Rig
	machine      *chainRig
	enrollmentID string
	lease        time.Duration
}

// newRenewalRig gives the broker's renewals lease, and the sign-in's first enrollment a minute, so
// the first command and the start of its renewer need not fit in one lease. The renewer's first
// renewal replaces the minute with lease, an expiry sooner than the minute's, so a wait for a
// renewal looks for another expiry, not a later one (waitRenewals).
func newRenewalRig(t *testing.T, lease time.Duration, options ...ciphertest.Option) *renewalRig {
	t.Helper()
	broker := ciphertest.NewRig(t, append([]ciphertest.Option{ciphertest.WithLease(lease)}, options...)...)
	machine := newChainRig(t, chainBinary(t), nil)
	machine.env["AGENT_SECRETS_URL"] = broker.URL
	enrollmentID, key := broker.NewSession(t, broker.Operator)
	rig := &renewalRig{t: t, ctx: testwait.Context(t), broker: broker, machine: machine, enrollmentID: enrollmentID, lease: lease}
	// In place of the hour InsertSession writes.
	rig.setEnrollmentLease(enrollmentID, time.Minute)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := cipherclient.SignIns(machine.getenv).Write(cipherclient.SignInRecord{
		Person: broker.Operator, Issuer: "https://accounts.google.com", ClientID: "device-client", RefreshToken: "not-a-secret-refresh-token",
		BoxKey: string(keyPEM(key)), Thumbprint: thumbprint, EnrollmentID: enrollmentID, SignedInAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.stopRenewers)
	return rig
}

// setEnrollmentLease sets the expiry of a fixture enrollment from the database's clock.
func (r *renewalRig) setEnrollmentLease(enrollmentID string, lease time.Duration) {
	r.t.Helper()
	if _, err := r.broker.Store.Pool.Exec(r.ctx,
		`update enrollments set lease_expires_at = now() + make_interval(secs => $2) where id = $1`,
		enrollmentID, lease.Seconds()); err != nil {
		r.t.Fatalf("set enrollment %s lease: %v", enrollmentID, err)
	}
}

// sweep runs the broker's sweep once, as BROKER_SWEEP_SECONDS runs it: it ends every enrollment
// whose lease has lapsed, revoking its grants and cancelling its pending requests.
func (r *renewalRig) sweep() {
	r.t.Helper()
	if _, err := (&enroll.Service{Store: r.broker.Store}).EndLapsed(context.Background()); err != nil {
		r.t.Fatalf("the broker's sweep: %v", err)
	}
}

// waitLeases lets n leases pass, sweeping each half lease and at the end: an enrollment nothing
// renewed in that time is ended by then.
func (r *renewalRig) waitLeases(n float64) {
	r.t.Helper()
	const why = "the test checks that an enrollment lives through real leases of a child process against Postgres now(); no test state can advance the child's clock or the database's"
	end := time.Now().Add(time.Duration(n * float64(r.lease)))
	for remaining := time.Until(end); remaining > 0; remaining = time.Until(end) {
		testwait.Span(r.t, min(r.lease/2, remaining), why)
		r.sweep()
	}
}

// ageUse makes the command's use two leases old: the renewer reads only used's mtime, so the
// pending request or a live grant, not recent use, must keep the enrollment renewed.
func (r *renewalRig) ageUse() {
	r.t.Helper()
	used := time.Now().Add(-2 * r.lease)
	if err := os.Chtimes(filepath.Join(r.renewalDir(), "used"), used, used); err != nil {
		r.t.Fatalf("age the sign-in's last use: %v", err)
	}
}

// waitRenewals waits for n renewals of this enrollment, one testwait.Until each: a renewal is a
// live expiry other than the one seen before it. The first renewal may shorten the minute's
// startup lease, so any different live expiry counts, not only a later one.
//
// Each poll reads expiry and liveness together (leaseState), using the broker's own test on the
// database's clock. A lease that lapsed fails that poll whether or not a sweep has ended the
// enrollment yet. The sweep runs on its own cadence, so an enrollment whose
// renewal fails still loses its grants and pending requests: at the start, on the first poll once
// half a lease has passed since the last sweep finished, and at each renewal, where it also starts
// the wait for the next. A renewal counts only once a read after a sweep finds the enrollment
// live, so the caller's checks of grants and requests read what that sweep left.
func (r *renewalRig) waitRenewals(n int) {
	r.t.Helper()
	var swept time.Time
	sweep := func() {
		r.sweep()
		swept = time.Now()
	}
	sweep()
	previous := r.leaseExpiry()
	for renewal := 1; renewal <= n; renewal++ {
		requireLive := func(live bool) {
			if !live {
				r.t.Fatalf("enrollment %s ended while waiting for renewal %d of %d (renewer log %q)", r.enrollmentID, renewal, n, r.renewerLog())
			}
		}
		previous = testwait.Until(r.t, fmt.Sprintf("renewal %d of %d of enrollment %s", renewal, n, r.enrollmentID), func() (time.Time, bool) {
			sweptFirst := time.Since(swept) >= r.lease/2
			if sweptFirst {
				sweep()
			}
			expires, live := r.leaseState()
			requireLive(live)
			if expires.Equal(previous) {
				return expires, false
			}
			// A poll that swept has already read after its sweep. Any other sweeps now and reads
			// again, so the renewal counts only once a read after a sweep finds it live.
			if !sweptFirst {
				sweep()
				expires, live = r.leaseState()
				requireLive(live)
			}
			return expires, !expires.Equal(previous)
		})
	}
}

// enrollmentLive reports whether the sign-in's enrollment is live at the broker: not revoked, and
// its lease not lapsed.
func (r *renewalRig) enrollmentLive() bool {
	r.t.Helper()
	var live bool
	if err := r.broker.Store.Pool.QueryRow(context.Background(),
		`select revoked_at is null and enrollment_lease_live(lease_expires_at) from enrollments where id = $1`, r.enrollmentID).Scan(&live); err != nil {
		r.t.Fatal(err)
	}
	return live
}

// leaseExpiry is when the sign-in's enrollment's lease lapses, as the broker holds it.
func (r *renewalRig) leaseExpiry() time.Time {
	r.t.Helper()
	return r.enrollmentLeaseExpiry(r.enrollmentID)
}

func (r *renewalRig) enrollmentLeaseExpiry(enrollmentID string) time.Time {
	r.t.Helper()
	var expires time.Time
	if err := r.broker.Store.Pool.QueryRow(r.ctx,
		`select lease_expires_at from enrollments where id = $1`, enrollmentID).Scan(&expires); err != nil {
		r.t.Fatalf("read enrollment %s lease: %v", enrollmentID, err)
	}
	return expires
}

// leaseState reads the sign-in's enrollment's lease expiry and whether it is live in one
// statement, so both describe the same row at the same moment. Live is the test enrollmentLive
// reads, the broker's own on the database's clock. It writes nothing: the sweep is the caller's.
func (r *renewalRig) leaseState() (expires time.Time, live bool) {
	r.t.Helper()
	if err := r.broker.Store.Pool.QueryRow(r.ctx,
		`select lease_expires_at, revoked_at is null and enrollment_lease_live(lease_expires_at) from enrollments where id = $1`, r.enrollmentID).Scan(&expires, &live); err != nil {
		r.t.Fatalf("read enrollment %s lease: %v", r.enrollmentID, err)
	}
	return expires, live
}

// requestRow is what the broker holds of one secret request.
type requestRow struct {
	ID, State, RecordID, Detail string
}

// requests is every request of the sign-in's enrollment, oldest first.
func (r *renewalRig) requests() []requestRow {
	r.t.Helper()
	rows, _ := r.broker.Store.Pool.Query(context.Background(),
		`select id::text, state, coalesce(record_id, ''), coalesce(decision_detail, '') from requests where enrollment_id = $1 order by created_at`, r.enrollmentID)
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (requestRow, error) {
		var req requestRow
		err := row.Scan(&req.ID, &req.State, &req.RecordID, &req.Detail)
		return req, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// grantOf is the grant request requestID made and whether it is live, or "" where it made none.
func (r *renewalRig) grantOf(requestID string) (grantID, revokedBy string, live bool) {
	r.t.Helper()
	err := r.broker.Store.Pool.QueryRow(context.Background(),
		`select id::text, coalesce(revoked_by, ''), revoked_at is null and (expires_at is null or expires_at > now()) from grants where request_id = $1`, requestID).
		Scan(&grantID, &revokedBy, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return grantID, revokedBy, live
}

// useSecret is the use command for TEST_SECRET with a grant of a minute and the wait given, whose
// child prints the length of the value it got (chain_test.go's useArgs is TEST_KEY's).
func (r *renewalRig) useSecret(wait string) []string {
	return []string{"TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m", "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

// assertSessionLeader fails t unless process pid leads a session of its own (/proc/<pid>/stat's
// sixth field is its pid), as `setsid` makes the renewer: no hang-up of the command's terminal and
// no signal to the command's process group reaches it.
func (r *renewalRig) assertSessionLeader(pid int) {
	r.t.Helper()
	fields, err := sessionStatFields(pid)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(fields) < 4 || fields[3] != strconv.Itoa(pid) {
		r.t.Fatalf("renewer %d: /proc stat fields after the name %q; want its session (the fourth) to be its own pid", pid, fields)
	}
}

// sessionLeader reports whether pid leads its own session without failing the test: a process
// whose /proc entry vanished between the pid scan and this read is no running renewer.
func (r *renewalRig) sessionLeader(pid int) bool {
	fields, err := sessionStatFields(pid)
	if err != nil {
		return false
	}
	return len(fields) >= 4 && fields[3] == strconv.Itoa(pid)
}

func sessionStatFields(pid int) ([]string, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	// The command name, the second field, is in parentheses and may hold spaces.
	return strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])), nil
}

// renewerSessionLeaders excludes the first-stage processes, which run the same command in the
// use command's session; only their detached renewers lead sessions of their own.
func (r *renewalRig) renewerSessionLeaders() []int {
	return slices.DeleteFunc(r.renewerPIDs(), func(pid int) bool { return !r.sessionLeader(pid) })
}

// renewerPIDs is every agent-secrets renewer of this rig's sign-in that runs now: a process of the
// rig's binary whose arguments are `renew --sign-in` and whose HOME is the rig's.
func (r *renewalRig) renewerPIDs() []int {
	r.t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		r.t.Fatal(err)
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if len(args) != 3 || args[0] != r.machine.binary || args[1] != "renew" || args[2] != "--sign-in" {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil {
			continue
		}
		for _, variable := range strings.Split(string(environ), "\x00") {
			if variable == "HOME="+r.machine.home {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

// stopRenewers ends every renewer of this rig's sign-in, each by its own pid, and waits until none
// runs, so no test leaves one behind renewing at a broker that is gone.
func (r *renewalRig) stopRenewers() {
	for _, pid := range r.renewerPIDs() {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	r.waitFor("every renewer of the rig's sign-in to end", func() bool { return len(r.renewerPIDs()) == 0 })
}

// waitFor checks condition at testwait's pace until it holds or the shared wait gives up.
func (r *renewalRig) waitFor(what string, condition func() bool) {
	r.t.Helper()
	testwait.Until(r.t, what, func() (bool, bool) {
		ok := condition()
		return ok, ok
	})
}

// renewalDir is the sign-in's renewal directory.
func (r *renewalRig) renewalDir() string {
	return cipherclient.SignIns(r.machine.getenv).RenewalDir(r.broker.Operator)
}

// renewerLog is what the sign-in's renewers wrote, for a failure message.
func (r *renewalRig) renewerLog() string {
	raw, _ := os.ReadFile(filepath.Join(r.renewalDir(), "renewer.log"))
	return string(raw)
}

// rewriteRecord changes the sign-in's record with edit, as a command or a sign-in writes it.
func (r *renewalRig) rewriteRecord(edit func(*cipherclient.SignInRecord)) {
	r.t.Helper()
	store := cipherclient.SignIns(r.machine.getenv)
	record, err := store.Read(store.Path(r.broker.Operator))
	if err != nil {
		r.t.Fatal(err)
	}
	edit(&record)
	if err := store.Write(record); err != nil {
		r.t.Fatal(err)
	}
}

// assertRenewalModes fails t unless the renewal directory and what a command made in it are its
// owner's alone: the directories 0700, the files 0600.
func (r *renewalRig) assertRenewalModes() {
	r.t.Helper()
	for name, want := range map[string]os.FileMode{"": 0o700 | os.ModeDir, "pending": 0o700 | os.ModeDir, "used": 0o600, "lock": 0o600, "renewer.log": 0o600} {
		info, err := os.Stat(filepath.Join(r.renewalDir(), name))
		if err != nil {
			r.t.Fatalf("the renewal directory's %q: %v", name, err)
		}
		if got := info.Mode() & (os.ModeDir | os.ModePerm); got != want {
			r.t.Fatalf("the renewal directory's %q has mode %v, want %v", name, got, want)
		}
	}
}

// killRenewer kills the sign-in's one renewer by its pid, as a kill of its process tree does, and
// answers that pid once it is gone.
func (r *renewalRig) killRenewer() int {
	r.t.Helper()
	var pids []int
	r.waitFor("one detached renewer of the sign-in", func() bool {
		pids = r.renewerSessionLeaders()
		if len(pids) != 1 && !r.enrollmentLive() {
			r.t.Fatalf("enrollment %s ended while waiting for one detached renewer; renewers %v (renewer log %q)", r.enrollmentID, pids, r.renewerLog())
		}
		return len(pids) == 1
	})
	r.killRenewerPID(pids[0])
	return pids[0]
}

// killRenewerPID kills the selected renewer and waits until it is gone.
func (r *renewalRig) killRenewerPID(pid int) {
	r.t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		r.t.Fatal(err)
	}
	r.waitFor("the killed renewer to be gone", func() bool { return !slices.Contains(r.renewerPIDs(), pid) })
}

// killRenewerOncePending waits until the use command has recorded requestID as pending, kills
// its detached renewer twice, and observes a restart after each kill; it answers the second pid
// it killed. keepSignIn's start returned before the request was made. After the pending file
// exists, only notePending's one ensureRenewer and watchRenewer can start one while the
// enrollment stays live: no re-registration reaches keepSignIn then. Of two restarts after two
// kills at least one is therefore the watch's. Count only session leaders, not first-stage
// processes that may exit without starting a renewer.
//
// The lock, not the count of processes, makes the one renewer (ensureRenewer, cmdRenewSignIn): a
// command lets the lock go before it starts a renewer, which takes it later, so until it does
// every other ensureRenewer finds the lock free and starts one more, and a process started then
// runs until its own lock try fails and it exits. Only the lock holder renews, and while the
// request waits it does not stop, so after a renewal every other detached process is one that
// lost the lock and exits. It therefore reads the renewer only after a renewal, as the one session
// leader left (renewerAfterRenewal): before the first round, and again at the end of each round.
// Each round waits for a fresh live renewal before its kill, and kills the renewer only where the
// one left after that renewal is the one read before it, so the pid it kills held the lock before
// and after its pre-kill renewal; it never accepts a different sole renewer. A replacement must
// replenish the short lease before the next kill, not merely start, and the caller looks next at
// the holder read after the second restart. These synchronizations do not count toward the
// caller's post-restart renewal checks.
func (r *renewalRig) killRenewerOncePending(requestID string) int {
	r.t.Helper()
	r.waitFor("the use command to record request "+requestID+" as pending", func() bool {
		_, err := os.Stat(filepath.Join(r.renewalDir(), "pending", requestID))
		return err == nil
	})
	holder := r.renewerAfterRenewal()
	var killed int
	for restart := 1; restart <= 2; restart++ {
		if left := r.renewerAfterRenewal(); left != holder {
			r.t.Fatalf("before restart %d of 2, the one renewer left after the pre-kill renewal is %d; want %d, the renewer that held the lock before it (renewer log %q)", restart, left, holder, r.renewerLog())
		}
		killed = holder
		r.killRenewerPID(killed)
		r.waitFor(fmt.Sprintf("detached renewer restart %d of 2 after killing %d", restart, killed), func() bool {
			if !r.enrollmentLive() {
				r.t.Fatalf("enrollment %s ended while waiting for detached renewer restart %d of 2 after killing %d (renewer log %q)", r.enrollmentID, restart, killed, r.renewerLog())
			}
			pids := r.renewerSessionLeaders()
			return len(pids) == 1 && pids[0] != killed
		})
		holder = r.renewerAfterRenewal()
	}
	return killed
}

// renewerAfterRenewal waits for a live renewal and then until one detached renewer is left, and
// answers its pid: the lock holder that renewed, once each process that lost the lock has exited
// (killRenewerOncePending).
func (r *renewalRig) renewerAfterRenewal() int {
	r.t.Helper()
	r.waitRenewals(1)
	var pids []int
	r.waitFor("one detached renewer of the sign-in", func() bool {
		pids = r.renewerSessionLeaders()
		if len(pids) != 1 && !r.enrollmentLive() {
			r.t.Fatalf("enrollment %s ended while waiting for one detached renewer; renewers %v (renewer log %q)", r.enrollmentID, pids, r.renewerLog())
		}
		return len(pids) == 1
	})
	return pids[0]
}

// TestAPlainRenewRefusesASignInAndStillRenewsABox: a plain `renew` whose chain's first source is a
// person's live sign-in sends no renewal, exits 1 and names `renew --sign-in`, since only the
// sign-in's renewer trades the person's identity; with a box's key directory first in the chain,
// it still renews the box's own enrollment.
func TestAPlainRenewRefusesASignInAndStillRenewsABox(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	// A renewal would replace the startup minute with the broker's lease of renewalLease.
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
	if pids := rig.renewerPIDs(); len(pids) != 0 {
		t.Fatalf("plain renew started sign-in renewers with pids %v; want none", pids)
	}

	boxEnrollment, boxKey := rig.broker.NewSession(t, rig.broker.Operator)
	rig.machine.env["AGENT_SECRETS_KEY_DIR"] = writeKeyDir(t, boxKey, boxEnrollment)
	rig.setEnrollmentLease(boxEnrollment, rig.lease)
	boxLease := rig.enrollmentLeaseExpiry(boxEnrollment)
	box := startCall(t, rig.machine.command("renew"))
	rig.waitFor("plain renew to extend the box's lease", func() bool {
		if box.ended() {
			t.Fatalf("box renew exited %d before extending its lease: %s", box.cmd.ProcessState.ExitCode(), box.stderr.String())
		}
		return rig.enrollmentLeaseExpiry(boxEnrollment).After(boxLease)
	})
	if err := box.cmd.Process.Kill(); err != nil {
		t.Fatalf("stop box renew: %v", err)
	}
	box.end(t)
	assertSignInLease()
}

// TestAPersonApprovedGrantOutlivesTheSignInsLease: a person approves a sign-in's request for a
// human-tier secret for a minute. With recent use aged out and no command running, three renewals
// keep the grant live on the same enrollment, so the next use is served by that grant at once and
// asks nobody again. In the second row the renewer is killed after the approval and one command
// of the sign-in runs within the lease, which starts a renewer again.
func TestAPersonApprovedGrantOutlivesTheSignInsLease(t *testing.T) {
	t.Parallel()
	for _, kill := range []bool{false, true} {
		t.Run(map[bool]string{false: "renewed", true: "renewer killed"}[kill], func(t *testing.T) {
			t.Parallel()
			rig := newRenewalRig(t, waitedLease)
			code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m", "--json")
			if code != exitPending {
				t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d, waiting for the secret's person", code, stdout, stderr, exitPending)
			}
			var asked RequestResult
			if err := json.Unmarshal([]byte(stdout), &asked); err != nil || asked.RecordID == nil {
				t.Fatalf("request --json printed %q (%v); want the pending request with its record", stdout, err)
			}
			rig.broker.Decide(t, *asked.RecordID, true)
			grantID, _, live := rig.grantOf(asked.RequestID)
			if !live {
				t.Fatalf("request %s made no live grant once its person approved it", asked.RequestID)
			}
			if kill {
				killed := rig.killRenewer()
				if code, stdout, stderr := rig.machine.run("self"); code != 0 {
					t.Fatalf("self after the renewer was killed: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
				}
				rig.waitFor("a renewer that the command started again", func() bool {
					pids := rig.renewerPIDs()
					return len(pids) == 1 && pids[0] != killed
				})
			}

			rig.ageUse()
			rig.waitRenewals(3)

			if _, revokedBy, live := rig.grantOf(asked.RequestID); !live || !rig.enrollmentLive() {
				t.Fatalf("after three renewals with no recent use or command: the grant %s is live %v (revoked by %q) and the enrollment is live %v; want both live (renewer log %q)",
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

// TestAPendingRequestWaitsAcrossTheSignInsLease: a request for a human-tier secret stays pending
// through three renewals without recent use before its person answers. Rows: a use command waits
// for it and then runs with the value; the same, with two renewer kills and restarts while the
// command waits, at least one restart by its watch (killRenewerOncePending); and a `request` that
// left it pending with no command running after it. The pending request keeps the renewer running,
// rather than a waiting command repeatedly replacing a renewer that wrongly stopped as unused.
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
			rig := newRenewalRig(t, waitedLease)
			var cmd *exec.Cmd
			var stdout, stderr bytes.Buffer
			var exited chan struct{}
			if row.waits {
				cmd = rig.machine.command(rig.useSecret("1m")...)
				exited = make(chan struct{})
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				go func() { _ = cmd.Wait(); close(exited) }()
				defer func() { _ = cmd.Process.Kill(); <-exited }()
			} else if code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m"); code != exitPending {
				t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
			}
			pending := testwait.Until(t, "the request to wait for its person", func() (requestRow, bool) {
				requests := rig.requests()
				select {
				case <-exited:
					t.Fatalf("the use command exited %d before its request was observed pending: stdout %q, stderr %q", cmd.ProcessState.ExitCode(), stdout.String(), stderr.String())
				default:
				}
				for _, request := range requests {
					if request.State != "pending" {
						t.Fatalf("request %s is %q while waiting for its person, want pending: %+v", request.ID, request.State, request)
					}
				}
				return firstOr(requests), len(requests) == 1 && requests[0].State == "pending"
			})
			killed := 0
			if row.killed {
				killed = rig.killRenewerOncePending(pending.ID)
			}

			var kept []int
			rig.waitFor("one detached renewer to keep the pending request", func() bool {
				kept = rig.renewerSessionLeaders()
				return len(kept) == 1
			})
			rig.ageUse()
			rig.waitRenewals(3)

			if pids := rig.renewerPIDs(); row.killed && (len(pids) != 1 || pids[0] == killed) {
				t.Fatalf("three renewals after renewer %d was killed, renewers %v; want one the waiting command started again (renewer log %q)", killed, pids, rig.renewerLog())
			}
			if pids := rig.renewerSessionLeaders(); !slices.Contains(pids, kept[0]) {
				t.Fatalf("pending request did not keep renewer %d running through three renewals without recent use; renewers %v (renewer log %q)", kept[0], pids, rig.renewerLog())
			}
			if requests := rig.requests(); len(requests) != 1 || requests[0].State != "pending" || !rig.enrollmentLive() {
				t.Fatalf("after three renewals without recent use: the enrollment holds requests %+v and is live %v; want the one request still pending (renewer log %q)", requests, rig.enrollmentLive(), rig.renewerLog())
			}
			rig.broker.Decide(t, pending.RecordID, true)
			if !row.waits {
				if _, _, live := rig.grantOf(pending.ID); !live {
					t.Fatalf("request %s made no live grant once its person approved it", pending.ID)
				}
				return
			}
			testwait.Receive(t, "the use command to exit once its person approved", exited)
			if code := cmd.ProcessState.ExitCode(); code != 0 || strings.TrimSpace(stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
				t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want the value once its person approved", code, stdout.String(), stderr.String())
			}
		})
	}
}

// firstOr is the first of rows, or the zero row.
func firstOr(rows []requestRow) requestRow {
	if len(rows) == 0 {
		return requestRow{}
	}
	return rows[0]
}

// useAutoSecret runs the agent-tier TEST_AUTO_SECRET, granted at once, for ttl. It waits for
// the renewer the command started and returns the time the command finished.
func (r *renewalRig) useAutoSecret(ttl string) time.Time {
	r.t.Helper()
	code, stdout, stderr := r.machine.run("TEST_AUTO_SECRET", "--ttl", ttl, "--wait", "0s", "--", "true")
	if code != 0 {
		r.t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	done := time.Now()
	r.waitFor("a renewer of the sign-in", func() bool { return len(r.renewerPIDs()) == 1 })
	return done
}

// holdLeasesLive writes one broker_serving row with one beat of the broker's own serving clock
// (enroll.ServingClock.Beat) on the rig's database, with NotServingAfter left at zero, so that
// from just after the beat the store's outage rule (broker_outage_since, migration 0024) reads no
// broker serving. enrollment_lease_live then holds live every lease that runs past the beat, each
// later renewal's included, whatever the wall clock. Where the last renewal's lease lapsed before
// the renewer's stop decision reads the broker, that read answers not live, and the renewer renews
// and is refused for good rather than stopping as unused; under the row it reads the enrollment
// live however late the decision comes. A second beat would find the outage and give its gap back
// to every unended lease, so a test beats once. requireRenewalEnds deletes the row.
func (r *renewalRig) holdLeasesLive() {
	r.t.Helper()
	clock := &enroll.ServingClock{Enrollments: &enroll.Service{Store: r.broker.Store, Lease: r.lease}, Interval: r.lease}
	if err := clock.Beat(r.ctx); err != nil {
		r.t.Fatalf("write the broker_serving row: %v", err)
	}
}

// requireRenewalEnds waits for the renewer to stop, deletes any broker_serving row
// (holdLeasesLive) before it waits for the lease to lapse, and checks that the renewer's log gives
// the reason in want.
func (r *renewalRig) requireRenewalEnds(want string) {
	r.t.Helper()
	r.waitFor("the sign-in's renewer to stop", func() bool { return len(r.renewerPIDs()) == 0 })
	// A row left in place holds every lease that runs past its beat live, so the lease would never
	// read lapsed. In a rig that wrote none, this deletes nothing.
	if _, err := r.broker.Store.Pool.Exec(r.ctx, `delete from broker_serving`); err != nil {
		r.t.Fatalf("delete the broker_serving row: %v", err)
	}
	// enrollmentLive reads `revoked_at is null and enrollment_lease_live(lease_expires_at)`, the
	// rule the broker's sweep (EndLapsed) applies, so a sweep at each read would make the lease
	// read lapsed no sooner.
	r.waitFor("the enrollment's lease to lapse", func() bool { return !r.enrollmentLive() })
	if log := r.renewerLog(); !strings.Contains(log, want) {
		r.t.Fatalf("the renewer log %q; want the line that says %q", log, want)
	}
}

// TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment checks that the renewer keeps the
// enrollment while command use is recent, then stops once no command, pending request or live
// grant needs it.
func TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment(t *testing.T) {
	t.Parallel()
	t.Run("idle", func(t *testing.T) {
		rig := newRenewalRig(t, idleLease, ciphertest.WithSessionProofsOnly())
		// A grant of two seconds: once it ends and a lease has passed since the command, nothing
		// needs the enrollment.
		done := rig.useAutoSecret("2s")
		rig.waitLeases(1)
		if !rig.enrollmentLive() {
			t.Fatalf("one lease after the command, the enrollment ended; want it renewed while the command's use is recent (renewer log %q)", rig.renewerLog())
		}
		// Only after the check above: written before it, the row would hold the lease live, and the
		// check would prove nothing.
		rig.holdLeasesLive()
		rig.requireRenewalEnds("stopped: nothing has used it")
		// The renewer renews only while the command's use is less than a lease old, so the lease
		// its last renewal got lapses less than two leases after the command. The slack is a third
		// of a lease, one cycle of the renewer: under a whole-module test run a loaded machine has
		// delayed a cycle, the renewals and this wait's polls by more than half a second.
		if took := time.Since(done); took > 2*rig.lease+rig.lease/3 {
			t.Fatalf("the idle enrollment ended %s after the command, want two leases at most, %s, and a cycle (renewer log %q)", took, 2*rig.lease, rig.renewerLog())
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
		rig := newRenewalRig(t, waitedLease, ciphertest.WithSessionProofsOnly())
		code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m", "--json")
		if code != exitPending {
			t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
		}
		var asked RequestResult
		if err := json.Unmarshal([]byte(stdout), &asked); err != nil {
			t.Fatal(err)
		}
		rig.ageUse()
		rig.waitRenewals(3)
		if len(rig.renewerPIDs()) != 1 || !rig.enrollmentLive() {
			t.Fatalf("three renewals after the request without recent use: renewers %v, enrollment live %v; want the pending request to keep it (renewer log %q)", rig.renewerPIDs(), rig.enrollmentLive(), rig.renewerLog())
		}
		// Once the cancel ends the pending request, nothing needs the enrollment: the row holds it
		// live through the renewer's stop decision.
		rig.holdLeasesLive()
		if code, stdout, stderr := rig.machine.run("cancel", asked.RequestID); code != 0 {
			t.Fatalf("cancel: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		rig.ageUse()
		rig.requireRenewalEnds("stopped: nothing has used it")
		if entries, err := os.ReadDir(filepath.Join(rig.renewalDir(), "pending")); err != nil || len(entries) != 0 {
			t.Fatalf("the pending directory holds %v (%v); want the cancelled request's file removed", entries, err)
		}
	})
	t.Run("record removed", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease, ciphertest.WithSessionProofsOnly())
		// useAutoSecret waits for a renewer's process, which is counted from its exec, before it
		// has read the record: removed then, the record is gone when that renewer first reads it,
		// and it exits saying nobody is signed in. A live renewal shows it has read the record
		// and replaced the startup minute with the broker's lease. The minute is read before the
		// command starts that renewer, whose first renewal can come before useAutoSecret sees its
		// process, so the wait ends at that first renewal rather than at the next. leaseState
		// reads the expiry and its liveness in one statement.
		leased := rig.leaseExpiry()
		rig.useAutoSecret("1m")
		rig.waitFor("a live renewal before removing the record", func() bool {
			expires, live := rig.leaseState()
			return live && !expires.Equal(leased)
		})
		if err := os.Remove(cipherclient.SignIns(rig.machine.getenv).Path(rig.broker.Operator)); err != nil {
			t.Fatal(err)
		}
		rig.requireRenewalEnds("stopped: the sign-in is no longer on this machine")
	})
	t.Run("no enrollment", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease, ciphertest.WithSessionProofsOnly())
		// The startup minute, read before the command, as in the record removed row.
		leased := rig.leaseExpiry()
		rig.useAutoSecret("1m")
		rig.waitFor("a live renewal before ending the record's enrollment", func() bool {
			expires, live := rig.leaseState()
			return live && !expires.Equal(leased)
		})
		rig.rewriteRecord(func(record *cipherclient.SignInRecord) { record.EnrollmentID = "" })
		rig.requireRenewalEnds("stopped: the sign-in holds no enrollment")
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		rig := newRenewalRig(t, renewalLease, ciphertest.WithSessionProofsOnly())
		rig.useAutoSecret("1m")
		// As a person's revoke of the sign-in ends its enrollment.
		if _, err := rig.broker.Store.Pool.Exec(context.Background(), `update enrollments set revoked_at = now() where id = $1`, rig.enrollmentID); err != nil {
			t.Fatal(err)
		}
		rig.requireRenewalEnds("permanently refused by the broker AGENT_SECRETS_URL names: HTTP 401 ENROLLMENT_NOT_LIVE")
	})
}

// TestARenewerFollowsTheEnrollmentTheRecordNames: a command that found the enrollment ended
// registers the next one and writes it to the record. The renewer already running renews that one
// from its next renewal on: while a command uses the sign-in each renewal, the same renewer, by its
// pid, keeps the new enrollment live, and the commands start no other. The record names the next
// enrollment before the first ends, and the first ends only once the renewer has renewed the next:
// a renewal of the first that the broker refused between its end and the record's write would stop
// the renewer, as it rightly does where the record names no other enrollment (endRefused), and the
// test could not tell that stop from one that ignores the record.
func TestARenewerFollowsTheEnrollmentTheRecordNames(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, waitedLease, ciphertest.WithSessionProofsOnly())
	code, stdout, stderr := rig.machine.run("TEST_AUTO_SECRET", "--ttl", "1m", "--wait", "0s", "--", "true")
	if code != 0 {
		t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	var first []int
	rig.waitFor("a renewer of the sign-in", func() bool { first = rig.renewerPIDs(); return len(first) == 1 })
	// The next enrollment of the same box key under the same sign-in, as registerSignInSession
	// makes one once the broker ended the first.
	ended, next := rig.enrollmentID, uuid.NewString()
	if _, err := rig.broker.Store.Pool.Exec(context.Background(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		select $2::text::uuid, kind, 'session-' || $2::text, operator, thumbprint, launcher_credential_id, now() + make_interval(secs => $3) from enrollments where id = $1`,
		ended, next, rig.lease.Seconds()); err != nil {
		t.Fatal(err)
	}
	rig.rewriteRecord(func(record *cipherclient.SignInRecord) { record.EnrollmentID = next })
	rig.enrollmentID = next
	made := rig.leaseExpiry()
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
		rig.waitRenewals(1)
		if pids := rig.renewerPIDs(); len(pids) != 1 || pids[0] != first[0] || !rig.enrollmentLive() {
			t.Fatalf("after the record named enrollment %s: it is live %v with renewers %v; want it renewed by renewer %d (renewer log %q)", next, rig.enrollmentLive(), pids, first[0], rig.renewerLog())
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
	if pids := rig.renewerPIDs(); len(pids) != 0 {
		t.Fatalf("renewers %v started; want none", pids)
	}
}

// TestCommandsAtOnceKeepOneRenewer: a busy machine runs eight commands of one sign-in at once,
// again after each of six renewals. The first eight leave exactly one renewer, every later round
// finds it and starts none, so the same renewer runs to the end, and the enrollment lives on
// through it.
func TestCommandsAtOnceKeepOneRenewer(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, waitedLease, ciphertest.WithSessionProofsOnly())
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
	var first []int
	rig.waitFor("one renewer of the sign-in", func() bool { first = rig.renewerPIDs(); return len(first) == 1 })
	rig.assertSessionLeader(first[0])
	for range 6 {
		rig.waitRenewals(1)
		round()
		if pids := rig.renewerPIDs(); len(pids) != 1 || pids[0] != first[0] || !rig.enrollmentLive() {
			t.Fatalf("after a round of eight commands: renewers %v, enrollment live %v; want the one renewer %d and a live enrollment (renewer log %q)",
				pids, rig.enrollmentLive(), first[0], rig.renewerLog())
		}
	}
}
