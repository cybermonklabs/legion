//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	separateApp  = "SEPARATE_APP"
	separateOpen = "SEPARATE_OPEN"
	separateNew  = "SEPARATE_NEW"
	separateKept = "SEPARATE_KEPT"
)

// TestAWithdrawalAtOneBrokerEndsTheUseAtAnother: two processes of the compiled broker serve one
// database at one address. The first start converts the deployment's GitHub App. The App's owner
// removes every policy that permits the use of a profile, on the page of one broker, and the other
// broker has read nothing of it. At each of the two a live grant of the profile, which nothing has
// asked for since, is then used once more: the request is answered 407 GRANT_NOT_LIVE inside its
// connection, nothing of it is forwarded, and the grant is ended. A further CONNECT with the grant is
// refused with the same words. A grant of another profile, which the change leaves alone, is served
// there right after. The audit holds who removed the policies, and the request, the release and the end
// of each refused grant; a record of each request that such a grant was allowed holds the policies that
// allowed it.
//
// There are two changes, each followed by one kind of connection:
//  1. a change at the first broker, then a request on the connection that each grant has open: at the
//     first broker, and then at the second, which is behind the change;
//  2. a change at the second broker, then a request on a new connection of each grant: at the first
//     broker, which is behind the change, and then at the second.
//
// Afterwards the second broker stops and starts again, and on a new connection to it the grant it refused
// last is still refused and the one it served is still served.
//
// TestAnAccessChangeHoldsAtBothBrokers (internal/cipher/e2e) holds the refusal at both brokers, on both
// kinds of connection, after a change at one of them, with both in the test's own process. Here each
// broker is a process, so one learns of the other's change from the database alone.
func TestAWithdrawalAtOneBrokerEndsTheUseAtAnother(t *testing.T) {
	t.Parallel()
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{decisionAPIHost}})
	if err != nil {
		t.Fatalf("start the service the proxy forwards to: %v", err)
	}
	t.Cleanup(upstream.Close)
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	appValue, appKey := lifecycleAppValue(t)
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{decisionAccount: 7},
		Repositories:   map[string][]string{decisionAccount: {"widgets"}},
		AppKey:         appKey,
		DistinctTokens: true,
	}).Answer)

	profile := func(name string) string {
		return `{"name": "` + name + `", "source": "` + separateApp + `",
			"github": {"accounts": ["` + decisionAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
	}
	kinds := rereadKinds(t, []string{decisionAPIHost}, `[{"method": "GET", "pathPrefix": "/v1/"}]`)
	f := newFleet(t, buildBroker(t), []fleetSecret{{
		name: separateApp, owner: ada, tier: policy.TierAgent, value: appValue,
		tags: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: decisionAccount, policy.TagProxy: rereadKind},
	}}, append(airlockEnv(t),
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.PolicyStore(policytest.KindsFileOf(kinds, profile(separateOpen), profile(separateNew), profile(separateKept)), separateApp)),
		gateOwnerTableEnv(t, map[string]string{separateApp: ada}),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL(),
		"BROKER_AIRLOCK_TEST_GITHUB_API_HOST="+decisionAPIHost,
		"BROKER_AIRLOCK_TEST_RESOLVE="+decisionAPIHost+"="+upstream.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+decisionAPIHost+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+writeTempFile(t, "service-ca.pem", upstream.Authority().CertificatePEM()))...)

	first := f.start(t)
	first.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	second := f.start(t)
	converted := f.head(t).revision
	adopted(t, second, converted)
	testwait.Until(t, "both brokers to be recorded", func() (int, bool) {
		recorded := f.count(t, `select count(*) from policy_replicas`)
		return recorded, recorded == 2
	})
	binary, err := os.ReadFile(f.binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the first broker is process %d and the second is process %d of %s, sha256 %x",
		first.Cmd.Process.Pid, second.Cmd.Process.Pid, f.binary, sha256.Sum256(binary))

	brokers := []struct {
		name string
		*fleetProcess
	}{{"the first broker", first}, {"the second broker", second}}
	// held is a grant of one session, which one broker has carried a call of.
	type held struct {
		proxied
		password string
	}
	// call sends one request under g to a broker, on the connection that g has open there or on a new
	// one, and answers how many requests reached the service.
	call := func(what string, at int, g *held, open bool, path string) (answer *http.Response, body string, reached int) {
		t.Helper()
		if !open {
			g.client = clientAt(t, f, brokers[at].fleetProcess, g.password)
		}
		sent := len(upstream.Requests())
		answer, body = namedCall(t, g.proxied, decisionAPIHost, path)
		if reused := g.client.Transport.(*seenTransport).reused; reused != open {
			t.Fatalf("%s at %s went on a connection that was open before it: %t; want %t", what, brokers[at].name, reused, open)
		}
		return answer, body, len(upstream.Requests()) - sent
	}
	carried := func(what string, at int, g *held, open bool, path string) {
		t.Helper()
		answer, body, reached := call(what, at, g, open, path)
		if answer.StatusCode != http.StatusOK || answer.Header.Get("Cipher-Proxy-Forwarded") != "true" || reached != 1 {
			t.Fatalf("%s at %s = %d, Cipher-Proxy-Forwarded %q (%s), and reached the service %d times; want 200, true and once",
				what, brokers[at].name, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Forwarded"), body, reached)
		}
	}
	refused := func(what string, at int, answer *http.Response, reached int) {
		t.Helper()
		code, forwarded := answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded")
		if answer.StatusCode != http.StatusProxyAuthRequired || code != "GRANT_NOT_LIVE" || forwarded != "false" || reached != 0 {
			t.Fatalf("%s at %s = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, and reached the service %d times; want 407, GRANT_NOT_LIVE, false and never",
				what, brokers[at].name, answer.StatusCode, code, forwarded, reached)
		}
	}
	refusedAnew := func(what string, at int, g *held) {
		t.Helper()
		sent := len(upstream.Requests())
		answer := refusedConnect(t, airlockProxyAddr(t, brokers[at].brokerProcess), decisionAPIHost, g.password)
		refused(what, at, answer, len(upstream.Requests())-sent)
	}
	login, sessions := f.login(t, second, ada), 0
	hold := func(at int, name string) *held {
		t.Helper()
		sessions++
		broker := brokers[at]
		owner := login.session(t, broker.fleetProcess, "separate-brokers-"+strconv.Itoa(sessions))
		g := &held{}
		g.grantID = broker.ask(t, owner, name, nil).granted(t, "the owner's request for "+name)
		released := broker.release(t, owner, g.grantID)
		if released.Status != http.StatusOK || released.Airlock == nil {
			t.Fatalf("the release of %s = %d, code %q; want 200 with an airlock", name, released.Status, released.Code)
		}
		g.placeholder, g.password = released.Airlock.Names[name].Slots[requests.GitHubSlot(decisionAccount)], released.Airlock.ProxyPassword
		if g.placeholder == "" || g.password == "" {
			t.Fatalf("the release of %s carries no proxy password or no slot for %s", name, decisionAccount)
		}
		carried("the first call of a grant of "+name, at, g, false, "/v1/before")
		return g
	}

	kept := []*held{hold(0, separateKept), hold(1, separateKept)}
	var ended *held // the last grant that the second broker refused
	for _, change := range []struct {
		profile string
		at      int  // the broker whose page takes the change
		open    bool // the calls after it go on the connection that the grant has open
		on      string
	}{
		{separateOpen, 0, true, "on the connection the grant has open"},
		{separateNew, 1, false, "on a new connection"},
	} {
		measured, before := []*held{hold(0, change.profile), hold(1, change.profile)}, f.head(t).revision
		removePolicies(t, f, brokers[change.at].fleetProcess, "converted/"+separateApp+"/use/"+change.profile+"/")
		head := f.head(t).revision
		if head <= before {
			t.Fatalf("the owner's change at %s left the head at revision %d; want one past %d", brokers[change.at].name, head, before)
		}
		for at, broker := range brokers {
			grant := measured[at]
			if served := gauge(t, broker.fleetProcess, "broker_policy_revision"); at != change.at && served != float64(before) {
				t.Fatalf("%s serves revision %v before the call; this test rests on it being behind the change, at %d", broker.name, served, before)
			}
			if live := f.count(t, `select count(*) from grants where id=$1 and revoked_at is null`, grant.grantID); live != 1 {
				t.Fatal("the change itself ended the grant; this test rests on the grant being live when the call comes")
			}
			first := "the first call after the change at " + brokers[change.at].name + ", " + change.on + ","
			answer, _, reached := call(first, at, grant, change.open, "/v1/after")
			refused(first, at, answer, reached)
			if by := f.count(t, `select count(*) from grants where id=$1 and revoked_at is not null and revoked_by=$2`, grant.grantID, requests.GrantEndedActor); by != 1 {
				t.Fatalf("the refused call at %s did not end the grant as %s", broker.name, requests.GrantEndedActor)
			}
			refusedAnew("a further CONNECT with the ended grant", at, grant)
			carried("the call of the grant the change leaves alone", at, kept[at], change.open, "/v1/after")
			t.Logf("%s, at %s: 407 GRANT_NOT_LIVE, and the other grant is served", first, broker.name)
		}
		adopted(t, first, head)
		adopted(t, second, head)
		ended = measured[1]

		// What the database keeps: who made the change, which policies allowed each request, and each
		// step of the grants.
		if removed := f.count(t, `select count(*) from audit where kind='policy.item.changed' and actor=$1
			and (detail->>'policy_revision')::bigint=$2 and detail->>'op'='remove'`, ada, head); removed == 0 {
			t.Errorf("no audit row names %s as who removed the policies at revision %d", ada, head)
		}
		testwait.Until(t, "a record of each request of "+change.profile+" with the policies that allowed it", func() (int, bool) {
			recorded := f.count(t, `select count(*) from github_request_decisions where profile=$1 and allowed and cardinality(policies) > 0`, change.profile)
			return recorded, recorded == len(measured)
		})
		for at, grant := range measured {
			var trail string
			if err := f.conn.QueryRow(testwait.Context(t), `select coalesce(string_agg(a.kind || ' by ' || a.actor, ', ' order by a.id), '')
				from audit a join grants g on g.request_id = a.request_id where g.id=$1`, grant.grantID).Scan(&trail); err != nil {
				t.Fatalf("read the audit of the grant: %v", err)
			}
			if !strings.HasPrefix(trail, "request.created by ") || !strings.Contains(trail, "grant.used by session:") || !strings.HasSuffix(trail, "grant.revoked by "+requests.GrantEndedActor) {
				t.Errorf("the audit of the grant used at %s is %q; want its request, its release to its session and its end by %s", brokers[at].name, trail, requests.GrantEndedActor)
			}
			t.Logf("the audit of the grant used at %s: %s", brokers[at].name, trail)
		}
	}

	second.stop(t)
	brokers[1].fleetProcess = f.start(t)
	adopted(t, brokers[1].fleetProcess, f.head(t).revision)
	t.Logf("the second broker started again as process %d", brokers[1].Cmd.Process.Pid)
	refusedAnew("a new connection of the ended grant after the restart", 1, ended)
	carried("a call of the grant the changes leave alone, after the restart,", 1, kept[1], false, "/v1/restarted")
}

