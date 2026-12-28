package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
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
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

const renewalLease = 3 * time.Second

const idleLease = 5 * time.Second

const setupLease = time.Hour

const heldGrant = "1h"

const renewalSecretValue = "test-secret-v1"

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
	if _, err := os.Stat(rig.renewalDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the sign-in's renewal directory after plain renew: %v; want it never made, with %v", err, fs.ErrNotExist)
	}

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
			var polls testwait.Stream[string]
			rig := newRenewalRig(t, renewalLease, ciphertest.WithObserver(func(call *http.Request) {
				if call.Method == http.MethodGet && call.URL.Query().Has("wait") {
					if id, ok := strings.CutPrefix(call.URL.Path, "/v1/requests/"); ok {
						polls.Add(id)
					}
				}
			}))
			setup := rig.leaseExpiry()
			var cmd *exec.Cmd
			var stdout, stderr bytes.Buffer
			waited := make(chan struct{})
			ask := func() (requestRow, *exec.Cmd) {
				t.Helper()
				if row.waits {
					cmd = rig.machine.command(rig.useSecret(heldGrant)...)
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					go func() { defer close(waited); _ = cmd.Wait() }()
					t.Cleanup(func() {
						_ = cmd.Process.Kill()
						if _, ended := testwait.Within(waited, testwait.CleanupShare()); !ended {
							t.Errorf("the waiting use command did not exit within %s after it was killed", testwait.CleanupShare())
						}
					})
				} else if code, stdout, stderr := rig.machine.run("request", "TEST_SECRET", "--reason", "check the sign-in renewal", "--ttl", "1m"); code != exitPending {
					t.Fatalf("request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
				}
				pending := testwait.Until(t, "the request to wait for its person", func() (requestRow, bool) {
					requests := rig.requests()
					return firstOr(requests), len(requests) == 1 && requests[0].State == "pending"
				})
				return pending, cmd
			}
			var pending requestRow
			if row.killed {
				pending = rig.killRenewerWhileAUseWaits(setup, ask, &polls)
			} else {
				pending, _ = ask()
				rig.waitRenewed(setup)
				rig.waitLeases(4)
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
			testwait.Receive(t, "the use command to exit after its person approved", waited)
			if code := cmd.ProcessState.ExitCode(); code != 0 || strings.TrimSpace(stdout.String()) != strconv.Itoa(len(renewalSecretValue)) {
				t.Fatalf("the use command: exit %d, stdout %q, stderr %q; want the value once its person approved", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestASignInsRenewerStopsWhenNothingNeedsTheEnrollment(t *testing.T) {
	t.Parallel()
	t.Run("idle", func(t *testing.T) {
		rig := newRenewalRig(t, idleLease)
		rig.grantNow()
		renewer := rig.useAutoSecret()
		rig.waitRenewed(rig.leaseExpiry())
		release := rig.holdReaped(renewer)
		rig.endGrants()
		rig.setEnrollmentLease(rig.enrollmentID, setupLease)
		if code, stdout, stderr := rig.machine.run("self"); code != 0 {
			t.Fatalf("self: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
		}
		used := rig.usedAt()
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
	})
}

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
		if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update enrollments set revoked_at = now() where id = $1`, rig.enrollmentID); err != nil {
			t.Fatal(err)
		}
		rig.requireRenewalEnds("permanently refused by the broker AGENT_SECRETS_URL names: HTTP 401 ENROLLMENT_NOT_LIVE")
	})
}

func TestARenewerFollowsTheEnrollmentTheRecordNames(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
	setup := rig.leaseExpiry()
	rig.grantNow()
	rig.holdGrant()
	renewer := rig.renewerAfter(setup)
	ended, next := rig.enrollmentID, uuid.NewString()
	if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		select $2::text::uuid, kind, 'session-' || $2::text, operator, thumbprint, launcher_credential_id, now() + make_interval(secs => $3) from enrollments where id = $1`,
		ended, next, setupLease.Seconds()); err != nil {
		t.Fatal(err)
	}
	release := rig.holdReaped(renewer)
	rig.rewriteRecord(func(record *cipherclient.SignInRecord) { record.EnrollmentID = next })
	rig.enrollmentID = next
	rig.holdGrant()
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
	if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update enrollments set revoked_at = now() where id = $1`, ended); err != nil {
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

func TestACommandThatCannotKeepTheSignInRenewedSaysSoAndGoesOn(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, renewalLease)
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
	info, err := os.Lstat(rig.renewalDir())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("the renewal path is %v of %d bytes; want the empty file this row wrote, so the command made no renewal directory and started no renewer", info.Mode(), info.Size())
	}
}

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

func TestAStoppedProcessIsReleasedByItsHandle(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"continued", "reaped before release", "reaped before cleanup"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			rig := &renewalRig{t: t}
			start := func() *exec.Cmd {
				t.Helper()
				cmd := exec.Command("sleep", "30")
				cmd.Env = []string{"PATH=/usr/bin:/bin"}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				})
				return cmd
			}
			held, named := start(), start()
			report := func(cmd *exec.Cmd, events int) unix.Siginfo {
				t.Helper()
				var info unix.Siginfo
				var waitErr error
				err := cmd.Process.WithHandle(func(handle uintptr) {
					waitErr = unix.Waitid(unix.P_PIDFD, int(handle), &info, events|unix.WNOWAIT|unix.WNOHANG, nil)
				})
				if err := errors.Join(err, waitErr); err != nil {
					t.Fatalf("read child process %d's state: %v", cmd.Process.Pid, err)
				}
				return info
			}
			if err := named.Process.Signal(unix.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			rig.waitFor("the process named by the numeric pid to stop", func() bool {
				return report(named, unix.WSTOPPED).Code == cldStopped
			})
			assertNamedStopped := func() {
				t.Helper()
				if info := report(named, unix.WCONTINUED); info.Signo != 0 {
					t.Fatalf("process %d, which only the numeric pid names, reported si_code %d after the rig signalled the process its handle holds; want it still stopped and never continued", named.Process.Pid, info.Code)
				}
				if info := report(named, unix.WSTOPPED); info.Code != cldStopped {
					t.Fatalf("process %d, which only the numeric pid names, reports si_signo %d si_code %d; want it still stopped (si_code %d)", named.Process.Pid, info.Signo, info.Code, cldStopped)
				}
			}
			t.Cleanup(assertNamedStopped)
			release := rig.stopProcess(named.Process.Pid, rig.childPIDFD(held.Process))
			rig.waitFor("the process held by its handle to stop", func() bool {
				assertNamedStopped()
				return report(held, unix.WSTOPPED).Code == cldStopped
			})
			if when == "continued" {
				release()
				rig.waitFor("the process held by its handle to continue", func() bool {
					assertNamedStopped()
					return report(held, unix.WCONTINUED).Code == cldContinued
				})
				release()
				return
			}
			if err := held.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			var exited *exec.ExitError
			if err := held.Wait(); !errors.As(err, &exited) || exited.ExitCode() != -1 {
				t.Fatalf("the held process after SIGKILL: %v; want a signal exit", err)
			}
			if when == "reaped before release" {
				release()
				release()
			}
		})
	}
}

func TestARenewerHandleRefusesAProcessItsIdentityCheckRefuses(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "30")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid := cmd.Process.Pid
	var asked []int
	fd, err := renewalPIDFD(pid, func(checked int) bool {
		asked = append(asked, checked)
		return false
	})
	if err == nil {
		_ = unix.Close(fd)
	}
	if !errors.Is(err, unix.ESRCH) || fd != -1 {
		t.Fatalf("renewalPIDFD(%d) when the identity check refuses the process = fd %d, %v; want -1 and ESRCH", pid, fd, err)
	}
	if len(asked) != 1 || asked[0] != pid {
		t.Fatalf("renewalPIDFD(%d) asked the identity check about %v; want only %d", pid, asked, pid)
	}
	fd, err = renewalPIDFD(pid, func(int) bool { return true })
	if err != nil {
		t.Fatalf("renewalPIDFD(%d) when the identity check accepts the process: %v", pid, err)
	}
	_ = unix.Close(fd)
}

func TestAPIDTheReaperReportsStartedAgainIsLiveWithNoExit(t *testing.T) {
	t.Parallel()
	const pid = 4242
	reports := []string{fmt.Sprintf("started %d", pid), fmt.Sprintf("exited %d 3", pid), fmt.Sprintf("started %d", pid)}
	var reaped reapedChildren
	for _, line := range reports {
		reaped.record(line)
	}
	if child, failure := reaped.of(pid), reaped.failed(); child.stops != 0 || child.exited || failure != "" {
		t.Fatalf("after the reports %q the reaper's record of %d = %d stops, exited %v with code %d, failure %q; want the command started second live, with no stop and no exit", reports, pid, child.stops, child.exited, child.code, failure)
	}
	if live := reaped.live(); !slices.Equal(live, []int{pid}) {
		t.Fatalf("after the reports %q the reaper's live processes = %v; want [%d], the command started second", reports, live, pid)
	}
}

func TestTheRigHoldsARenewerThatReusesAnEndedCommandsPID(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	rig := &renewalRig{t: t, executable: os.Args[0], machine: &chainRig{home: home, env: map[string]string{"HOME": home}}, broker: &ciphertest.Rig{Operator: "person@example.com"}}
	standIn, _ := startStandIn(t, home, rig.executable, "renew", "--sign-in")
	pid := standIn.Process.Pid
	renewers := filepath.Join(rig.renewalDir(), renewalRenewersDir)
	if err := os.MkdirAll(renewers, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(renewers, strconv.Itoa(pid)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rig.reaped.record(fmt.Sprintf("started %d", pid))
	rig.reaped.record(fmt.Sprintf("exited %d 3", pid))
	go func() {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WNOWAIT, nil); err == nil && info.Code == cldStopped {
			rig.reaped.record(fmt.Sprintf("stopped %d", pid))
		}
	}()
	if found := rig.oneRenewer(); found != pid {
		t.Fatalf("the rig found renewer %d in its PID file; want the stand-in %d", found, pid)
	}
	rig.holdReaped(pid)
}

func TestTheRigsTeardownKillsARenewerThatOutlivesSIGTERM(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	rig := &renewalRig{t: t, executable: os.Args[0], machine: &chainRig{home: home}}
	standIn, exited := startStandIn(t, home, rig.executable, "renew", "--sign-in")
	if pids := rig.renewerProcesses(); !slices.Equal(pids, []int{standIn.Process.Pid}) {
		t.Fatalf("the rig finds the renewers %v; want the stand-in %d", pids, standIn.Process.Pid)
	}
	if killed, ended := rig.endRenewers(testwait.Poll, testwait.CleanupShare()); !killed || !ended {
		t.Fatalf("the rig's end of a renewer that ignores SIGTERM: killed %v, ended %v; want it killed and ended", killed, ended)
	}
	testwait.Receive(t, "the killed renewer stand-in to exit", exited)
	if status, ok := standIn.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the renewer stand-in ended with %v; want it killed by SIGKILL", standIn.ProcessState)
	}
}

func TestTheRigsTeardownKillsAReapedCommandThatOutlivesItsReaper(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	rig := &renewalRig{t: t, executable: os.Args[0], machine: &chainRig{home: home}}
	standIn, exited := startStandIn(t, home, rig.executable, "self")
	reportsEnded := make(chan struct{})
	close(reportsEnded)
	rig.reapers = []*renewalReaper{{reportsEnded: reportsEnded}}
	rig.reaped.record(fmt.Sprintf("started %d", standIn.Process.Pid))
	if killed, ended := rig.endRenewers(testwait.Poll, testwait.CleanupShare()); !killed || !ended {
		t.Fatalf("the rig's end of a reaped command that ignores SIGTERM after its reaper's reports ended: killed %v, ended %v; want it killed and ended", killed, ended)
	}
	testwait.Receive(t, "the killed command stand-in to exit", exited)
	if status, ok := standIn.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the command stand-in ended with %v; want it killed by SIGKILL", standIn.ProcessState)
	}
}

func startStandIn(t *testing.T, home string, args ...string) (standIn *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	ready, readyWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	standIn = &exec.Cmd{Path: os.Args[0], Args: args, Env: []string{"HOME=" + home, standInVar + "=1"}, Stdout: readyWrite}
	hold, err := standIn.StdinPipe()
	if err != nil {
		readyWrite.Close()
		t.Fatal(err)
	}
	err = standIn.Start()
	readyWrite.Close()
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { defer close(waited); _ = standIn.Wait() }()
	t.Cleanup(func() {
		_ = standIn.Process.Kill()
		_ = hold.Close()
		testwait.ReceiveInCleanup(t, "the stand-in to exit", waited)
	})
	if end, bounded := testwait.GiveUpAt(t); bounded {
		if err := ready.SetReadDeadline(end); err != nil {
			t.Fatal(err)
		}
	}
	if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || line != "ignoring SIGTERM\n" {
		t.Fatalf("the stand-in wrote %q (%v); want it to say that it ignores SIGTERM", line, err)
	}
	return standIn, waited
}
