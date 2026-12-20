//go:build multiprocess

package main

import (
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
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

// countedMode is a command mode that sends JetStream API requests: the row starts it as a real
// process, on a NATS of its own whose recorder starts before the process. serve starts it, given an
// inbox prefix of the row's for a mode whose prefix is a setting, and returns what the row reads.
type countedMode struct {
	command string
	name    string
	serve   func(t *testing.T, prefix string) servedMode
}

// servedMode is a counted mode's process as its row reads it: the read of its /metrics and what
// ends it; the recorder of the launch that serves that /metrics, started before that launch, and
// the inbox prefix it took its replies under; whether serve returned with the process held at a
// barrier of the test's, after the requests the row reads, so the row reads it at once; and, for
// a held mode whose every count is fixed by then, the exact deltas from its lifetime's start (nil
// for a mode read only by the recorder's bounds).
type servedMode struct {
	scrape   func() string
	finish   func()
	recorder *jsapitap.Recorder
	prefix   string
	held     bool
	want     map[string]uint64
}

// countedModes are every counted command mode, by the command whose build serves it.
var countedModes = []countedMode{
	{"github.com/sjawhar/envoy/cmd/listener", "the listener", onPlainHub(provisionBuckets, serveListenerMode)},
	{"github.com/sjawhar/envoy/cmd/dispatch", "Dispatch's server", onPlainHub(provisionStream, serveDispatchServer)},
	{"github.com/sjawhar/envoy/cmd/dispatch", "redeliver-webhooks", onPlainHub(nil, serveSweepMode(false))},
	{"github.com/sjawhar/envoy/cmd/dispatch", "redeliver-webhooks --dry-run", onPlainHub(nil, serveSweepMode(true))},
	{"github.com/sjawhar/envoy/cmd/mcp", "envoy-mcp", serveBridgeMode},
	{"github.com/sjawhar/envoy/cmd/natstail", "natstail", onPlainHub(nil, serveTailMode)},
	{"github.com/sjawhar/envoy/cmd/intake-receiver", "envoy-intake-receiver", serveIntakeReceiverMode},
	{"github.com/sjawhar/envoy/infra/cmd/envoy-infra", "envoy-infra topology check", serveTopologyMode("check")},
	{"github.com/sjawhar/envoy/infra/cmd/envoy-infra", "envoy-infra topology apply", serveTopologyMode("apply")},
	{"github.com/sjawhar/envoy/infra/cmd/envoy-infra", "envoy-infra buckets check", serveBucketsMode("", "check", "--first-deployment")},
	{"github.com/sjawhar/envoy/infra/cmd/envoy-infra", "envoy-infra buckets create", serveBucketsMode(bus.CopiedBuckets()[len(bus.CopiedBuckets())-1], "create")},
	{"github.com/sjawhar/envoy/infra/cmd/envoy-infra", "envoy-infra buckets create --break-glass", serveBreakGlassMode},
}

// exemptCommands are the other commands under packages/envoy/cmd and packages/envoy/infra/cmd
// whose builds link internal/bus or nats.go, each with why it counts no JetStream API request.
var exemptCommands = map[string]string{
	"github.com/sjawhar/envoy/cmd/dispatch-seed":                     "it seeds Postgres and makes no NATS request",
	"github.com/sjawhar/envoy/cmd/dispatch-freeze-test":              "it runs HNSW freeze proofs on a scratch Postgres and the envoy-dispatch servers it starts with DISPATCH_NATS_DISABLED=1, and makes no NATS request",
	"github.com/sjawhar/envoy/cmd/natsprobe":                         "it is the operator's permission probe, a tool, exempt as such and not as a program that makes no API call: its --publish subject is unrestricted",
	"github.com/sjawhar/envoy/cmd/envoy-probe":                       "it makes no JetStream API request (bus.Dial, a core subscription and receipt publishes), which its own recorder row, TestTheProbeMakesNoJetStreamAPIRequest, proves",
	"github.com/sjawhar/envoy/cmd/cipherd":                           "its NATS auth service connects with bus.Dial and is core only",
	"github.com/sjawhar/envoy/cmd/dispatch-grant":                    "it renders a grant and connects to nothing",
	"github.com/sjawhar/envoy/cmd/merge-bot-check":                   "it checks the merge bot's evidence from GitHub's and Dispatch's HTTP APIs, files and git, and makes no NATS request",
	"github.com/sjawhar/envoy/infra/cmd/pulumi-resource-envoy-infra": "the Pulumi plugin renders grants, settings and subjects from internal/bus and connects to no NATS",
}

// dispatchModesBeforeTheBus are Dispatch's subcommands other than the counted redeliver-webhooks:
// each branches before the server's bus starts (runSubcommand, from prepareStartup) and connects
// no NATS client of its own.
var dispatchModesBeforeTheBus = []string{
	"backfill-block-ids", "backfill-anchor-blocks", "backfill-graph-store", "restore-answered-asks", "convert-decisions",
	"rebuild-refs", "census", "versions", "backfill-files", "lens-kind-add", "premortem-convert", "keyword-versions-restore",
	"stored-order", "delivery-audit", "project-owner", "issue-records", "merge-window-tail", "settings", "routes", "mounted-paths", "operating-limits", "openapi",
}

// TestEveryCommandThatLinksTheBusIsCountedOrExempt drives each counted command mode as a real
// process and finds the bank's lifetime and cut series on its /metrics, with every request the
// server received under the mode's prefix counted there and no request under a prefix no mode
// names, and, for a mode whose every count is fixed where the test holds it, each count of its
// lifetime exactly; and it holds every other command that links internal/bus or nats.go, by its
// build's dependencies, to a named exemption. A command in neither list fails the inventory.
func TestEveryCommandThatLinksTheBusIsCountedOrExempt(t *testing.T) {
	t.Parallel()
	t.Run("inventory", func(t *testing.T) {
		linked := commandsLinkingTheBus(t)
		counted := map[string]bool{}
		for _, mode := range countedModes {
			counted[mode.command] = true
		}
		for command := range linked {
			reason, exempt := exemptCommands[command]
			switch {
			case counted[command] && exempt:
				t.Errorf("%s is both counted and exempt", command)
			case counted[command]:
				t.Logf("counted: %s", command)
			case exempt:
				t.Logf("exempt: %s: %s", command, reason)
			default:
				t.Errorf("%s links internal/bus or nats.go and is neither counted nor exempt", command)
			}
		}
		for command := range counted {
			if !linked[command] {
				t.Errorf("the counted %s links neither internal/bus nor nats.go", command)
			}
		}
		for command := range exemptCommands {
			if !linked[command] {
				t.Errorf("the exempt %s links neither internal/bus nor nats.go", command)
			}
		}
		names := make([]string, 0, len(subcommands))
		for _, sub := range subcommands {
			names = append(names, sub.name)
			if sub.name != "redeliver-webhooks" && !slices.Contains(dispatchModesBeforeTheBus, sub.name) {
				t.Errorf("Dispatch's subcommand %s is neither counted nor exempt", sub.name)
			}
		}
		for _, name := range dispatchModesBeforeTheBus {
			if !slices.Contains(names, name) {
				t.Errorf("Dispatch has no subcommand %s", name)
			}
		}
	})
	if t.Failed() {
		return
	}
	requireDispatchDatabase(t)
	for i, mode := range countedModes {
		t.Run(mode.name, func(t *testing.T) {
			served := mode.serve(t, "_INBOX_jsapi_command_"+strconv.Itoa(i))
			if !served.held {
				testwait.Until(t, mode.name+"'s first counted JetStream API attempt", func() (string, bool) {
					body := served.scrape()
					return body, familyTotal(readAPICut(t, body).attempts) > 0
				})
			}
			strict := listenertest.MustAPICut(t, served.scrape())
			if _, err := listenertest.APIInterval(listenertest.APIAtStart(strict), strict); err != nil {
				t.Fatalf("%s incomplete strict start-to-cut interval: %v", mode.name, err)
			}
			if served.want != nil {
				listenertest.RequireExactAPIDelta(t, mode.name+" from its lifetime's start to its held request", listenertest.APIAtStart(strict), strict, served.want)
			}
			read := cutBetweenReads(t, served.recorder, served.prefix, served.scrape)
			if familyTotal(read.after) == 0 {
				t.Fatalf("the server received no JetStream API request under %s's prefix %s", mode.name, served.prefix)
			}
			if unattributed := served.recorder.Subjects()[jsapitap.Unattributed]; len(unattributed) > 0 {
				t.Fatalf("the server received JetStream API requests under no prefix the row names: %v", unattributed)
			}
			t.Logf("%s under %s: lifetime %v, A=%d R=%d F=%d at the cut, the recorder's %d", mode.name, served.prefix, read.cut.lifetime,
				familyTotal(read.cut.attempts), familyTotal(read.cut.answers), familyTotal(read.cut.refusals), familyTotal(read.after))
			served.finish()
		})
	}
}

// commandsLinkingTheBus is every main package under packages/envoy/cmd and packages/envoy/infra/cmd
// whose build links internal/bus or nats.go, by import path: go list reads each module's
// dependencies of each command, and compiles nothing.
func commandsLinkingTheBus(t *testing.T) map[string]bool {
	t.Helper()
	linked := map[string]bool{}
	for _, module := range []struct{ dir, pattern string }{
		{testcheckout.Dir(t), "github.com/sjawhar/envoy/cmd/..."},
		{testcheckout.In(t, filepath.Join("..", "..", "infra")), "github.com/sjawhar/envoy/infra/cmd/..."},
	} {
		list := exec.Command("go", "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}{{range .Deps}} {{.}}{{end}}{{"\n"}}{{end}}`, module.pattern)
		list.Dir = module.dir
		out, err := list.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				t.Fatalf("go list %s in %s: %v\n%s", module.pattern, module.dir, err, exit.Stderr)
			}
			t.Fatalf("go list %s in %s: %v", module.pattern, module.dir, err)
		}
		commands := 0
		for line := range strings.Lines(string(out)) {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			commands++
			if slices.Contains(fields[1:], "github.com/sjawhar/envoy/internal/bus") || slices.Contains(fields[1:], "github.com/nats-io/nats.go") {
				linked[fields[0]] = true
			}
		}
		if commands == 0 {
			t.Fatalf("UNKNOWN: go list named no command under %s", module.pattern)
		}
	}
	return linked
}

