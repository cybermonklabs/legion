//go:build natslive

package gcp_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	clusteredHubListenerLiveHost = "envoy-hub.example-tailnet.ts.net"

	clusteredHubListenerOtherHost = "envoy.example.invalid"

	clusteredHubListenerPodIP = "127.0.0.2"

	clusteredHubListenerLiveMachineID = "clustered-hub-live"
<<<<<<< 7bdb6ef38e7cab2d2d3260aeb0a58446201ee863

	clusteredHubListenerHandoverDeadline = 135 * time.Second
=======
>>>>>>> 56d62717df62b443dc82b74be30a71b27d7069ff
)

var liveListenerClient = &http.Client{
	Transport: http.DefaultTransport.(*http.Transport).Clone(),
	Timeout:   10 * time.Second,
}

func buildLiveListener(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: filepath.Join("..", "..", "cmd", "listener")})
}

func buildArmedLiveListener(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Dir:   filepath.Join("..", "..", "cmd", "listener"),
		Flags: []string{"-ldflags", "-X main.identityGiveUpBuild=none"},
	})
}

func liveListenerEnv(t *testing.T, port int, natsURL string, allowUnauthenticated bool) []string {
	t.Helper()
	env, err := core.ListenerConfig{
		MachineID:    clusteredHubListenerLiveMachineID,
		Port:         port,
		ListenHost:   "0.0.0.0",
		AllowedHosts: []string{clusteredHubListenerLiveHost},
	}.Env([]string{natsURL})
	require.NoError(t, err)
	if allowUnauthenticated {
		env = append(env, "ENVOY_API_ALLOW_UNAUTHENTICATED=1")
	}
	return env
}

func startLiveListener(t *testing.T, name, binary, natsURL string) (*cmdtest.Process, int) {
	t.Helper()
	bustest.ProvisionURL(t, natsURL, 1)
	return startReservedListener(t, name, binary, func(port int) []string {
		return liveListenerEnv(t, port, natsURL, true)
	})
}

func startReservedListener(t *testing.T, name, binary string, env func(port int) []string) (*cmdtest.Process, int) {
	t.Helper()
	var process *cmdtest.Process
	var port int
	startFirstTime(t, name, func() ([]*cmdtest.Process, error) {
		port = reservePorts(t, 1)[0]
		cmd := exec.Command(binary)
		cmd.Env = env(port)
		var err error
		process, err = startReady(t, name, cmd, func(*cmdtest.Process) error {
			status, body, err := liveListenerHealthz(port)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return fmt.Errorf("/healthz answered %d: %s", status, body)
			}
			return nil
		})
		return []*cmdtest.Process{process}, err
	})
	return process, port
}

func liveListenerHealthz(port int) (int, string, error) {
	resp, err := liveListenerClient.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/healthz")
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func awaitListenerStatus(t *testing.T, process *cmdtest.Process, port int, want ...string) (time.Duration, string, int) {
	t.Helper()
	var body string
	answers := 0
	waited := within(t, fmt.Sprintf("the listener's /healthz answers with %q", want), func() error {
		select {
		case <-process.Exited:
			t.Fatalf("the listener exited before /healthz answered with %q:\n%s", want, process.Output.String())
		default:
		}
		status, read, err := liveListenerHealthz(port)
		if err != nil {
			return err
		}
		answers++
		if status != http.StatusOK {
			return fmt.Errorf("/healthz answered %d: %s", status, read)
		}
		for _, field := range want {
			if !strings.Contains(read, field) {
				return fmt.Errorf("/healthz answered %s without %s", read, field)
			}
		}
		body = read
		return nil
	})
	return waited, body, answers
}

func liveListenerAnswer(t *testing.T, addr, path, host string) (int, string) {
	t.Helper()
	return liveListenerAnswerAs(t, addr, path, host, "")
}

func liveListenerAnswerAs(t *testing.T, addr, path, host, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+addr+path, nil)
	require.NoError(t, err)
	req.Host = host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the listener's response: %v", err)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func liveListenerLogLines(process *cmdtest.Process, text string) int {
	lines := 0
	for _, line := range strings.Split(process.Output.String(), "\n") {
		if strings.Contains(line, text) {
			lines++
		}
	}
	return lines
}

