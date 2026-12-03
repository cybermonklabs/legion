// packages/envoy/cmd/cipherd/proxy_chain_test.go
// The broker binary on each form of the proxy's chain: an intermediate from a pool (here the
// stand-in of Certificate Authority Service the local stack runs), which it is not ready
// without, and a mounted intermediate with its chain; and what it refuses to start on.
package main

//ci:reads packages/envoy/scripts/lib/ca-policy.jq caPolicyNames runs jq -f ../../scripts/lib/ca-policy.jq for TestABrokerWithADpopBlockIsReadyUnderTheLocalCAPolicy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testProxyPool = "projects/example-project/locations/us-west1/caPools/proxy"

// localProxyEnv is what a broker with a proxy is started with on the local stack, less the
// authority: the database at databaseURL, a port of its own, a fake secret store, which makes it
// a local run, and a profiles file declaring one bound kind.
func localProxyEnv(t *testing.T, databaseURL string) []string {
	t.Helper()
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"kinds": [{"name": "deel", "hosts": ["api.deel.com"], "ways": ["swap"]}], "profiles": []}`),
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"KUBERNETES_SERVICE_HOST=",
	}
}

// healthz answers GET /healthz at addr: its status and body.
func healthz(t *testing.T, addr string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET http://%s/healthz: %v", addr, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func caStandService(t *testing.T, options proxyrulestest.CAOptions) (*proxyrulestest.CAStand, *proxyrulestest.Service) {
	t.Helper()
	stand, err := proxyrulestest.NewCAStand(options)
	if err != nil {
		t.Fatal(err)
	}
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	service.AnswerWith(stand.Answer)
	return stand, service
}

// intermediateRetryOffset is how far TestABrokerOnAPoolIsNotReadyUntilItHoldsAnIntermediate moves
// the broker's clock once its pool answers: past the longest wait of the retry's backoff
// (intermediateRetryMax, 5 minutes), so whichever wait the retry is in ends at once, and days
// short of the moment the broker renews the intermediate it then takes (IntermediateRenewBefore,
// 2 days before its end).
const intermediateRetryOffset = time.Hour

// TestABrokerOnAPoolIsNotReadyUntilItHoldsAnIntermediate: a broker whose settings name a pool
// serves, and answers 503 NO_INTERMEDIATE while the service fails every request, logging each
// failure; once the service answers it logs its intermediate, with the names of its bound host,
// and is ready. The stand-in is sent no credential. The retry's backoff waits seconds on the
// broker's clock, so the broker and the stand run on a clock file, which the row moves on once
// the service answers: the retry then asks at once rather than at the end of its real wait.
func TestABrokerOnAPoolIsNotReadyUntilItHoldsAnIntermediate(t *testing.T) {
	t.Parallel()
	clockFile, clock, setOffset := offsetClock(t)
	stand, service := caStandService(t, proxyrulestest.CAOptions{Now: clock.Now})
	stand.Fail(true)
	broker := startBroker(t, brokerOptions{Env: append(localProxyEnv(t, storetest.URL(t)),
		"BROKER_PROXY_CA_POOL="+testProxyPool,
		"BROKER_PROXY_TEST_CA_URL="+service.URL(),
		"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE="+clockFile,
	)})
	broker.AwaitRecord(t, "proxy intermediate request failed", map[string]any{"pool": testProxyPool})
	if status, body := healthz(t, broker.Addr); status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"NO_INTERMEDIATE"`) {
		t.Fatalf("GET /healthz while the pool fails = %d %s; want 503 NO_INTERMEDIATE", status, body)
	}
	stand.Fail(false)
	setOffset(intermediateRetryOffset)
	line := broker.AwaitRecord(t, "proxy intermediate", map[string]any{"names": "api.deel.com"})
	issued := stand.Issued()
	if len(issued) != 1 || line["serial"] != issued[0].SerialNumber.Text(16) {
		t.Fatalf("the broker logged %v; want the serial of the one certificate the stand issued", line)
	}
	testwait.Until(t, "GET /healthz to answer 200 once the broker holds its intermediate", func() (string, bool) {
		status, body := healthz(t, broker.Addr)
		return body, status == http.StatusOK
	})
	for _, seen := range service.Requests() {
		if got := seen.Header.Get("Authorization"); got != "" {
			t.Fatalf("the stand-in was sent the credential %q; want none", got[:min(len(got), 12)])
		}
	}
}