// onPlainHub is serve's mode on a NATS of its own with no users, its replies under the row's
// prefix, whose recorder starts before the process. provision, where it is set, makes what the
// mode does not make itself before the recorder starts, so the recorder holds only the program's
// own requests.
func onPlainHub(provision func(t *testing.T, natsURL string), serve func(t *testing.T, natsURL, prefix string) (func() string, func())) func(t *testing.T, prefix string) servedMode {
	return func(t *testing.T, prefix string) servedMode {
		_, natsURL := testnats.Start(t)
		if provision != nil {
			provision(t, natsURL)
		}
		recorder := testnats.RecordJSAPI(t, natsURL, prefix)
		scrape, finish := serve(t, natsURL, prefix)
		return servedMode{scrape: scrape, finish: finish, recorder: recorder, prefix: prefix}
	}
}

// provisionStream makes the notification stream, which Dispatch's server does not own.
func provisionStream(t *testing.T, natsURL string) {
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
}

// provisionBuckets makes the buckets a listener copies, which no listener creates.
func provisionBuckets(t *testing.T, natsURL string) {
	listenertest.Provision(t, natsURL, nil)
}

// jsapiCommandsToken is the /v1 bearer of the listener the command row starts.
const jsapiCommandsToken = "jsapi-commands-token"

