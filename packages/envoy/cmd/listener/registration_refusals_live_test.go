package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type refusalGroup struct {
	name   string
	chain  bool
	causes []registrationRefusal
	run    func(t *testing.T, binary string, rows *refusalRows)
}

// Every cause of the docs list is refused once under its own label: the process rows run on
// listener processes of this head's build and each fault-only cause on the listener's handler
// chain in this process. A cause the code names with no row fails, as does a row made by a
// mechanism its fault-only mark does not name. After each row the listener's
// /metrics has grown, under each cause, by exactly the refusals the row counted from the answers
// it read, and under other by nothing.
func TestEachRegistrationRefusalCountsItsCause(t *testing.T) {
	t.Parallel()
	groups := []refusalGroup{
		{name: "a listener whose NATS refuses", causes: []registrationRefusal{refusedNotReady}, run: notReadyRefusals},
		{name: "an open listener and an edge listener beside it", causes: []registrationRefusal{
			refusedHostNotAllowed, refusedContentTypeNotJSON, refusedMethod, refusedBodyTooLarge, refusedInvalidJSON,
			refusedSessionIDMissing, refusedSessionIDReserved, refusedPort, refusedNotRequested, refusedInvalidSessionID,
			refusedCallerAddressMissing, refusedProxiedWithoutBrokerToken, refusedEdgeCredential, refusedTokenNotAdmitted, refusedTopicNotInProject,
			refusedRepositoryNotInProject, refusedRepositoriesUnknown, refusedEdgeReleaseFailed,
		}, run: openAndEdgeRefusals},
		{name: "a listener under the stub broker", causes: []registrationRefusal{
			refusedTokenNotActive, refusedTokenRefused, refusedMembershipHeld, refusedMembershipLapsed, refusedDelegationOnly,
			refusedSessionNotBound, refusedPathTooOld, refusedPathElsewhere, refusedPathUnknown, refusedRegistrationNotProven, refusedRegistrationMoveRefused,
			refusedBrokerUnreachable, refusedTokenCheckFailed, refusedKnownRecordUnreadable, refusedRateLimited,
		}, run: brokerRefusals},
		{name: "a listener taking an issuer's identity tokens", causes: []registrationRefusal{
			refusedUnauthorized, refusedIdentityIssuerUnavailable, refusedIdentityToken,
		}, run: identityRefusals},
		{name: "a listener whose only credential is a broker token it requires", causes: []registrationRefusal{refusedBrokerTokenRequired}, run: brokerRequiredRefusals},
		{name: "a listener whose grant manages no session consumer", causes: []registrationRefusal{refusedNoGrant}, run: grantRefusals},
		{name: "a listener on a server with a small max payload", causes: []registrationRefusal{refusedTooLarge}, run: payloadRefusals},
		{name: "the listener's handler chain", chain: true, causes: []registrationRefusal{
			refusedTokensOpening, refusedConsumerError, refusedRegistryUnavailable, refusedStoreUnavailable,
			refusedInterestPlanConflict, refusedAnswerUnrecorded, refusedAnswerStoreError, refusedConsumerLimit,
			refusedEdgeBusUnavailable, refusedPrivateProjectsUnknown, refusedRegistrationRepairFailed,
		}, run: chainRefusals},
	}
	rowOf := map[registrationRefusal]string{}
	for _, group := range groups {
		for _, cause := range group.causes {
			if earlier, twice := rowOf[cause]; twice {
				t.Errorf("cause %s has a row on %q and on %q", cause, earlier, group.name)
			}
			rowOf[cause] = group.name
			if cause.faultOnly() != group.chain {
				t.Errorf("cause %s is made on %q, but its fault-only mark is %t: a fault-only cause is made on the handler chain and every other on a process", cause, group.name, cause.faultOnly())
			}
		}
	}
	for _, cause := range registrationRefusalCauses {
		if _, made := rowOf[cause]; !made {
			t.Errorf("cause %s has no row", cause)
		}
	}
	for cause, group := range rowOf {
		if !slices.Contains(registrationRefusalCauses, cause) {
			t.Errorf("the row of %s on %q makes a cause the code does not name", cause, group)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	binary := listenertest.Binary(t, listenertest.Build{})
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			rows := &refusalRows{}
			group.run(t, binary, rows)
			if !slices.Equal(rows.done, group.causes) {
				t.Fatalf("the rows made %v, want %v", rows.done, group.causes)
			}
		})
	}
}

type refusalRows struct {
	read  func(t *testing.T) string
	done  []registrationRefusal
	cause registrationRefusal
	coded bool
}

// refusalCodes is the listenerwire code the answer of each cause names, by which a client tells
// the causes apart without reading the answer's words. A cause it does not list answers with no
// code: a refusal of what the caller sent, which the caller must change before it asks again.
var refusalCodes = map[registrationRefusal]string{
	refusedNotReady:                  listenerwire.CodeServiceStarting,
	refusedTokensOpening:             listenerwire.CodeServiceStarting,
	refusedRepositoriesUnknown:       listenerwire.CodeRepositoriesUnknown,
	refusedEdgeReleaseFailed:         listenerwire.CodeEdgeReleaseFailed,
	refusedTokenNotActive:            listenerwire.CodeBrokerTokenNotActive,
	refusedMembershipHeld:            listenerwire.CodeMembershipHeld,
	refusedMembershipLapsed:          listenerwire.CodeBrokerUnavailable,
	refusedDelegationOnly:            listenerwire.CodeDelegationOnlyToken,
	refusedBrokerUnreachable:         listenerwire.CodeBrokerUnreachable,
	refusedTokenCheckFailed:          listenerwire.CodeTokenUnchecked,
	refusedKnownRecordUnreadable:     listenerwire.CodeKnownRecordUnreadable,
	refusedIdentityIssuerUnavailable: listenerwire.CodeIdentityUnchecked,
	refusedNoGrant:                   listenerwire.CodeNoGrant,
	refusedConsumerError:             listenerwire.CodeConsumerError,
	refusedRegistryUnavailable:       listenerwire.CodeBusUnanswered,
	refusedStoreUnavailable:          listenerwire.CodeBusUnanswered,
	refusedInterestPlanConflict:      listenerwire.CodeStoreConflict,
	refusedAnswerUnrecorded:          listenerwire.CodeAnswerUnrecorded,
	refusedConsumerLimit:             listenerwire.CodeConsumerLimit,
	refusedEdgeBusUnavailable:        listenerwire.CodeBusUnanswered,
	refusedPrivateProjectsUnknown:    listenerwire.CodePrivateProjectsUnknown,
	refusedRegistrationRepairFailed:  listenerwire.CodeRegistrationRepairFailed,
	refusedPathElsewhere:             listenerwire.CodePathElsewhere,
	refusedPathUnknown:               listenerwire.CodePathUnknown,
}

func (rows *refusalRows) on(t *testing.T, read func(t *testing.T) string) {
	t.Helper()
	rows.read = read
	start := refusalCounts(t, read(t))
	for _, cause := range slices.Concat(registrationRefusalCauses, []registrationRefusal{metrics.Other}) {
		if count, served := start[cause]; !served || count != 0 {
			t.Fatalf("the listener's /metrics serves %s{cause=%q} as %d (served %t) before any row, want every cause at 0 from its start", registrationsRefusedMetric, cause, count, served)
		}
	}
}

