package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/google/pprof/profile"
)

var profilePaths = []string{
	"/debug/pprof/",
	"/debug/pprof/heap",
	"/debug/pprof/allocs",
	"/debug/pprof/goroutine",
	"/debug/pprof/cmdline",
	"/debug/pprof/profile",
	"/debug/pprof/symbol",
	"/debug/pprof/trace",
}

func profilePort(t *testing.T, process *cmdtest.Process, apiPort int) int {
	t.Helper()
	line := `"msg":"` + profileListeningLine + `"`
	process.WaitForOutput(t, line)
	addr, _ := soleRecord(t, process.Output.Lines(line))["addr"].(string)
	host, portText, err := net.SplitHostPort(addr)
	port, portErr := strconv.Atoi(portText)
	if err != nil || portErr != nil || host != "127.0.0.1" || port == 0 || port == apiPort {
		t.Fatalf("the profile server listens on %q, want 127.0.0.1 on a port of its own apart from the API port %d", addr, apiPort)
	}
	return port
}

func requireProfile(t *testing.T, what, body, sampleType string) {
	t.Helper()
	parsed, err := profile.ParseData([]byte(body))
	if err != nil {
		t.Fatalf("the %s profile does not parse as a profile: %v", what, err)
	}
	var types []string
	for _, valueType := range parsed.SampleType {
		types = append(types, valueType.Type)
	}
	if !slices.Contains(types, sampleType) {
		t.Fatalf("the %s profile samples %v, want %s among them", what, types, sampleType)
	}
}

func listeningPorts(t *testing.T, process *cmdtest.Process) []int {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Fatalf("listeningPorts reads Linux's /proc, and this system is %s", runtime.GOOS)
	}
	pid := process.Cmd.Process.Pid
	descriptors := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(descriptors)
	if err != nil {
		t.Fatalf("list the listener's descriptors: %v", err)
	}
	sockets := map[string]bool{}
	for _, entry := range entries {
		if link, err := os.Readlink(filepath.Join(descriptors, entry.Name())); err == nil {
			if inode, ok := strings.CutPrefix(link, "socket:["); ok {
				sockets[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	var ports []int
	for _, table := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", pid, table))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read the listener's %s table: %v", table, err)
		}
		for _, row := range strings.Split(string(raw), "\n")[1:] {
			fields := strings.Fields(row)
			if len(fields) < 10 || fields[3] != "0A" || !sockets[fields[9]] {
				continue
			}
			_, portHex, _ := strings.Cut(fields[1], ":")
			port, err := strconv.ParseUint(portHex, 16, 16)
			if err != nil {
				t.Fatalf("read the local port of %s row %q: %v", table, row, err)
			}
			ports = append(ports, int(port))
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}

// ENVOY_PROFILE_PORT serves heap and CPU profiles that go tool pprof reads, and the index,
// cmdline and trace beside them, on the listener's host and a port of its own, on a mux that holds
// those routes alone. It answers 404 to symbol, whose handler in net/http/pprof reads a request of
// any size and holds its whole answer in memory. The API port answers 404 to every profile path:
// the routes are on no mux it serves, and importing net/http/pprof registered them, symbol among
// them, on http.DefaultServeMux, which nothing in the listener serves.
func TestTheProfilePortServesHeapAndCPUAndTheAPIPortServesNone(t *testing.T) {
	t.Parallel()
	started := listenertest.Start(t, listenertest.Options{
		NATSURL: testnats.URL(t), MachineID: "profile-port", Token: listenerTestToken,
		Env: []string{"ENVOY_PROFILE_PORT=0"},
	})
	profiled := profilePort(t, started.Process, started.Port)
	started.WaitForOutput(t, readyLine)

	for _, read := range []struct{ what, path, sampleType string }{
		{"heap", "/debug/pprof/heap", "inuse_space"},
		{"CPU", "/debug/pprof/profile?seconds=1", "cpu"},
	} {
		status, body := callListener(t, profiled, http.MethodGet, read.path, "")
		if status != http.StatusOK {
			t.Fatalf("the profile port answered %s with %d: %s", read.path, status, body)
		}
		requireProfile(t, read.what, body, read.sampleType)
	}
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/trace?seconds=0.1"} {
		if status, body := callListener(t, profiled, http.MethodGet, path, ""); status != http.StatusOK {
			t.Errorf("the profile port answered %s with %d, want 200: %s", path, status, body)
		}
	}
	for _, refused := range []struct{ method, path, body string }{
		{http.MethodGet, "/metrics", ""},
		{http.MethodGet, "/healthz", ""},
		{http.MethodPost, "/debug/pprof/symbol", "0x1+0x2"},
	} {
		if status, _ := callListener(t, profiled, refused.method, refused.path, refused.body); status != http.StatusNotFound {
			t.Errorf("the profile port answered %s %s with %d, want 404", refused.method, refused.path, status)
		}
	}
	for _, path := range profilePaths {
		if status, body := callListener(t, started.Port, http.MethodGet, path, ""); status != http.StatusNotFound {
			t.Errorf("the API port answered %s with %d, want 404: %.200s", path, status, body)
		}
	}
}

// Each handler of net/http/pprof that samples reads the form of its request, and a multipart form
// stays in memory until the answer ends, an hour later for heap?seconds=3600. So the profile server
// stops reading a body at its limit, and answers the profile all the same.
func TestTheProfileServerStopsReadingALargeRequestBody(t *testing.T) {
	t.Parallel()
	form := strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n" + strings.Repeat("a", 1<<20) + "\r\n--b--\r\n")
	request := httptest.NewRequest(http.MethodPost, "/debug/pprof/heap", form)
	request.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	answer := httptest.NewRecorder()
	profileHandler().ServeHTTP(answer, request)
	if read := form.Size() - int64(form.Len()); read > profileBodyLimit+1 {
		t.Errorf("the profile server read %d bytes of a form of %d, want no more than the limit of %d and the byte past it", read, form.Size(), profileBodyLimit)
	}
	if answer.Code != http.StatusOK {
		t.Fatalf("the profile server answered the heap profile with %d, want 200: %.200s", answer.Code, answer.Body)
	}
	requireProfile(t, "heap", answer.Body.String(), "inuse_space")
}

// ENVOY_PROXY_PORT serves the API's mux behind its PROXY header, and so answers 404 to every
// profile path, while the same process serves profiles on its profile port. The proxy port's answer
// of /healthz is the control: a request this test sends there reaches the API's routes.
func TestTheProxyPortServesNoProfile(t *testing.T) {
	t.Parallel()
	started := listenertest.Start(t, listenertest.Options{
		NATSURL: testnats.URL(t), MachineID: "profile-proxy-port", Token: listenerTestToken,
		Env: []string{"ENVOY_PROXY_PORT=0", "ENVOY_PROFILE_PORT=0"},
	})
	profiled := profilePort(t, started.Process, started.Port)
	const proxyLine = `"msg":"envoy-listener PROXY listening"`
	started.WaitForOutput(t, proxyLine, readyLine)
	proxyAddr, _ := soleRecord(t, started.Output.Lines(proxyLine))["addr"].(string)

	viaProxy := func(path string) (int, string) {
		t.Helper()
		conn := dialProxyTest(t, proxyAddr)
		if _, err := fmt.Fprintf(conn, "%sGET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nAuthorization: Bearer %s\r\n\r\n",
			proxyTestV1Header, path, conn.RemoteAddr(), listenerTestToken); err != nil {
			t.Fatalf("send GET %s on the PROXY port: %v", path, err)
		}
		return readProxyTestResponse(t, conn)
	}
	var status int
	var body string
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		status, body = viaProxy("/healthz")
		return status == http.StatusOK
	}) {
		t.Fatalf("control: the PROXY port answered /healthz with %d, want the API's 200: %s", status, body)
	}
	if status, body := callListener(t, profiled, http.MethodGet, "/debug/pprof/heap", ""); status != http.StatusOK {
		t.Fatalf("control: the profile port answered the heap profile with %d, want 200: %s", status, body)
	}
	for _, path := range profilePaths {
		if status, body := viaProxy(path); status != http.StatusNotFound {
			t.Errorf("the PROXY port answered %s with %d, want 404: %.200s", path, status, body)
		}
	}
}