func serveListenerMode(t *testing.T, natsURL, prefix string) (func() string, func()) {
	listener := listenertest.Start(t, listenertest.Options{NATSURL: natsURL, MachineID: "jsapi-commands", Token: jsapiCommandsToken,
		Env: []string{"ENVOY_INBOX_PREFIX=" + prefix}, Unprovisioned: true})
	listener.AwaitHealthy(t)
	t.Logf("the listener: inbox prefix %s; served port %d", prefix, listener.Port)
	return func() string { return listener.Metrics(t) }, func() { listener.Stopped(t) }
}

// serveDispatchServer starts Dispatch's server with a GitHub App, so its two delivery intakes
// connect beside its publisher and the Legion state intake, and returns once both delivery
// durables are bound.
func serveDispatchServer(t *testing.T, natsURL, prefix string) (func() string, func()) {
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	}})
	env := githubAppEnv(t, github)
	env["DISPATCH_NATS_INBOX_PREFIX"] = prefix
	server := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, SkipProvision: true, Env: env})
	server.waitHealthy(t)
	for _, durable := range deliveryDurables {
		server.waitForLog(t, 30*time.Second, `msg="dispatch delivery: NATS consumer bound"`, "name="+durable)
	}
	t.Logf("Dispatch's server: inbox prefix %s; served port %d", prefix, server.port)
	return func() string { return scrapeMetrics(t, server.url("/metrics")) }, func() {
		server.Terminate(t)
		server.WaitExit(t, "SIGTERM")
	}
}

