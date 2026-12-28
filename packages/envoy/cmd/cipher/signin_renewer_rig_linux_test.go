//go:build linux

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
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/enroll/enrolltest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

type renewalRig struct {
	t            *testing.T
	ctx          context.Context
	broker       *ciphertest.Rig
	machine      *chainRig
	executable   string
	enrollmentID string
	lease        time.Duration
	reaped       reapedChildren
	reapers      []*renewalReaper
}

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

func (r *renewalRig) setEnrollmentLease(enrollmentID string, lease time.Duration) {
	r.t.Helper()
	if _, err := r.broker.Store.Pool.Exec(r.ctx,
		`update enrollments set lease_expires_at = now() + make_interval(secs => $2) where id = $1`,
		enrollmentID, lease.Seconds()); err != nil {
		r.t.Fatalf("set enrollment %s lease: %v", enrollmentID, err)
	}
}

func (r *renewalRig) sweep() {
	r.t.Helper()
	enrollments, err := enroll.New(&enroll.Service{Store: r.broker.Store}, requests.PendingEnder{})
	if err != nil {
		r.t.Fatalf("enroll.New: %v", err)
	}
	if _, err := enrollments.EndLapsed(r.ctx); err != nil {
		r.t.Fatalf("the broker's sweep: %v", err)
	}
}

func (r *renewalRig) waitLeases(n float64) {
	r.t.Helper()
	const why = "the test checks that an enrollment lives through real leases of a child process against Postgres now(); no test state can advance the child's clock or the database's"
	end := time.Now().Add(time.Duration(n * float64(r.lease)))
	for remaining := time.Until(end); remaining > 0; remaining = time.Until(end) {
		testwait.Span(r.t, min(r.lease/2, remaining), why)
		r.sweep()
	}
}

func (r *renewalRig) enrollmentLive() bool {
	r.t.Helper()
	var live bool
	if err := r.broker.Store.Pool.QueryRow(r.ctx,
		`select revoked_at is null and enrollment_lease_live(lease_expires_at) from enrollments where id = $1`, r.enrollmentID).Scan(&live); err != nil {
		r.t.Fatal(err)
	}
	return live
}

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

type requestRow struct {
	ID, State, RecordID, Detail string
}

