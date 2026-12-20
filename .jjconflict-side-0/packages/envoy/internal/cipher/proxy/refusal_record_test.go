// packages/envoy/internal/cipher/proxy/refusal_record_test.go
//
// The airlock's half of the refusal record (internal/cipher/api's refusal_record_test.go is the
// API port's half): a refusal driven through each place the proxy port refuses a call, on the
// real proxy of the rig, reading the one record refuse writes under answer.RefusalMessage, the
// answer id the answer carries in its X-Broker-Answer-Id header and at the end of its text body,
// and the answer's count on broker_answers_total. Then the answers that are no refusal: each
// carries its id, writes no record, and is counted.
package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The places the proxy port refuses a call, each one no other row drives: the eight of the
// outer server and the 407 among them, and the refusals of a call to a bound host that bound.go,
// azure.go and aws.go hand to refuse.
const (
	siteNotAProxyRequest = "proxy.go serveProxy: a request that is no proxy request (400)"
	siteCredential       = "proxy.go refuseCredential: a credential that opens nothing (407)"
	siteGrantRefused     = "proxy.go serveProxy: a grant the broker refuses (403)"
	siteHeldConnection   = "proxy.go serveProxy: a grant whose session acts for a person Dispatch holds (403)"
	siteConnectTarget    = "connect.go serveConnect: a CONNECT target that is no host and port (400)"
	siteConnectAddress   = "connect.go serveConnect: an address the proxy never dials (403)"
	sitePlainBound       = "proxy.go servePlain: plain http to a bound host (403)"
	sitePlainAddress     = "proxy.go servePlain: an address the proxy never dials (403)"
	siteBoundConnection  = "bound.go serveBound: a grant that ended on an open connection"
	siteHeldRequest      = "bound.go serveBound: a person Dispatch held after their connection opened"
	siteProtocolSwitch   = "bound.go serveBound: a CONNECT on a connection the proxy decrypted"
	siteBoundValues      = "bound.go serveBound: a grant the release checks refuse"
	siteBoundDecision    = "bound.go serveBound: a request the decision refuses"
	siteAWSSignature     = "bound.go serveBound: an AWS call the airlock will not sign"
	siteAppToken         = "bound.go serveBound: the App's JSON Web Token outside GET and HEAD under /app"
	siteBoundCut         = "bound.go serveBound: a call whose grant ended before its service answered"
	siteFederatedSwap    = "bound.go serveBound: the federated token outside an exchange"
	siteAzureAssertion   = "azure.go exchangeToken: a token request that is not this grant's"
	siteAzureBound       = "azure.go exchangeToken: a token request as an application the document does not name"
)

// refusalSites is every site above, in the order the table names them.
var refusalSites = []string{
	siteNotAProxyRequest, siteCredential, siteGrantRefused, siteHeldConnection, siteConnectTarget,
	siteConnectAddress, sitePlainBound, sitePlainAddress, siteBoundConnection, siteHeldRequest,
	siteProtocolSwitch, siteBoundValues, siteBoundDecision, siteAWSSignature, siteAppToken, siteBoundCut,
	siteFederatedSwap, siteAzureAssertion, siteAzureBound,
}

// answerIDPattern is an answer id: 16 random bytes, in hex (answer.NewID).
var answerIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// proxyAnswer is one answer of the proxy port as its client read it.
type proxyAnswer struct {
	status int
	header http.Header
	body   string
}

func (a proxyAnswer) id() string { return a.header.Get(answer.Header) }

// answeredBy reads what the rig's helpers answer.
func answeredBy(response *http.Response, body string) proxyAnswer {
	return proxyAnswer{status: response.StatusCode, header: response.Header, body: body}
}

// connectAnswer is the answer to one CONNECT of target with the header lines given.
func connectAnswer(t *testing.T, r *rig, target string, headers ...string) proxyAnswer {
	t.Helper()
	response, _, _ := r.connectRaw(target, headers...)
	return answeredBy(response, bodyOf(t, response))
}

// answersCounted is registry's broker_answers_total sample naming labels, 0 when it has none.
func answersCounted(t *testing.T, registry *metrics.Registry, labels string) int {
	t.Helper()
	w := httptest.NewRecorder()
	registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "broker_answers_total{"+labels+"} "); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("broker_answers_total{%s} is no count: %q", labels, value)
			}
			return n
		}
	}
	return 0
}

// answersCountedReach waits for registry's sample naming labels to reach want: an answer is
// counted once its handler returns, which for a streamed answer is after the client has read
// it. A count past want fails the row.
func answersCountedReach(t *testing.T, registry *metrics.Registry, labels string, want int) {
	t.Helper()
	got := testwait.Until(t, fmt.Sprintf("broker_answers_total{%s} to reach %d", labels, want), func() (int, bool) {
		got := answersCounted(t, registry, labels)
		return got, got >= want
	})
	if got != want {
		t.Errorf("broker_answers_total{%s} = %d; want %d", labels, got, want)
	}
}

// linesNaming is every line of lines that names the answer id.
func linesNaming(lines []logLine, id string) []logLine {
	var naming []logLine
	for _, line := range lines {
		if line.fields["answer_id"] == id {
			naming = append(naming, line)
		}
	}
	return naming
}

// boundCaller is the caller a line names for the rig's grant.
const boundCaller = testGrantID + "@" + testEnrollID

