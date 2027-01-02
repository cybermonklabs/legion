package launcher

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTheLauncherAnswersItsReadinessProbeWhileItRunsAndNoDaemonAnswers(t *testing.T) {
	t.Parallel()
	away, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	daemon := away.Addr().String()
	if err := away.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served, ended := make(chan string, 1), make(chan error, 1)
	cfg := launcherFor(t, Config{
		Connect: "tcp://" + daemon, Token: ownToken("launcher-token"), Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1",
		PrivateDir: shortTempDir(t), Stderr: &lockedBuffer{}, ProbeAddress: "127.0.0.1:0", probeServed: func(address string) { served <- address },
	})
	go func() { ended <- Run(ctx, cfg) }()

	var address string
	select {
	case address = <-served:
	case err := <-ended:
		t.Fatalf("the launcher ended before it served its readiness probe: %v", err)
	case <-time.After(waitBound(t)):
		t.Fatal("the launcher serves no readiness probe")
	}
	client := &http.Client{Timeout: waitBound(t), Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Get("http://" + address + ProbePath)
	if err != nil {
		t.Fatalf("the readiness probe of a launcher that waits for its daemon: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Error(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("the readiness probe of a launcher that waits for its daemon is answered %s, want 200", response.Status)
	}

	cancel()
	select {
	case <-ended:
	case <-time.After(waitBound(t)):
		t.Fatal("the launcher did not end")
	}
	if response, err := client.Get("http://" + address + ProbePath); err == nil {
		_ = response.Body.Close()
		t.Errorf("a launcher that ended still answers its readiness probe with %s", response.Status)
	}
}

type ordersBehindALock struct{ toldOrders }

func (*ordersBehindALock) Taken(ctx context.Context) bool {
	<-ctx.Done()
	return false
}

func TestTheReadinessProbeFailsWhileOneRoleTakesNoOrder(t *testing.T) {
	t.Parallel()
	managers := []*manager{{role: "architect"}, {role: "tester", child: &child{orders: &toldOrders{}}}}
	handler := &probeHandler{bound: 100 * time.Millisecond}
	answers := func(when string, want int) {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, ProbePath, nil))
		if answer.Code != want {
			t.Errorf("%s the readiness probe is answered %d %s, want %d", when, answer.Code, answer.Body, want)
		}
	}
	answers("before the roles are known", http.StatusOK)
	handler.managers.Store(&managers)
	answers("while each role takes orders", http.StatusOK)
	managers[1].mu.Lock()
	answers("while the lock of a role is held", http.StatusServiceUnavailable)
	managers[1].mu.Unlock()
	answers("after the lock of the role came free", http.StatusOK)
	managers[1].child.orders = &ordersBehindALock{}
	answers("while the agent's runner takes no order", http.StatusServiceUnavailable)
}