func (r *renewalRig) requests() []requestRow {
	r.t.Helper()
	rows, err := r.broker.Store.Pool.Query(r.ctx,
		`select id::text, state, coalesce(record_id, ''), coalesce(decision_detail, '') from requests where enrollment_id = $1 order by created_at`, r.enrollmentID)
	if err != nil {
		r.t.Fatal(err)
	}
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

func (r *renewalRig) grantOf(requestID string) (grantID, revokedBy string, live bool) {
	r.t.Helper()
	err := r.broker.Store.Pool.QueryRow(r.ctx,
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

func (r *renewalRig) useSecret(wait string) []string {
	return []string{"TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", heldGrant, "--wait", wait, "--", "sh", "-c", "echo ${#TEST_SECRET}"}
}

func (r *renewalRig) holdGrant() {
	r.t.Helper()
	if code, stdout, stderr := r.runReaped("TEST_AUTO_SECRET", "--ttl", heldGrant, "--wait", "0s", "--", "true"); code != 0 {
		r.t.Fatalf("the use command under enrollment %s: exit %d, stdout %q, stderr %q; want 0", r.enrollmentID, code, stdout, stderr)
	}
}

func (r *renewalRig) grantNow() {
	r.t.Helper()
	enrolltest.InsertLiveGrant(r.t, &enroll.Service{Store: r.broker.Store}, uuid.MustParse(r.enrollmentID))
}

func (r *renewalRig) endGrants() {
	r.t.Helper()
	if _, err := r.broker.Store.Pool.Exec(r.ctx,
		`update grants set expires_at = now() where enrollment_id = $1 and expires_at > now()`, r.enrollmentID); err != nil {
		r.t.Fatalf("end the grants of enrollment %s: %v", r.enrollmentID, err)
	}
}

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

func (r *renewalRig) assertSessionLeader(pid int) {
	r.t.Helper()
	if fields, _ := r.statFields(pid); len(fields) < 4 || fields[3] != strconv.Itoa(pid) {
		r.t.Fatalf("renewer %d: /proc stat fields after the name %q; want its session (the fourth) to be its own pid", pid, fields)
	}
}

// A tracer can stop a child before delivering SIGSTOP; its real parent's wait confirms delivery.
func (r *renewalRig) holdReaped(pid int) (release func()) {
	r.t.Helper()
	before, exited, code, failure := r.reaped.of(pid)
	if failure != "" {
		r.t.Fatalf("the rig's reaper %s", failure)
	} else if exited {
		r.t.Fatalf("renewer %d ended (code %d) before it stopped", pid, code)
	}
	fd, err := renewalPIDFD(pid, r.isRenewer)
	if err != nil {
		r.t.Fatalf("hold renewer %d before stopping it: %v", pid, err)
	}
	release = r.stopProcess(pid, fd)
	r.waitFor(fmt.Sprintf("the reaper's report that renewer %d stopped (a renewer that runReaped's command started)", pid), func() bool {
		stops, exited, code, failure := r.reaped.of(pid)
		switch {
		case failure != "":
			r.t.Fatalf("the rig's reaper %s", failure)
		case exited:
			r.t.Fatalf("renewer %d ended (code %d) before it stopped", pid, code)
		}
		return stops > before
	})
	return release
}

// WNOWAIT leaves the child's status to the goroutine that waits for its end.
func (r *renewalRig) holdChild(process *os.Process) (release func()) {
	r.t.Helper()
	pid, fd := process.Pid, r.childPIDFD(process)
	release = r.stopProcess(pid, fd)
	r.waitFor(fmt.Sprintf("process %d to stop", pid), func() bool {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil); err != nil {
			r.t.Fatalf("wait for process %d to stop: %v", pid, err)
		}
		switch {
		case info.Signo == 0:
			return false
		case info.Code == cldStopped:
			return true
		}
		r.t.Fatalf("process %d ended before it stopped", pid)
		return false
	})
	return release
}

// cldStopped is CLD_STOPPED, the si_code of a child's stop in <asm-generic/siginfo.h>, which
// golang.org/x/sys/unix does not export.
const cldStopped = 5

// cldContinued is CLD_CONTINUED, the si_code of a stopped child's continue in
// <asm-generic/siginfo.h>, which golang.org/x/sys/unix does not export.
const cldContinued = 6

func (r *renewalRig) childPIDFD(process *os.Process) int {
	r.t.Helper()
	fd := -1
	var duplicateErr error
	err := process.WithHandle(func(handle uintptr) {
		fd, duplicateErr = unix.FcntlInt(handle, unix.F_DUPFD_CLOEXEC, 0)
	})
	if err := errors.Join(err, duplicateErr); err != nil {
		r.t.Fatalf("hold child process %d by its handle: %v", process.Pid, err)
	}
	return fd
}

func (r *renewalRig) stopProcess(pid, fd int) (release func()) {
	r.t.Helper()
	release = sync.OnceFunc(func() {
		defer unix.Close(fd)
		if err := unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
			r.t.Errorf("continue process %d: %v", pid, err)
		}
	})
	r.t.Cleanup(release)
	if err := unix.PidfdSendSignal(fd, unix.SIGSTOP, nil, 0); err != nil {
		r.t.Fatalf("stop process %d: %v", pid, err)
	}
	return release
}

func renewalPIDFD(pid int, matches func(int) bool) (int, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return -1, err
	}
	if !matches(pid) {
		_ = unix.Close(fd)
		return -1, unix.ESRCH
	}
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func (r *renewalRig) waitRenewed(from time.Time) {
	r.t.Helper()
	r.waitFor("a renewal of enrollment "+r.enrollmentID, func() bool { return !r.leaseExpiry().Equal(from) })
}

func (r *renewalRig) renewerAfter(from time.Time) int {
	r.t.Helper()
	r.waitRenewed(from)
	var pids []int
	r.waitFor("one renewer of the sign-in", func() bool { pids = r.renewerPIDs(); return len(pids) == 1 })
	return pids[0]
}

func (r *renewalRig) renewerPIDs() []int {
	r.t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.renewalDir(), renewalRenewersDir))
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
	return r.ownsProcess(pid)
}

func (r *renewalRig) ownsProcess(pid int) bool {
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(environ), "\x00"), "HOME="+r.machine.home)
}

func (r *renewalRig) stopRenewers() {
	r.t.Helper()
	defer r.closeReapers()
	share := testwait.CleanupShare()
	switch killed, ended := r.endRenewers(share*3/4, share/4); {
	case !ended:
		r.t.Errorf("the rig's renewers and their reaper reports did not end within %s of cleanup", share)
	case killed:
		r.t.Errorf("the rig's renewers and their reaper reports did not end within %s of SIGTERM and had to be killed", share*3/4)
	}
}

func (r *renewalRig) endRenewers(term, kill time.Duration) (killed, ended bool) {
	if r.signalRenewers(unix.SIGTERM, term) {
		return false, true
	}
	return true, r.signalRenewers(unix.SIGKILL, kill)
}

func (r *renewalRig) signalRenewers(signal unix.Signal, within time.Duration) bool {
	return testwait.Holds(within, testwait.Poll, func() bool {
		pids := r.renewerProcesses()
		for _, pid := range pids {
			r.signalProcess(pid, r.isRenewer, signal)
		}
		for _, pid := range r.reaped.live() {
			r.signalProcess(pid, r.ownsProcess, signal)
		}
		ended := len(pids) == 0
		for _, reaper := range r.reapers {
			select {
			case <-reaper.reportsEnded:
			default:
				ended = false
			}
		}
		return ended
	})
}