func (rows *refusalRows) row(t *testing.T, cause registrationRefusal, refuse func(t *testing.T) map[registrationRefusal]int) {
	t.Helper()
	before := refusalCounts(t, rows.read(t))
	rows.cause, rows.coded = cause, false
	made := refuse(t)
	after := refusalCounts(t, rows.read(t))
	if made[cause] < 1 {
		t.Fatalf("the row of %s made no refusal of its cause: %v", cause, made)
	}
	if _, coded := refusalCodes[cause]; coded && !rows.coded {
		t.Errorf("the row of %s read no code of its answer, want %q", cause, refusalCodes[cause])
	}
	for counted, count := range after {
		if grew, want := count-before[counted], int64(made[counted]); grew != want {
			t.Errorf("over the row of %s, %s{cause=%q} grew by %d, want %d: the row made %v", cause, registrationsRefusedMetric, counted, grew, want, made)
		}
	}
	for madeCause := range made {
		if _, served := after[madeCause]; !served {
			t.Errorf("the listener's /metrics serves no %s{cause=%q} after the row of %s", registrationsRefusedMetric, madeCause, cause)
		}
	}
	rows.done = append(rows.done, cause)
}

// requireCode reads the code of body, the answer of the cause of the row in hand, and errs unless
// it is the cause's code in refusalCodes.
func (rows *refusalRows) requireCode(t *testing.T, what, body string) {
	t.Helper()
	rows.coded = true
	want := refusalCodes[rows.cause]
	var answer struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Code != want {
		t.Errorf("%s (the row of %s) answered %s (%v), want code %q", what, rows.cause, body, err, want)
	}
}

func oneRefusal(cause registrationRefusal) map[registrationRefusal]int {
	return map[registrationRefusal]int{cause: 1}
}

func refusalCounts(t *testing.T, text string) map[registrationRefusal]int64 {
	t.Helper()
	counts := map[registrationRefusal]int64{}
	for labels, value := range seriesOf(t, text, registrationsRefusedMetric) {
		cause, ok := strings.CutPrefix(labels, `cause="`)
		if !ok || !strings.HasSuffix(cause, `"`) {
			t.Fatalf("%s carries the labels {%s}, want the cause label alone", registrationsRefusedMetric, labels)
		}
		counts[registrationRefusal(strings.TrimSuffix(cause, `"`))] = int64(value)
	}
	return counts
}

func seriesOf(t *testing.T, text, metric string) map[string]float64 {
	t.Helper()
	samples := map[string]float64{}
	for line := range strings.Lines(text) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), metric)
		if !ok || (!strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, " ")) {
			continue
		}
		labels := ""
		if inner, found := strings.CutPrefix(rest, "{"); found {
			end := strings.LastIndex(inner, "}")
			if end < 0 {
				t.Fatalf("the sample %q of %s does not close its labels", line, metric)
			}
			labels, rest = inner[:end], inner[end+1:]
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
		if err != nil {
			t.Fatalf("the sample %q of %s carries no number: %v", line, metric, err)
		}
		samples[labels] = value
	}
	return samples
}

const liveRequestBound = 30 * time.Second

func liveRequestContext(t *testing.T) (context.Context, context.CancelFunc) {
	ctx, cancel := callContext(t)
	bounded, cancelBound := context.WithTimeout(ctx, liveRequestBound)
	return bounded, func() {
		cancelBound()
		cancel()
	}
}

func dialLive(t *testing.T, address string) net.Conn {
	t.Helper()
	conn := dialProxyTest(t, address)
	if err := conn.SetDeadline(time.Now().Add(liveRequestBound)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func newListenerTestHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func processMetrics(port int) func(t *testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		ctx, cancel := liveRequestContext(t)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, listenerOrigin(port)+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		status, body, err := listenerTestRequest(request)
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		if status != http.StatusOK {
			t.Fatalf("GET /metrics answered %d: %s", status, body)
		}
		return body
	}
}

func chainMetrics(met *metrics.Registry) func(t *testing.T) string {
	return func(t *testing.T) string {
		recorder := httptest.NewRecorder()
		met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return recorder.Body.String()
	}
}

func listenerOrigin(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) }

func postRegistration(t *testing.T, origin, method, body string, edits ...func(*http.Request)) (int, string) {
	t.Helper()
	status, answer, err := sendRegistration(t, origin, method, body, edits...)
	if err != nil {
		t.Fatalf("%s %s: %v", method, subscribeRoute, err)
	}
	return status, answer
}

func sendRegistration(t *testing.T, origin, method, body string, edits ...func(*http.Request)) (int, string, error) {
	t.Helper()
	ctx, cancel := liveRequestContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, origin+subscribeRoute, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, edit := range edits {
		edit(request)
	}
	return listenerTestRequest(request)
}

func listenerTestRequest(request *http.Request) (int, string, error) {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, "", err
	}
	return response.StatusCode, string(answer), nil
}

func bearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

func dpop(t *testing.T, caller *ciphertokentest.Caller, origin, token string) func(*http.Request) {
	return func(r *http.Request) {
		signed := caller.Signed(t, r.Method, origin+subscribeRoute, token)
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func requireAnswer(t *testing.T, what string, status int, body string, wantStatus int, text string) {
	t.Helper()
	if status != wantStatus || !strings.Contains(body, text) {
		t.Fatalf("%s answered %d %s, want %d naming %q", what, status, body, wantStatus, text)
	}
}

func requireRecorded(t *testing.T, what string, recorder *httptest.ResponseRecorder, wantStatus int, text string) {
	t.Helper()
	requireAnswer(t, what, recorder.Code, recorder.Body.String(), wantStatus, text)
}

func notReadyRefusals(t *testing.T, binary string, rows *refusalRows) {
	started := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: "nats://" + testport.Refused(t), MachineID: "refusals-not-ready", Token: listenerTestToken, Unprovisioned: true})
	listeningAddr(t, started.Process)
	rows.on(t, processMetrics(started.Port))
	rows.row(t, refusedNotReady, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, listenerOrigin(started.Port), http.MethodPost, consumerRegistration("ses_refused_not_ready", "epoch-1"), bearer(listenerTestToken))
		requireAnswer(t, "a registration before /v1 opens", status, body, http.StatusServiceUnavailable, "service starting")
		rows.requireCode(t, "a registration before /v1 opens", body)
		return oneRefusal(refusedNotReady)
	})
}

