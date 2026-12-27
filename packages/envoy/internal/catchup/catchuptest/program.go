package catchuptest

import (
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	programStarted  = `"msg":"catch-up started"`
	programLostPort = `"msg":"catch-up health listen failed"`
	programStarts   = 4
)

// Program is a catch-up process and the in-process NATS cluster it serves.
type Program struct {
	Cluster *testnats.CatchupCluster
	Process *cmdtest.Process
}

// StartProgram starts binary on a new cluster and waits until its Dispatch endpoints are subscribed.
func StartProgram(t testing.TB, binary string, identities []string, sessions []testnats.SessionContext, extra ...string) *Program {
	t.Helper()
	cluster := StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond, DispatchIdentities: identities, SessionContexts: sessions})
	CreateStores(t, cluster)
	FanoutOwned(t, cluster)
	process := StartProcess(t, binary, Environ(t, cluster, extra...))
	for _, identity := range identities {
		subject, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
		if err != nil {
			t.Fatal(err)
		}
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
	return &Program{Cluster: cluster, Process: process}
}

// StartProcess starts binary under environ, on a free health port it adds, and waits until the program logs its start.
// When another process takes that port first, it starts the program again on a new one, and it tries no other failure again.
func StartProcess(t testing.TB, binary string, environ []string) *cmdtest.Process {
	t.Helper()
	return startProcessOn(t, binary, environ, freePort)
}

func startProcessOn(t testing.TB, binary string, environ []string, port func(testing.TB) int) *cmdtest.Process {
	t.Helper()
	for left := programStarts - 1; ; left-- {
		cmd := exec.Command(binary)
		cmd.Env = append(slices.Clip(environ), catchup.HealthPortSetting+"="+strconv.Itoa(port(t)))
		process := cmdtest.Start(t, "envoy-catchup", cmd)
		if left == 0 || !lostItsPort(t, process) {
			process.WaitForOutput(t, programStarted)
			return process
		}
	}
}

func lostItsPort(t testing.TB, process *cmdtest.Process) bool {
	t.Helper()
	return testwait.UntilChanged(t, "envoy-catchup to start or to end", func() (bool, bool, <-chan struct{}) {
		output, changed := process.Output.Snapshot()
		if strings.Contains(output, programStarted) {
			return false, true, nil
		}
		select {
		case <-process.Exited:
			output = process.Output.String()
			return strings.Contains(output, programLostPort) && strings.Contains(output, syscall.EADDRINUSE.Error()), true, nil
		default:
			return false, false, changed
		}
	})
}

func freePort(t testing.TB) int {
	t.Helper()
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}