func TestClusteredNatsHubListenerServesItsPodEnvironment(t *testing.T) {
	t.Parallel()
	binary := buildLiveListener(t)
	_, natsURL := testnats.Start(t)

	listeners := 0
	process, port := startLiveListener(t, "the listener", binary, natsURL)
	listeners++

	answers := 0
	status, body, err := liveListenerHealthz(port)
	require.NoError(t, err)
	answers++
	require.Equal(t, http.StatusOK, status, "/healthz answered %d: %s\n%s", status, body, process.Output.String())
	require.NotEmpty(t, body, "/healthz answered an empty body")
	t.Logf("the listener's first /healthz: %d %s", status, strings.TrimSpace(body))

	require.NotZero(t, liveListenerLogLines(process, "listener API auth: disabled"),
		"the listener logged no line saying /v1 takes no credential:\n%s", process.Output.String())
	hosts := "listener API hosts: loopback, " + clusteredHubListenerLiveHost
	require.NotZero(t, liveListenerLogLines(process, hosts),
		"the listener logged no %q line:\n%s", hosts, process.Output.String())

	waited, healthy, reads := awaitListenerStatus(t, process, port, `"status":"healthy"`)
	answers += reads
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the listener to hold its durable")
	t.Logf("the listener held its durable after %.1fs: %s", waited.Seconds(), strings.TrimSpace(healthy))

	controlPort := reservePorts(t, 1)[0]
	control := exec.Command(binary)
	control.Env = liveListenerEnv(t, controlPort, natsURL, false)
	refused := startLogged(t, "the listener without ENVOY_API_ALLOW_UNAUTHENTICATED", control)
	listeners++
	refused.WaitExit(t, "its own API check")
	require.NotNil(t, refused.Cmd.ProcessState, "the refused listener left no exit status")
	require.NotZero(t, refused.Cmd.ProcessState.ExitCode(),
		"the listener started with no bearer off loopback and no flag:\n%s", refused.Output.String())
	named := liveListenerLogLines(refused, "ENVOY_API_ALLOW_UNAUTHENTICATED")
	require.NotZero(t, named, "the refusal does not name the flag that would have allowed it:\n%s", refused.Output.String())
	t.Logf("the refusal exited %d and named the flag on %d line(s): %s",
		refused.Cmd.ProcessState.ExitCode(), named, strings.TrimSpace(refused.Output.String()))
	_, _, err = liveListenerHealthz(controlPort)
	require.Error(t, err, "something answered /healthz on the refused listener's port %d", controlPort)

	addr := net.JoinHostPort(clusteredHubListenerPodIP, strconv.Itoa(port))
	served, body := liveListenerAnswer(t, addr, "/v1/sessions", clusteredHubListenerLiveHost)
	answers++
	require.Equal(t, http.StatusOK, served,
		"the listener refused GET /v1/sessions at %s for the Host it was told, %s: %s\n%s",
		addr, clusteredHubListenerLiveHost, body, process.Output.String())
	t.Logf("GET /v1/sessions at %s as %s: %d %s", addr, clusteredHubListenerLiveHost, served, strings.TrimSpace(body))

	misdirected, body := liveListenerAnswer(t, addr, "/v1/sessions", clusteredHubListenerOtherHost)
	answers++
	require.Equal(t, http.StatusMisdirectedRequest, misdirected,
		"the listener served a Host it was never told, %s: %s\n%s", clusteredHubListenerOtherHost, body, process.Output.String())
	require.Contains(t, body, "ENVOY_ALLOWED_HOSTS",
		"the refusal does not name the list that would have served %s", clusteredHubListenerOtherHost)
	t.Logf("GET /v1/sessions at %s as %s: %d %s", addr, clusteredHubListenerOtherHost, misdirected, strings.TrimSpace(body))

	t.Logf("%d listener process(es) run, %d HTTP answer(s) read", listeners, answers)
}