func openAndEdgeRefusals(t *testing.T, binary string, rows *refusalRows) {
	uri := testnats.URL(t)
	started := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: "refusals-open"})
	open := &listenerProcess{Process: started.Process, port: started.Port}
	open.waitHealthy(t)
	origin := listenerOrigin(open.port)
	rows.on(t, processMetrics(open.port))
	rows.row(t, refusedHostNotAllowed, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses_refused_host", "epoch-1"), func(r *http.Request) { r.Host = "refusals.example" })
		requireAnswer(t, "a registration for a host the open listener does not serve", status, body, http.StatusMisdirectedRequest, "is not a host this listener serves")
		return oneRefusal(refusedHostNotAllowed)
	})
	rows.row(t, refusedContentTypeNotJSON, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses_refused_type", "epoch-1"), func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
		requireAnswer(t, "a text/plain registration", status, body, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return oneRefusal(refusedContentTypeNotJSON)
	})
	rows.row(t, refusedMethod, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodGet, "")
		requireAnswer(t, "GET of the registration route", status, body, http.StatusMethodNotAllowed, "method not allowed")
		return oneRefusal(refusedMethod)
	})
	rows.row(t, refusedBodyTooLarge, func(t *testing.T) map[registrationRefusal]int {
		conn := dialLive(t, "127.0.0.1:"+strconv.Itoa(open.port))
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n", subscribeRoute, apiBodyLimit+1); err != nil {
			t.Fatal(err)
		}
		status, body := readProxyTestResponse(t, conn)
		requireAnswer(t, "a registration past the body limit", status, body, http.StatusRequestEntityTooLarge, apiBodyTooLarge)
		return oneRefusal(refusedBodyTooLarge)
	})
	rows.row(t, refusedInvalidJSON, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, "not json")
		requireAnswer(t, "a registration that is no JSON", status, body, http.StatusBadRequest, "invalid json")
		return oneRefusal(refusedInvalidJSON)
	})
	rows.row(t, refusedSessionIDMissing, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, "{}")
		requireAnswer(t, "a registration naming no session", status, body, http.StatusBadRequest, "session_id is required")
		return oneRefusal(refusedSessionIDMissing)
	})
	rows.row(t, refusedSessionIDReserved, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, `{"session_id":"`+contracts.TaskSubagentPrefix+`refused"}`)
		requireAnswer(t, "a registration of a task subagent's address", status, body, http.StatusBadRequest, "reserved task subagent prefix")
		return oneRefusal(refusedSessionIDReserved)
	})
	rows.row(t, refusedPort, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, `{"session_id":"ses_refused_port","port":1}`)
		requireAnswer(t, "a registration naming a port", status, body, http.StatusBadRequest, "port is not supported")
		return oneRefusal(refusedPort)
	})
	rows.row(t, refusedNotRequested, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, `{"session_id":"ses_refused_unasked","self_subscribed":true,"topics":[]}`)
		requireAnswer(t, "a registration asking for no consumer", status, body, http.StatusConflict, `"reason":"not_requested"`)
		return oneRefusal(refusedNotRequested)
	})
	rows.row(t, refusedInvalidSessionID, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses.refused.dotted", "epoch-1"))
		requireAnswer(t, "a registration of a dotted session id", status, body, http.StatusConflict, `"reason":"invalid_session_id"`)
		return oneRefusal(refusedInvalidSessionID)
	})

	const releasing, infraRole = "ses_refused_release", "legion-infra-infra-6-reviewer"
	registerAsTheClientDoes(t, open.port, consumerRegistration(releasing, "epoch-1", contracts.RoleTopicPrefix+infraRole))
	js, err := testnats.Connect(t, uri).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	roles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role claim bucket: %v", err)
	}
	if _, err := roles.Put(infraRole, []byte(`{"holder_session_id":7}`)); err != nil {
		t.Fatalf("store an unreadable claim of %s: %v", infraRole, err)
	}
	broker := ciphertokentest.NewStubBroker(t)
	broker.Repositories(edgeProject, "acme/widgets")
	caller := ciphertokentest.NewCaller(t)
	token := func(sessionID string, projects ...string) string {
		token := "access-token-of-" + sessionID
		broker.Says(token, ciphertoken.Introspection{
			Active: true, Session: sessionID, Person: "outside-person@example.test",
			ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects,
			ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
			ValidFor: new(int64(8)),
		})
		return token
	}
	edge := startEdgeListenerProcess(t, binary, uri, "refusals-edge", edgeProject, broker.Server.URL, edgeAccountToken, "ENVOY_PROXY_PORT=0",
		trustedProxyRangesEnvVar+"="+trustedProxyRange.String())
	edge.waitHealthy(t)
	proxyAddr, _ := soleRecord(t, edge.Output.Lines(`"msg":"envoy-listener PROXY listening"`))["addr"].(string)
	edgeOrigin := listenerOrigin(edge.port)
	rows.on(t, processMetrics(edge.port))
	rows.row(t, refusedCallerAddressMissing, func(t *testing.T) map[registrationRefusal]int {
		conn := dialLive(t, proxyAddr)
		body := consumerRegistration("ses_refused_unforwarded", "epoch-1")
		if _, err := fmt.Fprintf(conn, "PROXY TCP4 35.191.0.10 203.0.113.10 40100 9020\r\nPOST %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			subscribeRoute, proxyAddr, len(body), body); err != nil {
			t.Fatal(err)
		}
		status, answer := readProxyTestResponse(t, conn)
		requireAnswer(t, "a registration from Google's proxies forwarding no caller", status, answer, http.StatusBadRequest, forwardedForHeader)
		return oneRefusal(refusedCallerAddressMissing)
	})
	rows.row(t, refusedProxiedWithoutBrokerToken, func(t *testing.T) map[registrationRefusal]int {
		conn := dialLive(t, proxyAddr)
		body := consumerRegistration("ses_refused_proxied", "epoch-1")
		if _, err := fmt.Fprintf(conn, "PROXY TCP4 10.129.0.7 203.0.113.10 40101 9020\r\nPOST %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n%s: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			subscribeRoute, proxyAddr, forwardedForHeader, forwardedFor("198.51.100.20"), len(body), body); err != nil {
			t.Fatal(err)
		}
		status, answer := readProxyTestResponse(t, conn)
		requireAnswer(t, "a registration through a trusted proxy with no broker token", status, answer, http.StatusUnauthorized, trustedProxyRangesEnvVar)
		return oneRefusal(refusedProxiedWithoutBrokerToken)
	})
	rows.row(t, refusedEdgeCredential, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration("ses_refused_bearer", "epoch-1"), bearer(listenerTestToken))
		requireAnswer(t, "a registration at the edge on a bearer", status, body, http.StatusUnauthorized, "unauthorized")
		return oneRefusal(refusedEdgeCredential)
	})
	rows.row(t, refusedTokenNotAdmitted, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_other_project"
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration(sessionID, "epoch-1"), dpop(t, caller, edgeOrigin, token(sessionID, "OTHER")))
		requireAnswer(t, "a registration at the edge on a token of another project", status, body, http.StatusForbidden, `"reason":"token_not_admitted"`)
		return oneRefusal(refusedTokenNotAdmitted)
	})
	rows.row(t, refusedTopicNotInProject, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_topic"
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration(sessionID, "epoch-1", contracts.LegacyAgentSubject("ses_of_someone_else")),
			dpop(t, caller, edgeOrigin, token(sessionID, edgeProject)))
		requireAnswer(t, "a registration at the edge of another session's agent subject", status, body, http.StatusForbidden, `"reason":"topic_not_in_project"`)
		return oneRefusal(refusedTopicNotInProject)
	})
	gadgets := contracts.GithubRepositoryPrefix("acme", "gadgets") + ".>"
	rows.row(t, refusedRepositoryNotInProject, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_repository"
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration(sessionID, "epoch-1", gadgets), dpop(t, caller, edgeOrigin, token(sessionID, edgeProject)))
		requireAnswer(t, "a registration at the edge of a repository the broker does not name", status, body, http.StatusForbidden, `"reason":"repository_not_in_project"`)
		return oneRefusal(refusedRepositoryNotInProject)
	})
	rows.row(t, refusedRepositoriesUnknown, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_repositories_unread"
		broker.RefusesRepositories(http.StatusServiceUnavailable, "REPOSITORIES_UNKNOWN")
		defer broker.RefusesRepositories(0, "")
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration(sessionID, "epoch-1", gadgets), dpop(t, caller, edgeOrigin, token(sessionID, edgeProject)))
		requireAnswer(t, "a registration at the edge while the broker cannot read the repositories", status, body, http.StatusServiceUnavailable, `"reason":"repositories_unknown"`)
		rows.requireCode(t, "a registration at the edge while the broker cannot read the repositories", body)
		return oneRefusal(refusedRepositoriesUnknown)
	})
	rows.row(t, refusedEdgeReleaseFailed, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, edgeOrigin, http.MethodPost, consumerRegistration(releasing, "epoch-1"), dpop(t, caller, edgeOrigin, token(releasing, edgeProject)))
		requireAnswer(t, "a registration at the edge whose role release meets an unreadable claim", status, body, http.StatusServiceUnavailable, edgeReleaseFailedPrefix)
		rows.requireCode(t, "a registration at the edge whose role release meets an unreadable claim", body)
		return oneRefusal(refusedEdgeReleaseFailed)
	})
}