// TestEveryRefusalOfTheAirlockWritesOneRecord drives a refusal through each place the proxy port
// refuses a call, the 407 among them, and reads what each leaves: exactly one record under
// answer.RefusalMessage at WARN, naming the code, the reason, the caller (class airlock, and the
// grant once the proxy password proved one), the secret the call was handled for once one was
// chosen and how many that is (secrets_count, and never secrets_omitted), the host, the client's
// address (client_address, the loopback address the rig's client connected from), and the
// answer id, which the answer carries in its X-Broker-Answer-Id header and at the end of its text
// body; no call line beside it; and the refusal counted. No record holds a value or a placeholder.
// The hold's two rows need Postgres (storetest.Open), so they skip when BROKER_TEST_DATABASE_URL
// is unset. The check that the table drove every site then leaves their sites out and logs them;
// with a database every site counts.
func TestEveryRefusalOfTheAirlockWritesOneRecord(t *testing.T) {
	registry := metrics.New()
	answers := answer.NewAnswers(registry)
	plain := func(t *testing.T) *rig { return newRig(t, Options{Answers: answers}) }
	refused := fmt.Errorf("%w: AUTO_TOKEN", requests.ErrSecretNotInStore)
	chain := fmt.Errorf("%w: record 9f2c: stored body does not reproduce its id", requests.ErrGrantChainInvalid)
	// held is the rig of the hold's row being driven, which its drive moves into the hold: the
	// rig a real gate stands in front of (heldRig), set by that row's rig, as the rows run one at
	// a time.
	var held *heldRig
	holding := func(t *testing.T) *rig {
		held = newHeldRig(t, registry, answers)
		return held.rig
	}

	drove := map[string]bool{}
	needsDatabase := map[string]bool{}
	for _, row := range []struct {
		site, name string
		rig        func(t *testing.T) *rig
		drive      func(t *testing.T, r *rig) proxyAnswer
		status     int
		code       string
		reason     string
		caller     string
		secrets    []string
		host       string
		path       string
		// challenge is the Proxy-Authenticate the answer carries, "" for none.
		challenge string
		// database says the row's rig needs Postgres: storetest.Open skips the row when
		// BROKER_TEST_DATABASE_URL is unset.
		database bool
	}{
		{
			site: siteNotAProxyRequest, name: "an ordinary GET of the port", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				response, err := http.DefaultClient.Do(r.healthzRequest(t))
				if err != nil {
					t.Fatalf("GET the proxy port: %v", err)
				}
				return answeredBy(response, bodyOf(t, response))
			},
			status: http.StatusBadRequest, code: codeNotAProxyRequest,
			reason: "not a proxy request: this port takes CONNECT and absolute-URL proxy requests alone",
			host:   "127.0.0.1", path: "/healthz",
		},
		{
			site: siteCredential, name: "a CONNECT that carries no credential", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return connectAnswer(t, r, net.JoinHostPort(tunnelHost, "443"))
			},
			status: http.StatusProxyAuthRequired, code: codeProxyCredential,
			reason: "this port takes a Proxy-Authorization: Basic credential whose password is a placeholder of a live grant, and this request carries none",
			host:   tunnelHost, challenge: `Basic realm="airlock"`,
		},
		{
			site: siteCredential, name: "a CONNECT whose grant has ended", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
				return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			},
			status: http.StatusProxyAuthRequired, code: codeGrantNotLive, reason: requests.ErrGrantNotLive.Error(),
			host: boundHost, challenge: `Basic realm="airlock"`,
		},
		{
			site: siteGrantRefused, name: "a CONNECT whose grant the broker refuses", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.grants.refuseConnection(workerPlaceholder, refused)
				return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			},
			status: http.StatusForbidden, code: codeSecretNotInStore, reason: refused.Error(), host: boundHost,
		},
		{
			site: siteHeldConnection, name: "a CONNECT of ada's grant once Dispatch holds her", rig: holding, database: true,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				held.dispatch.SetHeld(heldPerson, true)
				return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			},
			status: http.StatusForbidden, code: "MEMBERSHIP_HELD", reason: adaHeld, caller: boundCaller, host: boundHost,
		},
		{
			site: siteConnectTarget, name: "a CONNECT of a bracketed address with no port", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return connectAnswer(t, r, "[::1]", basic(workerPlaceholder))
			},
			status: http.StatusBadRequest, code: codeConnectTarget, reason: "[::1] is no host and port",
			caller: boundCaller, host: "[::1]",
		},
		{
			site: siteConnectAddress, name: "a CONNECT of a loopback address", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return connectAnswer(t, r, "127.0.0.1:443", basic(workerPlaceholder))
			},
			status: http.StatusForbidden, code: codeAddressRefused,
			reason: "127.0.0.1 resolves to 127.0.0.1, a loopback IPv4 address, which this proxy never dials",
			caller: boundCaller, host: "127.0.0.1",
		},
		{
			site: sitePlainBound, name: "a plain-http call to the bound host", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.get(r.client(workerPlaceholder), "http://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusForbidden, code: codePlainHTTP,
			reason: "refusing plain http to " + boundHost + ", a host behind the airlock: a secret of this grant may reach it only inside TLS, so ask for it over https",
			caller: boundCaller, host: boundHost, path: "/v1/things",
		},
		{
			site: sitePlainAddress, name: "a plain-http call to a private address", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.get(r.client(workerPlaceholder), "http://10.1.2.3/v1/things"))
			},
			status: http.StatusForbidden, code: codeAddressRefused,
			reason: "10.1.2.3 resolves to 10.1.2.3, a private IPv4 address, which this proxy never dials",
			caller: boundCaller, host: "10.1.2.3", path: "/v1/things",
		},
		{
			site: siteBoundConnection, name: "the second call of a connection whose grant ended after the first", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				client := r.client(workerPlaceholder)
				if first, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder); first.StatusCode != http.StatusOK {
					t.Fatalf("the first call answered %d %q; want 200", first.StatusCode, body)
				}
				r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
				return answeredBy(r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusProxyAuthRequired, code: codeGrantNotLive, reason: requests.ErrGrantNotLive.Error(),
			caller: boundCaller, host: boundHost, path: "/v1/things",
		},
		{
			site: siteHeldRequest, name: "the second call of ada's connection, Dispatch holding her since the first", rig: holding, database: true,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				client := r.client(workerPlaceholder)
				if first, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder); first.StatusCode != http.StatusOK {
					t.Fatalf("the first call answered %d %q; want 200", first.StatusCode, body)
				}
				held.dispatch.SetHeld(heldPerson, true)
				held.passThirtySeconds()
				return answeredBy(r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusForbidden, code: "MEMBERSHIP_HELD", reason: adaHeld,
			caller: boundCaller, host: boundHost, path: "/v1/things",
		},
		{
			site: siteProtocolSwitch, name: "a CONNECT written inside the decrypted connection", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				_, conn, _ := r.connectRaw(net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
				decrypted := tls.Client(conn, &tls.Config{RootCAs: r.trust, ServerName: boundHost})
				t.Cleanup(func() { decrypted.Close() })
				if _, err := decrypted.Write([]byte("CONNECT " + boundHost + ":443 HTTP/1.1\r\nHost: " + boundHost + ":443\r\n\r\n")); err != nil {
					t.Fatalf("write the CONNECT: %v", err)
				}
				response, err := http.ReadResponse(bufio.NewReader(decrypted), &http.Request{Method: http.MethodConnect})
				if err != nil {
					t.Fatalf("read the answer to the CONNECT: %v", err)
				}
				return answeredBy(response, bodyOf(t, response))
			},
			status: http.StatusForbidden, code: codeProtocolSwitch,
			reason: "refusing a CONNECT inside a connection the proxy decrypted: it would open a tunnel to the service whose bytes the proxy does not read",
			caller: boundCaller, host: boundHost, path: "",
		},
		{
			site: siteBoundValues, name: "a grant whose approval chain no longer verifies", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.grants.refuseValues(chain)
				return answeredBy(r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusForbidden, code: codeGrantChain, reason: chain.Error(),
			caller: boundCaller, secrets: []string{workerName}, host: boundHost, path: "/v1/things",
		},
		{
			site: siteBoundDecision, name: "a path with a dot segment", rig: plain,
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/../admin/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusForbidden, code: codeNotAllowed, reason: "path has a dot segment",
			caller: boundCaller, secrets: []string{workerName}, host: boundHost, path: "/v1/../admin/things",
		},
		{
			site: siteAWSSignature, name: "a call signed with Signature Version 4a",
			rig: func(t *testing.T) *rig {
				r := newRuledRig(t, awsRules(), Options{Answers: answers})
				awsGrant(r, false)
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				request, err := http.NewRequest(http.MethodGet, "https://"+boundHost+"/v1/things", nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", sigV4aScheme+" Credential="+awsKeyPlaceholder+"/20260101/"+awsRegion+"/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature="+strings.Repeat("0", 96))
				request.Header.Set("X-Amz-Region-Set", "*")
				request.Header.Set("X-Amz-Date", "20260101T000000Z")
				return answeredBy(sendAWS(t, r.client(awsKeyPlaceholder), request))
			},
			status: http.StatusForbidden, code: codeAWSSignature,
			reason: "refusing Signature Version 4a (" + sigV4aScheme + "): the airlock signs again with Signature Version 4 alone",
			caller: boundCaller, secrets: []string{awsName}, host: boundHost, path: "/v1/things",
		},
		{
			site: siteAppToken, name: "a POST under /app carrying the App's JSON Web Token's placeholder",
			rig: func(t *testing.T) *rig {
				r := newRig(t, Options{Answers: answers, GitHubAPIHost: boundHost})
				r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
					workerName: {Slots: map[string]string{requests.SlotValue: workerValue}, Type: "github-app", GitHubValue: githubname.ValueApp},
				})
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.do(r.client(workerPlaceholder), http.MethodPost, "https://"+boundHost+"/app/installations/1/access_tokens", "", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusForbidden, code: codeAppTokenRefused,
			reason: "the App's JSON Web Token goes into GET and HEAD under /app on " + boundHost + " alone",
			caller: boundCaller, secrets: []string{workerName}, host: boundHost, path: "/app/installations/1/access_tokens",
		},
		{
			site: siteBoundCut, name: "a long poll whose grant ended while its service had not answered",
			rig: func(t *testing.T) *rig { return newRig(t, Options{Answers: answers, Clock: fakeClock()}) },
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.answerWith(func(_ http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
					<-request.Context().Done()
					return true
				})
				done := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+"/v1/poll", "", "Authorization", "Bearer "+workerPlaceholder)
				// The grant ends once the call has reached the service, which is when the
				// call is waiting on its answer, and the watcher reads it at its next interval.
				r.awaitSent(t, "the long poll to reach the service")
				r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
				r.watchTick(t)
				got := testwait.Receive(t, "the long poll to be answered once the watcher read its ended grant", done)
				if got.err != nil {
					t.Fatalf("the long poll through the proxy: %v", got.err)
				}
				return answeredBy(got.answer, got.body)
			},
			status: http.StatusProxyAuthRequired, code: codeGrantNotLive, reason: requests.ErrGrantNotLive.Error(),
			caller: boundCaller, secrets: []string{workerName}, host: boundHost, path: "/v1/poll",
		},
		{
			site: siteFederatedSwap, name: "a GET carrying the federated token's placeholder",
			rig: func(t *testing.T) *rig {
				r, _ := newAzureRig(t, Options{Answers: answers})
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.get(r.client(azureFederatedPlaceholder), "https://"+boundHost+"/v1/subscriptions", "Authorization", "Bearer "+azureFederatedPlaceholder))
			},
			status: http.StatusForbidden, code: codeFederatedSwap,
			reason: "refusing to swap " + azureName + "'s federated token into a request that is no token request: that token leaves the broker only in an exchange at the token authority",
			caller: boundCaller, secrets: []string{azureName}, host: boundHost, path: "/v1/subscriptions",
		},
		{
			site: siteAzureAssertion, name: "a token request carrying an assertion of its own",
			rig: func(t *testing.T) *rig {
				r, _ := newAzureRig(t, Options{Answers: answers})
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(tokenRequest(t, r, r.client(azureFederatedPlaceholder), "an.assertion.of.its.own"))
			},
			status: http.StatusForbidden, code: codeTokenAssertion,
			reason: "refusing a token request whose client_assertion is not this grant's placeholder",
			caller: boundCaller, secrets: []string{azureName}, host: boundHost, path: azureTokenPath,
		},
		{
			site: siteAzureBound, name: "a token request naming another client_id",
			rig: func(t *testing.T) *rig {
				r, _ := newAzureRig(t, Options{Answers: answers})
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				form := tokenForm(azureFederatedPlaceholder)
				form.Set("client_id", azureOtherClientID)
				return answeredBy(tokenRequestAt(t, r, r.client(azureFederatedPlaceholder), azureTokenPath, form))
			},
			status: http.StatusForbidden, code: codeTokenApplication,
			reason: "refusing an exchange of " + azureName + "'s federated token whose client_id is not the application " + azureName + "'s secret names",
			caller: boundCaller, secrets: []string{azureName}, host: boundHost, path: azureTokenPath,
		},
	} {
		if row.database {
			needsDatabase[row.site] = true
		}
		t.Run(row.site+": "+row.name, func(t *testing.T) {
			r := row.rig(t)
			labels := `outcome="refused",code="` + row.code + `",caller_class="` + answer.CallerAirlock + `"`
			before := answersCounted(t, registry, labels)
			got := row.drive(t, r)
			drove[row.site] = true
			id := got.id()
			if !answerIDPattern.MatchString(id) {
				t.Fatalf("%s: the answer carries %s %q, want an answer id (%d %q)", row.site, answer.Header, id, got.status, got.body)
			}
			if got.status != row.status {
				t.Fatalf("%s: the answer is %d %q, want %d", row.site, got.status, got.body, row.status)
			}
			if want := "airlock: " + row.reason + " (answer " + id + ")\n"; got.body != want {
				t.Errorf("%s: the body is %q, want %q, ending with the answer id", row.site, got.body, want)
			}
			if challenge := got.header.Get("Proxy-Authenticate"); challenge != row.challenge {
				t.Errorf("%s: Proxy-Authenticate = %q, want %q", row.site, challenge, row.challenge)
			}

			records := linesNaming(r.logs.refusals(), id)
			if len(records) != 1 {
				t.Fatalf("%s: the refusal wrote %d records under %q naming its answer id, want 1: %v", row.site, len(records), answer.RefusalMessage, r.logs.refusals())
			}
			record := records[0]
			if record.level != slog.LevelWarn {
				t.Errorf("%s: the record is at %v, want WARN", row.site, record.level)
			}
			secrets := row.secrets
			if secrets == nil {
				secrets = []string{}
			}
			for field, want := range map[string]any{
				"status": int64(row.status), "code": row.code, "reason": row.reason, "caller_class": answer.CallerAirlock,
				"caller": row.caller, "secrets": secrets, "secrets_count": len(secrets), "host": row.host, "path": row.path, "route": "",
			} {
				if fmt.Sprint(record.fields[field]) != fmt.Sprint(want) {
					t.Errorf("%s: the record's %s is %v, want %v: %v", row.site, field, record.fields[field], want, record.fields)
				}
			}
			if omitted, carried := record.fields["secrets_omitted"]; carried {
				t.Errorf("%s: the record carries secrets_omitted %v for a call that named one secret at most: %v", row.site, omitted, record.fields)
			}
			if address, port, err := net.SplitHostPort(fmt.Sprint(record.fields["client_address"])); err != nil || address != "127.0.0.1" || port == "" {
				t.Errorf("%s: the record's client_address is %v, want the loopback address and port the rig's client connected from: %v", row.site, record.fields["client_address"], record.fields)
			}
			for _, never := range []string{workerValue, workerPlaceholder, azureRealFederated, azureFederatedPlaceholder, awsRealSecret, awsKeyPlaceholder} {
				if strings.Contains(fmt.Sprint(record.fields), never) {
					t.Errorf("%s: the record holds %q: %v", row.site, never, record.fields)
				}
			}
			if calls := linesNaming(r.logs.calls(), id); len(calls) != 0 {
				t.Errorf("%s: the refusal also wrote the call lines %v, want its record alone", row.site, calls)
			}
			if after := answersCounted(t, registry, labels); after != before+1 {
				t.Errorf("%s: broker_answers_total{%s} went from %d to %d, want one more", row.site, labels, before, after)
			}
		})
	}
	noDatabase := os.Getenv(storetest.DatabaseURLEnv) == ""
	var missing, leftOut []string
	for _, site := range refusalSites {
		switch {
		case drove[site]:
		case noDatabase && needsDatabase[site]:
			leftOut = append(leftOut, site)
		default:
			missing = append(missing, site)
		}
	}
	if len(leftOut) != 0 {
		t.Logf("%s is unset, so the rows that need Postgres skipped; the check leaves out their sites %v", storetest.DatabaseURLEnv, leftOut)
	}
	if len(drove)+len(leftOut) < len(refusalSites) || len(missing) != 0 {
		t.Fatalf("the table drove %d of the proxy port's %d refusal sites; it never drove %v", len(drove), len(refusalSites), missing)
	}
}

