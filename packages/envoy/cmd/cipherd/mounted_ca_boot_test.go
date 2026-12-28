// The REAL compiled broker, started on a mounted proxy certificate over a database it has
// converted. A mounted certificate is the one a pod cannot renew while it runs, so what it names is
// read once, at the start, against three sets of hosts: those of the profiles file, which it must
// name; those of the policy store's live kinds, which it may leave out; and those a conversion of
// this database once wrote, which it may name and nothing binds. No other test covers the start:
// the end-to-end rig builds its own proxy.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// fileHost is bound by keptKind, a kind of the profiles file, through keptName, a stored token
	// behind it: a host every certificate of these tests must name, so each pod runs its proxy
	// whatever the policy store binds.
	fileHost  = "api.kept.test"
	keptKind  = "kept"
	keptName  = "KEPT_TOKEN"
	keptValue = "the-kept-stand-token"
	// widerHost is in none of the three sets: no file kind, no stored kind and no conversion names it.
	widerHost = "wider.example"
)

// mountedDeployment is storedKind, converted, with keptName and its host beside the App: the
// profiles file of every later start declares keptKind, and the stand-in service kept answers
// fileHost.
type mountedDeployment struct {
	*storedKind
	kept *proxyrulestest.Service
}

func convertForMounted(t *testing.T) *mountedDeployment {
	t.Helper()
	s := convertStoredKind(t)
	// Its own loopback address, since the test resolve setting gives each address one port
	// (config.parseAirlockTestResolve), and the lifecycle service holds 127.0.0.1. One authority over
	// both services keeps the upstream trust file as it is.
	kept, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Addr: "127.0.0.2:0", Hosts: []string{fileHost}, Authority: s.upstream.Authority()})
	if err != nil {
		t.Fatalf("start the service %s answers: %v", fileHost, err)
	}
	t.Cleanup(kept.Close)

	// The token joins the store after the conversion, since the file it converted under declares no
	// kind for it.
	app := policytest.TypeSecret("AIRLOCK_APP", ada, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	app.Tags[policy.TagGitHubOwners] = decisionAccount
	token := memory.Secret{Name: testSecretsPrefix + "kept-token", Value: keptValue,
		Tags: map[string]string{"owner": ada, "tier": policy.TierAgent, policy.TagProxy: keptKind}}
	secrets, err := json.Marshal(map[string][]memory.Secret{"secrets": {app, token}})
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, settingValue(t, s.settings, "BROKER_MEMORY_SECRETS_FILE"), string(secrets))

	s.settings = append(withoutSettings(s.settings, "BROKER_AIRLOCK_TEST_RESOLVE", "BROKER_AIRLOCK_TEST_DIAL_ALLOW"),
		"BROKER_AIRLOCK_TEST_RESOLVE="+lifecycleHost+"="+s.upstream.Addr()+" "+fileHost+"="+kept.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+lifecycleHost+":443 "+fileHost+":443")
	return &mountedDeployment{storedKind: s, kept: kept}
}

// settingValue is the value env gives name, which the test fails without.
func settingValue(t *testing.T, env []string, name string) string {
	t.Helper()
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	t.Fatalf("the settings give no %s", name)
	return ""
}

// keptFile is the profiles file of every start after the conversion, at generation: keptKind and
// no entry, so the converted profile is served from its row alone.
func keptFile(t *testing.T, generation int64) string {
	t.Helper()
	return "BROKER_PROFILES_FILE=" + profilesFile(t, atGeneration(t, `{"kinds": [{"name": "`+keptKind+`", "hosts": ["`+fileHost+`"], `+
		`"headers": ["authorization"], "ways": ["swap"]}], "profiles": []}`, generation))
}

// mountedProxy are the proxy's settings on the mounted pair certFile and keyFile.
func mountedProxy(certFile, keyFile string) []string {
	return []string{
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
	}
}