func brokerRefusals(t *testing.T, binary string, rows *refusalRows) {
	server, _ := testnats.Start(t)
	gate := testnats.StartGate(t, server)
	uri := gate.URL()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	listener := startListenerProcess(t, binary, uri, "refusals-broker",
		EnvBrokerURL+"="+broker.Server.URL, EnvBrokerAccountTokenFile+"="+account, EnvPublicURL+"="+listenerBrokerOrigin)
	listener.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	origin := listenerOrigin(listener.port)
	live := func(sessionID string, adjust func(*ciphertoken.Introspection)) string {
		token := "access-token-of-" + sessionID
		answer := sessionAnswer(sessionID, "outside-person@example.test", caller.JKT())
		answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
		if adjust != nil {
			adjust(&answer)
		}
		broker.Says(token, answer)
		return token
	}
	registerOn := func(t *testing.T, sessionID string, edits ...func(*http.Request)) (int, string) {
		t.Helper()
		return postRegistration(t, origin, http.MethodPost, consumerRegistration(sessionID, "epoch-1"), edits...)
	}
	rows.on(t, processMetrics(listener.port))
	rows.row(t, refusedTokenNotActive, func(t *testing.T) map[registrationRefusal]int {
		status, body := registerOn(t, "ses_refused_unknown_token", dpop(t, caller, listenerBrokerOrigin, "access-token-the-broker-never-issued"))
		requireAnswer(t, "a registration on a token the broker was never told of", status, body, http.StatusUnauthorized, "unauthorized")
		rows.requireCode(t, "a registration on a token the broker was never told of", body)
		return oneRefusal(refusedTokenNotActive)
	})
	rows.row(t, refusedTokenRefused, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_proof"
		status, body := registerOn(t, sessionID, dpop(t, ciphertokentest.NewCaller(t), listenerBrokerOrigin, live(sessionID, nil)))
		requireAnswer(t, "a registration whose proof another key signed", status, body, http.StatusUnauthorized, "unauthorized")
		return oneRefusal(refusedTokenRefused)
	})
	rows.row(t, refusedMembershipHeld, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_held"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) { answer.Held = true })))
		requireAnswer(t, "a registration of a person Dispatch holds", status, body, http.StatusUnauthorized, "Dispatch holds")
		rows.requireCode(t, "a registration of a person Dispatch holds", body)
		return oneRefusal(refusedMembershipHeld)
	})
	rows.row(t, refusedMembershipLapsed, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_lapsed"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) {
			answer.NotHeldUntil, answer.ValidFor = oauthwire.NotHeldUntilPassed, new(int64(0))
		})))
		requireAnswer(t, "a registration whose not-held answer has lapsed", status, body, http.StatusServiceUnavailable, "may still act could not be read")
		rows.requireCode(t, "a registration whose not-held answer has lapsed", body)
		return oneRefusal(refusedMembershipLapsed)
	})
	rows.row(t, refusedDelegationOnly, func(t *testing.T) map[registrationRefusal]int {
		const sessionID, project = "ses_refused_delegated", "INFRA"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) {
			answer.ProjectScope, answer.Subject, answer.Projects = ciphertoken.ProjectScopeDelegated, sessionID, []string{project}
			answer.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + project}
		})))
		requireAnswer(t, "a registration on a delegated token", status, body, http.StatusForbidden, "this delegated token permits only")
		rows.requireCode(t, "a registration on a delegated token", body)
		return oneRefusal(refusedDelegationOnly)
	})
	rows.row(t, refusedSessionNotBound, func(t *testing.T) map[registrationRefusal]int {
		status, body := registerOn(t, "ses_refused_bound_other", dpop(t, caller, listenerBrokerOrigin, live("ses_refused_bound", nil)))
		requireAnswer(t, "a registration of another session than the token's", status, body, http.StatusForbidden, "so it may not act as ses_refused_bound_other")
		return oneRefusal(refusedSessionNotBound)
	})
	rows.row(t, refusedPathTooOld, func(t *testing.T) map[registrationRefusal]int {
		const sessionID, install = "ses_refused_too_old", "install the plugin 9.9.9 or later"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) {
			answer.StoredPath, answer.PathInstall = "native", install
		})))
		requireAnswer(t, "a registration of a program that knows the old path alone", status, body, http.StatusConflict, install)
		return oneRefusal(refusedPathTooOld)
	})
	rows.row(t, refusedPathElsewhere, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_elsewhere"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) {
			answer.StoredPath, answer.StoredPathPlace = "native", new(int64(0))
		})))
		requireAnswer(t, "a registration of a session that another path serves", status, body, http.StatusServiceUnavailable, "moves to another path, or is on one")
		rows.requireCode(t, "a registration of a session that another path serves", body)
		return oneRefusal(refusedPathElsewhere)
	})
	rows.row(t, refusedPathUnknown, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_unknown_path"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, func(answer *ciphertoken.Introspection) {
			answer.StoredPath = "unknown"
		})))
		requireAnswer(t, "a registration whose path the broker cannot tell", status, body, http.StatusServiceUnavailable, "makes nothing new for "+sessionID)
		rows.requireCode(t, "a registration whose path the broker cannot tell", body)
		return oneRefusal(refusedPathUnknown)
	})
	rows.row(t, refusedRegistrationNotProven, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_unproven"
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, live(sessionID, nil)))
		requireAnswer(t, "the session's registration", status, body, http.StatusOK, "")
		stranger := ciphertokentest.NewCaller(t)
		const token = "access-token-of-another-person"
		answer := sessionAnswer(sessionID, "another-person@example.test", stranger.JKT())
		answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
		broker.Says(token, answer)
		status, body = registerOn(t, sessionID, dpop(t, stranger, listenerBrokerOrigin, token))
		requireAnswer(t, "a registration that proves neither the session's key nor its person", status, body, http.StatusForbidden, "changing the registration principal requires its current key, its current proof")
		return oneRefusal(refusedRegistrationNotProven)
	})
	rows.row(t, refusedRegistrationMoveRefused, func(t *testing.T) map[registrationRefusal]int {
		const sessionID, account = "019a0000-0000-7000-8000-00000000ca01", "system:serviceaccount:example-legacy:runner"
		source := serviceAnswer(sessionID, account, caller.JKT())
		source.ExpiresAt = time.Now().Add(time.Hour).Unix()
		broker.Says("access-token-of-the-replaced-registration", source)
		status, body := registerOn(t, sessionID, dpop(t, caller, listenerBrokerOrigin, "access-token-of-the-replaced-registration"))
		requireAnswer(t, "the registration that a move may replace", status, body, http.StatusOK, sessionID)
		move := func(key *ciphertokentest.Caller, priorKey string) func(*http.Request) {
			token := "access-token-of-a-move-from-" + priorKey
			answer := moveAnswer(sessionID, "service:"+account, priorKey, key)
			answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
			broker.Says(token, answer)
			return dpop(t, key, listenerBrokerOrigin, token)
		}
		status, body = registerOn(t, sessionID, move(ciphertokentest.NewCaller(t), "a-key-the-record-does-not-hold"))
		requireAnswer(t, "a move from a key the session's record does not hold", status, body, http.StatusForbidden, session.ErrRegistrationMoveMismatch.Error())
		status, body = registerOn(t, sessionID, move(caller, caller.JKT()))
		requireAnswer(t, "a move onto the key it replaces", status, body, http.StatusForbidden, "requires the attested destination Sandbox and session")
		return map[registrationRefusal]int{refusedRegistrationMoveRefused: 2}
	})
	rows.row(t, refusedBrokerUnreachable, func(t *testing.T) map[registrationRefusal]int {
		const token = "access-token-the-broker-cannot-answer"
		broker.Answers(token, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
		status, body := registerOn(t, "ses_refused_broker", dpop(t, caller, listenerBrokerOrigin, token))
		requireAnswer(t, "a registration whose token the broker does not answer", status, body, http.StatusServiceUnavailable, "the secrets broker cannot be reached")
		rows.requireCode(t, "a registration whose token the broker does not answer", body)
		return oneRefusal(refusedBrokerUnreachable)
	})
	gate.Close()
	t.Cleanup(server.Freeze(t))
	rows.row(t, refusedTokenCheckFailed, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_unchecked"
		from := listener.Output.Len()
		status, body, err := sendRegistration(t, origin, http.MethodPost, consumerRegistration(sessionID, "epoch-1"), dpop(t, caller, listenerBrokerOrigin, live(sessionID, nil)))
		if err != nil {
			testwait.Until(t, fmt.Sprintf("the check_failed rejection after the registration reached no HTTP answer (%v)", err), func() (string, bool) {
				logged := listener.Output.String()[from:]
				return logged, strings.Contains(logged, `"msg":"listener: broker token rejected"`) && strings.Contains(logged, `"reason":"check_failed"`)
			})
			return oneRefusal(refusedTokenCheckFailed)
		}
		requireAnswer(t, "a registration whose proof the spent-proof store cannot record", status, body, http.StatusServiceUnavailable, "this access token could not be checked")
		rows.requireCode(t, "a registration whose proof the spent-proof store cannot record", body)
		return oneRefusal(refusedTokenCheckFailed)
	})
	rows.row(t, refusedKnownRecordUnreadable, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_record"
		status, body := registerOn(t, sessionID, bearer(listenerTestToken))
		requireAnswer(t, "a registration whose known-session record cannot be read", status, body, http.StatusServiceUnavailable, "read the known-session record of "+sessionID)
		rows.requireCode(t, "a registration whose known-session record cannot be read", body)
		return oneRefusal(refusedKnownRecordUnreadable)
	})
	rows.row(t, refusedRateLimited, func(t *testing.T) map[registrationRefusal]int {
		made := map[registrationRefusal]int{}
		for i := 0; made[refusedRateLimited] == 0; i++ {
			if i > 10*ciphertoken.DefaultAddressLimit.Burst {
				t.Fatalf("%d tokens the broker does not know were refused %v and none rate limited", i, made)
			}
			status, body := registerOn(t, "ses_refused_flood", dpop(t, caller, listenerBrokerOrigin, "access-token-of-the-flood-"+strconv.Itoa(i)))
			switch {
			case status == http.StatusTooManyRequests:
				made[refusedRateLimited]++
			case status == http.StatusUnauthorized && strings.Contains(body, oauthwire.TokenNotActiveCode):
				made[refusedTokenNotActive]++
			default:
				t.Fatalf("the flood's token %d answered %d %s, want 401 not active until 429", i, status, body)
			}
		}
		return made
	})
}