func (r *renewalRig) signalProcess(pid int, matches func(int) bool, signal unix.Signal) {
	fd, err := renewalPIDFD(pid, matches)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	_ = unix.PidfdSendSignal(fd, signal, nil, 0)
	_ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0)
}

func (r *renewalRig) waitFor(what string, condition func() bool) {
	r.t.Helper()
	testwait.Until(r.t, what, func() (bool, bool) {
		ok := condition()
		return ok, ok
	})
}

func (r *renewalRig) renewalDir() string {
	return cipherclient.SignIns(r.machine.getenv).RenewalDir(r.broker.Operator)
}

func (r *renewalRig) renewerLog() string {
	raw, _ := os.ReadFile(filepath.Join(r.renewalDir(), "renewer.log"))
	return string(raw)
}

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
	fd, err := renewalPIDFD(pid, r.isRenewer)
	if err != nil {
		r.t.Fatalf("hold renewer %d before killing it: %v", pid, err)
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil {
		r.t.Fatal(err)
	}
	r.waitFor("the killed renewer to exit", func() bool { return r.exited(pid, started) })
	r.setEnrollmentLease(r.enrollmentID, setupLease)
	return pid, r.leaseExpiry()
}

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

func (r *renewalRig) killRenewerOncePending(requestID string, waiting *os.Process, initialRenewer int, polls *testwait.Stream[string]) int {
	r.t.Helper()
	r.waitFor("the use command to record request "+requestID+" as pending", func() bool {
		_, err := os.Stat(filepath.Join(r.renewalDir(), "pending", requestID))
		return err == nil
	})
	testwait.Next(r.t, "the waiting use command's first long poll for request "+requestID, polls, func(id string) bool { return id == requestID })
	release := r.holdChild(waiting)
	r.waitFor(fmt.Sprintf("only the renewer %d established before the waiting command started", initialRenewer), func() bool {
		return slices.Equal(r.renewerProcesses(), []int{initialRenewer})
	})
	killed, setup := r.killRenewer()
	r.waitFor(fmt.Sprintf("the reaper's report that renewer %d was killed", killed), func() bool {
		_, exited, code, failure := r.reaped.of(killed)
		if failure != "" {
			r.t.Fatalf("the rig's reaper %s", failure)
		}
		if exited && code != -1 {
			r.t.Fatalf("renewer %d exited with code %d; want it killed by SIGKILL", killed, code)
		}
		return exited
	})
	release()
	r.waitRenewed(setup)
	return killed
}

func (r *renewalRig) renewerProcesses() []int {
	r.t.Helper()
	entries, err := os.ReadDir("/proc")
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

func firstOr(rows []requestRow) requestRow {
	if len(rows) == 0 {
		return requestRow{}
	}
	return rows[0]
}

func (r *renewalRig) useAutoSecret() int {
	r.t.Helper()
	setup := r.leaseExpiry()
	code, stdout, stderr := r.runReaped("TEST_AUTO_SECRET", "--ttl", "1m", "--wait", "0s", "--", "true")
	if code != 0 {
		r.t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	return r.renewerAfter(setup)
}

func (r *renewalRig) usedAt() time.Time {
	r.t.Helper()
	info, err := os.Stat(filepath.Join(r.renewalDir(), renewalUsedFile))
	if err != nil {
		r.t.Fatal(err)
	}
	return info.ModTime()
}

func (r *renewalRig) holdLeasesLive() {
	r.t.Helper()
	clock := &enroll.ServingClock{Enrollments: &enroll.Service{Store: r.broker.Store, Lease: r.lease}, Interval: r.lease}
	if err := clock.Beat(r.ctx); err != nil {
		r.t.Fatalf("write the broker_serving row: %v", err)
	}
}

func (r *renewalRig) requireRenewalEnds(want string) {
	r.t.Helper()
	r.waitFor("the sign-in's renewer to stop", func() bool { return len(r.renewerPIDs()) == 0 })
	if _, err := r.broker.Store.Pool.Exec(r.ctx, `delete from broker_serving`); err != nil {
		r.t.Fatalf("delete the broker_serving row: %v", err)
	}
	ends := r.leaseExpiry()
	r.waitFor("the enrollment's lease to lapse at "+ends.Format(time.RFC3339Nano), func() bool {
		var live bool
		var expires, now time.Time
		if err := r.broker.Store.Pool.QueryRow(context.Background(),
			`select revoked_at is null and enrollment_lease_live(lease_expires_at), lease_expires_at, now() from enrollments where id = $1`, r.enrollmentID).
			Scan(&live, &expires, &now); err != nil {
			r.t.Fatal(err)
		}
		if live && (!expires.Equal(ends) || !now.Before(ends)) {
			r.t.Fatalf("the enrollment is live at %s on Postgres's clock, its lease ending %s; once the renewer stopped, the broker's record of its last lease ended %s (renewer log %q)",
				now, expires, ends, r.renewerLog())
		}
		return !live
	})
	if log := r.renewerLog(); !strings.Contains(log, want) {
		r.t.Fatalf("the renewer log %q; want the line that says %q", log, want)
	}
}