// clientAt is a client of p's proxy under the grant whose proxy password is password.
func clientAt(t *testing.T, f *fleet, p *fleetProcess, password string) *http.Client {
	t.Helper()
	client := proxyClient(t, &airlockRereadRig{
		certFile: settingsOf(f.env)["BROKER_AIRLOCK_CA_CERT_FILE"], proxyAddr: airlockProxyAddr(t, p.brokerProcess),
	}, password)
	client.Transport = &seenTransport{Transport: client.Transport.(*http.Transport)}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

// seenTransport says whether its last request went on a connection that was open before it.
type seenTransport struct {
	*http.Transport
	reused bool
}

func (s *seenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return s.Transport.RoundTrip(r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(got httptrace.GotConnInfo) { s.reused = got.Reused },
	})))
}

// removePolicies has ada remove each policy in force whose id begins with prefix, on p's own page:
// she uploads the file that removes them, and confirms the change on the page that shows it.
func removePolicies(t *testing.T, f *fleet, p *fleetProcess, prefix string) {
	t.Helper()
	inForce, err := store.ReadPolicyRows(testwait.Context(t), f.conn, f.head(t).revision)
	if err != nil {
		t.Fatalf("read the policies in force: %v", err)
	}
	var ids []string
	for _, row := range inForce.Policies {
		if strings.HasPrefix(row.ID, prefix) {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) == 0 {
		t.Fatalf("no policy in force has an id that begins with %s", prefix)
	}
	slices.Sort(ids)
	file, err := json.Marshal(map[string]any{"format": "cipher-policy/1", "remove": map[string]any{"policies": ids}})
	if err != nil {
		t.Fatal(err)
	}

	browser := f.browser(t, p)
	signedIn := browser.Get(t, browser.Authorize(t, browser.StartSignIn(t, "/policy/new?sign-in=1"), ciphertest.Person(ada)))
	if signedIn.Status != http.StatusSeeOther && signedIn.Status != http.StatusFound {
		t.Fatalf("the owner's sign-in = %d; want a redirect to the page", signedIn.Status)
	}
	form := hiddenFields(t, browser.Get(t, "/policy/new"))
	var body bytes.Buffer
	upload := multipart.NewWriter(&body)
	part, err := upload.CreateFormFile("file", "policy.json")
	if err != nil {
		t.Fatal(err)
	}
	_, written := part.Write(file)
	if err := errors.Join(written, upload.WriteField("token", form.Get("token")), upload.WriteField("expires", form.Get("expires")), upload.Close()); err != nil {
		t.Fatalf("write the upload: %v", err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, fleetPublicURL+"/policy/changes", &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", upload.FormDataContentType())
	request.Header.Set("Origin", fleetPublicURL)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: browser.Cookie(t, sessionCookieName)})
	client := &http.Client{
		Transport:     pinned(func() string { return p.Addr }),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("upload the policy file: %v", err)
	}
	defer answer.Body.Close()
	page, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to the upload: %v", err)
	}
	change := answer.Header.Get("Location")
	if answer.StatusCode != http.StatusSeeOther || !strings.HasPrefix(change, "/policy/changes/") {
		t.Fatalf("the upload = %d to %q; want 303 to the change's page:\n%s", answer.StatusCode, change, page)
	}
	if confirmed := browser.FromPage(t, change+"/confirm", hiddenFields(t, browser.Get(t, change))); confirmed.Status != http.StatusSeeOther {
		t.Fatalf("the owner's confirmation = %d; want 303:\n%s", confirmed.Status, confirmed.Body)
	}
}

// hiddenFields is the token of a policy page's form and the time it expires.
func hiddenFields(t *testing.T, page ciphertest.Response) url.Values {
	t.Helper()
	fields := url.Values{}
	for _, name := range []string{"token", "expires"} {
		found := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page.Body)
		if page.Status != http.StatusOK || found == nil {
			t.Fatalf("the page = %d with no %s field:\n%s", page.Status, name, page.Body)
		}
		fields.Set(name, found[1])
	}
	return fields
}