func identityRefusals(t *testing.T, binary string, rows *refusalRows) {
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "refusals-key")
	issuer.FailDiscovery(http.StatusServiceUnavailable)
	listener := startListenerProcess(t, binary, testnats.URL(t), "refusals-identity",
		"ENVOY_OIDC_ISSUER="+issuer.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience, "ENVOY_OIDC_ACCOUNTS="+listenerListedSubject)
	listener.waitHealthy(t)
	origin := listenerOrigin(listener.port)
	projected := issuer.Mint(t, key, issuer.Claims(listenerListedSubject, listenerTestAudience))
	other := issuer.Mint(t, key, issuer.Claims("system:serviceaccount:other:refusals", listenerTestAudience))
	forged := projected[:strings.LastIndex(projected, ".")] + other[strings.LastIndex(other, "."):]
	rows.on(t, processMetrics(listener.port))
	rows.row(t, refusedUnauthorized, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses_refused_bearer", "epoch-1"), bearer("not-the-listener-token"))
		requireAnswer(t, "a registration on a wrong bearer", status, body, http.StatusUnauthorized, "unauthorized")
		return oneRefusal(refusedUnauthorized)
	})
	rows.row(t, refusedIdentityIssuerUnavailable, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses_refused_issuer", "epoch-1"), bearer(projected))
		requireAnswer(t, "a registration on a projected token while its issuer cannot be read", status, body, http.StatusServiceUnavailable, "this identity token could not be checked")
		rows.requireCode(t, "a registration on a projected token while its issuer cannot be read", body)
		return oneRefusal(refusedIdentityIssuerUnavailable)
	})
	rows.row(t, refusedIdentityToken, func(t *testing.T) map[registrationRefusal]int {
		issuer.FailDiscovery(0)
		made := map[registrationRefusal]int{}
		testwait.Until(t, "the forged token refused once the issuer answers", func() (string, bool) {
			status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration("ses_refused_forged", "epoch-1"), bearer(forged))
			switch status {
			case http.StatusServiceUnavailable:
				made[refusedIdentityIssuerUnavailable]++
			case http.StatusUnauthorized:
				made[refusedIdentityToken]++
			default:
				t.Fatalf("the forged token answered %d %s, want 503 until the issuer is read and 401 after", status, body)
			}
			return "status " + strconv.Itoa(status), status == http.StatusUnauthorized
		})
		return made
	})
}

func brokerRequiredRefusals(t *testing.T, binary string, rows *refusalRows) {
	uri := testnats.URL(t)
	listenertest.Provision(t, uri, nil)
	wildcard, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen on every interface: %v", err)
	}
	port := wildcard.Addr().(*net.TCPAddr).Port
	socket, err := wildcard.(*net.TCPListener).File()
	_ = wildcard.Close()
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	const machineID = "refusals-broker-required"
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + uri,
		"ENVOY_LISTEN_FD=3",
		EnvBrokerURL + "=" + ciphertokentest.NewStubBroker(t).Server.URL,
		EnvBrokerAccountTokenFile + "=" + account,
		EnvPublicURL + "=" + listenerBrokerOrigin,
	}
	cmd.ExtraFiles = []*os.File{socket}
	listener := cmdtest.Start(t, "the listener "+machineID, cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	testwait.Until(t, "the listener's /readyz to answer 200", func() (string, bool) {
		status, body := callListener(t, port, http.MethodGet, "/readyz", "")
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(body)), status == http.StatusOK
	})
	origin := listenerOrigin(port)
	rows.on(t, processMetrics(port))
	rows.row(t, refusedBrokerTokenRequired, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_no_broker_token"
		status, body := postRegistration(t, origin, http.MethodPost, consumerRegistration(sessionID, "epoch-1"))
		requireAnswer(t, "a registration with no credential", status, body, http.StatusUnauthorized, "unauthorized")
		status, body = postRegistration(t, origin, http.MethodPost, consumerRegistration(sessionID, "epoch-1"), bearer(listenerTestToken))
		requireAnswer(t, "a registration on a bearer the listener does not take", status, body, http.StatusUnauthorized, "unauthorized")
		return map[registrationRefusal]int{refusedBrokerTokenRequired: 2}
	})
}

func grantRefusals(t *testing.T, binary string, rows *refusalRows) {
	const machineID = "refusals-granted"
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machineID)
	sessionCreates := []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".*", "$JS.API.CONSUMER.CREATE." + bus.Stream + ".*.>"}
	held := len(grant.Publish.Allow)
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool { return slices.Contains(sessionCreates, subject) })
	if len(grant.Publish.Allow) != held-len(sessionCreates) {
		t.Fatalf("the listener's grant does not hold each of %q once: %q", sessionCreates, grant.Publish.Allow)
	}
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	listenertest.Provision(t, granted.AdminURL, nil)
	listener := startListenerProcessAsIs(t, binary, granted.URL(), machineID, bus.NkeySeedEnvVar+"="+seed)
	listener.waitHealthy(t)
	rows.on(t, processMetrics(listener.port))
	rows.row(t, refusedNoGrant, func(t *testing.T) map[registrationRefusal]int {
		status, body := postRegistration(t, listenerOrigin(listener.port), http.MethodPost, consumerRegistration("ses_refused_grant", "epoch-1"), bearer(listenerTestToken))
		requireAnswer(t, "a registration on a listener that may create no session consumer", status, body, http.StatusServiceUnavailable, `"reason":"no_grant"`)
		rows.requireCode(t, "a registration on a listener that may create no session consumer", body)
		return oneRefusal(refusedNoGrant)
	})
}