// TestAnAirlockRefusalNamesItsClient: a refusal of the proxy port names the client that sent it,
// a refusal before the proxy password proved a grant among them, whose caller is empty: the 407
// to a CONNECT that carries no credential (PROXY_CREDENTIAL_INVALID), the challenge git answers at
// once, and the 407 to a password no live grant holds (GRANT_NOT_LIVE), which a command sends
// again on each call until it asks for a new grant. Each line names client_address, the address
// of the connection the CONNECT came on, as the rig's client dialled it. The refusal of a
// placeholder no grant was read for names placeholder_sha256_prefix, the first 16 hexadecimal
// characters of the placeholder's SHA-256, for a release's placeholder, a minted capability's
// and one under a kind's own placeholder_prefix alike, and never the whole hash. Only a password
// that is one whole placeholder is hashed: a password that is no placeholder is named by nothing,
// not even by its hash, and neither is a near-miss - a placeholder one character short or one
// long, a whole placeholder inside other text, one whose last character is outside the alphabet,
// and a kind's placeholder with a letter before its prefix. A refusal once the password proved a
// grant names the grant and its enrollment as its caller, and the session and the runtime that
// enrollment names. No line, as the broker writes it, holds the password, and none holds a
// placeholder the mask had to hide.
//
// The named revert: drop client_address from refusalFields' extras, and every row fails; drop the
// placeholder check from presentedPlaceholder, and the row of a password that is no placeholder
// and the near-miss rows fail; hash whatever placeholder the password holds rather than the
// password alone, and the near-miss rows fail.
func TestAnAirlockRefusalNamesItsClient(t *testing.T) {
	// guessable is a password a person might type, whose hash a dictionary turns back into it.
	const guessable = "hunter2"
	// kindPrefix is a kind's own placeholder_prefix, which the rows that name it put on the first
	// kind of the rig's rules, and kindPlaceholder a whole placeholder under it.
	const (
		kindPrefix      = "tml-"
		kindPlaceholder = kindPrefix + "0123456789abcdef0123456789abcdef"
	)
	for _, row := range []struct {
		name string
		// password is the proxy password the CONNECT sends, "" for no Proxy-Authorization.
		password string
		// kindPrefix, where set, is the placeholder_prefix of the first kind of the rig's rules.
		kindPrefix string
		target     string
		ended      bool
		code       string
		caller     string
		// presented is the placeholder_sha256_prefix the line names, "" for none.
		presented        string
		session, runtime string
	}{
		{name: "a CONNECT that carries no credential", target: net.JoinHostPort(boundHost, "443"), code: codeProxyCredential},
		{
			name: "a CONNECT of a placeholder whose grant has ended", password: workerPlaceholder, ended: true,
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive, presented: placeholder.Hash(workerPlaceholder)[:16],
		},
		{
			name: "a CONNECT of a minted capability's placeholder no grant holds", password: mintedPlaceholder,
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive, presented: placeholder.Hash(mintedPlaceholder)[:16],
		},
		{
			name: "a CONNECT whose password is no placeholder", password: guessable,
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			name: "a CONNECT whose password is a placeholder one character short", password: workerPlaceholder[:len(workerPlaceholder)-1],
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			name: "a CONNECT whose password is a placeholder one character long", password: workerPlaceholder + "Q",
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			name: "a CONNECT whose password holds a whole placeholder inside other text", password: "x" + workerPlaceholder + "x",
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			name: "a CONNECT whose password is a placeholder ending in a character outside the alphabet", password: workerPlaceholder[:len(workerPlaceholder)-1] + "!",
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			name: "a CONNECT whose password is a kind's placeholder with a letter before its prefix", password: "h" + kindPlaceholder, kindPrefix: kindPrefix,
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive,
		},
		{
			// The control of the row above: the same placeholder alone, under the same rules, is
			// one whole placeholder, so the row above names nothing for the rule's sake and not
			// because the kind's prefix went unread.
			name: "a CONNECT whose password is a kind's whole placeholder", password: kindPlaceholder, kindPrefix: kindPrefix,
			target: net.JoinHostPort(boundHost, "443"), code: codeGrantNotLive, presented: placeholder.Hash(kindPlaceholder)[:16],
		},
		{
			name: "a CONNECT of a loopback address once the password proved a grant", password: workerPlaceholder,
			target: "127.0.0.1:443", code: codeAddressRefused, caller: boundCaller, session: testSession, runtime: testRuntime,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rules := testRules()
			if row.kindPrefix != "" {
				rules.Kinds[0].PlaceholderPrefix = row.kindPrefix
			}
			r := newRuledRig(t, rules, Options{})
			if row.ended {
				r.grants.refuseConnection(row.password, requests.ErrGrantNotLive)
			}
			var headers []string
			if row.password != "" {
				headers = append(headers, basic(row.password))
			}
			response, conn, _ := r.connectRaw(row.target, headers...)
			got := answeredBy(response, bodyOf(t, response))
			id := got.id()
			records := linesNaming(r.logs.refusals(), id)
			if len(records) != 1 {
				t.Fatalf("the refusal (%d %q) wrote %d records naming its answer id, want 1: %v", got.status, got.body, len(records), r.logs.refusals())
			}
			record := records[0]
			for field, want := range map[string]string{
				"code": row.code, "caller_class": answer.CallerAirlock, "caller": row.caller,
				"client_address": conn.LocalAddr().String(),
			} {
				if fmt.Sprint(record.fields[field]) != want {
					t.Errorf("the record's %s is %v, want %q: %v", field, record.fields[field], want, record.fields)
				}
			}
			for field, want := range map[string]string{
				"placeholder_sha256_prefix": row.presented, "session": row.session, "runtime": row.runtime,
			} {
				value, named := record.fields[field]
				switch {
				case want == "" && named:
					t.Errorf("the record names %s %v, want none: %v", field, value, record.fields)
				case want != "" && fmt.Sprint(value) != want:
					t.Errorf("the record's %s is %v, want %q: %v", field, value, want, record.fields)
				}
			}

			var written string
			for line := range strings.Lines(r.logs.written.String()) {
				if strings.Contains(line, answer.RefusalMessage) && strings.Contains(line, id) {
					written = line
				}
			}
			if written == "" {
				t.Fatalf("the broker wrote no refusal line naming the answer id %s: %s", id, r.logs.written.String())
			}
			if strings.Contains(written, logmask.Mark) {
				t.Errorf("the written line holds %q, so a field of it held a placeholder: %s", logmask.Mark, written)
			}
			if row.password != "" {
				hash := placeholder.Hash(row.password)
				if strings.Contains(written, row.password) || strings.Contains(written, hash) {
					t.Errorf("the written line holds the password or its whole hash: %s", written)
				}
				if row.presented == "" && strings.Contains(written, hash[:16]) {
					t.Errorf("the written line names a password that is no placeholder by its hash: %s", written)
				}
			}
		})
	}
}

