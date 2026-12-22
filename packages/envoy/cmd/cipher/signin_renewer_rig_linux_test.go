//go:build linux

// The fixture of signin_renewer_linux_test.go's rows: one machine with a person's sign-in on it,
// the broker behind it, and the reads of the renewal directory, the renewers it records and the
// broker's own tables that those rows share.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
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
	"github.com/sjawhar/envoy/internal/cipher/enroll/enrolltest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewalRig is one machine with a person's sign-in on it: the chainRig's own home, runtime and
// state directories, and a sign-in record naming an enrollment the rig's broker holds under that
// person, with the sign-in's box key as the enrollment's key.
type renewalRig struct {
	t       *testing.T
	ctx     context.Context
	broker  *ciphertest.Rig
	machine *chainRig
	// executable is the rig's binary as its renewers name it: the command and the first stage each
	// start os.Executable, which on Linux is /proc/self/exe, the binary's path with every symbolic
	// link resolved. Under Bazel the binary is a runfile, a link into the output base, so a
	// renewer's first argument is not the path the rig runs.
	executable   string
	enrollmentID string
	lease        time.Duration
}

// newRenewalRig gives the broker's renewals lease, and the sign-in's initial enrollment setupLease;
// options are the broker's beside it.
func newRenewalRig(t *testing.T, lease time.Duration, options ...ciphertest.Option) *renewalRig {
	t.Helper()
	broker := ciphertest.NewRig(t, append([]ciphertest.Option{ciphertest.WithLease(lease)}, options...)...)
	machine := newChainRig(t, chainBinary(t), nil)
	machine.env["AGENT_SECRETS_URL"] = broker.URL
	executable, err := filepath.EvalSymlinks(machine.binary)
	if err != nil {
		t.Fatal(err)
	}
	enrollmentID, key := broker.NewSession(t, broker.Operator)
	rig := &renewalRig{t: t, ctx: testwait.Context(t), broker: broker, machine: machine, executable: executable, enrollmentID: enrollmentID, lease: lease}
	rig.setEnrollmentLease(enrollmentID, setupLease)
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
// whose lease has lapsed, revoking its grants and cancelling its pending requests through the
// requests package's PendingEnder, as the broker's own enrollment service does.
func (r *renewalRig) sweep() {
	r.t.Helper()
	enrollments, err := enroll.New(&enroll.Service{Store: r.broker.Store}, requests.PendingEnder{})
	if err != nil {
		r.t.Fatalf("enroll.New: %v", err)
	}
	if _, err := enrollments.EndLapsed(context.Background()); err != nil {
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

// enrollmentLeaseExpiry reads outside the shared wait's context, as enrollmentLive does: a wait
// that gives up asks once more after that context has ended, and its failure then names what it
// waited for rather than this read's context deadline.
func (r *renewalRig) enrollmentLeaseExpiry(enrollmentID string) time.Time {
	r.t.Helper()
	var expires time.Time
	if err := r.broker.Store.Pool.QueryRow(context.Background(),
		`select lease_expires_at from enrollments where id = $1`, enrollmentID).Scan(&expires); err != nil {
		r.t.Fatalf("read enrollment %s lease: %v", enrollmentID, err)
	}
	return expires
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

// useSecret is the use command for TEST_SECRET with a grant of heldGrant and the wait given, whose
// child prints the length of the value it got (chain_test.go's useArgs is TEST_KEY's). The
// broker reuses a live grant only for a request of the same lifetime, so a use after
// TestAPersonApprovedGrantOutlivesTheSignInsLease's approval asks for heldGrant as its request did.
func (r *renewalRig) useSecret(wait string) []string {
	return []string{"TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", heldGrant, "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

// holdGrant runs the use command for the agent-tier TEST_AUTO_SECRET, granted at once for
// heldGrant, under the enrollment the record names. That grant has an end, so it keeps the
// renewer renewing once no command has used the sign-in for a lease (need), however far apart a
// loaded machine puts a row's commands.
func (r *renewalRig) holdGrant() {
	r.t.Helper()
	if code, stdout, stderr := r.machine.run("TEST_AUTO_SECRET", "--ttl", heldGrant, "--wait", "0s", "--", "true"); code != 0 {
		r.t.Fatalf("the use command under enrollment %s: exit %d, stdout %q, stderr %q; want 0", r.enrollmentID, code, stdout, stderr)
	}
}

// grantNow writes a live grant of the sign-in's enrollment that ends in an hour
// (enrolltest.InsertLiveGrant), with no command. A row writes it before its first command, so the
// renewer finds it whenever no command has used the sign-in for a lease (need): not only the gaps
// between the row's commands but the time one use command takes from its recorded use to its own
// grant, which a loaded machine can stretch past renewalLease.
func (r *renewalRig) grantNow() {
	r.t.Helper()
	enrolltest.InsertLiveGrant(r.t, &enroll.Service{Store: r.broker.Store}, uuid.MustParse(r.enrollmentID))
}

// endGrants ends now every grant of the sign-in's enrollment that has an end, so that from here on
// no grant keeps the renewer renewing (need).
func (r *renewalRig) endGrants() {
	r.t.Helper()
	if _, err := r.broker.Store.Pool.Exec(context.Background(),
		`update grants set expires_at = now() where enrollment_id = $1 and expires_at > now()`, r.enrollmentID); err != nil {
		r.t.Fatalf("end the grants of enrollment %s: %v", r.enrollmentID, err)
	}
}

// statFields is /proc/<pid>/stat's fields after the command name, the second field, which is in
// parentheses and may hold spaces: the state first, then the parent, the process group and the
// session, and the start time twentieth. ok is false once the process is gone.
func (r *renewalRig) statFields(pid int) (fields []string, ok bool) {
	r.t.Helper()
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return nil, false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])), true
}

// assertSessionLeader fails t unless process pid leads a session of its own (/proc/<pid>/stat's
// sixth field is its pid), as `setsid` makes the renewer: no hang-up of the command's terminal and
// no signal to the command's process group reaches it.
func (r *renewalRig) assertSessionLeader(pid int) {
	r.t.Helper()
	if fields, _ := r.statFields(pid); len(fields) < 4 || fields[3] != strconv.Itoa(pid) {
		r.t.Fatalf("renewer %d: /proc stat fields after the name %q; want its session (the fourth) to be its own pid", pid, fields)
	}
}

// holdProcess stops process pid (SIGSTOP) and returns once /proc reads it stopped, so it does
// nothing until the release it answers continues it (SIGCONT). A held renewer renews and decides
// nothing and keeps its lock, so no command starts another; a held use command polls nothing and
// its watch starts no renewer. A cleanup continues it too: a row that fails while it holds leaves
// no stopped renewer, which stopRenewers' SIGTERM would not end.
func (r *renewalRig) holdProcess(pid int) (release func()) {
	r.t.Helper()
	release = sync.OnceFunc(func() {
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil && !errors.Is(err, syscall.ESRCH) {
			r.t.Errorf("continue process %d: %v", pid, err)
		}
	})
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(release)
	r.waitFor(fmt.Sprintf("process %d to stop", pid), func() bool {
		fields, ok := r.statFields(pid)
		if !ok {
			r.t.Fatalf("process %d ended before it stopped", pid)
		}
		return fields[0] == "T"
	})
	return release
}

// waitRenewed waits until a renewer has renewed the sign-in's enrollment since its lease's expiry
// read from.
func (r *renewalRig) waitRenewed(from time.Time) {
	r.t.Helper()
	r.waitFor("a renewal of enrollment "+r.enrollmentID, func() bool { return !r.leaseExpiry().Equal(from) })
}

// renewerAfter waits for a renewal since the lease expiry from (waitRenewed) and answers the one
// renewer's pid. A renewer records itself only once it holds the lock, so a renewer process a
// command started meanwhile and that has yet to take it is named nowhere, and the one renewer
// renewerPIDs finds is the one that renewed.
func (r *renewalRig) renewerAfter(from time.Time) int {
	r.t.Helper()
	r.waitRenewed(from)
	var pids []int
	r.waitFor("one renewer of the sign-in", func() bool { pids = r.renewerPIDs(); return len(pids) == 1 })
	return pids[0]
}

// renewerPIDs is every agent-secrets renewer of this rig's sign-in that runs now. Each renewer
// that holds the sign-in's lock names itself in the renewal directory (renewalRenewersDir, a file
// named by its pid), so this reads one process by each pid named there, as
// docs/testing/a-test-that-looks-for-a-process-it-started.md says, and keeps the pid of a process
// of the rig's binary (executable) whose arguments are `renew --sign-in` and whose HOME is the
// rig's. A file whose renewer was killed, and so could not remove it, names no such process.
func (r *renewalRig) renewerPIDs() []int {
	r.t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.renewalDir(), renewalRenewersDir))
	// No renewal directory, or one a row made a file
	// (TestACommandThatCannotKeepTheSignInRenewedSaysSoAndGoesOn): either way no command made the
	// directory, so no renewer recorded itself.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !r.isRenewer(pid) {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

// isRenewer says whether process pid runs now as a renewer of this rig's sign-in: the rig's
// binary, with the arguments `renew --sign-in` and the rig's HOME. A process that has ended, a
// zombie among them, has no arguments.
func (r *renewalRig) isRenewer(pid int) bool {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	cmdline, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(args) != 3 || args[0] != r.executable || args[1] != "renew" || args[2] != "--sign-in" {
		return false
	}
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(environ), "\x00"), "HOME="+r.machine.home)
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
	for name, want := range map[string]os.FileMode{"": 0o700 | os.ModeDir, "pending": 0o700 | os.ModeDir, "renewers": 0o700 | os.ModeDir, "used": 0o600, "lock": 0o600, "renewer.log": 0o600} {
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
// once it has exited (exited) gives the enrollment setupLease. It answers the pid and that lease's
// expiry, from which the row waits for the next renewer's renewal (waitRenewed). A killed renewer
// reads as gone, its command line empty, before its threads have closed its files, the renewal
// lock among them: a command run in that time finds the lock held and starts no renewer. The
// broker cancels a request's context, under which Renew runs, once it reads the connection close
// at the renewer's exit, so a renewal the renewer had in flight can land after the setupLease write
// only in the moment before it reads that close.
func (r *renewalRig) killRenewer() (killed int, setup time.Time) {
	r.t.Helper()
	var pids []int
	r.waitFor("one renewer of the sign-in", func() bool { pids = r.renewerPIDs(); return len(pids) == 1 })
	pid := pids[0]
	fields, ok := r.statFields(pid)
	if !ok || len(fields) < 20 {
		r.t.Fatalf("renewer %d before the kill: /proc stat fields after the name %q; want 20 or more", pid, fields)
	}
	started := fields[19]
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		r.t.Fatal(err)
	}
	r.waitFor("the killed renewer to exit", func() bool { return r.exited(pid, started) })
	r.setEnrollmentLease(r.enrollmentID, setupLease)
	return pid, r.leaseExpiry()
}

// exited reports whether the process pid that started at start has exited: it is gone, its pid
// names a later process, or it is a zombie whose other threads have all left /proc/<pid>/task.
// Each thread lets go of the process's files before it turns zombie (the leader) or leaves task
// (the others), and the last to let go closes them, so the process then holds no file, its renewal
// lock among them, whether or not anything has reaped it. It reads only that process, where
// /proc/locks would take the kernel's lock on every file lock of the machine for the read, and is
// absent under gVisor. A process being reaped as the row reads answers ESRCH, not ENOENT, to the
// open of task, and the kernel lists a thread that dies as it reads with no type, which os.ReadDir
// would stat into the same ESRCH, so this reads task's names alone and takes ESRCH as gone.
func (r *renewalRig) exited(pid int, start string) bool {
	r.t.Helper()
	fields, ok := r.statFields(pid)
	if !ok || len(fields) < 20 || fields[19] != start {
		return true
	}
	if fields[0] != "Z" {
		return false
	}
	gone := func(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) }
	dir, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "task"))
	if gone(err) {
		return true
	}
	if err != nil {
		r.t.Fatal(err)
	}
	defer dir.Close()
	tasks, err := dir.Readdirnames(-1)
	if gone(err) {
		return true
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return len(tasks) == 1
}

