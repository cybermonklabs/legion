//go:build multiprocess

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	journeyApp           = "JOURNEY_APP"
	journeyRead          = "JOURNEY_READ"
	journeyKept          = "JOURNEY_KEPT"
	journeyAdministrator = "cleo@example.com"
	journeyOther         = "dana@example.com"
	journeyPermit        = "journey/member-reads-widgets"
	journeyOtherPermit   = "journey/other-reads-widgets"
	journeyWidgets       = decisionAccount + "/widgets"
	journeyGadgets       = decisionAccount + "/gadgets"
)

// journeyReadHeader carries the name of one read of the journey, which the proxy forwards with the read.
const journeyReadHeader = "X-Journey-Read"

// journeyPerson is a person's machine login, and the socket that signs their commands with it.
type journeyPerson struct {
	fleetLogin
	socket string
}

// journeyPage is a change's page in the browser of one person, as that browser last read it.
type journeyPage struct {
	browser *ciphertest.Browser
	path    string
	shown   ciphertest.Response
}

// journeyAnswer is one read through a broker's proxy: its answer, every request that meanwhile reached the
// host the proxy forwards to, and the calls of the path read that GitHub's stand-in answered.
type journeyAnswer struct {
	// id is the read's own name, which its request carries in journeyReadHeader.
	id string

	status                int
	code, forwarded, body string
	forwards              []proxyrulestest.Request
	calls                 []proxyrulestest.GitHubCall
}

// journeyCodes are the words of a command's output that are written as a refusal's code is, which a failure
// prints in place of the output.
var journeyCodes = regexp.MustCompile(`\b[A-Z]+(?:_[A-Z]+)+\b`)

// TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokers: two processes of the compiled broker serve one database at
// one address. The owner of a GitHub App runs the compiled `agent-secrets policy propose` and confirms on
// the page it names, and so lets a member read one of the two repositories the App reaches. At each broker
// the member's read of that repository is served, and the read of the other is refused and not forwarded.
// The owner withdraws the permit the same way at the other broker. At each broker, the next use of a grant
// that was live until the withdrawal is then refused, and so is a new request of the member's. From the
// withdrawal to the last of those four, the test sends the brokers nothing else but the enrollment of the
// session of each new request, and one read of the metrics of the broker that is behind.
//
// The broker where the owner let the member read is behind when its grant is used: the test holds that use in
// the read that admits it (holdAdmission), and while it waits there the withdrawal is committed, the grant is
// live and that broker still serves the revision before. It takes the withdrawal to answer the use.
//
// The refusal of the second repository is the policy's alone: the owner's own grants read it through both
// brokers, and the token that carried the member's allowed read reaches it at GitHub's stand-in directly.
// The stand-in refuses a token it never made and the placeholder the member holds. A token limited to the
// first repository reads that one there, and not the second.
//
// Another member, who owns and administers nothing, holds a grant of another profile at each broker. It reads
// the first repository and is refused the second, before the member's permit, under it and after it.
//
// A member who administers nothing may not propose the permit. An administrator, whom the owner made one for
// this credential alone, may propose it, and the change then waits for the owner: its page offers the
// administrator no confirmation, and a confirmation sent anyway, with a page token made for that session and
// that report, is refused because the change waits for the owner.
//
// The owner reads each change as applied on its page, and `agent-secrets policy export` holds the permit
// after the owner confirms the grant and not after the withdrawal.
//
// Once both brokers have ended and the host has read all they sent, the test accounts for every request that
// the host was sent since just before the withdrawal (unaccounted). The brokers' own requests are to be the
// other member's reads, each once, so the broker that was behind forwarded nothing of the use it refused, then
// or later. Two controls hold that account, and the other member's reads are in each:
//   - While the grants are live, the same reads by the same grants go through the same brokers, and the account
//     rejects each of them. So it sees what a broker forwards, and only the state of the grant differs. The
//     check of a withdrawn grant's next use (endedUse) fails on each of those reads too.
//   - After the withdrawal, the test sends the host one read itself, under a name made for it that no broker
//     was given, and the account rejects that read alone. This is a control of the account, and says nothing
//     of a broker.
//
// What is not real: the sign-in provider, GitHub, and the helper that holds a person's machine login; the
// people, the App's key, the owner table and the profiles; the settings, which only a test makes, that send a
// broker's GitHub traffic to the stand-in; and the forwarder, with which the test picks the broker that a
// command or a page reaches. The test's own code asks for the grants and sends the reads. ciphertest.Browser
// reads the page and posts its form over HTTP, and runs no script of it.
//
// This test has the owner confirm the permit at the first broker and withdraw it at the second.
// TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokersInReverse has the two the other way round.
// TestAWithdrawalAtOneBrokerEndsTheUseAtAnother has either broker behind, on an open and on a new connection.
func TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokers(t *testing.T) {
	t.Parallel()
	ownerJourney(t, 0)
}

// TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokersInReverse is the whole of that journey again, with two brokers
// and a database of its own: the owner proposes and confirms each change that gives access at the second broker
// and withdraws the permit at the first, so the second broker is the one that is behind at the next use.
func TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokersInReverse(t *testing.T) {
	t.Parallel()
	ownerJourney(t, 1)
}

// ownerJourney is the journey of TestAnOwnerGrantsUsesAndWithdrawsAtTwoBrokers, where granting is the broker at
// which the owner confirms what gives access. The owner withdraws at the other one.
func ownerJourney(t *testing.T, granting int) {
	withdrawing := 1 - granting
	appValue, appKey := lifecycleAppValue(t)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{decisionAccount: 7},
		Repositories:   map[string][]string{decisionAccount: {"widgets", "gadgets"}},
		AppKey:         appKey,
		DistinctTokens: true,
	})
	serve := func(what string, options proxyrulestest.ServiceOptions) *proxyrulestest.Service {
		t.Helper()
		service, err := proxyrulestest.NewService(options)
		if err != nil {
			t.Fatalf("start %s: %v", what, err)
		}
		t.Cleanup(service.Close)
		service.AnswerWith(stand.Answer)
		return service
	}
	github := serve("GitHub's stand-in", proxyrulestest.ServiceOptions{Plain: true})
	upstream := serve("the host the proxy forwards to", proxyrulestest.ServiceOptions{Hosts: []string{decisionAPIHost}, HTTP1: true})

	directly := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	// direct sends one request to GitHub's stand-in, through no broker and no proxy.
	direct := func(method, path, authorization, body string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), method, github.URL()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		answer, err := directly.Do(request)
		if err != nil {
			t.Fatalf("%s %s at GitHub's stand-in: %v", method, path, err)
		}
		defer answer.Body.Close()
		read, err := io.ReadAll(answer.Body)
		if err != nil {
			t.Fatalf("read the answer to %s %s: %v", method, path, err)
		}
		return answer.StatusCode, read
	}
	// minted is a token of the App's installation with the limits asked. The stand-in checks no signature of
	// that request.
	minted := func(limits string) string {
		t.Helper()
		status, body := direct(http.MethodPost, "/app/installations/7/access_tokens", "", limits)
		var answer struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusCreated || answer.Token == "" {
			t.Fatalf("a token of the App's installation = %d (%v); want 201 with a token", status, err)
		}
		return "Bearer " + answer.Token
	}
	reaches := func(what, authorization string, widgets, gadgets int) {
		t.Helper()
		for _, want := range []struct {
			repository string
			status     int
		}{{journeyWidgets, widgets}, {journeyGadgets, gadgets}} {
			if status, _ := direct(http.MethodGet, "/repos/"+want.repository, authorization, ""); status != want.status {
				t.Fatalf("%s, sent to GitHub's stand-in directly for %s, = %d; want %d", what, want.repository, status, want.status)
			}
		}
	}
	reaches("a token GitHub never made", "Bearer not-a-token", http.StatusUnauthorized, http.StatusUnauthorized)
	reaches("a token limited to "+journeyWidgets,
		minted(`{"repositories": ["widgets"], "permissions": {"contents": "read", "metadata": "read"}}`), http.StatusOK, http.StatusNotFound)
	reaches("a token with no limit of repositories",
		minted(`{"permissions": {"contents": "read", "metadata": "read"}}`), http.StatusOK, http.StatusOK)

	profile := func(name string) string {
		return `{"name": "` + name + `", "source": "` + journeyApp + `",
			"github": {"accounts": ["` + decisionAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`
	}
	kinds := rereadKinds(t, []string{decisionAPIHost}, `[{"method": "GET", "pathPrefix": "/repos/"}]`)
	// The requesters tag names the owner alone, so the conversion permits nobody else.
	f := newFleet(t, buildBroker(t), []fleetSecret{{
		name: journeyApp, owner: ada, tier: policy.TierAgent, value: appValue,
		tags: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: decisionAccount,
			policy.TagProxy: rereadKind, policy.TagRequesters: ada},
	}}, append(airlockEnv(t),
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.PolicyStore(policytest.KindsFileOf(kinds,
			profile(journeyRead), profile(journeyKept)), journeyApp)),
		gateOwnerTableEnv(t, map[string]string{journeyApp: ada}),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL(),
		"BROKER_AIRLOCK_TEST_GITHUB_API_HOST="+decisionAPIHost,
		"BROKER_AIRLOCK_TEST_RESOLVE="+decisionAPIHost+"="+upstream.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+decisionAPIHost+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+writeTempFile(t, "service-ca.pem", upstream.Authority().CertificatePEM()))...)

	// The command and the page reach a broker at the address both brokers name as theirs.
	front := startForwarder(t)
	first := f.serving(t, f.launchAt(t, front.url), front.url)
	first.AwaitRecord(t, policy.PolicyConversionMessage, nil)
	second := f.serving(t, f.launchAt(t, front.url), front.url)
	brokers := []*fleetProcess{first, second}
	adopted(t, second, f.head(t).revision)
	testwait.Until(t, "both brokers to be recorded", func() (int, bool) {
		recorded := f.count(t, `select count(*) from policy_replicas`)
		return recorded, recorded == len(brokers)
	})
	t.Logf("the brokers are processes %d and %d", first.Cmd.Process.Pid, second.Cmd.Process.Pid)

	cli := buildAgentSecrets(t)
	operator := func(login string) journeyPerson {
		t.Helper()
		held := f.login(t, first, login)
		return journeyPerson{held, operatorSocket(t, held, front.url)}
	}
	owner, member, administrator := operator(ada), operator(bob), operator(journeyAdministrator)
	other := f.login(t, first, journeyOther)
	command := func(by journeyPerson, args ...string) ranAtStart {
		t.Helper()
		env := append(agentSecretsEnv(front.url, t.TempDir()), "AGENT_SECRETS_HELPER_SOCK="+by.socket)
		return runAtStart(t, "agent-secrets "+strings.Join(args, " ")+" as "+by.person, cli, env, args...)
	}
	// propose runs `agent-secrets policy propose` at one broker. No proposal changes the policy.
	propose := func(by journeyPerson, at int, file map[string]any) ranAtStart {
		t.Helper()
		content, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "policy.json")
		writeWhole(t, path, string(content))
		front.route(brokers[at].Addr)
		before := f.head(t).revision
		ran := command(by, "policy", "propose", path)
		if now := f.head(t).revision; now != before {
			t.Fatalf("the proposal of %s moved the policy from revision %d to %d; want it unchanged until the owner confirms", by.person, before, now)
		}
		return ran
	}
	// proposed is the page a proposal names, on the last line the command prints. The command exits 0 only for a
	// change that is pending.
	proposed := func(by journeyPerson, at int, file map[string]any) string {
		t.Helper()
		ran := propose(by, at, file)
		lines := strings.Split(strings.TrimSpace(ran.stdout), "\n")
		page, ours := strings.CutPrefix(lines[len(lines)-1], front.url)
		if ran.exit != 0 || !ours || !strings.HasPrefix(page, "/policy/changes/") {
			t.Fatalf("policy propose as %s exited %d with the codes %q; want 0, and a change's page on its last line",
				by.person, ran.exit, journeyCodes.FindAllString(ran.stderr, -1))
		}
		return page
	}
	// exported requires that the owner's export is of the revision, and holds the member's permit or does not.
	exported := func(revision int64, permitted bool) {
		t.Helper()
		ran := command(owner, "policy", "export")
		var file struct {
			Revision string `json:"revision"`
			Policies []struct {
				ID string `json:"id"`
			} `json:"policies"`
		}
		if ran.exit != 0 {
			t.Fatalf("the owner's policy export exited %d with the codes %q; want 0", ran.exit, journeyCodes.FindAllString(ran.stderr, -1))
		}
		if err := json.Unmarshal([]byte(ran.stdout), &file); err != nil {
			t.Fatalf("read the owner's policy export: %v", err)
		}
		holds := false
		for _, held := range file.Policies {
			holds = holds || held.ID == journeyPermit
		}
		if file.Revision != strconv.FormatInt(revision, 10) || holds != permitted {
			t.Fatalf("the owner's policy export is of revision %q and holds %s: %t; want revision %d and %t", file.Revision, journeyPermit, holds, revision, permitted)
		}
	}

	open := func(login string, at int, path string) journeyPage {
		t.Helper()
		front.route(brokers[at].Addr)
		browser := ciphertest.NewBrowser(t, front.url, &http.Transport{DisableKeepAlives: true}, f.issuer)
		signedIn := browser.Get(t, browser.Authorize(t, browser.StartSignIn(t, path+"?sign-in=1"), ciphertest.Person(login)))
		if signedIn.Status != http.StatusSeeOther && signedIn.Status != http.StatusFound {
			t.Fatalf("the sign-in of %s = %d; want a redirect to the page", login, signedIn.Status)
		}
		return journeyPage{browser, path, browser.Get(t, path)}
	}
	shows := func(what string, page journeyPage, texts ...string) {
		t.Helper()
		if page.shown.Status != http.StatusOK {
			t.Fatalf("%s = %d; want 200", what, page.shown.Status)
		}
		for _, text := range texts {
			if !strings.Contains(page.shown.Body, text) {
				t.Fatalf("%s does not show %q", what, text)
			}
		}
	}
	// offered is the owner's page of a pending change, which shows the names and offers the confirmation.
	offered := func(at int, path string, names ...string) journeyPage {
		t.Helper()
		page := open(ada, at, path)
		shows("the owner's page of the pending change", page, "<dt>State</dt><dd>pending</dd>", `action="`+path+`/confirm"`)
		shows("the owner's page of the pending change", page, names...)
		return page
	}
	// confirmed is the revision that the form of the owner's page commits.
	confirmed := func(page journeyPage) int64 {
		t.Helper()
		before := f.head(t).revision
		if answer := page.browser.FromPage(t, page.path+"/confirm", hiddenFields(t, page.shown)); answer.Status != http.StatusSeeOther {
			t.Fatalf("the owner's confirmation = %d; want 303", answer.Status)
		}
		revision := f.head(t).revision
		if revision <= before {
			t.Fatalf("the owner's confirmation left the policy at revision %d; want one past %d", revision, before)
		}
		return revision
	}
	applied := func(page journeyPage, revision int64) {
		t.Helper()
		page.shown = page.browser.Get(t, page.path)
		shows("the owner's page of the confirmed change", page, "<dt>State</dt><dd>applied</dd>",
			"<dt>Applied revision</dt><dd>"+strconv.FormatInt(revision, 10)+"</dd>")
	}

	sessions := 0
	var clients []*http.Client
	enrolled := func(at int, by fleetLogin) fleetSession {
		t.Helper()
		sessions++
		return by.session(t, brokers[at], "journey-"+strconv.Itoa(sessions))
	}
	hold := func(at int, by fleetLogin, name string) proxied {
		t.Helper()
		session := enrolled(at, by)
		id := brokers[at].ask(t, session, name, nil).granted(t, "the request of "+by.person+" for "+name)
		released := brokers[at].release(t, session, id)
		if released.Status != http.StatusOK || released.Airlock == nil {
			t.Fatalf("the release of %s = %d, code %q; want 200 with an airlock", name, released.Status, released.Code)
		}
		placeholder, password := released.Airlock.Names[name].Slots[requests.GitHubSlot(decisionAccount)], released.Airlock.ProxyPassword
		if placeholder == "" || password == "" {
			t.Fatalf("the release of %s carries no proxy password or no slot for %s", name, decisionAccount)
		}
		clients = append(clients, clientAt(t, f, brokers[at], password))
		return proxied{grantID: id, placeholder: placeholder, client: clients[len(clients)-1]}
	}
	// denied requires that a new request of the member's, in a session of its own, finds no permit.
	denied := func(when string, at int) {
		t.Helper()
		asked := brokers[at].ask(t, enrolled(at, member.fleetLogin), journeyRead, nil)
		if asked.State != "denied" || !strings.Contains(asked.Body, policy.ReasonNoPolicyPermits) {
			t.Fatalf("the member's new request at broker %d %s = %d, state %q, code %q; want it denied with %s",
				at+1, when, asked.Status, asked.State, asked.Code, policy.ReasonNoPolicyPermits)
		}
	}
	reads := 0
	read := func(g proxied, repository string) journeyAnswer {
		t.Helper()
		reads++
		id := fmt.Sprintf("read %d under grant %s", reads, g.grantID)
		path := "/repos/" + repository
		forwards, calls := len(upstream.Requests()), len(stand.Calls())
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://"+decisionAPIHost+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+g.placeholder)
		request.Header.Set(journeyReadHeader, id)
		answer, err := g.client.Do(request)
		if err != nil {
			t.Fatalf("read %s through the proxy: %v", repository, err)
		}
		defer answer.Body.Close()
		body, err := io.ReadAll(answer.Body)
		if err != nil {
			t.Fatalf("read the proxy's answer for %s: %v", repository, err)
		}
		got := journeyAnswer{
			id: id, status: answer.StatusCode, code: answer.Header.Get("Cipher-Proxy-Code"), forwarded: answer.Header.Get("Cipher-Proxy-Forwarded"),
			body: string(body), forwards: upstream.Requests()[forwards:],
		}
		for _, call := range stand.Calls()[calls:] {
			if call.Path == path {
				got.calls = append(got.calls, call)
			}
		}
		return got
	}
	// carried requires that GitHub answered the read once, under a token the App's installation was given, and
	// returns the credential it was sent. served is the path of each such read, by the read's name.
	served := map[string]string{}
	carried := func(what string, g proxied, repository string) string {
		t.Helper()
		answer := read(g, repository)
		if answer.status != http.StatusOK || answer.forwarded != "true" || len(answer.forwards) != 1 || len(answer.calls) != 1 {
			t.Fatalf("%s of %s = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, with %d requests forwarded and %d calls at GitHub; want 200, true and one of each",
				what, repository, answer.status, answer.code, answer.forwarded, len(answer.forwards), len(answer.calls))
		}
		if call := answer.calls[0]; answer.forwards[0].Path != call.Path || !call.Minted || call.Installation != 7 {
			t.Fatalf("%s of %s was forwarded as %s, and its token is GitHub's: %t, of installation %d; want its own path and a token of installation 7",
				what, repository, answer.forwards[0].Path, call.Minted, call.Installation)
		}
		if got := answer.forwards[0].Header.Get(journeyReadHeader); got != answer.id {
			t.Fatalf("%s of %s was forwarded under the name %q; want its own, %q", what, repository, got, answer.id)
		}
		served[answer.id] = answer.forwards[0].Path
		return answer.forwards[0].Header.Get("Authorization")
	}
	// unpermitted requires that no policy permits the read, and that the read was not forwarded.
	unpermitted := func(what string, g proxied, repository string) {
		t.Helper()
		answer := read(g, repository)
		if answer.status == http.StatusOK || len(answer.forwards) != 0 || len(answer.calls) != 0 {
			t.Fatalf("Cipher let the second repository through: %s of %s = %d, Cipher-Proxy-Forwarded %q, with %d requests forwarded and %d calls at GitHub; want 403, false and none",
				what, repository, answer.status, answer.forwarded, len(answer.forwards), len(answer.calls))
		}
		var refusal struct {
			Code         string   `json:"code"`
			Reason       string   `json:"reason"`
			Repositories []string `json:"repositories"`
		}
		if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != http.StatusForbidden || answer.forwarded != "false" ||
			refusal.Code != "GITHUB_REQUEST_NOT_ALLOWED" || refusal.Reason != "none" || !slices.Equal(refusal.Repositories, []string{repository}) {
			t.Fatalf("%s of %s = %d, Cipher-Proxy-Forwarded %q, code %q, reason %q, repositories %q (%v); want 403, false and no permit for that repository",
				what, repository, answer.status, answer.forwarded, refusal.Code, refusal.Reason, refusal.Repositories, err)
		}
	}
	at := func(broker int) string { return " at broker " + strconv.Itoa(broker+1) }
	toHost := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: upstream.Authority().Pool(), MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
		},
	}
	// taken has both brokers serve the other member's calls, which brings each to the committed revision.
	taken := func(kept []proxied, revision int64) {
		t.Helper()
		for broker, g := range kept {
			what := "the other member's read at revision " + strconv.FormatInt(revision, 10) + at(broker)
			carried(what, g, journeyWidgets)
			unpermitted(what, g, journeyGadgets)
		}
		for _, broker := range brokers {
			adopted(t, broker, revision)
		}
	}
	live := func(what string, g proxied) {
		t.Helper()
		if n := f.count(t, `select count(*) from grants where id=$1 and revoked_at is null and (expires_at is null or expires_at > now())`, g.grantID); n != 1 {
			t.Fatalf("the member's grant had ended before %s; want it live until then", what)
		}
	}

	puts := func(policies ...map[string]string) map[string]any {
		return map[string]any{"format": "cipher-policy/1", "policies": policies}
	}
	readsWidgets := func(id, person, profile string) map[string]string {
		return map[string]string{"id": id, "text": `permit (principal in Person::"` + person + `", action == Action::"use", resource == Profile::"` + profile + `") when { ` +
			`context.decision == "automatic" && (!(context.target has method) || ` +
			`(context.target has repository && context.target.repository == GitHubRepository::"` + journeyWidgets + `")) };`}
	}

	t.Log("--- the owner's own grants read both repositories, and the member is given no grant")
	owned := []proxied{hold(0, owner.fleetLogin, journeyRead), hold(1, owner.fleetLogin, journeyRead)}
	readBoth := func(when string) {
		t.Helper()
		for broker, g := range owned {
			carried("the owner's read "+when+at(broker), g, journeyWidgets)
			carried("the owner's read "+when+at(broker), g, journeyGadgets)
		}
	}
	readBoth("before any change")
	for broker := range brokers {
		denied("before any change", broker)
	}

	t.Log("--- the owner lets an administrator propose, and another member read one repository")
	rights := offered(granting, proposed(owner, granting, puts(
		map[string]string{"id": "journey/administrator", "text": `permit (principal in Person::"` + journeyAdministrator +
			`", action == Action::"administer", resource == Credential::"` + journeyApp + `") when { context.decision == "automatic" };`},
		readsWidgets(journeyOtherPermit, journeyOther, journeyKept))), "journey/administrator", journeyAdministrator, journeyOtherPermit, journeyOther)
	given := confirmed(rights)
	applied(rights, given)
	readBoth("after the first change")
	for _, broker := range brokers {
		adopted(t, broker, given)
	}
	kept := []proxied{hold(0, other, journeyKept), hold(1, other, journeyKept)}
	taken(kept, given)

	t.Log("--- the member may not propose, and the administrator's proposal waits for the owner")
	access := puts(readsWidgets(journeyPermit, bob, journeyRead))
	if ran := propose(member, granting, access); ran.exit != 1 || !strings.Contains(ran.stderr, "POLICY_NOT_ADMINISTERED") {
		t.Fatalf("the member's proposal exited %d with the codes %q; want 1 and POLICY_NOT_ADMINISTERED", ran.exit, journeyCodes.FindAllString(ran.stderr, -1))
	}
	change, waiting := proposed(owner, granting, access), proposed(administrator, granting, access)
	waits := []string{"<dt>State</dt><dd>pending</dd>", "<li>" + ada + "</li>", "You can confirm this report after all owners approve it."}
	page := open(journeyAdministrator, granting, waiting)
	shows("the administrator's page of the waiting change", page, waits...)
	if strings.Contains(page.shown.Body, waiting+"/confirm") {
		t.Fatal("the administrator's page of the waiting change offers a confirmation; want none before the owner approves")
	}
	var report string
	if err := f.conn.QueryRow(testwait.Context(t), `select report_hash from policy_changes where id=$1`, strings.TrimPrefix(waiting, "/policy/changes/")).Scan(&report); err != nil {
		t.Fatalf("read the hash of the waiting change's report: %v", err)
	}
	before, expires := f.head(t).revision, time.Now().Add(time.Hour).Unix()
	answer := page.browser.FromPage(t, waiting+"/confirm", url.Values{
		"token":   {forgedPageToken(t, page.browser.Cookie(t, sessionCookieName), expires, waiting+"/confirm="+report)},
		"expires": {strconv.FormatInt(expires, 10)},
	})
	if named := strings.Contains(answer.Body, "this change waits for "+ada); answer.Status != http.StatusConflict || !named {
		t.Fatalf("the administrator's confirmation, sent anyway, = %d and says that it waits for %s: %t; want 409 and true", answer.Status, ada, named)
	}
	page.shown = page.browser.Get(t, waiting)
	shows("the administrator's page after the refusal", page, waits...)
	if now := f.head(t).revision; now != before {
		t.Fatalf("the administrator moved the policy from revision %d to %d; want it unchanged", before, now)
	}

	t.Logf("--- the owner confirms at broker %d, and the member reads one repository and not the other", granting+1)
	grant := offered(granting, change, journeyPermit, bob)
	allowed := confirmed(grant)
	applied(grant, allowed)
	taken(kept, allowed)
	exported(allowed, true)
	members := []proxied{hold(0, member.fleetLogin, journeyRead), hold(1, member.fleetLogin, journeyRead)}
	for broker, g := range members {
		credential := carried("the member's read"+at(broker), g, journeyWidgets)
		if strings.Contains(credential, g.placeholder) {
			t.Fatalf("the member's read%s reached GitHub with the placeholder the member holds; want a token in its place", at(broker))
		}
		reaches("the token that carried the member's read"+at(broker), credential, http.StatusOK, http.StatusOK)
		reaches("the placeholder the member holds"+at(broker), "Bearer "+g.placeholder, http.StatusUnauthorized, http.StatusUnauthorized)
		unpermitted("the member's read"+at(broker), g, journeyGadgets)
		t.Logf("broker %d: %s served, %s refused and not forwarded", broker+1, journeyWidgets, journeyGadgets)
	}
	// A record names no broker. A broker writes one for each kind of decision however often it repeats, so two
	// are one from each.
	for _, want := range []struct {
		repository string
		allowed    bool
	}{{journeyWidgets, true}, {journeyGadgets, false}} {
		testwait.Until(t, "two records of the member's reads of "+want.repository, func() (int, bool) {
			recorded := f.count(t, `select count(*) from github_request_decisions where route='proxy' and profile=$1 and principal=$2 and repositories=$3 and allowed=$4`,
				journeyRead, bob, []string{want.repository}, want.allowed)
			return recorded, recorded == len(brokers)
		})
	}

	t.Logf("--- the owner withdraws at broker %d, and both brokers refuse the member", withdrawing+1)
	withdrawal := proposed(owner, withdrawing, map[string]any{"format": "cipher-policy/1", "remove": map[string]any{"policies": []string{journeyPermit}}})
	// The withdrawal names the permit alone, so it is the report of what changes that names the member.
	removal := offered(withdrawing, withdrawal, journeyPermit, bob)
	holders := map[string]string{}
	for _, held := range []struct {
		whose  string
		grants []proxied
	}{
		{"the owner's", owned}, {"the other member's", kept}, {"the member's", members},
	} {
		for _, g := range held.grants {
			if other, twice := holders[g.grantID]; twice {
				t.Fatalf("grant %s is %s and also %s; want a grant of its own for each, or the end of one is the end of the other", g.grantID, other, held.whose)
			}
			holders[g.grantID] = held.whose
		}
	}
	// accounted requires that the account of sent finds the requests of the names given, each once, and nothing
	// else, beside a read of the other member's at each broker.
	accounted := func(what string, sent []proxyrulestest.Request, neighbours map[string]string, names ...string) {
		t.Helper()
		if len(neighbours) < len(brokers) {
			t.Fatalf("%s holds %d reads of the other member's; want one at each broker, or it shows nothing that was served", what, len(neighbours))
		}
		faults := unaccounted(sent, neighbours)
		found := len(faults) == len(names)
		for _, name := range names {
			found = found && slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, "named "+strconv.Quote(name)+",") })
		}
		if !found {
			t.Fatalf("the account of %s, %d requests, finds %q; want the requests named %q, each once, and nothing else", what, len(sent), faults, names)
		}
		t.Logf("%s: %d requests, %d of them the other member's reads, and the account finds %d", what, len(sent), len(neighbours), len(faults))
	}
	clear(served)
	sentLive := len(upstream.Requests())
	for broker, g := range kept {
		carried("the other member's read just before the withdrawal"+at(broker), g, journeyWidgets)
	}
	neighbours := maps.Clone(served)
	for broker, g := range members {
		answer := read(g, journeyWidgets)
		if answer.status != http.StatusOK || len(answer.forwards) != 1 || len(answer.calls) != 1 {
			t.Fatalf("the member's read just before the withdrawal%s = %d, with %d requests forwarded and %d calls at GitHub; want 200 and one of each",
				at(broker), answer.status, len(answer.forwards), len(answer.calls))
		}
		if err := endedUse(answer); err == nil {
			t.Fatalf("the check of a withdrawn grant's next use passes a read that was served%s", at(broker))
		}
		served[answer.id] = answer.forwards[0].Path
		live("the withdrawal", g)
	}
	var whileLive []string
	for name := range served {
		if _, neighbour := neighbours[name]; !neighbour {
			whileLive = append(whileLive, name)
		}
	}
	if want := len(members); len(whileLive) != want {
		t.Fatalf("%d reads of the member's were served just before the withdrawal; want %d, one by each grant", len(whileLive), want)
	}
	accounted("what the brokers forwarded while the member's grants were live", upstream.Requests()[sentLive:], neighbours, whileLive...)
	// What the host is sent from here on is accounted for once both brokers have ended.
	clear(served)
	sentBefore := len(upstream.Requests())
	withdrawn := confirmed(removal)
	// The broker that is behind gets the next use of the grant and then a new request. The one that took the
	// withdrawal gets a new request and then the next use. A new request needs a session, so the test enrolls one
	// at that broker just before it. From the confirmation to the last of the four, the test sends the brokers
	// nothing else, except that it reads the metrics of the broker that is behind while its next use waits.
	nextUse := func(broker int) {
		t.Helper()
		live("its next use"+at(broker), members[broker])
		if err := endedUse(read(members[broker], journeyWidgets)); err != nil {
			t.Fatalf("the withdrawn grant's next use%s = %v", at(broker), err)
		}
	}
	behind := members[granting].client.Transport.(*seenTransport)
	behind.during = holdAdmission(t, f, "the withdrawn grant's next use"+at(granting), func() {
		t.Helper()
		live("its next use"+at(granting)+" was decided", members[granting])
		served, committed := gauge(t, brokers[granting], servedRevision), f.head(t).revision
		if served != float64(allowed) || committed != withdrawn {
			t.Fatalf("broker %d serves revision %v while the use waits, and the policy is at %d; this test rests on that broker being at %d, behind the withdrawal at %d",
				granting+1, served, committed, allowed, withdrawn)
		}
		t.Logf("broker %d serves revision %v while the use waits, and the withdrawal is revision %d", granting+1, served, committed)
	})
	nextUse(granting)
	if behind.during != nil {
		t.Fatalf("the next use%s did not go through the transport that was to hold it, so nothing shows that the broker was behind", at(granting))
	}
	adopted(t, brokers[granting], withdrawn)
	denied("after the withdrawal", granting)
	denied("after the withdrawal", withdrawing)
	nextUse(withdrawing)

	t.Log("--- the test sends the host one read itself, for the account to find")
	token := minted(`{"repositories": ["widgets"], "permissions": {"contents": "read", "metadata": "read"}}`)
	synthetic := "synthetic read " + rand.Text()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://"+decisionAPIHost+"/repos/"+journeyWidgets, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", token)
	request.Header.Set(journeyReadHeader, synthetic)
	if err := reachesHost(toHost, request); err != nil {
		t.Fatalf("send the host the read that no broker was sent: %v", err)
	}

	applied(removal, withdrawn)
	taken(kept, withdrawn)
	exported(withdrawn, false)

	// What the database keeps: who changed the policy, by what and at which revision, and how each grant ended.
	for _, step := range []struct {
		page, op string
		revision int64
	}{{change, "put", allowed}, {withdrawal, "remove", withdrawn}} {
		var items string
		if err := f.conn.QueryRow(testwait.Context(t), `select coalesce(string_agg(concat_ws(' ', actor, detail->>'item', detail->>'key', detail->>'op',
				'by', detail->>'via', 'at', detail->>'policy_revision'), ', ' order by id), '')
			from audit where kind='policy.item.changed' and detail->>'change_id'=$1`, strings.TrimPrefix(step.page, "/policy/changes/")).Scan(&items); err != nil {
			t.Fatalf("read the audit of the change: %v", err)
		}
		if want := ada + " policy " + journeyPermit + " " + step.op + " by command at " + strconv.FormatInt(step.revision, 10); items != want {
			t.Errorf("the audit of the change is %q; want %q", items, want)
		}
		t.Logf("the audit: %s", items)
	}
	for broker, g := range members {
		var trail string
		if err := f.conn.QueryRow(testwait.Context(t), `select coalesce(string_agg(a.kind || ' by ' || a.actor, ', ' order by a.id), '')
			from audit a join grants g on g.request_id = a.request_id where g.id=$1`, g.grantID).Scan(&trail); err != nil {
			t.Fatalf("read the audit of the grant: %v", err)
		}
		if !strings.HasPrefix(trail, "request.created by ") || !strings.Contains(trail, "grant.used by session:") || !strings.HasSuffix(trail, "grant.revoked by "+requests.GrantEndedActor) {
			t.Errorf("the audit of the member's grant%s is %q; want its request, its release to its session and its end by %s", at(broker), trail, requests.GrantEndedActor)
		}
	}

	t.Log("--- from the withdrawal until both brokers ended, the brokers sent the host the other member's reads alone")
	for _, client := range clients {
		client.CloseIdleConnections()
	}
	for _, broker := range brokers {
		broker.stop(t)
	}
	// A broker can end while the host still reads what it sent, so the host reads each connection to its end.
	testwait.Until(t, "the host to have no connection left", func() (int, bool) {
		open := upstream.Open()
		return open, open == 0
	})
	// No broker was given the name of the test's own read, so none of a broker's is left out with it.
	sent := upstream.Requests()[sentBefore:]
	with := func(own ...string) []proxyrulestest.Request {
		return slices.DeleteFunc(slices.Clone(sent), func(r proxyrulestest.Request) bool {
			name := r.Header.Get(journeyReadHeader)
			return name == synthetic && !slices.Contains(own, name)
		})
	}
	accounted("what the brokers sent after the withdrawal", with(), served)
	accounted("the control of the account, with the read that no broker was sent", with(synthetic), served, synthetic)
}

