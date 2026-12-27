package catchuptest

import (
	"net"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary)
	cmd.Env = Environ(t, cluster, append(extra, catchup.HealthPortSetting+"="+strconv.Itoa(port))...)
	process := cmdtest.Start(t, "envoy-catchup", cmd)
	process.WaitForOutput(t, `"msg":"catch-up started"`)
	for _, identity := range identities {
		subject, err := listenerwire.CatchupDispatchUnfollowSubject(identity)
		if err != nil {
			t.Fatal(err)
		}
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
	return &Program{Cluster: cluster, Process: process}
}