// killRenewerOncePending waits until the use command, process waiting, has recorded requestID as
// pending, holds a span of renewerStartBound and renewerWatch (signin_renewer.go), kills the
// sign-in's one renewer by its pid (killRenewer), which it answers, and waits for the next
// renewer's renewal. A command starts a renewer only through ensureRenewer, which keepSignIn calls
// once at the command's start, before the request, notePending calls once it has written the
// pending file, and the waiting command's watch (watchRenewer) calls each renewerWatch.
// ensureRenewer reads the record and tries the flock, and where the lock is free startRenewer opens
// the log, runs the first stage and waits for it renewerStartBound at most, then kills it; the
// first stage starts the renewer and only then exits.
// So within renewerStartBound of startRenewer arming its timer, a start that keepSignIn or the
// command's record of the request decided on is a running renewer, or one that lost the lock and
// exits; renewerWatch covers the record read, the flock try and the log open before that timer.
// From the span's end on only the watch starts a renewer: with the correct code its next tick
// undoes the one kill, and a watch that watches nothing leaves the sign-in with no renewer.
//
// The waiting command is held (holdProcess) from the span's end until the enrollment holds
// setupLease again: held, it polls nothing and its watch starts no renewer, so no call reaches the
// broker while the killed renewer's last renewalLease runs, however long a loaded machine takes
// over the kill. Before the span ends a held command could freeze a start it decided on and finish
// it after the kill, in the watch's place; while the killed renewer lives, its lock keeps a watch
// tick from starting one.
func (r *renewalRig) killRenewerOncePending(requestID string, waiting int) int {
	r.t.Helper()
	r.waitFor("the use command to record request "+requestID+" as pending", func() bool {
		_, err := os.Stat(filepath.Join(r.renewalDir(), "pending", requestID))
		return err == nil
	})
	const why = "nothing the test can read shows a renewer start the use command decided on before that start's renewer records its pid, which renewerPIDs reads: " +
		"until then the start is the command's own record read, flock try, log open and fork, which leave the renewal directory as an earlier start left it; " +
		"the command is a child process, which synctest.Wait does not reach, and no later action of the test is ordered after its starts. " +
		"startRenewer waits for the first stage, which starts the renewer and only then exits, renewerStartBound at most, " +
		"and renewerWatch covers the record read, the flock try and the log open before it arms that bound"
	testwait.Span(r.t, renewerStartBound+renewerWatch, why)
	release := r.holdProcess(waiting)
	killed, setup := r.killRenewer()
	release()
	r.waitRenewed(setup)
	return killed
}

// firstOr is the first of rows, or the zero row.
func firstOr(rows []requestRow) requestRow {
	if len(rows) == 0 {
		return requestRow{}
	}
	return rows[0]
}

// useAutoSecret runs the agent-tier TEST_AUTO_SECRET, granted at once for a minute, and answers the
// pid of the renewer the command started once it has renewed the enrollment (renewerAfter): from
// then on it holds the lock and the enrollment's lease is the rig's, not setupLease.
func (r *renewalRig) useAutoSecret() int {
	r.t.Helper()
	setup := r.leaseExpiry()
	code, stdout, stderr := r.machine.run("TEST_AUTO_SECRET", "--ttl", "1m", "--wait", "0s", "--", "true")
	if code != 0 {
		r.t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	return r.renewerAfter(setup)
}

// usedAt is when a command last recorded its use of the sign-in: the mtime of the renewal
// directory's used file, which keepSignIn sets and the renewer's need reads.
func (r *renewalRig) usedAt() time.Time {
	r.t.Helper()
	info, err := os.Stat(filepath.Join(r.renewalDir(), renewalUsedFile))
	if err != nil {
		r.t.Fatal(err)
	}
	return info.ModTime()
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
