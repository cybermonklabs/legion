//go:build actorjobs

package actorjobs

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

type daemonProcess struct {
	*proc
	t          *testing.T
	binary     string
	configFile string
	env        []string
	home       string
	url        string
	port       int
	client     *http.Client
	starts     int
}

func (w *world) daemonConfig() string {
	q := strconv.Quote
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{%q:{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			githubOwner, role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' '" + release + "'"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "project: %s\n", w.project)
	fmt.Fprintf(&b, "bind: 127.0.0.1\nport: %d\n", w.daemonPort)
	fmt.Fprintf(&b, "daemon_url: %s\n", q(w.daemonURL))
	fmt.Fprintf(&b, "tls_cert_file: %s\ntls_key_file: %s\n", q(w.daemonCert), q(w.daemonKey))
	fmt.Fprintf(&b, "postgres_dsn: %s\n", q(w.legionDSN))
	fmt.Fprintf(&b, "state_dir: %s\n", q(filepath.Join(w.dir, "legion-state")))
	fmt.Fprintf(&b, "operator_token_file: %s\n", q(w.operatorTokenFile))
	fmt.Fprintf(&b, "dispatch_url: %s\n", q(w.dispatch.base))
	fmt.Fprintf(&b, "dispatch_token_file: %s\n", q(writeFile(w.t, filepath.Join(w.dir, "dispatch-token"), "unread-by-a-broker-daemon\n")))
	fmt.Fprintf(&b, "dispatch_token_broker: true\n")
	fmt.Fprintf(&b, "controller: daemon\n")
	fmt.Fprintf(&b, "envoy_url: %s\nenvoy_token_file: %s\n", q(w.listener.BaseURL()), q(w.listener.TokenFile(w.t)))
	fmt.Fprintf(&b, "nats_urls: [%s]\n", q(w.nats.url))
	fmt.Fprintf(&b, "admission_cap: 2\nworker_wakes_per_minute: 0\n")
	fmt.Fprintf(&b, "projects: {%s: {}}\n", w.project)
	fmt.Fprintf(&b, "github_apps:\n  implement: {app_id: \"1\", token_command: %s}\n  review: {app_id: \"2\", token_command: %s}\n", q(app("implement")), q(app("review")))
	fmt.Fprintf(&b, "runtime:\n  actors:\n")
	fmt.Fprintf(&b, "    api_address: %s\n", q(w.substrate.origin))
	fmt.Fprintf(&b, "    issue_template: %s\n    controller_template: %s\n", issueTemplate, controllerTemplate)
	if w.opts.coldTemplates {
		fmt.Fprintf(&b, "    issue_cold_template: %s\n    controller_cold_template: %s\n", issueColdTemplate, controllerColdTemplate)
	}
	fmt.Fprintf(&b, "    worker_stream_host: %s\n", streamHost)
	fmt.Fprintf(&b, "    worker_stream_ca_file: %s\n", imageCAFile)
	fmt.Fprintf(&b, "    session_dsn_file: %s\n", imageSessionDSNFile)
	fmt.Fprintf(&b, "    actor_token_issuers:\n      - url: %s\n        ca_file: %s\n", q(w.issuer.url), q(w.ca.file))
	fmt.Fprintf(&b, "    token_routes:\n      launcher: https://%s\n      model_gateway: https://%s\n      cipher: https://%s\n", launcherTokenHost, modelTokenHost, cipherTokenHost)
	fmt.Fprintf(&b, "    egress:\n      envoy_wss: %s\n      envoy_listener: %s\n      dispatch: %s\n      cipher_api: %s\n      cipher_airlock: %s\n      session_store: %s:%d\n",
		envoyHost, listenerHost, dispatchHost, cipherHost, airlockHost, poolerHost, poolerPort)
	b.WriteString(w.opts.extraActorsYAML)
	b.WriteString(w.opts.extraYAML)
	return b.String()
}

func (w *world) startDaemon() *daemonProcess {
	t := w.t
	t.Helper()
	bins := legionBinariesOf(t)
	home := filepath.Join(w.dir, "daemon-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	config := writeFile(t, filepath.Join(w.dir, "legion.yaml"), w.daemonConfig())
	env := append(fixtureenv.Isolated(home),
		"PATH="+filepath.Dir(bins.legion)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HTTPS_PROXY="+w.github.proxyURL, "HTTP_PROXY="+w.github.proxyURL, "https_proxy="+w.github.proxyURL, "http_proxy=",
		"ALL_PROXY=", "all_proxy=", "NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=127.0.0.0/8,localhost,::1",
		"SSL_CERT_FILE="+w.ca.file, "GIT_SSL_CAINFO="+w.ca.file,
		"GOOGLE_APPLICATION_CREDENTIALS="+w.substrate.credentials,
	)
	env = append(env, w.broker.daemonIdentity()...)
	env = append(env, w.opts.daemonEnv...)
	d := &daemonProcess{t: t, binary: bins.legiond, configFile: config, env: env, home: home,
		url: w.daemonURL, port: w.daemonPort, client: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: w.ca.clientConfig()}}}
	d.start()
	return d
}

func (d *daemonProcess) start() {
	d.t.Helper()
	d.starts++
	cmd := exec.Command(d.binary, "start", "--config", d.configFile)
	cmd.Dir, cmd.Env = d.home, d.env
	d.proc = startProc(d.t, fmt.Sprintf("legiond (start %d)", d.starts), cmd)
	deadline := time.Now().Add(120 * time.Second)
	for !d.healthy() {
		d.requireRunning()
		if time.Now().After(deadline) {
			d.t.Fatalf("legiond (PID %d) did not serve %s/healthz within 120s:\n%s", d.pid(), d.url, d.output.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.t.Logf("legiond (PID %d) serves %s", d.pid(), d.url)
}

func (d *daemonProcess) healthy() bool {
	resp, err := d.client.Get(d.url + "/healthz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (d *daemonProcess) restart() {
	d.t.Helper()
	if err := d.stop(syscall.SIGTERM, 60*time.Second); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			d.t.Fatalf("stop legiond (PID %d): %v\n%s", d.pid(), err, d.output.String())
		}
	}
	d.start()
}