func payloadRefusals(t *testing.T, binary string, rows *refusalRows) {
	const maxPayload = 64 << 10
	_, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	listener := startListenerProcess(t, binary, uri, "refusals-small-payload")
	listener.waitHealthy(t)
	rows.on(t, processMetrics(listener.port))
	rows.row(t, refusedTooLarge, func(t *testing.T) map[registrationRefusal]int {
		var topics []string
		for size := 0; size <= 2*maxPayload; {
			topic := fmt.Sprintf("notifications.dispatch.issue.WIDE-%03d.%s", len(topics), strings.Repeat("x", 2000))
			topics, size = append(topics, topic), size+len(topic)
		}
		status, body := postRegistration(t, listenerOrigin(listener.port), http.MethodPost, consumerRegistration("ses_refused_wide", "epoch-1", topics...), bearer(listenerTestToken))
		requireAnswer(t, "a registration whose filter passes the server's max payload", status, body, http.StatusRequestEntityTooLarge, `"reason":"too_large"`)
		return oneRefusal(refusedTooLarge)
	})
}

func chainRefusals(t *testing.T, _ string, rows *refusalRows) {
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	logger := logging.NewWithWriter("test", io.Discard)
	rows.on(t, chainMetrics(met))
	rows.row(t, refusedTokensOpening, func(t *testing.T) map[registrationRefusal]int {
		tokens := newBrokerTokens(listenerBrokerConfig{BrokerURL: "http://" + testport.Refused(t), AccountTokenFile: "/var/run/secrets/broker/token", Origin: listenerBrokerOrigin})
		front := apiAuth(listenerAPIAuth{brokers: tokens, logger: logger, refusals: refusals}, http.NotFoundHandler())
		recorder := httptest.NewRecorder()
		front.ServeHTTP(recorder, brokerTokenRequest(t, ciphertokentest.NewCaller(t), http.MethodPost, subscribeRoute, "access-token-too-early", consumerRegistration("ses_refused_early", "epoch-1")))
		requireRecorded(t, "a broker token before the spent-proof bucket opens", recorder, http.StatusServiceUnavailable, "service starting")
		rows.requireCode(t, "a broker token before the spent-proof bucket opens", recorder.Body.String())
		return oneRefusal(refusedTokensOpening)
	})

	rig := newGateRig(t)
	rig.deps.registrationRefusals = refusals
	routeOver := func(deps *listenerDeps, sessionID string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		subscribeHandler(holdRouteBounds(deps), "test-machine", logger).ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1")))
		return recorder
	}
	rows.row(t, refusedConsumerError, func(t *testing.T) map[registrationRefusal]int {
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: rig.harness.sessions, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_no_connection")
		requireRecorded(t, "a registration on a listener with no session-consumer connection", recorder, http.StatusServiceUnavailable, `"reason":"consumer_error"`)
		rows.requireCode(t, "a registration on a listener with no session-consumer connection", recorder.Body.String())
		return oneRefusal(refusedConsumerError)
	})
	rows.row(t, refusedRegistryUnavailable, func(t *testing.T) map[registrationRefusal]int {
		connection, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the session registry: %v", err)
		}
		sessions, err := session.OpenSessionRegistry(t.Context(), connection.Conn, session.WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open the session registry: %v", err)
		}
		connection.Close()
		deps := &listenerDeps{client: rig.harness.client, registry: rig.harness.registry, sessions: sessions, consumers: rig.deps.consumers, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_entry")
		requireRecorded(t, "a registration whose entry cannot be written", recorder, http.StatusServiceUnavailable, "session registry unavailable")
		rows.requireCode(t, "a registration whose entry cannot be written", recorder.Body.String())
		return oneRefusal(refusedRegistryUnavailable)
	})
	rows.row(t, refusedStoreUnavailable, func(t *testing.T) map[registrationRefusal]int {
		connection, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the interest registry: %v", err)
		}
		registry, err := store.Open(t.Context(), connection.Conn, store.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the interest registry: %v", err)
		}
		t.Cleanup(registry.StopWatch)
		connection.Close()
		deps := &listenerDeps{client: rig.harness.client, registry: registry, sessions: rig.harness.sessions, consumers: rig.deps.consumers, registrationRefusals: refusals}
		recorder := routeOver(deps, "ses_refused_row")
		requireRecorded(t, "a registration whose interest row cannot be stored", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
		rows.requireCode(t, "a registration whose interest row cannot be stored", recorder.Body.String())
		return oneRefusal(refusedStoreUnavailable)
	})
	rows.row(t, refusedInterestPlanConflict, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_outrun"
		passes := 0
		rig.deps.consumers.beforeRegister = func() {
			passes++
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{fmt.Sprintf("notifications.dispatch.issue.OUTRUN-%d.>", passes)}); err != nil {
				t.Errorf("store the session's row under the registration's plan: %v", err)
			}
		}
		defer func() { rig.deps.consumers.beforeRegister = nil }()
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON(subscribeRoute, consumerRegistration(sessionID, "epoch-1", "notifications.team.outrun")))
		requireRecorded(t, "a registration every plan of which is outrun", recorder, http.StatusServiceUnavailable, store.ErrInterestPlanConflict.Error())
		rows.requireCode(t, "a registration every plan of which is outrun", recorder.Body.String())
		if passes != registrationPlanAttempts {
			t.Fatalf("the registration made %d plans, want %d", passes, registrationPlanAttempts)
		}
		return oneRefusal(refusedInterestPlanConflict)
	})
	rows.row(t, refusedAnswerUnrecorded, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_unrecorded"
		kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		var once sync.Once
		rig.deps.consumers.beforeRegister = func() {
			once.Do(func() {
				if _, err := kv.Put(sessionID, []byte(`{"session_id":"`+sessionID+`","title":"written since the admission"}`)); err != nil {
					t.Errorf("write the session's known-session record under the registration: %v", err)
				}
			})
		}
		defer func() { rig.deps.consumers.beforeRegister = nil }()
		recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "registered as a service")
		requireRecorded(t, "a registration whose record another write beat", recorder, http.StatusServiceUnavailable, session.ErrRecordWrittenSince.Error())
		rows.requireCode(t, "a registration whose record another write beat", recorder.Body.String())
		return oneRefusal(refusedAnswerUnrecorded)
	})
	js := rig.harness.client.JS()
	known, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("read the known-session stream: %v", err)
	}
	known.Config.MaxMsgSize = 1
	if _, err := js.UpdateStream(&known.Config); err != nil {
		t.Fatalf("make the known-session stream take no write: %v", err)
	}
	rows.row(t, refusedAnswerStoreError, func(t *testing.T) map[registrationRefusal]int {
		const sessionID = "ses_refused_first_record"
		recorder := rig.registerTitled(t, rig.serviceToken(sessionID, gateService), sessionID, "a first registration")
		requireRecorded(t, "a first registration whose record the bucket refuses", recorder, http.StatusRequestEntityTooLarge, "")
		return oneRefusal(refusedAnswerStoreError)
	})

	rows.row(t, refusedConsumerLimit, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a stream at its consumer cap", func(t *testing.T) {
			const limit = 8
			url := testnats.URL(t)
			cappedNotificationStream(t, url, limit)
			client, err := bus.Connect([]string{url})
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(client.Close)
			capped := newSessionConsumerRigOn(t, client, url)
			capped.deps.registrationRefusals = refusals
			fillConsumerLimit(t, client, limit)
			refusal := capped.refusedSubscribe(t, consumerRegistration("ses_refused_capped", "epoch-1"))
			refusal.requireRefused(t, http.StatusServiceUnavailable, "consumer_limit")
			rows.requireCode(t, "a registration on a stream at its consumer cap", refusal.raw)
		})
		return oneRefusal(refusedConsumerLimit)
	})
	rows.row(t, refusedEdgeBusUnavailable, func(t *testing.T) map[registrationRefusal]int {
		t.Run("an edge listener whose claim read does not answer", func(t *testing.T) {
			edge := newEdgeRig(t)
			edge.deps.registrationRefusals = refusals
			onStillClock(edge.deps, edge.harness.sessionClock)
			const sessionID, infraRole = "ses_refused_release_unanswered", "legion-infra-infra-6-reviewer"
			edge.placeElsewhereFollowing(t, sessionID, []string{}, contracts.RoleTopicPrefix+infraRole)
			setRegistryRoleKV(t, edge.deps.registry, bucketThatFails{KeyValue: registryRoleKV(t, edge.deps.registry), err: errors.New("nats: timeout")})
			recorder := edge.subscribe(t, edge.personToken(sessionID, edgeProject), sessionID)
			requireRecorded(t, "a registration at the edge whose role release the bus does not answer", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
			rows.requireCode(t, "a registration at the edge whose role release the bus does not answer", recorder.Body.String())
		})
		return oneRefusal(refusedEdgeBusUnavailable)
	})
	rows.row(t, refusedPrivateProjectsUnknown, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a listener that has read no list of private projects", func(t *testing.T) {
			private := newPrivateRigWith(t, privateRigOptions{unread: true})
			private.deps.registrationRefusals = refusals
			const sessionID = "ses_refused_private_unread"
			recorder := private.subscribe(t, private.namedToken(sessionID, "INFRA"), sessionID, privTopic)
			requireRecorded(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder, http.StatusServiceUnavailable, `"reason":"`+privateProjectsUnknown+`"`)
			rows.requireCode(t, "a registration of a project's topic its token does not name while the listener holds no list of private projects", recorder.Body.String())
		})
		return oneRefusal(refusedPrivateProjectsUnknown)
	})
	rows.row(t, refusedRegistrationRepairFailed, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a listener whose repair of a refused registration's filter is denied", func(t *testing.T) {
			private := newPrivateRig(t)
			private.deps.registrationRefusals = refusals
			const sessionID = "ses_refused_repair_denied"
			token := private.namedToken(sessionID, "INFRA")
			requireStatus(t, private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"), http.StatusOK, "the registration of PRIV's topic while PRIV is public")
			private.makePrivate(t, "PRIV")
			private.deps.consumers.consumers.SetUpdateFault(func(string) error {
				return fmt.Errorf("%w: %w", bus.ErrConsumerNotGranted, fmt.Errorf("%w: nats: Permissions Violation for Publish to %q", bus.ErrPublishDenied, "$JS.API.CONSUMER.CREATE."+bus.Stream))
			})
			recorder := private.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")
			requireRecorded(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder, http.StatusServiceUnavailable, `"reason":"`+registrationRepairFailed+`"`)
			rows.requireCode(t, "a registration refused for PRIV's topic whose filter repair is denied", recorder.Body.String())
		})
		return oneRefusal(refusedRegistrationRepairFailed)
	})
}

