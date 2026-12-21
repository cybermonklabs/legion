package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The clustered hub's session listener, as a hub that checks broker tokens runs it, is reached two
// ways. A tailnet caller comes through the tailnet entry, which forwards its connection to the
// PROXY port (ENVOY_PROXY_PORT) behind a PROXY header naming the caller's tailnet address. A pod of
// the cluster comes through the internal load balancer, whose proxies ENVOY_TRUSTED_PROXY_RANGES
// lists. Here a PROXY header naming a tailnet address stands for the tailnet entry, and the main
// port's own peer, 127.0.0.1, stands for the load balancer's proxy.
const (
	hubEntranceHost   = "envoy-hub.example-tailnet.ts.net"
	hubEntranceOrigin = "http://" + hubEntranceHost + ":9020"
	hubEntranceCaller = "100.64.0.21"
	hubEntranceSecond = "100.64.0.22"
	// hubEntranceForwarded is the X-Forwarded-For line the load balancer's proxy writes: the pod it
	// forwards for, then its own address.
	hubEntranceForwarded = "10.8.0.9, 10.127.0.1"
)

// hubEntranceRoutes is one request to each route registerV1Routes serves.
var hubEntranceRoutes = []struct{ method, path string }{
	{http.MethodPost, "/v1/interests/subscribe"},
	{http.MethodPost, "/v1/interests/unsubscribe"},
	{http.MethodPost, "/v1/roles/set"},
	{http.MethodPost, "/v1/roles/set-if-holder"},
	{http.MethodGet, "/v1/roles/hub-entrance-role"},
	{http.MethodGet, "/v1/registry/ses_hub_entrance"},
	{http.MethodGet, "/v1/sessions/ses_hub_entrance/successors"},
	{http.MethodGet, "/v1/legion/agents"},
	{http.MethodPut, "/v1/legion/agents"},
	{http.MethodPut, "/v1/legion/agents/sessions/ses_hub_entrance"},
	{http.MethodGet, "/v1/legion/agents/roles/hub-entrance-token"},
	{http.MethodPut, "/v1/legion/projects/HUB"},
	{http.MethodGet, "/v1/interests/"},
	{http.MethodDelete, "/v1/interests/ses_hub_entrance"},
	{http.MethodGet, "/v1/sessions"},
	{http.MethodDelete, "/v1/sessions/ses_hub_entrance"},
	{http.MethodGet, "/v1/sessions/ses_hub_entrance/relay"},
	{http.MethodPost, sendRoute},
	{http.MethodPost, publishRoute},
	{http.MethodGet, "/v1"},
	{http.MethodGet, "/v1/"},
}

// hubEntranceCredentials are what a caller that holds no broker token presents: nothing, a token
// nobody issued, and the shared token a caller holds as its ENVOY_TOKEN, which a listener with no
// ENVOY_API_TOKEN takes as no credential at all.
var hubEntranceCredentials = []struct{ name, authorization string }{
	{"no credential", ""},
	{"a made-up token", "Bearer not-a-token"},
	{"the shared token", "Bearer " + listenerTestToken},
}

// hubEntrance is a hub session listener a test started: its process, and the loopback addresses of
// its main port and its PROXY port, both bound on every interface.
type hubEntrance struct {
	process     *cmdtest.Process
	main, proxy string
}

// startHubEntrance starts the listener binary as the hub's session listener, machine machineID, on
// a NATS server of its own, taking broker tokens from the broker at brokerURL, with env added to its
// environment, and returns it once /readyz answers 200. Its socket is one on every interface that
// it inherits, as the hub's pod binds 0.0.0.0.
func startHubEntrance(t *testing.T, machineID, brokerURL string, env ...string) *hubEntrance {
	t.Helper()
	natsURL := testnats.URL(t)
	bustest.ProvisionURL(t, natsURL, 1)
	wildcard, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen on every interface: %v", err)
	}
	port := wildcard.Addr().(*net.TCPAddr).Port
	socket, err := wildcard.(*net.TCPListener).File()
	_ = wildcard.Close() // The descriptor being passed now holds the socket.
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte("hub-listener-account-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = append([]string{
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + natsURL,
		"ENVOY_LISTEN_FD=3",
		"ENVOY_PROXY_PORT=0",
		"ENVOY_ALLOWED_HOSTS=" + hubEntranceHost,
		EnvBrokerURL + "=" + brokerURL,
		EnvBrokerAccountTokenFile + "=" + account,
		EnvPublicURL + "=" + hubEntranceOrigin,
		trustedProxyRangesEnvVar + "=127.0.0.0/8",
	}, env...)
	cmd.ExtraFiles = []*os.File{socket}
	process := cmdtest.Start(t, "the hub's session listener "+machineID, cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the hub's session listener %s wrote:\n%s", machineID, process.Output.String())
		}
	})
	const listening = `"msg":"envoy-listener PROXY listening"`
	process.WaitForOutput(t, listening)
	started := soleRecord(t, process.Output.Lines(listening))
	proxyAddr, _ := started["addr"].(string)
	_, proxyPort, err := net.SplitHostPort(proxyAddr)
	if err != nil {
		t.Fatalf("the PROXY port's address %q: %v", proxyAddr, err)
	}
	testwait.Until(t, "the hub's session listener's /readyz to answer 200", func() (string, bool) {
		status, body := callListener(t, port, http.MethodGet, "/readyz", "")
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(body)), status == http.StatusOK
	})
	return &hubEntrance{process: process, main: "127.0.0.1:" + strconv.Itoa(port), proxy: "127.0.0.1:" + proxyPort}
}