func TestClusteredNatsHubListenerRefusesAnInClusterCallWithoutAToken(t *testing.T) {
	t.Parallel()
	binary := buildArmedLiveListener(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "clustered-hub-listener")

	args := clusteredArgs()
	standaloneListener(args)
	rendered := containerEnv(t, podContainer(t, deploymentPodTemplate(t, runClusteredHub(t, args), clusteredListenerName), "listener"))
	require.Empty(t, listenerCredentialProblem(rendered, clusteredListenerAccount))
	require.Equal(t, clusteredListenerIssuer, rendered["ENVOY_OIDC_ISSUER"])

	envFor := func(port int, drop ...string) []string {
		var env []string
		for name, value := range rendered {
			text, ok := value.(string)
			require.True(t, ok, "%s is rendered from a Secret, which this machine cannot read", name)
			switch {
			case slices.Contains(drop, name), name == "NATS_NKEY_SEED_FILE":
				continue
			case name == "PORT":
				text = strconv.Itoa(port)
			case name == "NATS_URLS":
				text = natsURL
			case name == "ENVOY_OIDC_ISSUER":
				text = issuer.URL()
			}
			env = append(env, name+"="+text)
		}
		return env
	}

	answers, listeners := 0, 0
	process, port := startReservedListener(t, "the listener that requires a token", binary, func(port int) []string {
		return envFor(port)
	})
	listeners++
	require.NotZero(t, liveListenerLogLines(process, "oidc "+issuer.URL()+" for "+clusteredListenerAccount),
		"the listener logged no line saying it takes the issuer's tokens of the listed subject alone:\n%s", process.Output.String())
	waited, healthy, reads := awaitListenerStatus(t, process, port, `"status":"healthy"`)
	answers += reads
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the listener to hold its durable")
	t.Logf("the listener held its durable after %.1fs: %s", waited.Seconds(), strings.TrimSpace(healthy))

	addr := net.JoinHostPort(clusteredHubListenerPodIP, strconv.Itoa(port))
	host := "envoy-nats-listener.envoy.svc.cluster.local"
	for _, call := range []struct {
		name, token string
		want        int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"an unlisted subject's token", issuer.Mint(t, key, issuer.Claims("system:serviceaccount:legion:another-worker", clusteredListenerAudience)), http.StatusUnauthorized},
		{"another audience's token", issuer.Mint(t, key, issuer.Claims(clusteredListenerAccount, "dispatch")), http.StatusUnauthorized},
		{"the listed subject's token", issuer.Mint(t, key, issuer.Claims(clusteredListenerAccount, clusteredListenerAudience)), http.StatusOK},
	} {
		status, body := liveListenerAnswerAs(t, addr, "/v1/sessions", host, call.token)
		answers++
		require.Equal(t, call.want, status, "GET /v1/sessions at %s with %s answered %d: %s\n%s", addr, call.name, status, body, process.Output.String())
		t.Logf("GET /v1/sessions at %s with %s: %d %s", addr, call.name, status, strings.TrimSpace(body))
	}

	controlPort := reservePorts(t, 1)[0]
	control := exec.Command(binary)
	control.Env = envFor(controlPort, "ENVOY_OIDC_ISSUER", "ENVOY_OIDC_AUDIENCE", "ENVOY_OIDC_ACCOUNTS")
	refused := startLogged(t, "the same listener without its token check", control)
	listeners++
	refused.WaitExit(t, "its own API check")
	require.NotNil(t, refused.Cmd.ProcessState, "the refused listener left no exit status")
	require.NotZero(t, refused.Cmd.ProcessState.ExitCode(),
		"the listener started off loopback with neither a token check nor the open flag:\n%s", refused.Output.String())
	require.NotZero(t, liveListenerLogLines(refused, "ENVOY_API_ALLOW_UNAUTHENTICATED"),
		"the refusal does not name the flag:\n%s", refused.Output.String())
	_, _, err := liveListenerHealthz(controlPort)
	require.Error(t, err, "something answered /healthz on the refused listener's port %d", controlPort)

	t.Logf("%d listener process(es) run, %d HTTP answer(s) read", listeners, answers)
}

func TestClusteredNatsHubListenerHandsOverItsDurable(t *testing.T) {
	t.Parallel()
	binary := buildLiveListener(t)
	_, natsURL := testnats.Start(t)

	listeners := 0
	answers := 0
	first, firstPort := startLiveListener(t, "the first listener", binary, natsURL)
	listeners++
	waited, healthy, reads := awaitListenerStatus(t, first, firstPort, `"status":"healthy"`, `"role":"active"`)
	answers += reads
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the first listener")
	t.Logf("the first listener held its durable after %.1fs: %s", waited.Seconds(), strings.TrimSpace(healthy))

	second, secondPort := startLiveListener(t, "the second listener", binary, natsURL)
	listeners++

	_, body, reads := awaitListenerStatus(t, second, secondPort, `"status":"healthy"`, `"role":"standby"`, `"active_instance":`)
	answers += reads
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the standby")
	t.Logf("the second listener's /healthz while the first holds the lease: %s", strings.TrimSpace(body))

	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	handover, body, reads := awaitListenerStatus(t, second, secondPort, `"role":"active"`)
	answers += reads
	require.NotZero(t, reads, "no /healthz answer was read while waiting for the hand-over")
	t.Logf("the hand-over took %.1fs: %s", handover.Seconds(), strings.TrimSpace(body))
<<<<<<< 7bdb6ef38e7cab2d2d3260aeb0a58446201ee863
	require.Less(t, handover, clusteredHubListenerHandoverDeadline,
		"the hand-over took %.1fs, at or past the %s this test allows it, at which a pod that took the lease and still cannot receive the durable answers /healthz 503:\n%s",
		handover.Seconds(), clusteredHubListenerHandoverDeadline, second.Output.String())
=======
	// The listener itself bounds the hand-over: once cmd/listener/durable.go's durableBindDeadline
	// has passed with an attempt refused, bindListenerDurable returns errListenerDurableBindExhausted
	// and the listener shuts its start down (main.go, "subscribe failed after max attempts"), which
	// shows as the second listener exiting, which awaitListenerStatus fails on. An attempt that
	// began inside the deadline and bound after it, or a reconnect's re-subscribe that bound
	// (bindListenerDurable's client.SubOK), is a hand-over the listener takes by design, and
	// passes. The select below reads the exit once more, for a listener that answered healthy, the
	// durable bound, and then ended at once.
	select {
	case <-second.Exited:
		t.Fatalf("the second listener exited just after it reported the durable bound:\n%s", second.Output.String())
	default:
	}
>>>>>>> 56d62717df62b443dc82b74be30a71b27d7069ff

	t.Logf("%d listener process(es) run, %d HTTP answer(s) read", listeners, answers)
}