// A listener that is not an edge refuses a broker token's registration for a topic of a private
// project the token does not name, and its release of the session's claim of that project's role
// fails (dropRefusedStored): the refusal counts under the release's cause, as at the edge -
// edge_bus_unavailable where the role bucket's read does not answer, edge_release_failed where it
// answers with a claim record no read decodes. TestEachRegistrationRefusalCountsItsCause makes
// both causes on the edge's path alone, so these rows hold the private path's count. Control: the
// release's refusal written uncounted in dropRefusedStored fails both rows.
func TestAPrivateRoleReleaseThatFailsCountsItsCause(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	rows := &refusalRows{}
	rows.on(t, chainMetrics(met))
	const asked = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	rows.row(t, refusedEdgeBusUnavailable, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a role bucket whose read does not answer", func(t *testing.T) {
			const sessionID = "ses_private_release_unanswered"
			rig, token := privateRoleHolder(t, refusals, sessionID)
			setRegistryRoleKV(t, rig.deps.registry, bucketThatFails{KeyValue: registryRoleKV(t, rig.deps.registry), err: errors.New("nats: timeout")})
			recorder := rig.subscribe(t, token, sessionID, asked)
			requireRecorded(t, "a registration refused for PRIV's topic whose release of PRIV's role the bus does not answer", recorder, http.StatusServiceUnavailable, busUnansweredPrefix)
			rows.requireCode(t, "a registration refused for PRIV's topic whose release of PRIV's role the bus does not answer", recorder.Body.String())
		})
		return oneRefusal(refusedEdgeBusUnavailable)
	})
	rows.row(t, refusedEdgeReleaseFailed, func(t *testing.T) map[registrationRefusal]int {
		t.Run("a claim record no read decodes", func(t *testing.T) {
			const sessionID = "ses_private_release_unreadable"
			rig, token := privateRoleHolder(t, refusals, sessionID)
			if _, err := registryRoleKV(t, rig.deps.registry).Put(privRole, []byte(`{"holder_session_id":7}`)); err != nil {
				t.Fatalf("store an unreadable claim of %s: %v", privRole, err)
			}
			recorder := rig.subscribe(t, token, sessionID, asked)
			requireRecorded(t, "a registration refused for PRIV's topic whose release meets PRIV's unreadable role claim", recorder, http.StatusServiceUnavailable, edgeReleaseFailedPrefix)
			rows.requireCode(t, "a registration refused for PRIV's topic whose release meets PRIV's unreadable role claim", recorder.Body.String())
		})
		return oneRefusal(refusedEdgeReleaseFailed)
	})
}

func privateRoleHolder(t *testing.T, refusals *registrationRefusals, sessionID string) (*privateRig, string) {
	t.Helper()
	rig := newPrivateRig(t)
	rig.deps.registrationRefusals = refusals
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.subscribe(t, token, sessionID, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"), http.StatusOK, "the registration while PRIV is public")
	requireStatus(t, rig.claimAs(t, token, sessionID, privRole), http.StatusOK, "the claim of PRIV's role while PRIV is public")
	rig.makePrivate(t, "PRIV")
	return rig, token
}

type relayedSession struct {
	uri, machineID, sessionID string
	binary                    string
	listener                  *listenerProcess
	standIn                   *listenertest.StandIn
	publisher                 *bus.Client
}

func startRelayedSession(t *testing.T, machineID, sessionID string, rule listenertest.Rule) *relayedSession {
	t.Helper()
	uri := testnats.URL(t)
	binary := listenertest.Binary(t, listenertest.Build{})
	relayed := &relayedSession{uri: uri, machineID: machineID, sessionID: sessionID, binary: binary,
		listener: startListenerProcess(t, binary, uri, machineID), publisher: connectPublisher(t, uri)}
	relayed.listener.waitHealthy(t)
	relayed.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, rule)
	relayed.register(t)
	return relayed
}

func (s *relayedSession) register(t *testing.T) {
	t.Helper()
	registerAsTheClientDoes(t, s.listener.port, consumerRegistration(s.sessionID, "epoch-1"))
}

func (s *relayedSession) store(t *testing.T, text string) {
	t.Helper()
	publish(t, s.publisher, newEnvelope("agent", contracts.LegacyAgentSubject(s.sessionID), text))
}

func (s *relayedSession) requireRelayed(t *testing.T, when string) {
	t.Helper()
	requireFrameOf(t, s.standIn, s.publisher, s.sessionID, "relayed "+when)
}

type consumerSeries struct {
	without, missing float64
	restarts         map[string]float64
}

func readConsumerSeries(t *testing.T, port int) consumerSeries {
	t.Helper()
	text := processMetrics(port)(t)
	series := consumerSeries{
		without:  seriesOf(t, text, sessionsWithoutConsumerMetric)[""],
		missing:  seriesOf(t, text, consumerMissingMetric)[""],
		restarts: map[string]float64{},
	}
	for labels, value := range seriesOf(t, text, consumerRestartsMetric) {
		series.restarts[strings.TrimSuffix(strings.TrimPrefix(labels, `reason="`), `"`)] = value
	}
	for _, reason := range []string{consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair, metrics.Other} {
		if _, served := series.restarts[reason]; !served {
			t.Fatalf("the listener's /metrics serves no %s{reason=%q}:\n%s", consumerRestartsMetric, reason, text)
		}
	}
	return series
}