// TestAnAirlockRefusalOfAnEndedGrantNamesItsSessionAndWhy: a password whose grant the broker still
// holds a row of, but which is not live (requests.EndedGrant), is refused 407 GRANT_NOT_LIVE in
// ErrGrantNotLive's words, as every ended grant is, and its refusal line names what that row says:
// the grant as placeholder_grant, its enrollment's session and runtime, why the grant is not live
// (not_live), when that end came (ended_at) and who revoked it (revoked_by), where someone did,
// beside the start of the password's hash. A connection whose grant ended after it opened names
// the grant as its caller, as before, and why it ended beside it. The answer names none of the
// row: a command reads the same 407 as before. A password no row holds names none of it either,
// the control.
//
// The named revert: drop the ended grant from refuseRead's call (c.ended), and the CONNECT rows
// name no grant, session or end; drop it from serveBound's, and the open connection's row names no
// end.
func TestAnAirlockRefusalOfAnEndedGrantNamesItsSessionAndWhy(t *testing.T) {
	endedAt := time.Date(2026, 12, 18, 2, 21, 0, 0, time.UTC)
	const (
		endedGrant   = "grant-00000009"
		endedSession = "session-00000009"
		endedRuntime = "runtime-00000009"
		revoker      = "session:enrollment-00000009"
	)
	revoked := &requests.EndedGrant{GrantID: endedGrant, SessionID: endedSession, RuntimeID: endedRuntime,
		Why: requests.GrantRevoked, At: endedAt, RevokedBy: revoker}
	expired := &requests.EndedGrant{GrantID: endedGrant, SessionID: endedSession, RuntimeID: endedRuntime,
		Why: requests.GrantExpired, At: endedAt}
	connect := func(t *testing.T, r *rig, why error) proxyAnswer {
		r.grants.refuseConnection(workerPlaceholder, why)
		return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
	}
	secondCall := func(t *testing.T, r *rig, why error) proxyAnswer {
		client := r.client(workerPlaceholder)
		if first, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder); first.StatusCode != http.StatusOK {
			t.Fatalf("the first call answered %d %q; want 200", first.StatusCode, body)
		}
		r.grants.refuseConnection(workerPlaceholder, why)
		return answeredBy(r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
	}
	presented := placeholder.Hash(workerPlaceholder)[:16]
	for _, row := range []struct {
		name  string
		why   error
		drive func(t *testing.T, r *rig, why error) proxyAnswer
		// named is each field the line names, with its value as fmt.Sprint writes it; absent is
		// each field it must not name.
		named  map[string]string
		absent []string
		// endedAt says the line names ended_at, as endedAt.
		endedAt bool
	}{
		{
			name: "a CONNECT of a placeholder whose grant its session revoked", why: revoked, drive: connect,
			named: map[string]string{
				"caller": "", "placeholder_grant": endedGrant, "session": endedSession, "runtime": endedRuntime,
				"not_live": requests.GrantRevoked, "revoked_by": revoker, "placeholder_sha256_prefix": presented,
			},
			endedAt: true,
		},
		{
			name: "a CONNECT of a placeholder whose grant expired", why: expired, drive: connect,
			named: map[string]string{
				"caller": "", "placeholder_grant": endedGrant, "session": endedSession, "runtime": endedRuntime,
				"not_live": requests.GrantExpired, "placeholder_sha256_prefix": presented,
			},
			absent: []string{"revoked_by"}, endedAt: true,
		},
		{
			name: "the second call of a connection whose grant was revoked after the first", why: revoked, drive: secondCall,
			named: map[string]string{
				"caller": boundCaller, "session": testSession, "runtime": testRuntime,
				"not_live": requests.GrantRevoked, "revoked_by": revoker,
			},
			absent: []string{"placeholder_grant", "placeholder_sha256_prefix"}, endedAt: true,
		},
		{
			name: "a CONNECT of a placeholder no row holds", why: requests.ErrGrantNotLive, drive: connect,
			named:  map[string]string{"caller": "", "placeholder_sha256_prefix": presented},
			absent: []string{"placeholder_grant", "session", "runtime", "not_live", "ended_at", "revoked_by"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			got := row.drive(t, r, row.why)
			if got.status != http.StatusProxyAuthRequired || !strings.Contains(got.body, requests.ErrGrantNotLive.Error()) {
				t.Fatalf("the refusal answered %d %q, want 407 in ErrGrantNotLive's words", got.status, got.body)
			}
			for _, held := range []string{endedGrant, endedSession, endedRuntime, revoker} {
				if strings.Contains(got.body, held) {
					t.Errorf("the answer names %q, which the line names and the answer does not: %q", held, got.body)
				}
			}
			records := linesNaming(r.logs.refusals(), got.id())
			if len(records) != 1 {
				t.Fatalf("the refusal wrote %d records naming its answer id, want 1: %v", len(records), r.logs.refusals())
			}
			fields := records[0].fields
			if fields["code"] != codeGrantNotLive {
				t.Errorf("the record's code is %v, want %s: %v", fields["code"], codeGrantNotLive, fields)
			}
			for field, want := range row.named {
				if fmt.Sprint(fields[field]) != want {
					t.Errorf("the record's %s is %v, want %q: %v", field, fields[field], want, fields)
				}
			}
			for _, field := range row.absent {
				if value, named := fields[field]; named {
					t.Errorf("the record names %s %v, want none: %v", field, value, fields)
				}
			}
			if at, _ := fields["ended_at"].(time.Time); row.endedAt && !at.Equal(endedAt) {
				t.Errorf("the record's ended_at is %v, want %v: %v", fields["ended_at"], endedAt, fields)
			}
		})
	}
}

