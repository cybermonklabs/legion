//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
}

// renewalReaperVar makes the test binary a reaper of the renewal rig (runRenewalReaper).
const renewalReaperVar = "AGENT_SECRETS_RENEWAL_REAPER"

func init() {
	if os.Getenv(renewalReaperVar) != "" {
		os.Exit(runRenewalReaper())
	}
}

// runRenewalReaper runs the command os.Args[1:] as a child subreaper, so each renewer the command
// detaches becomes the reaper's child when the command's first stage ends. It reaps every child and
// writes one line to file descriptor 3 for the command's start, "started <pid>", and for each stop
// and end of a child, "stopped <pid>" or "exited <pid> <code>" (-1 where a signal ended it). The
// kernel reports a stop to the parent also when another process, such as strace, traces the child.
// It exits when its standard input ends.
func runRenewalReaper() int {
	syscall.CloseOnExec(3)
	reports := os.NewFile(3, "reports")
	failed := func(format string, args ...any) int {
		fmt.Fprintf(reports, "failed "+format+"\n", args...)
		return 1
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return failed("to set the child subreaper: %v", err)
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, renewalReaperVar+"=") })
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return failed("to start %s: %v", os.Args[1], err)
	}
	fmt.Fprintf(reports, "started %d\n", cmd.Process.Pid)
	// The rig reads the command's output to its end, which a copy the reaper kept would hold off.
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return failed("to open %s: %v", os.DevNull, err)
	}
	for _, fd := range []int{1, 2} {
		if err := unix.Dup2(int(null.Fd()), fd); err != nil {
			return failed("to close its copy of file descriptor %d: %v", fd, err)
		}
	}
	null.Close()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WUNTRACED, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.ECHILD):
			// With no child it has no descendant either, so no process can become its child.
			select {}
		case err != nil:
			return failed("to wait for a child: %v", err)
		case status.Stopped():
			fmt.Fprintf(reports, "stopped %d\n", pid)
		case status.Exited():
			fmt.Fprintf(reports, "exited %d %d\n", pid, status.ExitStatus())
		case status.Signaled():
			fmt.Fprintf(reports, "exited %d -1\n", pid)
		}
	}
}

// reapedChildren is what the rig's reapers reported: each child's count of stops and its exit code.
type reapedChildren struct {
	mu      sync.Mutex
	stops   map[int]int
	exits   map[int]int
	failure string
}

func (c *reapedChildren) record(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stops == nil {
		c.stops, c.exits = map[int]int{}, map[int]int{}
	}
	var pid, code int
	if _, err := fmt.Sscanf(line, "stopped %d", &pid); err == nil {
		c.stops[pid]++
	} else if _, err := fmt.Sscanf(line, "exited %d %d", &pid, &code); err == nil {
		c.exits[pid] = code
	} else if !strings.HasPrefix(line, "started ") {
		c.failure = line
	}
}