// startOn starts a broker over the deployment whose proxy signs with a mounted intermediate that
// names names, on keptFile at generation, the one the deployment's head is at (raise), and answers it
// and the intermediate once the broker logs that it signs with it.
func (d *mountedDeployment) startOn(names []string, generation int64) (*airlockRereadRig, *x509.Certificate) {
	d.t.Helper()
	certFile, keyFile, intermediate := mountedIntermediate(d.t, names)
	r := d.start(append(mountedProxy(certFile, keyFile), keptFile(d.t, generation))...)
	r.certFile = certFile
	r.broker.AwaitRecord(d.t, "proxy intermediate", map[string]any{"serial": intermediate.SerialNumber.Text(16), "self_signed": false})
	if r.proxyAddr == "" {
		d.t.Fatalf("the broker on a certificate of %v runs no airlock proxy", names)
	}
	return r, intermediate
}

// proxyClient reaches r's proxy under the grant whose proxy password is password, and trusts only
// the chain r's proxy signs with.
func proxyClient(t *testing.T, r *airlockRereadRig, password string) *http.Client {
	t.Helper()
	anchor := x509.NewCertPool()
	certificate, err := os.ReadFile(r.certFile)
	if err != nil {
		t.Fatal(err)
	}
	if !anchor.AppendCertsFromPEM(certificate) {
		t.Fatalf("the proxy's chain did not parse: %s", r.certFile)
	}
	proxyURL, err := url.Parse("http://agent:" + password + "@" + r.proxyAddr)
	if err != nil {
		t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: anchor, MinVersion: tls.VersionTLS12},
	}}
}

// proxiedGet sends GET https://host+path through client with held as its bearer, and answers the
// status and body, or the error where no answer came.
func proxiedGet(t *testing.T, client *http.Client, host, path, held string) (int, string, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+held)
	answer, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	return answer.StatusCode, string(body), err
}

// requireKeptWorks requires that a new grant of keptName on r reads fileHost through r's proxy, the
// stand-in receiving the stored token in the placeholder's place, and answers the grant's proxy
// password and placeholder. It is what shows r's proxy terminates a host its certificate names.
func (d *mountedDeployment) requireKeptWorks(r *airlockRereadRig, when string) (password, held string) {
	d.t.Helper()
	granted := r.api.ask(r.pod, keptName)
	if granted.GrantID == nil {
		d.t.Fatalf("the request for %s %s is answered %s; want a grant at once", keptName, when, granted.State)
	}
	password, slots := airlockOf(r.api, r.pod, *granted.GrantID)
	held = slots[requests.SlotValue]
	if password == "" || held == "" {
		d.t.Fatalf("the release of %s %s carries no proxy password or no value placeholder", keptName, when)
	}
	sent := len(d.kept.Requests())
	status, body, err := proxiedGet(d.t, proxyClient(d.t, r, password), fileHost, "/v1/read", held)
	carried := d.kept.Requests()[sent:]
	if err != nil || status != http.StatusOK || len(carried) != 1 || carried[0].Header.Get("Authorization") != "Bearer "+keptValue {
		d.t.Fatalf("GET /v1/read of %s %s = %d %q (%v), reaching it %d times; want its 200 from one call carrying the stored token",
			fileHost, when, status, body, err, len(carried))
	}
	return password, held
}

// grantLive reports whether grantID is neither revoked nor past its expiry in the shared store.
func grantLive(t *testing.T, d *mountedDeployment, grantID string) bool {
	t.Helper()
	var live bool
	if err := d.db.QueryRow(testwait.Context(t),
		`select revoked_at is null and expires_at > now() from grants where id = $1`, grantID).Scan(&live); err != nil {
		t.Fatalf("read grant %s: %v", grantID, err)
	}
	return live
}

// headRevision is the newest revision of the policy store.
func headRevision(t *testing.T, d *mountedDeployment) int64 {
	t.Helper()
	var head int64
	if err := d.db.QueryRow(testwait.Context(t), `select coalesce(max(revision), 0) from policy_revisions`).Scan(&head); err != nil {
		t.Fatalf("read the policy store's head: %v", err)
	}
	return head
}