// A listener started with no ENVOY_PROFILE_PORT holds no listening socket but its API port's, and
// logs no profile listening line. The control is a listener started beside it with the variable
// set: the same reading finds its profile port beside its API port, so a reading that finds
// nothing is not one that cannot see a second socket.
func TestAnUnsetProfilePortStartsNoListener(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("socket inventory reads Linux's /proc")
	}
	uri := testnats.URL(t)
	unset := listenertest.Start(t, listenertest.Options{NATSURL: uri, MachineID: "profile-port-unset", Token: listenerTestToken})
	control := listenertest.Start(t, listenertest.Options{
		NATSURL: uri, MachineID: "profile-port-control", Token: listenerTestToken,
		Env: []string{"ENVOY_PROFILE_PORT=0"},
	})
	profiled := profilePort(t, control.Process, control.Port)
	control.WaitForOutput(t, readyLine)
	if got, want := listeningPorts(t, control.Process), slices.Sorted(slices.Values([]int{control.Port, profiled})); !slices.Equal(got, want) {
		t.Fatalf("control: the listener started with ENVOY_PROFILE_PORT=0 listens on %v, want its API port and its profile port %v", got, want)
	}

	unset.WaitForOutput(t, readyLine)
	if got := listeningPorts(t, unset.Process); !slices.Equal(got, []int{unset.Port}) {
		t.Fatalf("the listener started with no ENVOY_PROFILE_PORT listens on %v, want its API port %d alone", got, unset.Port)
	}
	if lines := unset.Output.Lines(profileListeningLine); lines != "" {
		t.Fatalf("the listener started with no ENVOY_PROFILE_PORT logged a profile server:\n%s", lines)
	}
}

// An ENVOY_PROFILE_PORT that is no port from 0 to 65535 refuses the start, naming the variable and
// the value, before the listener serves anything; so does a port another program holds, naming the
// variable, since a listener asked for a profile server never starts without one.
func TestAProfilePortOutOfRangeRefusesStart(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	occupied, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	addr := occupied.Addr().(*net.TCPAddr)
	noNATS := "nats://" + testport.Refused(t)
	for _, row := range []struct{ name, port, want string }{
		{"-1", "-1", `invalid ENVOY_PROFILE_PORT "-1"`},
		{"65536", "65536", `invalid ENVOY_PROFILE_PORT "65536"`},
		{"not-a-port", "not-a-port", `invalid ENVOY_PROFILE_PORT "not-a-port"`},
		{"occupied", strconv.Itoa(addr.Port), "bind ENVOY_PROFILE_PORT"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"ENVOY_MACHINE_ID=invalid-profile-port",
				"NATS_URLS=" + noNATS,
				"ENVOY_API_TOKEN=" + listenerTestToken,
				"ENVOY_LISTEN_HOST=" + addr.IP.String(),
				"PORT=0",
				"ENVOY_PROFILE_PORT=" + row.port,
			}
			process := refusedStart(t, cmd)
			if output := process.Output.String(); !strings.Contains(output, row.want) {
				t.Fatalf("start did not refuse the profile port with %q:\n%s", row.want, output)
			}
		})
	}
}