func (c *reapedChildren) of(pid int) (stops int, exited bool, code int, failure string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	code, exited = c.exits[pid]
	return c.stops[pid], exited, code, c.failure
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
	if _, err := enrollments.EndLapsed(context.Background()); err != nil {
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
	if err := r.broker.Store.Pool.QueryRow(context.Background(),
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
	if err := r.broker.Store.Pool.QueryRow(context.Background(),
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
	if _, err := r.broker.Store.Pool.Exec(context.Background(),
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

// runReaped runs the machine's command under a reaper of its own (runRenewalReaper), so each
// renewer the command starts is the reaper's child, whose stops holdProcess reads. The reaper
// lives until the test ends, as the renewers can.
func (r *renewalRig) runReaped(args ...string) (code int, stdout, stderr string) {
	r.t.Helper()
	command := r.machine.command(args...)
	cmd := exec.Command(os.Args[0], append([]string{command.Path}, command.Args[1:]...)...)
	cmd.Env = append(command.Env, renewalReaperVar+"=1")
	control, err := cmd.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	var reads, writes [3]*os.File
	for i := range reads {
		if reads[i], writes[i], err = os.Pipe(); err != nil {
			r.t.Fatal(err)
		}
	}
	cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = writes[0], writes[1], []*os.File{writes[2]}
	err = cmd.Start()
	for _, write := range writes {
		write.Close()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	started := make(chan int, 1)
	var reporting sync.WaitGroup
	reporting.Go(func() {
		defer reads[2].Close()
		lines := bufio.NewScanner(reads[2])
		for lines.Scan() {
			var pid int
			if _, err := fmt.Sscanf(lines.Text(), "started %d", &pid); err == nil {
				started <- pid
			}
			r.reaped.record(lines.Text())
		}
	})
	r.t.Cleanup(func() {
		control.Close()
		_ = cmd.Wait()
		reporting.Wait()
	})
	var output [2][]byte
	var reading sync.WaitGroup
	for i := range output {
		reading.Go(func() {
			defer reads[i].Close()
			output[i], _ = io.ReadAll(reads[i])
		})
	}
	pid := 0
	r.waitFor(fmt.Sprintf("the reaper's report that agent-secrets %v ended", args), func() bool {
		if pid == 0 {
			select {
			case pid = <-started:
			default:
			}
		}
		_, exited, exitCode, failure := r.reaped.of(pid)
		if failure != "" {
			r.t.Fatalf("the rig's reaper %s", failure)
		}
		code = exitCode
		return pid != 0 && exited
	})
	reading.Wait()
	return code, string(output[0]), string(output[1])
}

// holdProcess stops pid, a renewer that a reaper of the rig is the parent of (runReaped), and
// waits for that reaper's report of the stop.
func (r *renewalRig) holdProcess(pid int) (release func()) {
	r.t.Helper()
	before, _, _, _ := r.reaped.of(pid)
	release = r.stopProcess(pid)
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

// holdChild stops pid, a process the test started, and waits for its stop as its parent sees it:
// waitid's WNOWAIT leaves the child's status to the goroutine that waits for its end.
func (r *renewalRig) holdChild(pid int) (release func()) {
	r.t.Helper()
	release = r.stopProcess(pid)
	r.waitFor(fmt.Sprintf("process %d to stop", pid), func() bool {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil); err != nil {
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

func (r *renewalRig) stopProcess(pid int) (release func()) {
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
	return release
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
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(string(environ), "\x00"), "HOME="+r.machine.home)
}

func (r *renewalRig) stopRenewers() {
	for _, pid := range r.renewerPIDs() {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	r.waitFor("every renewer of the rig's sign-in to end", func() bool { return len(r.renewerPIDs()) == 0 })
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
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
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

func (r *renewalRig) killRenewerOncePending(requestID string, waiting int) int {
	r.t.Helper()
	r.waitFor("the use command to record request "+requestID+" as pending", func() bool {
		_, err := os.Stat(filepath.Join(r.renewalDir(), "pending", requestID))
		return err == nil
	})
	var holder []int
	r.waitFor("one renewer of the sign-in to hold its lock", func() bool { holder = r.renewerPIDs(); return len(holder) == 1 })
	const why = "a renewer start the use command decided while no renewer held the lock leaves nothing the test can read until it forks its first stage: " +
		"until then the start is the command's own record read, flock try, log open and fork, which leave the renewal directory as an earlier start left it; " +
		"the command is a child process, which synctest.Wait does not reach. Every decision made once a renewer holds the lock finds it held and starts nothing, " +
		"and that holder recorded its pid, which renewerPIDs read, only after it took the lock, so renewerWatch from now, which covers that work up to the fork, " +
		"is past the fork of every start decided before; the first stage and the renewer it starts are then processes renewerProcesses reads until they end"
	testwait.Span(r.t, renewerWatch, why)
	release := r.holdChild(waiting)
	r.waitFor(fmt.Sprintf("every renewer start of the held use command to end, leaving renewer %d alone", holder[0]), func() bool {
		return slices.Equal(r.renewerProcesses(), holder)
	})
	killed, setup := r.killRenewer()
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
	r.waitFor("the enrollment's lease to lapse", func() bool { return !r.enrollmentLive() })
	if log := r.renewerLog(); !strings.Contains(log, want) {
		r.t.Fatalf("the renewer log %q; want the line that says %q", log, want)
	}
}