func requireRestarts(t *testing.T, what string, series consumerSeries, want map[string]float64) {
	t.Helper()
	for reason, count := range series.restarts {
		if count != want[reason] {
			t.Errorf("%s: %s{reason=%q} reads %g, want %g (every reason: %v)", what, consumerRestartsMetric, reason, count, want[reason], series.restarts)
		}
	}
}

func (s *relayedSession) loseConsumer(t *testing.T) consumerSeries {
	t.Helper()
	s.requireRelayed(t, "before its consumer is deleted")
	if series := readConsumerSeries(t, s.listener.port); series.without != 0 || series.missing != 0 {
		t.Fatalf("before the delete the listener counts %g sessions without a consumer and %g finds, want 0 and 0", series.without, series.missing)
	}
	name, _ := bus.SessionConsumerName(s.sessionID)
	if err := s.publisher.JS().DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("delete the session's consumer %s: %v", name, err)
	}
	s.store(t, "stored while the session has no consumer")
	var series consumerSeries
	testwait.Until(t, "the relay to find the session's consumer gone", func() (string, bool) {
		series = readConsumerSeries(t, s.listener.port)
		return fmt.Sprintf("%+v", series), series.missing > 0
	})
	return series
}

// A registered session whose consumer is deleted while its delivery path needs it counts in
// envoy_sessions_without_consumer from its relay's restart that found no consumer, and
// envoy_session_consumer_missing_total counts that find, read before the session registers again.
// Its next registration makes the consumer, and once the session is relayed again the gauge reads
// 0 while the count of finds stands. The listener clears the gauge when that create lands, which
// can come after the registration answers (consumerCreateGrace) but always comes before the relay
// that the landing starts sends anything (sessionDelivery.land).
func TestARelayThatFindsNoConsumerCountsTheSessionWithoutOneUntilItsRegistration(t *testing.T) {
	t.Parallel()
	s := startRelayedSession(t, "consumer-missing", "ses_consumer_missing", listenertest.Done)
	if series := s.loseConsumer(t); series.missing != 1 || series.without != 1 {
		t.Fatalf("once the relay found the consumer gone the listener counts %g sessions without a consumer and %g finds, want 1 and 1", series.without, series.missing)
	}
	s.register(t)
	s.requireRelayed(t, "after its registration")
	if series := readConsumerSeries(t, s.listener.port); series.without != 0 || series.missing != 1 {
		t.Fatalf("after the session's registration the listener counts %g sessions without a consumer and %g finds, want 0 and 1", series.without, series.missing)
	}
}

// The registration that makes again the consumer a session's relay found missing is a restart of
// reason lost, and nothing else of the session's is a restart: not its first registration's
// create, which made the consumer, and not the start of the relay that registration starts, which
// keeps the consumer it made. The counts are read once the session is relayed again, since the
// listener counts the restart when the registration's create lands (sessionDelivery.land), as it
// clears the gauge of TestARelayThatFindsNoConsumerCountsTheSessionWithoutOneUntilItsRegistration.
func TestAConsumerMadeAgainAfterItWasLostIsCountedAsALostRestart(t *testing.T) {
	t.Parallel()
	s := startRelayedSession(t, "consumer-lost", "ses_consumer_lost", listenertest.Done)
	requireRestarts(t, "once the consumer is lost", s.loseConsumer(t), nil)
	s.register(t)
	s.requireRelayed(t, "after its registration")
	requireRestarts(t, "after the registration that made it again", readConsumerSeries(t, s.listener.port), map[string]float64{consumerRestartLost: 1})
}

// A relay whose session answers no frame pauses and sends that frame again as its probe, under the
// frame's own reply token and with no restart. The session's received to the probe takes the relay
// to the full restart at its consumer's ack floor with the frame awaiting its acknowledgement:
// RestartAtFloor keeps the consumer and has the server put the frame back, which is sent again under
// a new token and counts as no recreation.
func TestARelayRestartThatPutsUnacknowledgedFramesBackIsNoRestart(t *testing.T) {
	t.Parallel()
	var answerCopies atomic.Bool
	s := startRelayedSession(t, "consumer-put-back", "ses_consumer_put_back", func(frame listenertest.Frame) []string {
		if answerCopies.Load() {
			return listenertest.Done(frame)
		}
		return listenertest.Nothing(frame)
	})
	s.store(t, "unanswered until it comes again")
	first := s.standIn.Next(t)
	probe := s.standIn.Next(t)
	if probe.Msg.Reply != first.Msg.Reply {
		t.Fatalf("the copy after the pause came on reply subject %s, want the probe's resend on the frame's own %s", probe.Msg.Reply, first.Msg.Reply)
	}
	answerCopies.Store(true)
	s.standIn.Reply(probe, bus.RelayReplyReceived)
	if err := s.standIn.Flush(testnats.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's answer: %v", err)
	}
	if again := s.standIn.Next(t); again.Msg.Reply == first.Msg.Reply {
		t.Fatalf("the copy after the probe's answer came on the probe's reply subject %s, want the restart's new token", again.Msg.Reply)
	}
	testwait.Until(t, "the redelivered message to complete and its consumer to hold an empty pull", func() (string, bool) {
		info := sessionConsumerInfo(t, s.publisher, s.sessionID)
		return fmt.Sprintf("pending=%d ack_pending=%d waiting=%d", info.NumPending, info.NumAckPending, info.NumWaiting),
			info.NumPending == 0 && info.NumAckPending == 0 && info.NumWaiting > 0
	})
	series := readConsumerSeries(t, s.listener.port)
	requireRestarts(t, "after the copy sent again", series, nil)
	if series.missing != 0 || series.without != 0 {
		t.Fatalf("the paused session's restarts counted %g finds of no consumer and %g sessions without one, want none", series.missing, series.without)
	}
}

// A relay start that keeps its consumer counts no restart: the first start after the session's
// registration, whose consumer has nothing awaiting an acknowledgement (RestartAtFloor's keep), and
// the start of the listener that takes the machine's binding over, which keeps the consumer as its
// list read it (KeepListed). The session is relayed through each.
func TestARelayStartThatKeepsItsConsumerIsNoRestart(t *testing.T) {
	t.Parallel()
	s := startRelayedSession(t, "consumer-kept", "ses_consumer_kept", listenertest.Done)
	s.requireRelayed(t, "by the relay's first start")
	requireRestarts(t, "after the relay's first start", readConsumerSeries(t, s.listener.port), nil)
	testwait.Until(t, "the relayed message's acknowledgement before the listener stops", func() (string, bool) {
		info := sessionConsumerInfo(t, s.publisher, s.sessionID)
		return fmt.Sprintf("pending=%d ack_pending=%d", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
	s.listener.Terminate(t)
	s.listener.WaitExit(t, "SIGTERM")
	next := startListenerProcess(t, s.binary, s.uri, s.machineID)
	next.waitHealthy(t)
	s.listener = next
	s.requireRelayed(t, "by the next listener's start")
	series := readConsumerSeries(t, next.port)
	requireRestarts(t, "after the next listener's start", series, nil)
	if series.missing != 0 || series.without != 0 {
		t.Fatalf("the kept consumer counted %g finds of no consumer and %g sessions without one, want none", series.missing, series.without)
	}
}

func moveAnswer(sessionID, priorPrincipal, priorKey string, mover *ciphertokentest.Caller) ciphertoken.Introspection {
	answer := sessionAnswer(sessionID, "outside-person@example.test", mover.JKT())
	answer.PersonPod, answer.SandboxUID = true, "019a0000-0000-7000-8000-00000000ca0b"
	answer.PriorRegistration = &oauthwire.PriorRegistration{Principal: priorPrincipal, KeyThumbprint: priorKey}
	return answer
}