// TestAnAirlockRefusalLineStaysUnderOneLogEntryWhateverHostTheCallerNames: a refusal's line on
// the proxy port is the one record of that refusal, so it must fit one Cloud Logging entry,
// 262,144 bytes, which Cloud Logging refuses past and GKE drops a jsonPayload entry past. Its
// host field is cut to 256 bytes, and so must be every other field that holds the caller's host:
// the reason of a CONNECT target that is no host and port, and of a name that does not resolve,
// on a CONNECT and on a plain proxy request, names the host, and net/http hands the handler an
// authority of up to a mebibyte. Each row writes its line through the broker's own JSON handler
// (logging.NewCloudHandler), so its size is the entry's.
//
// The named revert: put the caller's whole host into the reason (r.Host and checkedAddresses'
// error, as at 49bc87bc); each row's line is then about 300 KB and this test fails.
func TestAnAirlockRefusalLineStaysUnderOneLogEntryWhateverHostTheCallerNames(t *testing.T) {
	const entryLimit = 256 << 10
	long := strings.Repeat("a", 300000)
	driven := 0
	for _, row := range []struct {
		name   string
		status int
		send   func(r *rig) *http.Response
	}{
		{"a CONNECT target that does not resolve", http.StatusForbidden, func(r *rig) *http.Response {
			answer, _, _ := r.connectRaw(long+":443", basic(workerPlaceholder))
			return answer
		}},
		{"a CONNECT target that is no host and port", http.StatusBadRequest, func(r *rig) *http.Response {
			answer, _, _ := r.connectRaw(long+"]", basic(workerPlaceholder))
			return answer
		}},
		{"a plain proxy request to a host that does not resolve", http.StatusForbidden, func(r *rig) *http.Response {
			answer, _ := r.get(r.client(workerPlaceholder), "http://"+long+"/")
			return answer
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			driven++
			r := newRig(t, Options{})
			response := row.send(r)
			id := response.Header.Get(answer.Header)
			if response.StatusCode != row.status || id == "" {
				t.Fatalf("the answer is %d with answer id %q, want %d with one", response.StatusCode, id, row.status)
			}
			var lines []string
			for _, record := range r.logs.Records() {
				if record.Message != answer.RefusalMessage {
					continue
				}
				named := false
				record.Attrs(func(a slog.Attr) bool {
					named = named || (a.Key == "answer_id" && a.Value.String() == id)
					return true
				})
				if !named {
					continue
				}
				out := &logtest.Buffer{}
				if err := logging.NewCloudHandler(out).Handle(context.Background(), record); err != nil {
					t.Fatalf("write the refusal's line: %v", err)
				}
				lines = append(lines, out.String())
			}
			if len(lines) != 1 {
				t.Fatalf("the refusal wrote %d lines naming its answer id, want 1", len(lines))
			}
			if size := len(lines[0]); size >= entryLimit {
				t.Fatalf("the refusal's line is %d bytes, want under the %d bytes of one Cloud Logging entry", size, entryLimit)
			}
		})
	}
	if driven != 3 {
		t.Fatalf("the table drove %d rows, want 3", driven)
	}
}