// hubEntranceRequest is method to path as a caller of the hub's tailnet name sends it, presenting
// authorization when it is not empty, from a client that names itself agent, with a JSON body on a
// write.
func hubEntranceRequest(t *testing.T, method, path, authorization, agent string) *http.Request {
	t.Helper()
	var body io.Reader
	if method == http.MethodPost || method == http.MethodPut {
		body = strings.NewReader("{}")
	}
	request, err := http.NewRequest(method, hubEntranceOrigin+path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	request.Header.Set("User-Agent", agent)
	return request
}

// hubEntranceBrokerRequest is a GET of path presenting token, signed by caller for the hub's
// ENVOY_PUBLIC_URL as an agent's client signs one.
func hubEntranceBrokerRequest(t *testing.T, caller *ciphertokentest.Caller, path, token string) *http.Request {
	t.Helper()
	signed := caller.Signed(t, http.MethodGet, hubEntranceOrigin+path, token)
	request := hubEntranceRequest(t, http.MethodGet, path, signed.Header.Get("Authorization"), "hub-entrance-broker")
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	return request
}

// throughTailnet sends request as the tailnet entry forwards a call of the tailnet address caller:
// to the PROXY port, behind a PROXY header naming that address. It answers the status.
func (h *hubEntrance) throughTailnet(t *testing.T, caller string, request *http.Request) int {
	t.Helper()
	return hubEntranceSend(t, h.proxy, "PROXY TCP4 "+caller+" 100.100.0.1 40021 9021\r\n", request)
}

// throughInternal sends request as the internal load balancer's proxy forwards a pod's call: to the
// main port, carrying the X-Forwarded-For line the proxy writes. It answers the status.
func (h *hubEntrance) throughInternal(t *testing.T, request *http.Request) int {
	t.Helper()
	request.Header.Set("X-Forwarded-For", hubEntranceForwarded)
	return hubEntranceSend(t, h.main, "", request)
}

// hubEntranceSend writes header, then request, on a connection of its own to address, and answers
// the status of the response.
func hubEntranceSend(t *testing.T, address, header string, request *http.Request) int {
	t.Helper()
	conn := dialProxyTest(t, address)
	if _, err := io.WriteString(conn, header); err != nil {
		t.Fatal(err)
	}
	request.Close = true
	if err := request.Write(conn); err != nil {
		t.Fatalf("write %s %s: %v", request.Method, request.URL.Path, err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// metricsOf is the /metrics exposition of the listener at address.
func metricsOf(t *testing.T, address string) string {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, "http://"+address+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := dialProxyTest(t, address)
	request.Close = true
	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		t.Fatalf("scrape /metrics: %v", err)
	}
	defer response.Body.Close()
	exposition, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(exposition)
}

// counterSum is the sum of every series of the counter name in a /metrics exposition, 0 where it
// has none.
func counterSum(t *testing.T, exposition, name string) int64 {
	t.Helper()
	var sum int64
	for line := range strings.Lines(exposition) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), name)
		if !ok || (!strings.HasPrefix(rest, "{") && !strings.HasPrefix(rest, " ")) {
			continue
		}
		value := rest[strings.LastIndexByte(rest, ' ')+1:]
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("a sample of %s whose value is not a count: %q", name, line)
		}
		sum += count
	}
	return sum
}