// caPolicyNames is the names scripts/lib/ca-policy.jq gives the profiles file at path: the policy
// dev-airlock.sh and proxy-chain-check.sh apply to the ca stand before a broker starts on the file.
func caPolicyNames(t *testing.T, path string) []string {
	t.Helper()
	filter := filepath.Join("..", "..", "scripts", "lib", "ca-policy.jq")
	out, err := exec.Command("jq", "-c", "-f", filter, path).Output()
	if err != nil {
		t.Fatalf("jq -c -f %s %s: %v", filter, path, err)
	}
	var policy struct {
		Names []string `json:"names"`
	}
	if err := json.Unmarshal(out, &policy); err != nil {
		t.Fatalf("%s answered %q, no policy: %v", filter, out, err)
	}
	return policy.Names
}

// TestABrokerWithADpopBlockIsReadyUnderTheLocalCAPolicy: for a profiles file of a kind and a dpop
// block, the ca stand's policy scripts/lib/ca-policy.jq gives names both hosts, which boundHosts
// asks the intermediate to permit, so the broker takes the stand's answer, logs an intermediate of
// both names and is ready. Control: under a policy of the kind's hosts alone, the policy a filter
// that read no dpop block gave, the broker refuses every answer and answers 503 NO_INTERMEDIATE.
func TestABrokerWithADpopBlockIsReadyUnderTheLocalCAPolicy(t *testing.T) {
	t.Parallel()
	profiles := profilesFile(t, withKinds(mintedProfiles(`"dispatch.test"`, []string{"RESULTS_TOKEN"}),
		`[{"name": "deel", "hosts": ["api.deel.com"], "ways": ["swap"]}]`))
	names := caPolicyNames(t, profiles)
	if !slices.Equal(names, []string{"api.deel.com", "dispatch.test"}) {
		t.Fatalf("ca-policy.jq names %v for a kind of api.deel.com and a dpop block of dispatch.test; want both", names)
	}
	start := func(t *testing.T, policy []string) *brokerProcess {
		t.Helper()
		_, service := caStandService(t, proxyrulestest.CAOptions{Names: policy})
		return startBroker(t, brokerOptions{Env: append(localProxyEnv(t, storetest.URL(t)),
			"BROKER_PROFILES_FILE="+profiles,
			mintedDestination,
			"BROKER_PROXY_CA_POOL="+testProxyPool,
			"BROKER_PROXY_TEST_CA_URL="+service.URL(),
		)})
	}
	t.Run("the policy ca-policy.jq gives", func(t *testing.T) {
		broker := start(t, names)
		broker.AwaitRecord(t, "proxy intermediate", map[string]any{"names": "api.deel.com dispatch.test"})
		testwait.Until(t, "GET /healthz to answer 200 once the broker holds its intermediate", func() (string, bool) {
			status, body := healthz(t, broker.Addr)
			return body, status == http.StatusOK
		})
	})
	t.Run("control: the kind's hosts alone", func(t *testing.T) {
		broker := start(t, []string{"api.deel.com"})
		broker.AwaitRecord(t, "proxy intermediate request failed", map[string]any{"pool": testProxyPool})
		if status, body := healthz(t, broker.Addr); status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"NO_INTERMEDIATE"`) {
			t.Fatalf("GET /healthz under a policy without the dpop block's host = %d %s; want 503 NO_INTERMEDIATE", status, body)
		}
		if strings.Contains(broker.Log(), `"message":"proxy intermediate",`) {
			t.Fatalf("the broker took an intermediate that does not permit the dpop block's host:\n%s", broker.Log())
		}
	})
}

// TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft: the broker binary, on a pool that answers
// 3-day intermediates and on the clock BROKER_PROXY_TEST_CLOCK_OFFSET_FILE moves, records that it
// will ask for the next intermediate at the moment 2 days of its first remain, a day after the
// first's start and not halfway through its life. Once its clock passes that moment it takes the
// next, whose start, which the stand dates by the broker's clock at the request, says it asked no
// sooner, and it records the moment it will renew that one in turn.
func TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft(t *testing.T) {
	t.Parallel()
	rig := startRenewalRig(t)
	if life := rig.first.NotAfter.Sub(rig.first.NotBefore); life != 3*24*time.Hour {
		t.Fatalf("the stand answered an intermediate of %v; want 3 days", life)
	}
	t.Logf("first intermediate %s, %s to %s; 2 days remain from %s, %v after its start",
		rig.first.SerialNumber.Text(16), rig.first.NotBefore.UTC().Format(time.RFC3339), rig.first.NotAfter.UTC().Format(time.RFC3339),
		rig.due.UTC().Format(time.RFC3339), rig.due.Sub(rig.first.NotBefore))

	// What would make the broker renew is the moment its renewal loop waits for, and the broker
	// records that moment, with the serial of the intermediate it holds, before it waits. A broker
	// that would renew while 2 days and a minute remain records a moment a minute before due and
	// fails here. That renewsWhenDue can refuse is not assumed: the control's broker, whose margin
	// is 49 hours, records a moment an hour before due, and renewsWhenDue must answer no for it
	// (TestTheRenewalMomentCheckFailsOnABrokerThatRenewsEarly).
	if at := renewalAt(t, rig.broker, rig.first); !renewsWhenDue(at, rig.due) {
		t.Errorf("the broker records that it will ask for the next intermediate after %s at %s; want %s, the moment 2 days of it remain",
			rig.first.SerialNumber.Text(16), at.UTC().Format(time.RFC3339Nano), rig.due.UTC().Format(time.RFC3339Nano))
	}

	// A minute past due, the broker takes its next intermediate. The stand issues from this clock
	// proxyrulestest.CABackdate (5 minutes) before its own reading of it at the request, so the
	// certificate's start is the record of when the broker asked, and a renewal made once 2 days
	// remained starts no earlier than due-5m (renewedOnceDue). The control's broker renews with its
	// clock an hour short of due, and renewedOnceDue must answer no for its certificate.
	rig.setOffset(time.Until(rig.due.Add(time.Minute)))
	var second *x509.Certificate
	testwait.Until(t, "the broker to take its next intermediate once 2 days remain", func() (string, bool) {
		issued := rig.stand.Issued()
		if len(issued) > 1 {
			second = issued[1]
		}
		return fmt.Sprint(len(issued)), second != nil
	})
	rig.broker.AwaitRecord(t, "proxy intermediate", map[string]any{"serial": second.SerialNumber.Text(16)})
	t.Logf("clock at %s, a minute after: next intermediate %s, %s to %s",
		rig.clock.Now().UTC().Format(time.RFC3339), second.SerialNumber.Text(16),
		second.NotBefore.UTC().Format(time.RFC3339), second.NotAfter.UTC().Format(time.RFC3339))
	if ok, earliest := renewedOnceDue(second, rig.due); !ok {
		t.Errorf("the next intermediate starts %s, before %s: the broker renewed before 2 days remained, not once they did",
			second.NotBefore.UTC().Format(time.RFC3339), earliest.UTC().Format(time.RFC3339))
	}
	if got := len(rig.stand.Issued()); got != 2 {
		t.Errorf("the stand has issued %d intermediates; want the first and its renewal", got)
	}
	// The loop goes on: what it waits for next is the moment 2 days of the second remain.
	if next, due := renewalAt(t, rig.broker, second), second.NotAfter.Add(-2*24*time.Hour); !renewsWhenDue(next, due) {
		t.Errorf("the broker records that it will ask for the next intermediate after %s at %s; want %s, the moment 2 days of it remain",
			second.SerialNumber.Text(16), next.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano))
	}
	requireHealthy(t, rig.broker.Addr)
}

// renewalRig is a broker on a pool that answers 3-day intermediates, on the clock
// BROKER_PROXY_TEST_CLOCK_OFFSET_FILE moves, once it holds its first intermediate: the stand that
// answers it, which issues from that clock too, the broker, that clock and setOffset, which moves
// it, the first intermediate, and due, the moment 2 days of it remain.
type renewalRig struct {
	stand     *proxyrulestest.CAStand
	broker    *brokerProcess
	clock     *proxy.OffsetFileClock
	setOffset func(time.Duration)
	first     *x509.Certificate
	due       time.Time
}

// offsetClock is a clock file a broker reads its clock from (BROKER_PROXY_TEST_CLOCK_OFFSET_FILE),
// holding no offset yet, the clock a stand reads from the same file, and setOffset, which moves
// both by writing the file whole.
func offsetClock(t *testing.T) (clockFile string, clock *proxy.OffsetFileClock, setOffset func(time.Duration)) {
	t.Helper()
	clockFile = filepath.Join(t.TempDir(), "clock-offset")
	setOffset = func(offset time.Duration) {
		t.Helper()
		writeWhole(t, clockFile, offset.String()+"\n")
	}
	setOffset(0)
	clock, err := proxy.NewOffsetFileClock(clockFile)
	if err != nil {
		t.Fatal(err)
	}
	return clockFile, clock, setOffset
}

// startRenewalRig starts a renewalRig's broker, with env after its own settings, and waits for its
// first intermediate and the broker's line of it.
// TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft and its control both start from it, so
// the control's broker differs from the test's by env alone.
func startRenewalRig(t *testing.T, env ...string) renewalRig {
	t.Helper()
	clockFile, clock, setOffset := offsetClock(t)
	stand, service := caStandService(t, proxyrulestest.CAOptions{Now: clock.Now, MaxLifetime: 3 * 24 * time.Hour})
	broker := startBroker(t, brokerOptions{Env: append(append(localProxyEnv(t, storetest.URL(t)),
		"BROKER_PROXY_CA_POOL="+testProxyPool,
		"BROKER_PROXY_TEST_CA_URL="+service.URL(),
		"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE="+clockFile,
	), env...)})
	var first *x509.Certificate
	testwait.Until(t, "the broker's first intermediate", func() (string, bool) {
		issued := stand.Issued()
		if len(issued) > 0 {
			first = issued[0]
		}
		return fmt.Sprint(len(issued)), first != nil
	})
	broker.AwaitRecord(t, "proxy intermediate", map[string]any{"serial": first.SerialNumber.Text(16)})
	return renewalRig{
		stand:     stand,
		broker:    broker,
		clock:     clock,
		setOffset: setOffset,
		first:     first,
		due:       first.NotAfter.Add(-2 * 24 * time.Hour),
	}
}

// renewalAt waits for the broker's "proxy intermediate renewal" line of held, the intermediate it
// holds, and answers the moment the line names: the moment the broker's renewal loop waits for
// before it asks for the next intermediate.
func renewalAt(t *testing.T, broker *brokerProcess, held *x509.Certificate) time.Time {
	t.Helper()
	record := broker.AwaitRecord(t, "proxy intermediate renewal", map[string]any{"serial": held.SerialNumber.Text(16)})
	text, _ := record["at"].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the broker's renewal line of %s names no moment: %v", held.SerialNumber.Text(16), record)
	}
	return at
}

// renewsWhenDue is whether at, the moment a broker records that it will ask for the next
// intermediate (renewalAt), is due, the moment 2 days of the one it holds remain: a broker that
// would renew early records an earlier moment, and one that would renew late a later one. It is a
// predicate and takes no *testing.T, so the test that must pass it and the control that must fail
// it read the moment by the same code.
func renewsWhenDue(at, due time.Time) bool {
	return at.Equal(due)
}

// renewedOnceDue is whether renewed was issued once the renewal was due, and the floor it reads
// by. The ca stand issues proxyrulestest.CABackdate (5 minutes) before its reading, at the
// request, of the test's clock, which is the broker's, so a renewal made at due or later starts no
// earlier than due-5m, and one made an hour early, as the control's is, starts about an hour
// before that. It is a predicate and takes no *testing.T, so the test that must pass it and the
// control that must fail it read the same floor by the same code.
func renewedOnceDue(renewed *x509.Certificate, due time.Time) (ok bool, earliest time.Time) {
	earliest = due.Add(-proxyrulestest.CABackdate)
	return !renewed.NotBefore.Before(earliest), earliest
}

// TestTheRenewalMomentCheckFailsOnABrokerThatRenewsEarly is the control of
// TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft: a broker whose renewal margin is 49 hours
// (BROKER_PROXY_TEST_RENEWAL_MARGIN) records that it will renew an hour before the due moment, and
// renews once its clock reaches the moment it recorded. It proves that both checks that test reads
// by can refuse: renewsWhenDue answers no for the moment this broker records, and renewedOnceDue
// answers no for the certificate it takes. That certificate starts at the recorded moment plus the
// real time the renewal took, less the 5-minute backdate, so renewedOnceDue refuses it unless the
// renewal took an hour or more; an hour is past the test binary's -timeout (20m in the unit step
// of .github/workflows/ci-job-envoy-go.yaml), where testwait.Until gives up first, so no verdict
// rests on how long the renewal took.
func TestTheRenewalMomentCheckFailsOnABrokerThatRenewsEarly(t *testing.T) {
	t.Parallel()
	rig := startRenewalRig(t, "BROKER_PROXY_TEST_RENEWAL_MARGIN=49h")
	at := renewalAt(t, rig.broker, rig.first)
	if renewsWhenDue(at, rig.due) {
		t.Errorf("renewsWhenDue answers yes for %s, the moment a broker an hour early records against a due moment of %s: the record check in TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft cannot fail",
			at.UTC().Format(time.RFC3339Nano), rig.due.UTC().Format(time.RFC3339Nano))
	}

	rig.setOffset(time.Until(at))
	var second *x509.Certificate
	testwait.Until(t, "the early broker to renew once its clock reaches the moment it recorded", func() (string, bool) {
		issued := rig.stand.Issued()
		if len(issued) > 1 {
			second = issued[1]
		}
		return fmt.Sprint(len(issued)), second != nil
	})
	t.Logf("the early broker renewed at a clock of %s: next intermediate %s to %s",
		rig.clock.Now().UTC().Format(time.RFC3339),
		second.NotBefore.UTC().Format(time.RFC3339), second.NotAfter.UTC().Format(time.RFC3339))
	if ok, earliest := renewedOnceDue(second, rig.due); ok {
		t.Errorf("renewedOnceDue answers yes for a renewal made an hour early, which starts at %s against a floor of %s: the check in TestABrokerRenewsAThreeDayIntermediateWithTwoDaysLeft cannot fail",
			second.NotBefore.UTC().Format(time.RFC3339), earliest.UTC().Format(time.RFC3339))
	}
}

// TestABrokerStartsOnAMountedIntermediateAndItsChain is the local half of k21's control: a
// broker whose mounted pair is an intermediate and its chain to its root starts, ready, and logs
// that intermediate.
func TestABrokerStartsOnAMountedIntermediateAndItsChain(t *testing.T) {
	t.Parallel()
	certFile, keyFile, intermediate := mountedIntermediate(t, []string{"api.deel.com"})
	broker := startBroker(t, brokerOptions{Env: append(localProxyEnv(t, storetest.URL(t)),
		"BROKER_AIRLOCK_CA_CERT_FILE="+certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
	)})
	broker.AwaitRecord(t, "proxy intermediate", map[string]any{"serial": intermediate.SerialNumber.Text(16), "self_signed": false})
	requireHealthy(t, broker.Addr)
}

// TestMainRefusesAProxyChainItCannotStartOn: an intermediate whose name constraints leave out
// the bound host, and a clock file that holds no duration, each refuse the start naming what is
// wrong. The database is unreachable, so each refusal is made before the broker reaches it.
func TestMainRefusesAProxyChainItCannotStartOn(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	const unreachable = "postgres://nonexistent-host-this-test-must-never-reach/db"
	elsewhereCert, elsewhereKey, _ := mountedIntermediate(t, []string{"elsewhere.example"})
	boundCert, boundKey, _ := mountedIntermediate(t, []string{"api.deel.com"})
	for _, row := range []struct {
		name string
		env  []string
		want []string
	}{
		{"a mounted chain that signs nothing for the bound host", []string{
			"BROKER_AIRLOCK_CA_CERT_FILE=" + elsewhereCert, "BROKER_AIRLOCK_CA_KEY_FILE=" + elsewhereKey,
		}, []string{"BROKER_AIRLOCK_CA_CERT_FILE", "api.deel.com"}},
		{"a clock file with no duration", []string{
			"BROKER_AIRLOCK_CA_CERT_FILE=" + boundCert, "BROKER_AIRLOCK_CA_KEY_FILE=" + boundKey,
			"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE=" + writeTempFile(t, "clock-offset", []byte("two days\n")),
		}, []string{"BROKER_PROXY_TEST_CLOCK_OFFSET_FILE", "no duration"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := runRefusedBroker(t, binary, append(localProxyEnv(t, unreachable), row.env...)...)
			for _, want := range row.want {
				if !strings.Contains(out, want) {
					t.Fatalf("the broker refused, but its output does not name %q: %s", want, out)
				}
			}
		})
	}
}

// TestEveryProxyBlocksHostIsBound: the hosts every intermediate must permit exactly are those of
// every kind and inline dpop binding, each once, in the profiles file's order.
func TestEveryProxyBlocksHostIsBound(t *testing.T) {
	t.Parallel()
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{
			{Name: "deel", Hosts: []string{"api.deel.com", "*.deel.com"}},
			{Name: "other", Hosts: []string{"api.deel.com"}},
		},
		Names: []proxyrules.Binding{{Name: "WORKER_TOKEN", Inline: &proxyrules.Kind{Name: "dpop", Hosts: []string{"dispatch.internal.example"}}}},
	}
	want := []string{"api.deel.com", "*.deel.com", "dispatch.internal.example"}
	if got := boundHosts(rules); !slices.Equal(got, want) {
		t.Errorf("boundHosts = %v; want %v", got, want)
	}
}

// TestTheReleaseRootsFileHoldsRootsAlone: a file of two authorities is read in order; one that
// cannot be read, holds nothing, holds a key - which would otherwise ride in every release - or a
// certificate that is no authority is refused, naming the setting.
func TestTheReleaseRootsFileHoldsRootsAlone(t *testing.T) {
	t.Parallel()
	first, second := testAuthority(t, "today's authority"), testAuthority(t, "the new root")
	roots, err := readProxyReleaseRoots(writeTempFile(t, "roots.pem", slices.Concat(first.CertificatePEM(), second.CertificatePEM())))
	if err != nil || len(roots) != 2 || roots[0].Subject.CommonName != "today's authority" || roots[1].Subject.CommonName != "the new root" {
		t.Fatalf("readProxyReleaseRoots of two roots = %d roots, %v; want both, in order", len(roots), err)
	}
	if roots, err := readProxyReleaseRoots(""); roots != nil || err != nil {
		t.Fatalf("readProxyReleaseRoots of no path = %v, %v; want none", roots, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	_, leafPEM, err := first.Leaf([]string{"leaf.example"})
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"a path that cannot be read":         filepath.Join(t.TempDir(), "absent.pem"),
		"a file with no certificate":         writeTempFile(t, "empty.pem", []byte("no PEM here\n")),
		"a key beside a root":                writeTempFile(t, "key.pem", slices.Concat(first.CertificatePEM(), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))),
		"a certificate that is no authority": writeTempFile(t, "leaf.pem", leafPEM),
	} {
		if _, err := readProxyReleaseRoots(path); err == nil || !strings.Contains(err.Error(), "BROKER_PROXY_RELEASE_ROOTS_FILE") {
			t.Errorf("%s: readProxyReleaseRoots = %v; want a refusal naming the setting", name, err)
		}
	}
}

// testAuthority is a self-signed test authority whose common name is name.
func testAuthority(t *testing.T, name string) *proxyrulestest.Authority {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority(name)
	if err != nil {
		t.Fatal(err)
	}
	return authority
}

// mountedIntermediate writes an intermediate of path length 0 for names, signed by a root of
// its own, as the pair a deployment mounts: the certificate file holds the intermediate and then
// the root, the key file the intermediate's key.
func mountedIntermediate(t *testing.T, names []string) (certFile, keyFile string, intermediate *x509.Certificate) {
	t.Helper()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mounted test root"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(4242), Subject: pkix.Name{CommonName: "mounted test intermediate"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7*24*time.Hour - time.Hour),
		BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign,
		ExtKeyUsage:         []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		PermittedDNSDomains: names, PermittedDNSDomainsCritical: true,
		ExcludedIPRanges: []*net.IPNet{{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)}, {IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, root, &key.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	if intermediate, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})...)
	return writeTempFile(t, "chain.crt", chain), writeTempFile(t, "chain.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})), intermediate
}
