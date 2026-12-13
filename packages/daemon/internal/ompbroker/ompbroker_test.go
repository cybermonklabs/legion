package ompbroker

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// brokerScript stands in for Oh My Pi's broker: its command line carries BrokerArg, and it starts
// each service with exactly that service's environment, printing its pid. A service prefixed
// "ignore-term " ignores SIGTERM, which it installs before it execs sleep.
const brokerScript = `for service in "$@"; do
	case "$service" in
	"ignore-term "*) env -i ${service#ignore-term } PATH="$PATH" sh -c "trap '' TERM; exec sleep 600" & ;;
	*) env -i $service PATH="$PATH" sleep 600 & ;;
	esac
	echo $!
done
wait`

// startBroker runs the stand-in in a process group of its own, so no signal a case or End sends
// to a service's group can reach the test binary's.
func startBroker(t *testing.T, services ...string) []int {
	t.Helper()
	broker := exec.Command("/bin/sh", append([]string{"-c", brokerScript, BrokerArg}, services...)...)
	broker.Env = []string{"PATH=" + os.Getenv("PATH")}
	broker.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := broker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-broker.Process.Pid, syscall.SIGKILL)
		_ = broker.Wait()
	})
	var pids []int
	scanner := bufio.NewScanner(out)
	for len(pids) < len(services) && scanner.Scan() {
		pid, err := strconv.Atoi(strings.TrimSpace(scanner.Text()))
		if err != nil {
			t.Fatalf("the stand-in broker printed %q", scanner.Text())
		}
		pids = append(pids, pid)
	}
	if len(pids) != len(services) {
		t.Fatalf("the stand-in broker started %d services, want %d", len(pids), len(services))
	}
	for _, pid := range pids {
		awaitSleeping(t, pid)
	}
	return pids
}

func awaitSleeping(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(pollInterval) {
		if comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm")); err == nil && strings.TrimSpace(string(comm)) == "sleep" {
			return
		}
	}
	t.Fatalf("service %d never execed sleep", pid)
}

func service(bootTokenFile, role string, generation int) string {
	return fmt.Sprintf("LEGION_BOOT_TOKEN_FILE=%s LEGION_ROLE=%s LEGION_GENERATION=%d", bootTokenFile, role, generation)
}

func awaitEnded(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(pollInterval) {
		if !alive(pid) {
			return
		}
	}
	t.Fatalf("service %d still runs", pid)
}

// A numbered agent that now runs another role is named by its own boot-token file, whose path
// carries its token; LEGION_ROLE names the role it runs, not its slot. Only its services up to the
// original generation end: a newer generation's, an unrelated sibling's and a process no broker
// started stay.
func TestEndIdentifiesANumberedReroledClaimByItsBootTokenFile(t *testing.T) {
	t.Parallel()
	secrets := filepath.Join(t.TempDir(), "secrets")
	numbered := filepath.Join(secrets, "legion-acme-ACME-1-implementer-2")
	sibling := filepath.Join(secrets, "legion-acme-ACME-1-implementer")
	pids := startBroker(t, service(numbered, "reviewer", 7), service(numbered, "reviewer", 8), service(sibling, "implementer", 7))
	original, newer, unrelated := pids[0], pids[1], pids[2]
	orphan := exec.Command("sleep", "600")
	orphan.Env = append(strings.Fields(service(numbered, "reviewer", 7)), "PATH="+os.Getenv("PATH"))
	orphan.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orphan.Process.Kill(); _ = orphan.Wait() })

	ended, err := End(Claim{BootTokenFile: numbered, Through: 7}, time.Second)
	if err != nil || len(ended) != 1 || ended[0].Pid != original || ended[0].Generation != 7 || ended[0].Killed {
		t.Fatalf("End = %+v, %v; want only the original generation's service %d, ended by SIGTERM", ended, err, original)
	}
	awaitEnded(t, original)
	for name, pid := range map[string]int{"the newer generation's": newer, "the sibling's": unrelated, "a process no broker started": orphan.Process.Pid} {
		if !alive(pid) {
			t.Errorf("End ended %s process %d", name, pid)
		}
	}
}

// A service that does not end on SIGTERM is killed once the grace is spent.
func TestEndKillsAServiceThatOutlivesItsGrace(t *testing.T) {
	t.Parallel()
	boot := filepath.Join(t.TempDir(), "legion-acme-ACME-1-tester")
	pid := startBroker(t, "ignore-term "+service(boot, "tester", 1))[0]
	ended, err := End(Claim{BootTokenFile: boot, Through: 1}, 50*time.Millisecond)
	if err != nil || len(ended) != 1 || !ended[0].Killed {
		t.Fatalf("End = %+v, %v; want service %d killed", ended, err, pid)
	}
	awaitEnded(t, pid)
}

func TestEndRefusesAClaimItCannotName(t *testing.T) {
	t.Parallel()
	for _, c := range []Claim{{}, {BootTokenFile: "/state/secrets/claim"}, {Through: 1}} {
		if _, err := End(c, time.Second); err == nil {
			t.Errorf("End(%+v) succeeded", c)
		}
	}
}