func serveSweepMode(dryRun bool) func(t *testing.T, natsURL, prefix string) (func() string, func()) {
	return func(t *testing.T, natsURL, prefix string) (func() string, func()) {
		sweep := startHeldSweep(t, natsURL, prefix, dryRun)
		return func() string { return scrapeMetrics(t, sweep.metrics) }, func() { sweep.finish(t, dryRun) }
	}
}

// serveBridgeMode starts envoy-mcp with one scripted MCP server over HTTP, which answers every
// request with an empty result, on a NATS of its own with no users, and returns once a launch's
// /healthz answers 200. envoy-mcp connects to NATS before it binds its port, so a launch that finds
// its port taken has sent its startup requests first: each launch takes its replies under a prefix
// of its own, the row's with the launch's number, whose recorder starts before that launch, and
// only the launch that serves is read against its bank. The first launch's port is one the test
// holds, so that launch finds it taken and has sent requests the serving launch's recorder never
// holds.
func serveBridgeMode(t *testing.T, prefix string) servedMode {
	_, natsURL := testnats.Start(t)
	answers := make(chan string, 8)
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: endpoint\ndata: http://%s/message\n\n", r.Host)
			w.(http.Flusher).Flush()
			for {
				select {
				case answer := <-answers:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", answer)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		var request struct {
			ID int `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode an MCP request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.ID != 0 {
			answers <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, request.ID)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	_ = fake.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	fake.Listener = listener
	fake.Start()
	t.Cleanup(fake.Close)
	config := filepath.Join(t.TempDir(), "bridge.json")
	if err := os.WriteFile(config, fmt.Appendf(nil, `{"servers":[{"name":"scripted","transport":"http","url":%q,"resources":["demo://one"],"source":"envoy","topic_template":"notifications.team.{name}","uri_pattern":"demo://(?P<name>.+)"}]}`, fake.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-mcp", Dir: filepath.Join("..", "mcp")})
	// envoy-mcp binds ":<port>", every address, so the test holds the port the same way.
	taken, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	port := taken.Addr().(*net.TCPAddr).Port
	for launch := 1; ; launch++ {
		if launch > 1 {
			_, ports, err := testport.LoopbackPorts(1)
			if err != nil {
				t.Fatal(err)
			}
			port = ports[0]
		}
		launchPrefix := prefix + "_" + strconv.Itoa(launch)
		recorder := testnats.RecordJSAPI(t, natsURL, launchPrefix)
		cmd := exec.Command(binary)
		cmd.Env = []string{"ENVOY_MACHINE_ID=jsapi-commands", "NATS_URLS=" + natsURL, "ENVOY_MCP_CONFIG=" + config, "PORT=" + strconv.Itoa(port), "ENVOY_INBOX_PREFIX=" + launchPrefix}
		process := cmdtest.Start(t, "envoy-mcp", cmd)
		if launch == 1 {
			// The held port answers a TCP connect and never an HTTP request, so this launch is
			// waited for by its exit alone.
			process.WaitExit(t, "it was started on the port the test holds")
			if !testport.AddressInUse(errors.New(process.Output.String())) {
				t.Fatalf("envoy-mcp's first launch, on port %d, which the test holds, did not report it taken:\n%s", port, process.Output.String())
			}
			if err := taken.Close(); err != nil {
				t.Fatal(err)
			}
			sent := recordedUnder(t, recorder, launchPrefix)
			if familyTotal(sent) == 0 {
				t.Fatalf("envoy-mcp's first launch sent no JetStream API request under %s before it found port %d taken, so its collision proves nothing", launchPrefix, port)
			}
			t.Logf("launch 1 under %s found port %d taken after the server received %v under its prefix", launchPrefix, port, sent)
			continue
		}
		url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		ready := testwait.Until(t, "envoy-mcp's /healthz to answer 200 or the bridge to report a taken port", func() (bool, bool) {
			select {
			case <-process.Exited:
				if testport.AddressInUse(errors.New(process.Output.String())) {
					return false, true
				}
				t.Fatalf("envoy-mcp exited:\n%s", process.Output.String())
			default:
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := bankScrapes.Do(request)
			if err != nil {
				return false, false
			}
			response.Body.Close()
			return response.StatusCode == http.StatusOK, response.StatusCode == http.StatusOK
		})
		if !ready {
			t.Logf("launch %d under %s found port %d taken", launch, launchPrefix, port)
			continue
		}
		t.Logf("envoy-mcp launch %d: inbox prefix %s; served port %d", launch, launchPrefix, port)
		return servedMode{scrape: func() string { return scrapeMetrics(t, url+"/metrics") }, finish: func() {
			process.Terminate(t)
			process.WaitExit(t, "SIGTERM")
		}, recorder: recorder, prefix: launchPrefix}
	}
}

// serveTailMode starts natstail on a subject nothing publishes to, which waits for its envelope
// until its timeout, serving its bank on ENVOY_METRICS_ADDR.
func serveTailMode(t *testing.T, natsURL, prefix string) (func() string, func()) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "legion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "legion", "envoy.json"), fmt.Appendf(nil, `{"envoy":{"natsUrls":[%q]}}`, natsURL), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "natstail", Dir: filepath.Join("..", "natstail")})
	cmd := exec.Command(binary, "-subject", "notifications.team.jsapi", "-count", "1", "-timeout", "2m")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "ENVOY_INBOX_PREFIX=" + prefix,
		"ENVOY_METRICS_ADDR=" + net.JoinHostPort(testport.LoopbackIP().String(), "0")}
	process := cmdtest.Start(t, "natstail", cmd)
	process.WaitForOutput(t, "metrics listening on ")
	metrics := servedMetrics(t, process)
	t.Logf("natstail: inbox prefix %s; served metrics %s", prefix, metrics)
	return func() string { return scrapeMetrics(t, metrics) }, func() {
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
	}
}

// bucketsInbox is the inbox prefix envoy-infra buckets' normal path takes its replies under,
// infra/buckets.InboxPrefix, which this module does not import.
const bucketsInbox = "_INBOX_envoy_buckets"

// bucketsHostQueryDone ends a buckets host query that ran to its end, infra/buckets'
// hostQueryDone.
const bucketsHostQueryDone = "envoy-buckets-host-query-done"

// envoyInfra is the envoy-infra build, from its own module, packages/envoy/infra.
func envoyInfra(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "..", "infra", "cmd", "envoy-infra")})
}

// grantedHub starts a NATS server with JetStream whose one counted user, the nkey user of the seed
// it returns, holds exactly grant, beside an admin that a client presenting no credential becomes,
// as the recorder and the test's own fixture connections do. It returns the server's URL and the
// user's seed.
func grantedHub(t *testing.T, grant natsgrant.Permissions) (string, string) {
	t.Helper()
	seed, user := testnats.User(t)
	_, admin := testnats.User(t)
	quoted := func(subjects []string) string {
		list := make([]string, len(subjects))
		for i, subject := range subjects {
			list[i] = strconv.Quote(subject)
		}
		return "[" + strings.Join(list, ", ") + "]"
	}
	rules := func(allow, deny []string) string {
		text := "allow: " + quoted(allow)
		if len(deny) > 0 {
			text += ", deny: " + quoted(deny)
		}
		return "{ " + text + " }"
	}
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: %s, subscribe: %s } }, { nkey: %q } ]\n}\nno_auth_user: %q\n",
		user, rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny), admin, admin)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	return url, seed
}

// serveTopologyMode starts `envoy-infra topology <word>` as a static topology user holding exactly
// natsgrant.Topology(), through a relay to a hub of its own, a single server holding none of the
// declared stores, and returns while the relay holds the hub's answer to the run's last request.
// check reads each declared store's stream, each answered not found; apply reads the first store's
// stream, answered not found, and creates it, which a single server refuses for its three copies.
// Each is a raw request of the caller topology, so the held cut counts every request the run sent
// and every answer but the held one, exactly. The row reads it within that request's own bound,
// internal/topology's five-second requestTimeout. The run takes its replies under
// natsgrant.TopologyInbox, and leaves the row's prefix unused.
func serveTopologyMode(word string) func(t *testing.T, prefix string) servedMode {
	return func(t *testing.T, _ string) servedMode {
		hub, seed := grantedHub(t, natsgrant.Topology())
		stores := topology.Declared()
		reads := uint64(len(stores))
		request := "$JS.API.STREAM.INFO." + stores[len(stores)-1].Name()
		want := map[string]uint64{"A STREAM.INFO raw topology": reads, "R STREAM.INFO raw topology 10059": reads - 1, "O topology api coded_error 10059": reads - 1}
		if word == "apply" {
			request = "$JS.API.STREAM.CREATE." + stores[0].Name()
			want = map[string]uint64{"A STREAM.INFO raw topology": 1, "R STREAM.INFO raw topology 10059": 1, "O topology api coded_error 10059": 1,
				"A STREAM.CREATE raw topology": 1}
		}
		relay := testnats.StartReplyHoldRelay(t, hub, request)
		seedFile := filepath.Join(t.TempDir(), "topology.seed")
		if err := os.WriteFile(seedFile, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		recorder := testnats.RecordJSAPI(t, hub, natsgrant.TopologyInbox)
		name := "envoy-infra topology " + word
		cmd := exec.Command(envoyInfra(t), "topology", word, "--servers", relay.URL(), "--seed-file", seedFile)
		cmd.Env = []string{"ENVOY_METRICS_ADDR=" + net.JoinHostPort(testport.LoopbackIP().String(), "0")}
		process := cmdtest.Start(t, name, cmd)
		process.WaitForOutput(t, "metrics listening on ")
		metrics := servedMetrics(t, process)
		// Each word exits 1 once released: the hub lacks every store check reads, and refuses the
		// stream apply creates.
		finish := heldAtRelay(t, name, process, relay, request, 1)
		t.Logf("%s: inbox prefix %s; served metrics %s; the hub's answer to %s held", name, natsgrant.TopologyInbox, metrics, request)
		return servedMode{scrape: func() string { return scrapeMetrics(t, metrics) }, finish: finish,
			recorder: recorder, prefix: natsgrant.TopologyInbox, held: true, want: want}
	}
}

// serveBucketsMode starts `envoy-infra buckets` with args on a hub of its own, a single server that
// holds no copied bucket, as an nkey user that may send any JetStream API request and receive
// replies under bucketsInbox alone. create, which takes no writer proof, names the bucket it
// creates last, heldCreate, and connects through a relay, and the row reads it while the relay
// holds the hub's answer to that create: everything before it, the reads and the other creates, is
// sent by then. check, which creates nothing, names none: its writer proof names one host, which a
// stand-in for ssh answers (startHeldSSH), and the row reads it while the stand-in holds its proof's
// host query, after its every request. create's read of each bucket's stream and its creates are
// raw requests of the bus's caller stream_subjects, and its other requests, and check's, SDK
// requests through the bus, under the bus's own operation callers. create's row checks each count
// of its lifetime exactly (bucketsCreateDeltas); check's reads them by the recorder's bounds. The run
// takes its replies under bucketsInbox, and leaves the row's prefix unused.
func serveBucketsMode(heldCreate string, args ...string) func(t *testing.T, prefix string) servedMode {
	return func(t *testing.T, _ string) servedMode {
		hub, seed := grantedHub(t, natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{bucketsInbox + ".>"}})
		natsURL, request := hub, ""
		var relay *testnats.ReplyHoldRelay
		var ssh heldSSH
		if heldCreate != "" {
			request = "$JS.API.STREAM.CREATE.KV_" + heldCreate
			relay = testnats.StartReplyHoldRelay(t, hub, request)
			natsURL = relay.URL()
		} else {
			ssh = startHeldSSH(t, 1)
			args = append(slices.Clip(args), "--host", "writer-host", "--ssh", ssh.program)
		}
		var want map[string]uint64
		if heldCreate != "" {
			want = bucketsCreateDeltas(uint64(len(bus.CopiedBuckets())))
		}
		recorder := testnats.RecordJSAPI(t, hub, bucketsInbox)
		name := "envoy-infra buckets " + strings.Join(args, " ")
		cmd := exec.Command(envoyInfra(t), append(append([]string{"buckets"}, args...), "--nats", natsURL)...)
		cmd.Env = []string{"NATS_NKEY_SEED=" + seed, "ENVOY_METRICS_ADDR=" + net.JoinHostPort(testport.LoopbackIP().String(), "0")}
		process := cmdtest.Start(t, name, cmd)
		process.WaitForOutput(t, "metrics listening on ")
		metrics := servedMetrics(t, process)
		var finish func()
		if relay != nil {
			finish = heldAtRelay(t, name, process, relay, request, 0)
			t.Logf("%s: inbox prefix %s; served metrics %s; the hub's answer to %s held", name, bucketsInbox, metrics, request)
		} else {
			waiting := ssh.await(t, process, 0)
			finish = func() {
				releaseHeldRun(t, waiting)
				process.WaitExit(t, "its proof's host query was released")
				if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
					t.Fatalf("%s exited %d:\n%s", name, code, process.Output.String())
				}
			}
			t.Logf("%s: inbox prefix %s; served metrics %s; its proof's host query held", name, bucketsInbox, metrics)
		}
		return servedMode{scrape: func() string { return scrapeMetrics(t, metrics) }, finish: finish, recorder: recorder, prefix: bucketsInbox, held: true, want: want}
	}
}

// bucketsCreateDeltas is what `envoy-infra buckets create` counts from its lifetime's start to the
// hub's held answer to the last of its n creates, on a hub that holds no copied bucket and no
// notification stream. Its client's start reads the notification stream's subjects, an SDK
// STREAM.INFO the hub answers not found under a stream_subjects operation. Each bucket's judge
// read is a raw STREAM.INFO of the caller stream_subjects (bus.ServedStreamConfig), answered not
// found. Each create then looks the bucket up (an SDK STREAM.INFO answered not found, a kv
// operation that returns the bus's not-found error), asks the account's info (an SDK INFO, a kv
// operation), and sends its raw STREAM.CREATE of the caller stream_subjects, one operation of that
// caller. Each of the first n-1 creates' answers comes back, and the lookup that waits for the
// member to hold the bucket (a kv operation) reads its stream twice; the last create's answer is
// held, so it has its attempt and nothing else.
func bucketsCreateDeltas(n uint64) map[string]uint64 {
	return map[string]uint64{
		"A STREAM.INFO sdk none":                   1 + n + 2*(n-1),
		"R STREAM.INFO sdk none 10059":             1 + n,
		"R STREAM.INFO sdk none none":              2 * (n - 1),
		"O stream_subjects api coded_error 10059":  1 + n,
		"A STREAM.INFO raw stream_subjects":        n,
		"R STREAM.INFO raw stream_subjects 10059":  n,
		"O kv api returned_error none":             n,
		"A INFO sdk none":                          n,
		"R INFO sdk none none":                     n,
		"O kv api success none":                    n + n - 1,
		"A STREAM.CREATE raw stream_subjects":      n,
		"R STREAM.CREATE raw stream_subjects none": n - 1,
		"O stream_subjects api success none":       n - 1,
	}
}

// serveBreakGlassMode starts `envoy-infra buckets create --break-glass` for the session bucket, as
// a listener's nkey user holding exactly natsgrant.ListenerHost's grant, through a relay to a hub
// of its own that lacks the bucket, and returns while the relay holds the hub's answer to the
// bucket's create: its read of the bucket's stream, the create's own lookup and the create itself
// are sent by then. It takes its replies on nats.go's default _INBOX. prefix, and leaves the row's
// prefix unused.
func serveBreakGlassMode(t *testing.T, _ string) servedMode {
	hub, seed := grantedHub(t, natsgrant.ListenerHost("jsapi-commands"))
	request := "$JS.API.STREAM.CREATE.KV_" + bus.SessionBucket
	relay := testnats.StartReplyHoldRelay(t, hub, request)
	const prefix = "_INBOX"
	recorder := testnats.RecordJSAPI(t, hub, prefix)
	const name = "envoy-infra buckets create --break-glass"
	cmd := exec.Command(envoyInfra(t), "buckets", "create", "--break-glass", "--operator", "jsapi-commands", "--bucket", bus.SessionBucket, "--nats", relay.URL())
	cmd.Env = []string{"NATS_NKEY_SEED=" + seed, "ENVOY_METRICS_ADDR=" + net.JoinHostPort(testport.LoopbackIP().String(), "0")}
	process := cmdtest.Start(t, name, cmd)
	process.WaitForOutput(t, "metrics listening on ")
	metrics := servedMetrics(t, process)
	finish := heldAtRelay(t, name, process, relay, request, 0)
	t.Logf("%s: inbox prefix %s; served metrics %s; the hub's answer to %s held", name, prefix, metrics, request)
	return servedMode{scrape: func() string { return scrapeMetrics(t, metrics) }, finish: finish, recorder: recorder, prefix: prefix, held: true}
}

// heldAtRelay waits until relay holds the hub's answer to request, which process, the run named
// name, sends, and fails t if the run exits first. It returns what ends the run: the answer
// released, and the run's exit, which must be code.
func heldAtRelay(t *testing.T, name string, process *cmdtest.Process, relay *testnats.ReplyHoldRelay, request string, code int) func() {
	t.Helper()
	testwait.Until(t, "the relay to hold the hub's answer to "+request, func() (bool, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("%s exited before the hub answered %s:\n%s", name, request, process.Output.String())
		default:
		}
		return true, relay.Held()
	})
	return func() {
		if err := relay.Release(); err != nil {
			t.Fatalf("release the hub's answer to %s: %v", request, err)
		}
		process.WaitExit(t, "the hub's answer to "+request+" was released")
		if exited := process.Cmd.ProcessState.ExitCode(); exited != code {
			t.Fatalf("%s exited %d, want %d:\n%s", name, exited, code, process.Output.String())
		}
	}
}

// heldSSH is a stand-in for ssh that the buckets fence runs as its --ssh: its runs, one for each
// host of each proof, number themselves in the order they start; each of its first runs waits at
// a FIFO of its own until the test releases it, and every run then answers the host query with one
// process and no writer's name.
type heldSSH struct {
	program string
	fifos   []string
}

// startHeldSSH writes the stand-in, whose first holds runs wait at their FIFOs.
func startHeldSSH(t *testing.T, holds int) heldSSH {
	t.Helper()
	dir := t.TempDir()
	count := filepath.Join(dir, "runs")
	if err := os.WriteFile(count, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ssh := heldSSH{program: filepath.Join(dir, "held-ssh")}
	for run := range holds {
		fifo := filepath.Join(dir, "release."+strconv.Itoa(run))
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("make the stand-in's FIFO: %v", err)
		}
		ssh.fifos = append(ssh.fifos, fifo)
	}
	script := "#!/bin/sh\n" +
		"read -r run < '" + count + "'\n" +
		"echo $((run + 1)) > '" + count + "'\n" +
		"if [ \"$run\" -lt " + strconv.Itoa(holds) + " ]; then read -r line < '" + dir + "/release.'\"$run\"; fi\n" +
		"printf 'processes=1\\n" + bucketsHostQueryDone + "\\n'\n"
	if err := testexec.WriteFile(ssh.program, []byte(script), 0o700); err != nil {
		t.Fatalf("write the stand-in for ssh: %v", err)
	}
	// The run's envoy-infra is killed when the test ends, and a stand-in still waiting at its
	// FIFO would then wait for ever.
	t.Cleanup(func() {
		for _, fifo := range ssh.fifos {
			if waiting, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_, _ = waiting.Write([]byte("\n"))
				_ = waiting.Close()
			}
		}
	})
	return ssh
}

// await returns the write end of the FIFO of the stand-in's run numbered run once that run waits at
// it, and fails t if process exits first. A FIFO opened for writing without blocking opens only
// while a reader has it open.
func (s heldSSH) await(t *testing.T, process *cmdtest.Process, run int) *os.File {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the fence's host query %d to wait at the stand-in's FIFO", run+1), func() (*os.File, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the buckets run exited before its host query %d:\n%s", run+1, process.Output.String())
		default:
		}
		fifo, err := os.OpenFile(s.fifos[run], os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if errors.Is(err, syscall.ENXIO) {
			return nil, false
		}
		if err != nil {
			t.Fatalf("open the stand-in's FIFO: %v", err)
		}
		return fifo, true
	})
}

// releaseHeldRun lets the stand-in's run waiting at fifo, the write end await returned, answer its
// host query.
func releaseHeldRun(t *testing.T, fifo *os.File) {
	t.Helper()
	if _, err := fifo.Write([]byte("\n")); err != nil {
		t.Fatalf("release the stand-in's run: %v", err)
	}
	if err := fifo.Close(); err != nil {
		t.Fatalf("release the stand-in's run: %v", err)
	}
}
