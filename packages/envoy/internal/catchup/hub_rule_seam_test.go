//go:build hubruletest

package catchup_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

// hubRuleChild marks this test binary run again as hubRuleOfAChild's child.
const hubRuleChild = "CATCHUP_TEST_HUB_RULE_CHILD"

// refusingHubRule is a hub rule a release may carry under which the hub's own rule refuses every
// test server: a hold that names catch-up and fan-out on one patched build, at a commit no test
// server announces.
const refusingHubRule = `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4","GitCommit":"0000000"}]}`

// underRefusingRule reports whether this process is the child that runs t under refusingHubRule.
// In the test binary that go test runs, it runs t again in a child process of the binary with
// ENVOY_TEST_HUB_RULE set to refusingHubRule, which a build with the tag hubruletest takes as the
// hub's own rule at its start, fails t unless the child passes, and answers false.
func underRefusingRule(t *testing.T) bool {
	t.Helper()
	if os.Getenv(hubRuleChild) != "" {
		return true
	}
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
	child.Env = append(os.Environ(), hubRuleChild+"=1", natsversion.TestHubRuleEnv+"="+refusingHubRule)
	out, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("the child under %s=%s failed (%v):\n%s", natsversion.TestHubRuleEnv, refusingHubRule, err, out)
	}
	return false
}

// readyz is the status the service's /readyz answers.
func readyz(service *catchup.Service) int {
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return recorder.Code
}

// startPassing starts service on cluster and fails t unless its hub check passes: /readyz answers
// 200 once the start's facts hold and every serving cause holds, which Start may report after it
// returns (waitAtStart), and which a refusing hub check never gives. It then waits until every
// member holds the interest of each of its endpoints. A service whose check refuses never adds them,
// so the wait starts only once the check has passed.
func startPassing(t *testing.T, cluster *testnats.CatchupCluster, service *catchup.Service) {
	t.Helper()
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatalf("start the catch-up service: %v", err)
	}
	testwait.Until(t, "the replica's /readyz to answer 200 after its start, which a refusing hub check never gives", func() (int, bool) {
		code := readyz(service)
		return code, code == http.StatusOK
	})
	for _, subject := range catchuptest.EndpointSubjects() {
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}

// requireServesAStoredRead fails t unless service, started on cluster on the slot clock run, covers
// its rate slots once run steps it (catchuptest.Cover), reports ready on /readyz and answers a
// stored read of a context of session sid.
func requireServesAStoredRead(t *testing.T, cluster *testnats.CatchupCluster, service *catchup.Service, run *catchuptest.RunClock, sid string) {
	t.Helper()
	catchuptest.Cover(t, cluster, service, run)
	if code := readyz(service); code != http.StatusOK {
		t.Errorf("the serving replica's /readyz answers %d, want 200", code)
	}
	ctx, err := native.ContextID(sid, native.NewContextAuthority("person", false, []string{catchuptest.CopyProject}, "", 0))
	if err != nil {
		t.Fatalf("the context id: %v", err)
	}
	conn := cluster.Connect(t, 0, cluster.Session(t, sid, ctx))
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), sid, ctx)
	if err != nil {
		t.Fatalf("the stored read's subject: %v", err)
	}
	request := listenerwire.CatchupStoredReadRequest{RequestID: id.New(), Subject: "notifications.agent." + catchuptest.CopyProject + "." + sid, Since: time.Now(), Max: 1}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		t.Fatalf("encode the stored read: %v", err)
	}
	msg, err := conn.RequestWithContext(testwait.Context(t), subject, body)
	if err != nil {
		t.Fatalf("the stored read was not answered: %v", err)
	}
	var answer listenerwire.CatchupStoredReadAnswer
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.RequestID != request.RequestID {
		t.Errorf("the stored read was answered %q (%v), want an answer to %s", msg.Data, err, request.RequestID)
	}
}

// Every path that runs catch-up's code in this process sets its hub rule through the gate's seam
// (catchup.Config.HubGate): in a child of this test binary whose own hub rule refuses every test
// server (refusingHubRule), a service of catchuptest.NewWith, which New, Start and StartWith make
// theirs through, and one catchup.New makes with catchuptest.HubGate, each serve, ready on /readyz
// and answering a stored read; a service whose HubGate is nil, which takes the hub's own rule,
// refuses, not ready on /readyz.
func TestEveryInProcessCatchupPathSetsItsHubRule(t *testing.T) {
	if !underRefusingRule(t) {
		return
	}
	const sid = "ses_hub_rule_seam"
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: time.Minute, SessionIDs: []string{sid}})
	catchuptest.CreateStores(t, cluster)
	t.Run("catchuptest", func(t *testing.T) {
		run := catchuptest.NewRunClock()
		service := catchuptest.NewWith(t, cluster, func(c *catchup.Config) { catchup.SetSlotHooks(c, catchup.SlotHooks{Clock: run.Clock(1)}) })
		startPassing(t, cluster, service)
		requireServesAStoredRead(t, cluster, service, run, sid)
	})
	t.Run("catchup_new", func(t *testing.T) {
		values, err := catchup.ReadSettings(catchuptest.Environ(t, cluster))
		if err != nil {
			t.Fatalf("the catch-up settings for the cluster: %v", err)
		}
		config := catchup.Config{
			Settings: values, ProfileHistory: catchuptest.NewHistories(), Step: catchuptest.StepOn{}, Ownership: catchuptest.Owned{},
			HubGate: catchuptest.HubGate(t),
		}
		run := catchuptest.NewRunClock()
		catchup.SetSlotHooks(&config, catchup.SlotHooks{Clock: run.Clock(1)})
		service, err := catchup.New(config)
		if err != nil {
			t.Fatalf("make the catch-up service: %v", err)
		}
		t.Cleanup(func() {
			if err := service.Stop(testwait.Context(t)); err != nil {
				t.Errorf("stop the catch-up service: %v", err)
			}
		})
		startPassing(t, cluster, service)
		requireServesAStoredRead(t, cluster, service, run, sid)
	})
	t.Run("control_hub_rule", func(t *testing.T) {
		service := catchuptest.NewWith(t, cluster, func(c *catchup.Config) { c.HubGate = nil })
		if err := service.Start(testnats.Context(t)); err != nil {
			t.Fatalf("start the catch-up service: %v", err)
		}
		if code := readyz(service); code != http.StatusServiceUnavailable {
			t.Errorf("a service under the hub's own rule, which refuses every test server, answers /readyz %d, want 503", code)
		}
	})
}
