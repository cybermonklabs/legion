//go:build hubruletest

package catchup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// inPackageHubRuleChild marks this test binary run again as the child of
// TestTheInPackageTestServiceSetsItsHubRule.
const inPackageHubRuleChild = "CATCHUP_TEST_IN_PACKAGE_HUB_RULE_CHILD"

// noHistory is a ProfileHistory that reads no session's history: New requires one, and this test
// reads none.
type noHistory struct{}

func (noHistory) ReadProfile(context.Context, string) (ProfileReading, error) {
	return ProfileReading{}, errors.New("no session's history is read in this test")
}

// The in-package constructor of a test's service (newTestService) sets its hub rule through the
// gate's seam: in a child of this test binary whose own hub rule refuses every test server (a hold
// that names catch-up and fan-out on a patched build no test server announces), the hub check of
// a service newTestService makes passes a connection to an in-process server, and that of a
// service New makes with no gate, which takes the hub's own rule, refuses it.
func TestTheInPackageTestServiceSetsItsHubRule(t *testing.T) {
	if os.Getenv(inPackageHubRuleChild) == "" {
		const rule = `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4","GitCommit":"0000000"}]}`
		child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
		child.Env = append(os.Environ(), inPackageHubRuleChild+"=1", natsversion.TestHubRuleEnv+"="+rule)
		out, err := child.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("the child under %s=%s failed (%v):\n%s", natsversion.TestHubRuleEnv, rule, err, out)
		}
		return
	}
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect to the in-process server: %v", err)
	}
	t.Cleanup(client.Close)
	settings := Values{
		NATSURLs: []string{url}, Identity: "catchup-test", NATSTokenFile: "token",
		HealthPort: 8080, ContextCap: 2, ReadBound: time.Minute, MaxQueueAge: time.Minute,
		ResponseThreshold: time.Hour, DrainLimit: 45 * time.Second, LandingWait: time.Second,
		FollowsRate: 40,
		RequestTime: 40 * time.Second,
	}
	for _, row := range []struct {
		name   string
		make   func(cfg Config) (*Service, error)
		passes bool
	}{
		{"newTestService", func(cfg Config) (*Service, error) { return newTestService(t, cfg) }, true},
		{"control_hub_rule", New, false},
	} {
		service, err := row.make(Config{Settings: settings, ProfileHistory: noHistory{}})
		if err != nil {
			t.Fatalf("%s: make the service: %v", row.name, err)
		}
		err = service.hubGate(natsversion.ServiceCatchUp, client.Connection).Serving(testwait.Context(t))
		if (err == nil) != row.passes {
			t.Errorf("%s: the service's hub check of an in-process server answers %v, want it to pass: %t", row.name, err, row.passes)
		}
	}
}
