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
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hubEntranceHost   = "envoy-hub.example-tailnet.ts.net"
	hubEntranceOrigin = "http://" + hubEntranceHost + ":9020"
	hubEntranceCaller = "100.64.0.21"
	hubEntranceSecond = "100.64.0.22"
)

type hubEntrance struct {
	process *cmdtest.Process
	proxy   string
}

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
	_ = wildcard.Close()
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
	return &hubEntrance{process: process, proxy: "127.0.0.1:" + proxyPort}
}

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

func (h *hubEntrance) throughTailnet(t *testing.T, caller string, request *http.Request) int {
	t.Helper()
	return hubEntranceSend(t, h.proxy, "PROXY TCP4 "+caller+" 100.100.0.1 40021 9021\r\n", request)
}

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