// endedUse is what is wrong with answer, the next use of a grant whose permit was withdrawn, and nil where
// the grant had ended for it and nothing of it was forwarded.
func endedUse(answer journeyAnswer) error {
	if answer.status == http.StatusProxyAuthRequired && answer.code == "GRANT_NOT_LIVE" && answer.forwarded == "false" && len(answer.forwards) == 0 && len(answer.calls) == 0 {
		return nil
	}
	return fmt.Errorf("%d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, with %d requests forwarded and %d calls at GitHub; want 407, GRANT_NOT_LIVE, false and none",
		answer.status, answer.code, answer.forwarded, len(answer.forwards), len(answer.calls))
}

// unaccounted is what is wrong with sent, the requests that reached the host, where served is the path of
// each read that was to reach it once, by the read's name: each request of no such name, each for another
// path, each that came again, and each read that never came.
func unaccounted(sent []proxyrulestest.Request, served map[string]string) []string {
	var faults []string
	came := map[string]int{}
	for _, r := range sent {
		name := r.Header.Get(journeyReadHeader)
		came[name]++
		if path, named := served[name]; !named || r.Method != http.MethodGet || r.Path != path || came[name] != 1 {
			faults = append(faults, fmt.Sprintf("%s %s named %q, for the %d. time", r.Method, r.Path, name, came[name]))
		}
	}
	for name, path := range served {
		if came[name] == 0 {
			faults = append(faults, fmt.Sprintf("no GET %s named %q", path, name))
		}
	}
	return faults
}

