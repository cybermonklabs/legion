package catchuptest

import (
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
// When another process takes that port first, it starts the program again on a new one (testport.RetryAddressInUse).
func StartProcess(t testing.TB, binary string, environ []string) *cmdtest.Process {
	t.Helper()
	process, err := startProcessOn(t, binary, environ, freePort)
	if err != nil {
		t.Fatal(err)
	}
	return process
}

func startProcessOn(t testing.TB, binary string, environ []string, port func(testing.TB) int) (*cmdtest.Process, error) {
	t.Helper()
	var process *cmdtest.Process
	err := testport.RetryAddressInUse(func() error {
		cmd := exec.Command(binary)
		cmd.Env = append(slices.Clip(environ), catchup.HealthPortSetting+"="+strconv.Itoa(port(t)))
		process = cmdtest.Start(t, "envoy-catchup", cmd)
		started := testwait.UntilChanged(t, "envoy-catchup to start or to end", func() (bool, bool, <-chan struct{}) {
			output, changed := process.Output.Snapshot()
			if strings.Contains(output, `"msg":"catch-up started"`) {
				return true, true, nil
			}
			select {
			case <-process.Exited:
				return strings.Contains(process.Output.String(), `"msg":"catch-up started"`), true, nil
			default:
				return false, false, changed
			}
		})
		if !started {
			return fmt.Errorf("envoy-catchup ended before it started, logging:\n%s", process.Output.String())
		}
		return nil
	})
	return process, err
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