// TestEveryAnswerOfTheAirlockThatIsNoRefusalIsCountedAndWritesNoRecord: a call the airlock
// carried writes its one call line, a failure keeps the line its writer writes, and neither
// writes a refusal record; each carries its answer id and is counted, a carried call served
// whatever the service answered, and a failure failed under its code. A token endpoint's 429 the
// proxy forwards is no refusal record either, as a 429 of the API port is none: it keeps its
// call line and is counted rate_limited. A call to the bound host is two answers of the port,
// each counted: the 200 of the CONNECT its client opened, and the call's own on the decrypted
// connection.
func TestEveryAnswerOfTheAirlockThatIsNoRefusalIsCountedAndWritesNoRecord(t *testing.T) {
	registry := metrics.New()
	answers := answer.NewAnswers(registry)
	for _, row := range []struct {
		name string
		// rig is the row's rig; nil is the plain one.
		rig   func(t *testing.T) *rig
		drive func(t *testing.T, r *rig) proxyAnswer
		// status is the answer's; calls is how many call lines name its answer id; counted is
		// how many answers of the row its labels count.
		status  int
		calls   int
		counted int
		labels  string
	}{
		{
			name: "a carried call to the bound host, beside its CONNECT's 200",
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusOK, calls: 1, counted: 2, labels: `outcome="served",code="HTTP_200",caller_class="airlock"`,
		},
		{
			name: "a carried call the service refused",
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
					http.NotFound(w, nil)
					return true
				})
				return answeredBy(r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusNotFound, calls: 1, counted: 1, labels: `outcome="served",code="HTTP_404",caller_class="airlock"`,
		},
		{
			name: "a tunnel",
			drive: func(t *testing.T, r *rig) proxyAnswer {
				response, conn, _ := r.connectRaw(net.JoinHostPort(tunnelHost, "443"), basic(workerPlaceholder))
				conn.Close()
				return proxyAnswer{status: response.StatusCode, header: response.Header}
			},
			status: http.StatusOK, counted: 1, labels: `outcome="served",code="HTTP_200",caller_class="airlock"`,
		},
		{
			name: "a CONNECT whose grant read did not happen",
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.grants.refuseConnection(workerPlaceholder, databaseDown)
				return connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			},
			status: http.StatusServiceUnavailable, counted: 1, labels: `outcome="failed",code="` + codeGrantUnreadable + `",caller_class="airlock"`,
		},
		{
			name: "a call to the bound host whose grant read did not happen",
			drive: func(t *testing.T, r *rig) proxyAnswer {
				r.grants.refuseValues(databaseDown)
				return answeredBy(r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder))
			},
			status: http.StatusServiceUnavailable, calls: 1, counted: 1, labels: `outcome="failed",code="` + codeGrantUnreadable + `",caller_class="airlock"`,
		},
		{
			name: "a token endpoint's 429, forwarded",
			rig: func(t *testing.T) *rig {
				r, stand := newAzureRig(t, Options{Answers: answers})
				stand.Refuse(http.StatusTooManyRequests)
				return r
			},
			drive: func(t *testing.T, r *rig) proxyAnswer {
				return answeredBy(tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder))
			},
			status: http.StatusTooManyRequests, calls: 1, counted: 1, labels: `outcome="rate_limited",code="` + codeExchangeRefused + `",caller_class="airlock"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var r *rig
			if row.rig != nil {
				r = row.rig(t)
			} else {
				r = newRig(t, Options{Answers: answers})
			}
			before := answersCounted(t, registry, row.labels)
			got := row.drive(t, r)
			id := got.id()
			if !answerIDPattern.MatchString(id) {
				t.Fatalf("the answer carries %s %q, want an answer id (%d %q)", answer.Header, id, got.status, got.body)
			}
			if got.status != row.status {
				t.Fatalf("the answer is %d %q, want %d", got.status, got.body, row.status)
			}
			if strings.Contains(got.body, "(answer "+id+")") {
				t.Errorf("an answer that refused nothing ends its body with its answer id, as a refusal's does: %q", got.body)
			}
			answersCountedReach(t, registry, row.labels, before+row.counted)
			if records := r.logs.refusals(); len(records) != 0 {
				t.Errorf("an answer that refused nothing wrote the refusal records %v", records)
			}
			if row.calls > 0 {
				r.logs.callsAtLeast(t, row.calls)
			}
			if calls := linesNaming(r.logs.calls(), id); len(calls) != row.calls {
				t.Errorf("the answer wrote %d call lines naming its id, want %d: %v", len(calls), row.calls, r.logs.calls())
			}
		})
	}
}
