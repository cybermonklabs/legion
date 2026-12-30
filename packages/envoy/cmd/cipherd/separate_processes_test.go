//go:build multiprocess

package main

import (
	"bytes"
	"context"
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
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	separateApp          = "SEPARATE_APP"
	separateOpen         = "SEPARATE_OPEN"
	separateOpenAtSecond = "SEPARATE_OPEN_AT_SECOND"
	separateNew          = "SEPARATE_NEW"
	separateNewAtFirst   = "SEPARATE_NEW_AT_FIRST"
	separateKept         = "SEPARATE_KEPT"
)

// admissionRead begins the read that admits a proxied call (requests.Machine.airlockConnection). A broker
// takes the policies that it decides the call under before it sends this read (requests.admitted).
const admissionRead = "select p.grant_id, g.enrollment_id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),"

// servedRevision is the metric that says which policy revision a broker serves.
const servedRevision = "broker_policy_revision"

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
// There are eight combinations, each a subtest: the change at the first broker or at the second, the next
// use on the connection that the grant has open or on a new one, and that use at the first broker or at the
// second. A use can bring a broker that is behind up to the change, so each kind of connection has a change
// of its own. That makes four changes, each of a profile of its own with two fresh grants, one for the use
// at each broker, and each grant has carried a call before its change. A combination that fails leaves the
// other use of its change to run, and the test ends after that change.
//
// Before the two uses, the broker whose page took the change serves a call of the grant that the change leaves
// alone. That call brings the broker to the change, which the confirmation by itself need not do.
//
// The use at the broker that is behind comes first, and its subtest is named stale. Its call is held in the
// read that admits it (holdAdmission), and while it waits there the grant is live, that broker still serves
// the revision before the change, and the other serves the change. Once the call is refused, the broker
// serves the change before anything else is asked of it. After both uses, each ended grant is refused at
// the other broker too.
//
// Afterwards the second broker stops and starts again, and on a new connection to it the grant it refused
// last is still refused and the one it served is still served.
//
// TestAnAccessChangeHoldsAtBothBrokers (internal/cipher/e2e) holds the refusal at both brokers, on both
// kinds of connection, after a change at one of them, with both in the test's own process. Here each
// broker is a process, so one learns of the other's change from the database alone.
func TestAWithdrawalAtOneBrokerEndsTheUseAtAnother(t *testing.T) {
	t.Parallel()
	// The first cleanup registered is the last to run, so a cleanup that never ends keeps this line out of
	// the log.
	t.Cleanup(func() { t.Log("every other cleanup of this test has run") })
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
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.PolicyStore(policytest.KindsFileOf(kinds,
			profile(separateOpen), profile(separateOpenAtSecond), profile(separateNew), profile(separateNewAtFirst), profile(separateKept)), separateApp)),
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
	// one, and answers how many requests reached the service. A new connection closes when t ends. during,
	// where it is not nil, runs while the request is out (seenTransport).
	call := func(t *testing.T, what string, at int, g *held, open bool, path string, during func(answered <-chan struct{})) (answer *http.Response, body string, reached int) {
		t.Helper()
		if !open {
			g.client = clientAt(t, f, brokers[at].fleetProcess, g.password)
		}
		transport := g.client.Transport.(*seenTransport)
		transport.during = during
		sent := len(upstream.Requests())
		answer, body = namedCall(t, g.proxied, decisionAPIHost, path)
		if transport.during != nil {
			t.Fatalf("%s at %s did not go through the transport that was to watch it", what, brokers[at].name)
		}
		if transport.reused != open {
			t.Fatalf("%s at %s went on a connection that was open before it: %t; want %t", what, brokers[at].name, transport.reused, open)
		}
		return answer, body, len(upstream.Requests()) - sent
	}
	carried := func(t *testing.T, what string, at int, g *held, open bool, path string) {
		t.Helper()
		answer, body, reached := call(t, what, at, g, open, path, nil)
		if answer.StatusCode != http.StatusOK || answer.Header.Get("Cipher-Proxy-Forwarded") != "true" || reached != 1 {
			t.Fatalf("%s at %s = %d, Cipher-Proxy-Forwarded %q (%s), and reached the service %d times; want 200, true and once",
				what, brokers[at].name, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Forwarded"), body, reached)
		}
	}
	refused := func(t *testing.T, what string, at int, answer *http.Response, reached int) {
		t.Helper()
		code, forwarded := answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded")
		if answer.StatusCode == http.StatusOK || reached != 0 {
			t.Fatalf("the withdrawn grant is still permitted: %s at %s = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, and reached the service %d times; want 407, GRANT_NOT_LIVE, false and never",
				what, brokers[at].name, answer.StatusCode, code, forwarded, reached)
		}
		if answer.StatusCode != http.StatusProxyAuthRequired || code != "GRANT_NOT_LIVE" || forwarded != "false" {
			t.Fatalf("%s at %s = %d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q; want 407, GRANT_NOT_LIVE and false",
				what, brokers[at].name, answer.StatusCode, code, forwarded)
		}
	}
	refusedAnew := func(t *testing.T, what string, at int, g *held) {
		t.Helper()
		sent := len(upstream.Requests())
		answer := refusedConnect(t, airlockProxyAddr(t, brokers[at].brokerProcess), decisionAPIHost, g.password)
		refused(t, what, at, answer, len(upstream.Requests())-sent)
	}
	// serves waits for a broker to serve revision, and when is the step of the test that waits. A wait that
	// ends the test logs the step, the broker, how many of its reads the broker answered and what the last one
	// said, since the wait can end inside a read, whose own failure says none of that.
	serves := func(t *testing.T, when string, at int, revision int64) {
		t.Helper()
		reads, done := 0, false
		var last any = "none"
		defer func() {
			if !done {
				t.Logf("%s, %s did not serve revision %d: it answered %d reads of %s, the last with %v", when, brokers[at].name, revision, reads, servedRevision, last)
			}
		}()
		testwait.Until(t, brokers[at].name+" to serve revision "+strconv.FormatInt(revision, 10)+" "+when, func() (float64, bool) {
			served := gauge(t, brokers[at].fleetProcess, servedRevision)
			reads, last = reads+1, served
			return served, served == float64(revision)
		})
		done = true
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
		carried(t, "the first call of a grant of "+name, at, g, false, "/v1/before")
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
		// The changes followed by a call on an open connection come first: a new connection that a subtest
		// makes for a kept grant closes with that subtest.
		{separateOpen, 0, true, "a reused connection"},
		{separateOpenAtSecond, 1, true, "a reused connection"},
		{separateNewAtFirst, 0, false, "a new connection"},
		{separateNew, 1, false, "a new connection"},
	} {
		measured, before := []*held{hold(0, change.profile), hold(1, change.profile)}, f.head(t).revision
		removePolicies(t, f, brokers[change.at].fleetProcess, "converted/"+separateApp+"/use/"+change.profile+"/")
		head := f.head(t).revision
		if head <= before {
			t.Fatalf("the owner's change at %s left the head at revision %d; want one past %d", brokers[change.at].name, head, before)
		}
		// The confirmation commits the change, and the broker that took it can go on serving the revision before
		// until something there needs the committed one. A proxied call does (requests.admitted). This one is of
		// the grant that the change leaves alone, so it uses neither measured grant, and the other broker has no
		// part in it.
		t.Logf("%s served revision %v once its page had taken the change from revision %d to %d",
			brokers[change.at].name, gauge(t, brokers[change.at].fleetProcess, servedRevision), before, head)
		carried(t, "the call that brings the broker to the change, of the grant the change leaves alone,", change.at, kept[change.at], change.open, "/v1/changed")
		passed := true
		for _, at := range []int{1 - change.at, change.at} {
			broker, grant, state := brokers[at], measured[at], "current"
			if at != change.at {
				state = "stale"
			}
			passed = t.Run(state+", change at "+brokers[change.at].name+", next use at "+broker.name+" on "+change.on, func(t *testing.T) {
				requireLive := func() {
					t.Helper()
					if live := f.count(t, `select count(*) from grants where id=$1 and revoked_at is null`, grant.grantID); live != 1 {
						t.Fatal("the grant ended before its call was decided; this test rests on the call being what ends it")
					}
				}
				what := "the first call after the change at " + brokers[change.at].name + ", on " + change.on + ","
				serves(t, "before the "+state+" call", change.at, head)
				var during func(answered <-chan struct{})
				if at == change.at {
					requireLive()
				} else {
					during = holdAdmission(t, f, what+" at "+broker.name, func() {
						t.Helper()
						requireLive()
						if served := gauge(t, broker.fleetProcess, servedRevision); served != float64(before) {
							t.Fatalf("%s serves revision %v while its call waits; this test rests on it being behind the change, at %d", broker.name, served, before)
						}
						if served := gauge(t, brokers[change.at].fleetProcess, servedRevision); served != float64(head) {
							t.Fatalf("%s serves revision %v while the call at %s waits; want the change it took, %d", brokers[change.at].name, served, broker.name, head)
						}
					})
				}
				answer, _, reached := call(t, what, at, grant, change.open, "/v1/after", during)
				refused(t, what, at, answer, reached)
				serves(t, "after the refused "+state+" call", at, head)
				if by := f.count(t, `select count(*) from grants where id=$1 and revoked_at is not null and revoked_by=$2`, grant.grantID, requests.GrantEndedActor); by != 1 {
					t.Fatalf("the refused call at %s did not end the grant as %s", broker.name, requests.GrantEndedActor)
				}
				refusedAnew(t, "a further CONNECT with the ended grant", at, grant)
				carried(t, "the call of the grant the change leaves alone", at, kept[at], change.open, "/v1/after")
				t.Logf("%s at %s: 407 GRANT_NOT_LIVE, and the other grant is served", what, broker.name)
			}) && passed
		}
		if passed {
			passed = t.Run("change at "+brokers[change.at].name+", each grant ended on "+change.on+" at the other broker", func(t *testing.T) {
				for at, grant := range measured {
					refusedAnew(t, "a CONNECT with the grant that "+brokers[at].name+" ended", 1-at, grant)
				}
			})
		}
		if !passed {
			// A broker that permitted the call need not have taken the change, so nothing waits for it to.
			t.Logf("the test ends here, since a use after the change at %s on %s failed", brokers[change.at].name, change.on)
			return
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
	refusedAnew(t, "a new connection of the ended grant after the restart", 1, ended)
	carried(t, "a call of the grant the changes leave alone, after the restart,", 1, kept[1], false, "/v1/restarted")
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

// holdAdmission makes the next call that a broker is to admit wait in the read that admits it. It returns what
// the test runs while that call, named what, is out: it waits for the read, runs check while the read waits,
// and lets it go on. The call took its policies before that read, and a broker serves no earlier revision
// after a later one, so where check finds the revision before a change served, the call took no later one.
//
// A lock on a table that the read joins is what holds it. The lock has a connection of its own, so f.conn
// looks at the waiting read from outside the lock's transaction: inside one, pg_stat_activity keeps what it
// said first. The database lets the lock go once it has stood for 30 seconds, and the end of t does too.
func holdAdmission(t *testing.T, f *fleet, what string, check func()) (during func(answered <-chan struct{})) {
	t.Helper()
	conn := connectToBroker(t, f.databaseURL)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = conn.Close(ctx)
	})
	lock, err := conn.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin the transaction that holds the admission: %v", err)
	}
	for _, statement := range []string{
		`set local lock_timeout = '10s'`,
		`set local idle_in_transaction_session_timeout = '30s'`,
		`lock table airlock_placeholders in access exclusive mode`,
	} {
		if _, err := lock.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var holder int
	if err := lock.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatalf("read which process of the database holds the lock: %v", err)
	}
	// waiting is how many admission reads wait for this lock and for nothing else, which they are, and the
	// start of each statement that waits so, for a failure to show.
	waiting := func() (reads int, which, all string) {
		t.Helper()
		if err := f.conn.QueryRow(testwait.Context(t), `select
				count(*) filter (where left(a.query, length($2::text)) = $2::text),
				coalesce(string_agg(format('%s since %s', a.pid, a.query_start), ', ') filter (where left(a.query, length($2::text)) = $2::text), ''),
				coalesce(string_agg(left(a.query, 120), '; '), '')
			from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.backend_type = 'client backend' and a.state = 'active'
				and a.wait_event_type = 'Lock' and a.wait_event = 'relation'
				and not l.granted and l.locktype = 'relation' and l.mode = 'AccessShareLock'
				and l.database = (select oid from pg_database where datname = current_database())
				and l.relation = 'airlock_placeholders'::regclass
				and pg_blocking_pids(a.pid) = array[$1::int]`, holder, admissionRead).Scan(&reads, &which, &all); err != nil {
			t.Fatalf("read what waits for the lock: %v", err)
		}
		return reads, which, all
	}
	return func(answered <-chan struct{}) {
		t.Helper()
		var held string
		testwait.Until(t, what+" to wait in the read that admits it", func() (string, bool) {
			select {
			case <-answered:
				t.Fatalf("%s was over before it was seen to wait in the read that admits it", what)
			default:
			}
			reads, which, all := waiting()
			held = which
			return "waiting for the lock: " + all, reads == 1
		})
		check()
		if reads, which, _ := waiting(); reads != 1 || which != held {
			t.Fatalf("%s did not wait in one read through the checks: first %q, then %q", what, held, which)
		}
		if err := lock.Rollback(testwait.Context(t)); err != nil {
			t.Fatalf("let %s go on: %v; the lock was to stand until now", what, err)
		}
	}
}

// seenTransport says whether its last request went on a connection that was open before it. during, where a
// test sets it, runs once, while the next request is out, on the goroutine that sent the request, so that it
// may end the test. answered closes when the request is over.
type seenTransport struct {
	*http.Transport
	reused bool
	during func(answered <-chan struct{})
}

func (s *seenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotConn: func(got httptrace.GotConnInfo) { s.reused = got.Reused },
	}))
	during := s.during
	if during == nil {
		return s.Transport.RoundTrip(r)
	}
	s.during = nil
	// The request ends here only where during ends the test: its answer's body is still to be read.
	ctx, cancel := context.WithCancel(r.Context())
	returned := false
	defer func() {
		if !returned {
			cancel()
		}
	}()
	var answer *http.Response
	var err error
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		answer, err = s.Transport.RoundTrip(r.WithContext(ctx))
	}()
	during(answered)
	returned = true
	<-answered
	return answer, err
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