// TestARemovedHostLetsThePodStartAndGetsNothing: the converted profile's row is removed, so no live
// kind binds its host, while the pod's mounted certificate still names it, as one issued before the
// removal does. The pod starts, since a conversion of this database wrote that host. The host then
// gets nothing: a request for the removed profile is refused with no grant, the grant from before
// releases nothing, and a CONNECT to the host under another grant reaches the proxy and is given no
// leaf of the proxy's and no route to the service. The same CONNECT to the host the file binds is
// served, so the proxy is live for a host something binds.
//
// Its control is the source mutant cipherd-mounted-converted-hosts-unread, under which the pod
// refuses to start.
func TestARemovedHostLetsThePodStartAndGetsNothing(t *testing.T) {
	t.Parallel()
	d := convertForMounted(t)
	// A revision past the conversion's, so the row can be removed at it.
	d.raise(keptFile(t, 2))
	head := headRevision(t, d)
	ctx := testwait.Context(t)
	removed, err := d.db.Exec(ctx, `update cedar_profiles set removed_revision = $2 where name = $1 and removed_revision is null`, storedKindProfile, head)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("remove the row of %s at revision %d: %v (%d rows); want the one live row", storedKindProfile, head, err, removed.RowsAffected())
	}
	if _, err := d.db.Exec(ctx, `update cedar_policies set removed_revision = $2 where removed_revision is null and text like '%Profile::"' || $1 || '"%'`,
		storedKindProfile, head); err != nil {
		t.Fatalf("remove the policies naming %s: %v", storedKindProfile, err)
	}

	d.raise(keptFile(t, 3))
	r, intermediate := d.startOn([]string{lifecycleHost, fileHost}, 3)
	password, held := d.requireKeptWorks(r, "on the certificate that still names the removed host")
	sent := len(d.upstream.Requests())

	asked, next := r.api.askRaw(r.pod, storedKindProfile)
	var reply requestReply
	if asked == http.StatusOK && (json.Unmarshal(next, &reply) != nil || reply.GrantID != nil) {
		t.Errorf("a request for the removed %s = %d, state %q; want no grant", storedKindProfile, asked, reply.State)
	}
	released, before := r.api.signed(r.pod, "/v1/grants/"+d.grantID+"/values", nil)
	if released < http.StatusBadRequest {
		t.Errorf("the release of the grant from before the removal = %d; want it refused", released)
	}
	status, body, err := proxiedGet(t, proxyClient(t, r, password), lifecycleHost, "/v1/read", held)
	if err == nil {
		t.Errorf("GET /v1/read of %s through the proxy = %d %q: the proxy terminated TLS for a host nothing binds, so it signed a leaf for it", lifecycleHost, status, body)
	}
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) && unknown.Cert != nil && unknown.Cert.Issuer.CommonName == intermediate.Subject.CommonName {
		t.Errorf("the proxy presented a leaf for %s issued by its own intermediate", lifecycleHost)
	}
	if carried := len(d.upstream.Requests()) - sent; carried != 0 {
		t.Errorf("the service of %s was reached %d times after the removal; want no route to it", lifecycleHost, carried)
	}
	d.requireNoToken(map[string]string{"the request's answer": string(next), "the release's answer": string(before), "the proxy's answer": body})
}

// TestAWiderCertificateIsStillRefusedAfterAConversion: on a converted database, a mounted
// certificate that names the bound hosts and one more, which no file kind, no stored kind and no
// conversion names, stops the start with today's message, before anything is served. The same
// deployment starts on a certificate of the bound hosts alone and serves both, so the refusal is of
// the one name.
//
// Its control is the source mutant cipherd-mounted-any-name-approved, under which the pod starts.
func TestAWiderCertificateIsStillRefusedAfterAConversion(t *testing.T) {
	t.Parallel()
	d := convertForMounted(t)
	d.raise(keptFile(t, 2))
	binary := buildBroker(t)
	widerCert, widerKey, _ := mountedIntermediate(t, []string{lifecycleHost, fileHost, widerHost})
	out := runRefusedBroker(t, binary, append(append(slices.Clone(d.settings), mountedProxy(widerCert, widerKey)...), d.profiles)...)
	for _, want := range []string{"BROKER_AIRLOCK_CA_CERT_FILE", "want exactly the bound hosts' names", widerHost} {
		if !strings.Contains(out, want) {
			t.Errorf("the broker on a certificate that also names %s refused to start, and its output does not name %q", widerHost, want)
		}
	}
	d.requireNoToken(map[string]string{"the refused broker's output": out})

	r, _ := d.startOn([]string{lifecycleHost, fileHost}, 2)
	d.requireLimitedRead(r, "on a certificate of the bound hosts alone")
	d.requireKeptWorks(r, "on a certificate of the bound hosts alone")
}