// requestSeriesOf is envoy_listener_requests_total as the listener at address reports it on
// /metrics, keyed by its credential and path labels.
func requestSeriesOf(t *testing.T, address string) map[[2]string]int64 {
	t.Helper()
	return parseRequestSeries(t, metricsOf(t, address))
}

// logRecordsOf is every JSON record of output whose msg is message, in the order written.
func logRecordsOf(output, message string) []map[string]any {
	var records []map[string]any
	for line := range strings.SplitSeq(output, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == message {
			records = append(records, record)
		}
	}
	return records
}

// refusedWithoutBrokerToken is the line the hub's session listener writes, at most once a minute
// for each caller address, for a request it refuses 401 for want of a broker token from a peer that
// is no trusted proxy.
const refusedWithoutBrokerToken = "listener: request refused without a broker token"

// The hub's session listener with broker settings and no ENVOY_API_ALLOW_UNAUTHENTICATED answers
// 401 through its tailnet entrance to a caller that presents no broker token, as it answers through
// the internal load balancer: no credential, a made-up token and the shared token each get 401 from
// every /v1 route, the session registration among them, through both, and the listener counts none
// of them admitted. A broker token the broker accepts is served through both, and the boot line says
// every Host must present a credential. As the internal load balancer's refusals are counted in
// envoy_listener_proxy_refusals_total, the tailnet entrance's are counted in
// envoy_listener_direct_refusals_total, and the caller is named in one line for its minute, with
// what it presented and its User-Agent. The control is the same listener with the flag set, as the
// hub runs today: through the tailnet entrance every one of those requests is admitted and counted
// as credential none, and none is counted or logged as refused, while the internal load balancer's
// path still refuses each.
func TestTheHubsTailnetEntranceRefusesACallerWithoutABrokerTokenUnlessTheFlagKeepsItOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machine, hosts string
		env                  []string
		open                 bool
	}{
		{
			name: "without ENVOY_API_ALLOW_UNAUTHENTICATED", machine: "hub-entrance-closed",
			hosts: "listener API hosts: any (a credential is required, so ENVOY_ALLOWED_HOSTS is unused)",
		},
		{
			name: "with ENVOY_API_ALLOW_UNAUTHENTICATED=1", machine: "hub-entrance-open",
			hosts: "listener API hosts: loopback, " + hubEntranceHost,
			env:   []string{"ENVOY_API_ALLOW_UNAUTHENTICATED=1"}, open: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			const session = "ses_hub_entrance_broker"
			token := "access-token-of-" + session
			broker.Says(token, sessionAnswer(session, "ada@example.com", caller.JKT()))
			hub := startHubEntrance(t, row.machine, broker.Server.URL, row.env...)
			if output := hub.process.Output.String(); !strings.Contains(output, row.hosts) {
				t.Errorf("the listener did not log %q", row.hosts)
			}

			for _, route := range hubEntranceRoutes {
				for _, credential := range hubEntranceCredentials {
					what := fmt.Sprintf("%s %s with %s", route.method, route.path, credential.name)
					tailnet := hub.throughTailnet(t, hubEntranceCaller, hubEntranceRequest(t, route.method, route.path, credential.authorization, "hub-entrance-test"))
					if !row.open && tailnet != http.StatusUnauthorized {
						t.Errorf("%s through the tailnet entrance answered %d, want 401", what, tailnet)
					}
					if internal := hub.throughInternal(t, hubEntranceRequest(t, route.method, route.path, credential.authorization, "hub-entrance-test")); internal != http.StatusUnauthorized {
						t.Errorf("%s through the internal load balancer answered %d, want 401", what, internal)
					}
				}
			}
			if status := hub.throughTailnet(t, hubEntranceCaller, hubEntranceBrokerRequest(t, caller, "/v1/sessions", token)); status != http.StatusOK {
				t.Errorf("GET /v1/sessions with a broker token the broker accepts through the tailnet entrance answered %d, want 200", status)
			}
			if status := hub.throughInternal(t, hubEntranceBrokerRequest(t, caller, "/v1/sessions", token)); status != http.StatusOK {
				t.Errorf("GET /v1/sessions with a broker token the broker accepts through the internal load balancer answered %d, want 200", status)
			}
			// The line of a trusted proxy's refusal is written for each request, before its answer:
			// once this one's is read, every line written before it has been read too.
			const markerCaller = "10.8.0.99"
			marker := hubEntranceRequest(t, http.MethodGet, "/v1/sessions", "", "marker/1")
			marker.Header.Set("X-Forwarded-For", markerCaller+", 10.127.0.1")
			if status := hubEntranceSend(t, hub.main, "", marker); status != http.StatusUnauthorized {
				t.Errorf("the marker through the internal load balancer answered %d, want 401", status)
			}
			hub.process.WaitForOutput(t, `"caller":"`+markerCaller+`"`)

			series := requestSeriesOf(t, hub.main)
			exposition := metricsOf(t, hub.main)
			var none int64
			for key, count := range series {
				if key[0] == credentialNone || key[0] == credentialNoneBrokerToken {
					none += count
				}
			}
			requests := int64(len(hubEntranceRoutes) * len(hubEntranceCredentials))
			wantNone, wantDirect, wantLines := int64(0), requests, 1
			if row.open {
				wantNone, wantDirect, wantLines = requests, 0, 0
			}
			if none != wantNone {
				t.Errorf("envoy_listener_requests_total counts %d requests admitted with no credential, want %d: %v", none, wantNone, series)
			}
			if got := series[[2]string{credentialBroker, "/v1/sessions"}]; got != 2 {
				t.Errorf("envoy_listener_requests_total counts %d broker requests to /v1/sessions, want 2: %v", got, series)
			}
			if got := counterSum(t, exposition, "envoy_listener_direct_refusals_total"); got != wantDirect {
				t.Errorf("envoy_listener_direct_refusals_total counts %d refusals, want %d", got, wantDirect)
			}
			if got := counterSum(t, exposition, "envoy_listener_proxy_refusals_total"); got != requests+1 {
				t.Errorf("envoy_listener_proxy_refusals_total counts %d refusals, want %d", got, requests+1)
			}
			lines := logRecordsOf(hub.process.Output.String(), refusedWithoutBrokerToken)
			if len(lines) != wantLines {
				t.Fatalf("%d lines %q, want %d for the one tailnet address in its minute: %v", len(lines), refusedWithoutBrokerToken, wantLines, lines)
			}
			for _, line := range lines {
				assertRecordFields(t, line, map[string]any{
					"path": hubEntranceRoutes[0].path, "presented": "none", "remote": hubEntranceCaller + ":40021",
					"user_agent": "hub-entrance-test", "held": float64(0),
				})
			}
		})
	}
}

