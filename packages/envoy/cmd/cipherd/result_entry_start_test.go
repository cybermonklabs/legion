package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const otherResultsHost = "evil.ci-results.test"

func withoutSettings(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); !slices.Contains(names, name) {
			out = append(out, entry)
		}
	}
	return out
}

func resultsProfilesBinding(hosts string, extra ...string) string {
	profiles := append([]string{`{"name": "DISPATCH_RESULTS_TOKEN", "proxy": {"hosts": [` + hosts + `], "headers": ["Authorization"],
	"allow": [{"method": "POST", "pathPrefix": "/api/v1/projects/"}], "kind": "dpop"}}`}, extra...)
	return `{"profiles": [` + strings.Join(profiles, ", ") + `]}`
}

// If this test fails because it is brittle, delete it.
func TestABrokerWithNoResultEntriesHoldsTheResultsEntryToTheDestinationsOneHost(t *testing.T) {
	t.Parallel()
	e := newResultsEnvironment(t)
	evil, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Addr: "127.0.0.2:0", Hosts: []string{otherResultsHost}, Authority: e.dispatch.service.Authority()})
	if err != nil {
		t.Fatalf("start the stand-in of %s: %v", otherResultsHost, err)
	}
	t.Cleanup(evil.Close)
	evil.AnswerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"stored":true}`)
		return true
	})
	routing := []string{
		"BROKER_AIRLOCK_TEST_RESOLVE=" + resultsBoundHost + "=" + e.dispatch.service.Addr() + " " + otherResultsHost + "=" + evil.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + resultsBoundHost + ":443 " + otherResultsHost + ":443",
	}
	a := e.start(t)
	g := e.grant(t, a, "7")
	binary := buildBroker(t)
	base := append(withoutSettings(e.env, "BROKER_PROFILES_FILE", "BROKER_AIRLOCK_TEST_RESOLVE", "BROKER_AIRLOCK_TEST_DIAL_ALLOW",
		"BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_PROXY_PRIVATE_UPSTREAM"), routing...)
	otherUpstream := "BROKER_PROXY_PRIVATE_UPSTREAM=" + otherResultsHost + "=https://" + otherResultsHost
	secondDPoP := `{"name": "OTHER_TOKEN", "proxy": {"hosts": ["` + otherResultsHost + `"], "headers": ["Authorization"], "allow": [{"method": "POST", "pathPrefix": "/api/"}], "kind": "dpop"}}`
	for _, c := range []struct {
		name, profiles, profile, says string
		upstream                      []string
	}{
		{"a wildcard profile", resultsProfilesBinding(`"*.ci-results.test"`), "DISPATCH_RESULTS_TOKEN", "one exact host", []string{resultsUpstream}},
		{"a two-host profile", resultsProfilesBinding(`"` + resultsBoundHost + `", "` + otherResultsHost + `"`), "DISPATCH_RESULTS_TOKEN", "one exact host", []string{resultsUpstream}},
		{"no private destination", resultsProfilesBinding(`"` + resultsBoundHost + `"`), "DISPATCH_RESULTS_TOKEN", "BROKER_PROXY_PRIVATE_UPSTREAM is unset", nil},
		{"a destination of another host", resultsProfilesBinding(`"` + resultsBoundHost + `"`), "DISPATCH_RESULTS_TOKEN", "which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names", []string{otherUpstream}},
		{"a second dpop profile of a host no destination names", resultsProfilesBinding(`"`+resultsBoundHost+`"`, secondDPoP), "OTHER_TOKEN", "binds " + otherResultsHost + ", which no entry of BROKER_PROXY_PRIVATE_UPSTREAM names", []string{resultsUpstream}},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := append(append(append([]string{}, base...), "BROKER_PROFILES_FILE="+profilesFile(t, c.profiles)), c.upstream...)
			out := refusedWithin(t, binary, append([]string{metricsListenEnv}, env...))
			if !strings.Contains(out, c.profile) || !strings.Contains(out, c.says) {
				t.Fatalf("B with %s was refused, but its output does not name %s and %q: %s", c.name, c.profile, c.says, out)
			}
			if strings.Contains(out, "BROKER_EXCHANGE_RESULT_WORKFLOWS") {
				t.Errorf("B's refusal names BROKER_EXCHANGE_RESULT_WORKFLOWS, which it was not given: %s", out)
			}
			if !strings.Contains(out, "BROKER_PROFILES_FILE") || strings.Contains(out, "BROKER_AIRLOCK_RULES_FILE") {
				t.Errorf("B's refusal does not name BROKER_PROFILES_FILE, whose proxy blocks are the rules, or names the removed BROKER_AIRLOCK_RULES_FILE: %s", out)
			}
			if seen := evil.Requests(); len(seen) != 0 {
				t.Fatalf("the stand-in of %s received %d request(s); want none", otherResultsHost, len(seen))
			}
		})
	}

	env := append(append([]string{}, base...), "BROKER_PROFILES_FILE="+profilesFile(t, resultsProfiles), resultsUpstream)
	served, giveUp := brokerGivingUp(t)
	process := startBroker(t, brokerOptions{Binary: served, Env: append(env, giveUp)})
	thumbprint, _ := process.AwaitRecord(t, dpopKeyLine, nil)["thumbprint"].(string)
	b := &resultsBroker{brokerProcess: process, proxyAddr: airlockProxyAddr(t, process), thumbprint: thumbprint}
	before := len(e.dispatch.service.Requests())
	answer, body := g.write(t, g.client(t, b))
	if answer.StatusCode != http.StatusCreated || len(e.dispatch.service.Requests()) != before+1 {
		t.Fatalf("control: A's placeholder through B answered %d %q and Dispatch's stand-in received %d request(s); want 201 and one", answer.StatusCode, body, len(e.dispatch.service.Requests())-before)
	}
	if seen := evil.Requests(); len(seen) != 0 {
		t.Fatalf("control: the stand-in of %s received %d request(s); want none", otherResultsHost, len(seen))
	}
}

func refusedWithin(t *testing.T, binary string, env []string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = append(append(append(os.Environ(), productionEnv(t, env)...), noAWSEnv(t)...), env...)
	out, err := cmd.CombinedOutput()
	switch {
	case ctx.Err() != nil:
		t.Fatalf("the broker started and ran for a minute; want a refusal at start: %s", out)
	case err == nil:
		t.Fatalf("the broker exited 0; want a refusal at start: %s", out)
	case strings.Contains(string(out), "broker listening"):
		t.Fatalf(`the broker logged "broker listening" before it exited: %s`, out)
	}
	return string(out)
}