// TestMixedReplicasServeAGrantWhereTheCertificateNamesItsHost: two pods over one database, one on a
// certificate that names the stored kind's host and one on a certificate that names only the file's.
// Both start. The narrow pod serves the profile behind that host to nobody (proxy-host-unsigned): it
// refuses the grant's release and a new request, says so in one line at its start, and still serves
// the file's host. The grant stays live in the shared store, and the wide pod then serves the same
// grant through its proxy. The narrow pod commits no revision over the wide one.
//
// Its control is the source mutant cipherd-mounted-unsigned-host-served, under which the narrow pod
// releases the grant.
func TestMixedReplicasServeAGrantWhereTheCertificateNamesItsHost(t *testing.T) {
	t.Parallel()
	d := convertForMounted(t)
	d.raise(keptFile(t, 2))
	wide, _ := d.startOn([]string{lifecycleHost, fileHost}, 2)
	if lines := recordsWith(wide.broker.Log(), unsignedHostsMessage, nil); len(lines) != 0 {
		t.Fatalf("the pod whose certificate names every bound host logged %v", lines)
	}
	head := headRevision(t, d)

	narrow, _ := d.startOn([]string{fileHost}, 2)
	if lines := recordsWith(narrow.broker.Log(), unsignedHostsMessage, map[string]any{"hosts": lifecycleHost}); len(lines) != 1 {
		t.Errorf("the narrow pod logged %d %q lines naming %s; want one", len(lines), unsignedHostsMessage, lifecycleHost)
	}
	if lines := recordsWith(narrow.broker.Log(), policy.RefusedMessage,
		map[string]any{"name": "profile:" + storedKindProfile, "reason": policy.ReasonProxyHostUnsigned}); len(lines) == 0 {
		t.Errorf("the narrow pod logged no refusal of %s for %s", storedKindProfile, policy.ReasonProxyHostUnsigned)
	}
	released, held := narrow.api.signed(narrow.pod, "/v1/grants/"+d.grantID+"/values", nil)
	if released == http.StatusOK {
		t.Errorf("the narrow pod released the grant of %s, whose host its certificate does not name", storedKindProfile)
	}
	asked, next := narrow.api.askRaw(narrow.pod, storedKindProfile)
	if asked != http.StatusForbidden || !strings.Contains(string(next), `"PROFILE_REFUSED"`) || !strings.Contains(string(next), policy.ReasonProxyHostUnsigned) {
		t.Errorf("a new request on the narrow pod = %d; want 403 PROFILE_REFUSED for %s", asked, policy.ReasonProxyHostUnsigned)
	}
	d.requireNoToken(map[string]string{"the narrow release's answer": string(held), "the narrow request's answer": string(next)})
	d.requireKeptWorks(narrow, "on the narrow pod")

	if !grantLive(t, d, d.grantID) {
		t.Fatalf("the grant of %s is no longer live once the narrow pod refused its release; another pod serves it", storedKindProfile)
	}
	password, slots := airlockOf(wide.api, wide.pod, d.grantID)
	placeholder := slots[requests.GitHubSlot(decisionAccount)]
	if password == "" || placeholder == "" {
		t.Fatalf("the wide pod releases the grant with no proxy password or no %s slot", requests.GitHubSlot(decisionAccount))
	}
	sent := len(d.upstream.Requests())
	answer, body := namedCall(t, proxied{grantID: d.grantID, placeholder: placeholder, client: proxyClient(t, wide, password)}, lifecycleHost, "/v1/read")
	carried := d.upstream.Requests()[sent:]
	if answer.StatusCode != http.StatusOK || len(carried) != 1 || !strings.HasPrefix(carried[0].Header.Get("Authorization"), "Bearer "+standToken) {
		t.Fatalf("GET /v1/read through the wide pod under the same grant = %d %q, reaching the service %d times; want its 200 under a minted token",
			answer.StatusCode, body, len(carried))
	}
	if now := headRevision(t, d); now != head {
		t.Errorf("the policy store's head moved from %d to %d while the narrow pod ran; the pods hold one revision", head, now)
	}
}