// An open tailnet entrance names each caller it admits with no credential: within one minute it
// logs one line for each tailnet address, naming the address, the route and the caller's
// User-Agent, and holds a second call from the first address in that address's count rather than
// logging it.
func TestTheOpenTailnetEntranceNamesEachCallerItAdmitsWithNoCredential(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	hub := startHubEntrance(t, "hub-entrance-callers", broker.Server.URL, "ENVOY_API_ALLOW_UNAUTHENTICATED=1")
	for _, call := range []struct{ address, agent string }{
		{hubEntranceCaller, "first-caller/1"},
		{hubEntranceCaller, "first-caller/1"},
		{hubEntranceSecond, "second-caller/2"},
	} {
		if status := hub.throughTailnet(t, call.address, hubEntranceRequest(t, http.MethodGet, "/v1/sessions", "", call.agent)); status != http.StatusOK {
			t.Fatalf("GET /v1/sessions with no credential from %s answered %d, want 200", call.address, status)
		}
	}
	// The listener writes each line before it answers, in the order it answers. So once the line
	// of a later request for a Host it does not serve is read, every line of the three calls before
	// it has been read too.
	const marker = "hub-entrance-marker.example"
	misdirected := hubEntranceRequest(t, http.MethodGet, "/v1/sessions", "", "marker/1")
	misdirected.Host = marker
	if status := hub.throughTailnet(t, hubEntranceSecond, misdirected); status != http.StatusMisdirectedRequest {
		t.Fatalf("GET /v1/sessions for Host %s answered %d, want 421", marker, status)
	}
	hub.process.WaitForOutput(t, `"host":"`+marker+`"`)
	lines := logRecordsOf(hub.process.Output.String(), openAdmittedMessage)
	want := []map[string]any{
		{"remote": hubEntranceCaller + ":40021", "user_agent": "first-caller/1"},
		{"remote": hubEntranceSecond + ":40021", "user_agent": "second-caller/2"},
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines %q, want one for each of the two addresses: %v", len(lines), openAdmittedMessage, lines)
	}
	for i, fields := range want {
		fields["credential"], fields["path"], fields["held"] = credentialNone, "/v1/sessions", float64(0)
		assertRecordFields(t, lines[i], fields)
	}
}