// reachesHost sends the host r through no broker, and requires that it is answered 200.
func reachesHost(host http.RoundTripper, r *http.Request) error {
	reached, err := host.RoundTrip(r)
	if err != nil {
		return err
	}
	defer reached.Body.Close()
	// The end of the answer says that the host has recorded the request and its own answer.
	if _, err := io.Copy(io.Discard, reached.Body); err != nil || reached.StatusCode != http.StatusOK {
		return fmt.Errorf("the host answered %d (%v); want 200", reached.StatusCode, err)
	}
	return nil
}

// operatorSocket stands in for the helper that holds login's machine login, and answers each call as
// journeySigned does.
func operatorSocket(t *testing.T, login fleetLogin, brokerURL string) string {
	t.Helper()
	socket := testtmp.Socket(t, "helper.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				line, _ := bufio.NewReader(conn).ReadBytes('\n')
				if data, err := json.Marshal(journeySigned(login, brokerURL, line)); err == nil {
					_, _ = conn.Write(append(data, '\n'))
				}
			}()
		}
	}()
	return socket
}

// journeySigned signs the two calls that `agent-secrets policy propose` and `policy export` make, as the
// helper does (sign-launcher), and refuses every other line.
func journeySigned(login fleetLogin, brokerURL string, line []byte) helper.Response {
	var asked helper.Request
	err := json.Unmarshal(line, &asked)
	path, ours := strings.CutPrefix(asked.URL, brokerURL)
	call := asked.Method + " " + path
	if err != nil || asked.Op != "sign-launcher" || !ours || (call != "GET /v1/policy" && call != "POST /v1/policy/changes") {
		return helper.Response{Code: helper.CodeBadRequest, Error: "this fixture signs a proposal and an export of the policy alone"}
	}
	signed, err := proof.SignLauncher(login.key, login.credentialID, asked.Method, asked.URL, time.Now())
	if err != nil {
		return helper.Response{Code: helper.CodeBadRequest, Error: "this fixture could not sign the call"}
	}
	return helper.Response{OK: true, Proof: signed, CredentialID: login.credentialID}
}
