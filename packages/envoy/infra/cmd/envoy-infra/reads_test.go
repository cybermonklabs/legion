package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/barrierread"
	"github.com/cybermonklabs/legion/packages/envoy/infra/census"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

var readFloor = strings.Repeat("a", 40)
var readCommit = strings.Repeat("e", 40)

func noStack(t *testing.T) barrierread.Opener {
	return func(string) (barrierread.Stack, error) {
		t.Helper()
		t.Fatal("the command opened a stack")
		return barrierread.Stack{}, nil
	}
}

type fakeStack struct {
	authConf  []byte
	readUntil time.Time
}

func (f *fakeStack) StatefulSet(ctx context.Context, ns, name string) (barrierread.StatefulSet, error) {
	f.readUntil, _ = ctx.Deadline()
	return barrierread.StatefulSet{UID: "hub-uid", Generation: 1, ObservedGeneration: 1, Replicas: 1, FirstOrdinal: 2, UpdateRevision: "hub-update", File: hubfile.File{ConfigMap: "hub-config", AuthConf: string(f.authConf)}}, nil
}
func (f *fakeStack) ControllerRevision(_ context.Context, _, _ string) (barrierread.ControllerRevision, error) {
	d, err := core.DenyRenderDigestOf(f.authConf)
	return barrierread.ControllerRevision{TemplateAnnotations: map[string]string{core.DenyRenderAnnotation: d}}, err
}
func (f *fakeStack) Pod(_ context.Context, _, name string) (barrierread.Pod, error) {
	if name != "hub-2" {
		return barrierread.Pod{}, barrierread.ErrNotFound
	}
	return barrierread.Pod{Phase: "Running", Labels: map[string]string{"controller-revision-hash": "hub-update"}}, nil
}

type fakeReleases struct{ status barrierread.CompareStatus }

func (f fakeReleases) Compare(context.Context, string, string) (barrierread.CompareStatus, error) {
	return f.status, nil
}
func (fakeReleases) TagCommit(context.Context, string) (string, error) { return readCommit, nil }

var readLevel, _ = natslevel.FirstDeny(bus.MailboxHoldBarrier)

func readsAuthorization(t *testing.T, step natslayout.Step, users ...core.User) string {
	t.Helper()
	listener := core.ListenerPermissions("example-listener")
	a := core.Authorization{Users: append([]core.User{
		{Name: "example-listener", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true},
		{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", HasSeed: true, Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
	}, users...), Callout: &core.AuthCallout{Issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", XKey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", ServiceUser: "example-auth"}, Layout: step, LoginLevel: new(readLevel), StaticPublishDeny: []string{"$JS.API.CONSUMER.>", "$JS.ACK.>"}}
	text, err := a.Render(nil)
	require.NoError(t, err)
	return text
}

func readArgs(t *testing.T, name string, fixture *censusfixturetest.Fixture) []string {
	t.Helper()
	args := []string{name, "--namespace", "hub", "--statefulset", "hub", "--kubeconfig", fixture.KubeconfigFile, "--census-namespace", "census", "--broker-url", fixture.BrokerURL, "--credentials-file", fixture.CredentialsFile, "--reader-service-account", fixture.ReaderServiceAccount, "--broker-audience", fixture.BrokerAudience}
	if name == "step-read" {
		path := filepath.Join(t.TempDir(), "auth.conf")
		require.NoError(t, os.WriteFile(path, []byte(readsAuthorization(t, natslayout.StepFirstHold)), 0600))
		args = append(args, "--render-release", "9.9.9", "--render-floor", readFloor, "--expected-render", path)
	}
	return args
}

func readingForCommand() census.Reading {
	return census.Reading{Hub: census.Hub{Namespace: "hub", StatefulSet: "hub", UID: "hub-uid", Generation: 1}, Servers: []census.ServerReading{{Name: "hub-2", VarzAfter: &census.Varz{Now: "2026-12-23T12:00:00Z"}, Login: &census.LoginReading{Level: readLevel}}}}
}

func TestTheReadsNameAMissingKubeconfigFile(t *testing.T) {
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fixture.Close)
	missing := filepath.Join(t.TempDir(), "missing-kubeconfig")
	for _, name := range []string{"barrier-read", "step-read"} {
		args := append(readArgs(t, name, fixture), "--kubeconfig", missing)
		var stderr bytes.Buffer
		require.Equal(t, 1, run(t.Context(), args, &bytes.Buffer{}, &stderr, closed(t)))
		require.Contains(t, stderr.String(), missing, name)
		require.Contains(t, stderr.String(), "no such file", name)
	}
}

func TestTheBarrierReadCommandRunsTheRead(t *testing.T) { testReadCommand(t, "barrier-read") }
func TestTheStepReadCommandRunsTheRead(t *testing.T)    { testReadCommand(t, "step-read") }

func testReadCommand(t *testing.T, name string) {
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	args := readArgs(t, name, fixture)
	src := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone))}
	calls := 0
	var counted time.Time
	open := func(kubeconfig string) (barrierread.Stack, error) {
		require.Equal(t, fixture.Kubeconfig, kubeconfig)
		return barrierread.Stack{Source: src, Release: fakeReleases{barrierread.Ahead}, Census: func(ctx context.Context, request census.Request) (census.Result, error) {
			calls++
			_, limited := ctx.Deadline()
			require.False(t, limited, "a second limit ends the census before its own, which names what it waited for")
			counted = time.Now()
			require.Equal(t, fixture.Kubeconfig, request.Kubeconfig)
			require.Equal(t, "hub", request.HubNamespace)
			require.Equal(t, "census", request.CensusNamespace)
			require.Equal(t, "hub", request.StatefulSetName)
			return census.Success(readingForCommand()), nil
		}}, nil
	}
	var out, diagnostic bytes.Buffer
	require.Zero(t, run(t.Context(), args, &out, &diagnostic, closed(t, func(o *openers) { o.stack = open })), diagnostic.String())
	require.Equal(t, 1, calls)
	require.WithinDuration(t, counted.Add(5*time.Minute), src.readUntil, time.Minute, "the reads after the census have five minutes of their own")
	require.Contains(t, out.String(), "Prerequisites passed")
	require.Empty(t, diagnostic.String())
	if name == "barrier-read" {
		for _, keys := range []bool{false, true} {
			out.Reset()
			var extra []string
			if keys {
				extra = []string{"--role-lease-keys"}
			}
			require.Zero(t, run(t.Context(), append(slices.Clone(args), extra...), &out, &diagnostic, closed(t, func(o *openers) { o.stack = open })), diagnostic.String())
			for _, key := range []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"} {
				require.Equal(t, keys, strings.Contains(out.String(), key), key)
			}
		}
		for _, row := range []struct {
			user, allow, subject string
			extra                []string
		}{
			{"example-writer", "notifications.>", "notifications.envoy.hold.barrier", nil},
			{"example-lease-writer", "$KV.envoy_role_leases.hold.*", "$KV.envoy_role_leases.hold.barrier", []string{"--role-lease-keys"}},
		} {
			src.authConf = []byte(readsAuthorization(t, natslayout.StepNone, core.User{Name: row.user, NKey: "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV", HasSeed: true, Kind: core.KindPermissions,
				Publish: &core.Rules{Allow: []string{row.allow}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}))
			out.Reset()
			diagnostic.Reset()
			require.Equal(t, 1, run(t.Context(), append(slices.Clone(args), row.extra...), &out, &diagnostic, closed(t, func(o *openers) { o.stack = open })))
			require.Empty(t, out.String())
			require.Contains(t, diagnostic.String(), row.user)
			require.Contains(t, diagnostic.String(), row.subject)
		}
	}
	required := []string{"--namespace", "--statefulset", "--kubeconfig", "--census-namespace", "--broker-url", "--credentials-file", "--reader-service-account", "--broker-audience"}
	if name == "step-read" {
		required = append(required, "--render-release", "--render-floor", "--expected-render")
	}
	out.Reset()
	for _, flag := range required {
		without := slices.Clone(args)
		i := slices.Index(without, flag)
		without = slices.Delete(without, i, i+2)
		require.Equal(t, 2, run(t.Context(), without, &out, &bytes.Buffer{}, closed(t)), flag)
		require.Empty(t, out.String(), flag)
	}
	for _, bad := range [][]string{{"--configmap", "canary"}, {"--auth-floor", "canary"}, {"--auth-deployment", "canary"}, {"--context", "canary"}, {"--kubectl", "canary"}, {"--reading", "canary"}, {"--rule", ""}} {
		var stderr bytes.Buffer
		require.Equal(t, 2, run(t.Context(), append(slices.Clone(args), bad...), &out, &stderr, closed(t)), bad[0])
		require.Empty(t, out.String(), bad[0])
		require.NotContains(t, stderr.String(), "canary", bad[0])
	}
	if name == "step-read" {
		require.Equal(t, 2, run(t.Context(), append(slices.Clone(args), "--role-lease-keys"), &bytes.Buffer{}, &bytes.Buffer{}, closed(t)))
	}
	refused := func(string) (barrierread.Stack, error) {
		return barrierread.Stack{Census: func(context.Context, census.Request) (census.Result, error) {
			return census.Refused(census.ReasonJobFailed, "fixture Job failed"), nil
		}}, nil
	}
	diagnostic.Reset()
	out.Reset()
	require.Equal(t, 1, run(t.Context(), args, &out, &diagnostic, closed(t, func(o *openers) { o.stack = refused })))
	require.Empty(t, out.String())
	require.Contains(t, diagnostic.String(), "job_failed")
}

func runBinary(t *testing.T, binary string, env []string, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s %s: %v", binary, strings.Join(args, " "), err)
	}
	return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
}

type readHub struct {
	*censusfixturetest.Fixture
	binary    string
	env, args []string
	forbidden []string
}

func newReadHub(t *testing.T, binary, name string) *readHub {
	t.Helper()
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fixture.Close)
	h := &readHub{Fixture: fixture, binary: binary}
	auth := readsAuthorization(t, natslayout.StepNone)
	digest, err := core.DenyRenderDigestOf([]byte(auth))
	require.NoError(t, err)
	api := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		var answer any
		switch r.URL.Path {
		case "/api/v1/namespaces/hub/configmaps/hub-config":
			answer = map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "hub-config"}, "data": map[string]string{"auth.conf": auth, "nats.conf": "include ./auth.conf\n"}}
		case "/apis/apps/v1/namespaces/hub/controllerrevisions/hub-update":
			answer = map[string]any{"apiVersion": "apps/v1", "kind": "ControllerRevision", "metadata": map[string]string{"name": "hub-update"}, "data": map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]string{core.DenyRenderAnnotation: digest}}}}}}
		case "/api/v1/namespaces/hub/pods/hub-2":
			answer = map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "hub-2", "labels": map[string]string{"controller-revision-hash": "hub-update"}}, "status": map[string]string{"phase": "Running"}}
		case "/apis/apps/v1/namespaces/hub/statefulsets/hub":
			answer = json.RawMessage(`{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"hub","namespace":"hub","generation":1},"spec":{"replicas":1,"ordinals":{"start":2},"template":{"spec":{"volumes":[{"name":"config","configMap":{"name":"hub-config"}}]}}},"status":{"replicas":1,"observedGeneration":1,"updateRevision":"hub-update"}}`)
		default:
			if strings.Contains(r.URL.Path, "deployments") || strings.Contains(r.URL.Path, "replicasets") {
				h.forbidden = append(h.forbidden, r.URL.Path)
			}
			fixture.ServeHTTP(out, r)
			return
		}
		require.Equal(t, http.MethodGet, r.Method)
		out.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(out).Encode(answer))
	}))
	t.Cleanup(api.Close)
	kubeconfig := strings.Replace(fixture.Kubeconfig, fixture.BrokerURL, api.URL, 1)
	require.NoError(t, os.WriteFile(fixture.KubeconfigFile, []byte(kubeconfig), 0600))
	gh := filepath.Join(t.TempDir(), "gh")
	require.NoError(t, os.WriteFile(gh, []byte("#!/bin/sh\ncase \"$*\" in\n*commits/refs/tags/*) printf '%s\\n' "+readCommit+" ;;\n*compare/*) printf '%s\\n' '{\"status\":\"ahead\",\"behind_by\":0}' ;;\n*) exit 3 ;;\nesac\n"), 0700))
	h.env = censusProcessEnv(fixture.Env(), []string{"PATH=" + filepath.Dir(gh) + ":" + os.Getenv("PATH")})
	h.args = readArgs(t, name, fixture)
	return h
}

func (h *readHub) read(t *testing.T, extra ...string) (stdout, stderr string, code int) {
	t.Helper()
	stdout, stderr, code = runBinary(t, h.binary, h.env, append(slices.Clone(h.args), extra...)...)
	t.Logf("stdout=%q stderr=%q exit=%d", stdout, stderr, code)
	require.Empty(t, h.forbidden)
	return stdout, stderr, code
}

func (h *readHub) requireCensuses(t *testing.T, want int) {
	t.Helper()
	require.Equal(t, want, h.Effects().Jobs)
	require.Equal(t, want, h.Effects().Deletes)
}

// Each row has a hub of its own. On a shared one the program finds the census Job of the row before, and waits
// a second for its end.
func TestLoginLevelBothCommandsRunTheirOwnCensusOnTheBinary(t *testing.T) {
	binary := buildCLI(t, "envoy-infra")
	for _, name := range []string{"barrier-read", "step-read"} {
		for _, row := range []struct {
			name    string
			level   int
			client  *census.Connection
			refuses bool
		}{
			{"each server at the level", readLevel, nil, false},
			{"a server below the level", readLevel - 1, nil, true},
			{"an open old client", readLevel, &census.Connection{State: "open"}, name == "barrier-read"},
			{"an old client ended twenty-nine minutes before", readLevel, &census.Connection{State: "closed", Stop: "2026-12-23T11:31:00Z"}, name == "barrier-read"},
			{"a lower-tagged client ended twenty-nine minutes before", readLevel, &census.Connection{State: "closed", Stop: "2026-12-23T11:31:00Z", LoginLevel: new(readLevel - 1)}, name == "barrier-read"},
			{"a client at the level that signed in before the raise", readLevel, &census.Connection{State: "open", LoginLevel: new(readLevel)}, false},
			{"a client at the level that ended ten seconds before", readLevel, &census.Connection{State: "closed", Stop: "2026-12-23T11:59:50Z", LoginLevel: new(readLevel)}, false},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				h := newReadHub(t, binary, name)
				var clients []census.Connection
				if row.client != nil {
					client := *row.client
					client.CID, client.AuthorizedUser, client.Class, client.Kind = "1", "session/example", census.ClassAuthService, "session"
					client.Start, client.Named = "2026-12-23T10:10:00Z", true
					clients = append(clients, client)
				}
				h.SetLog(commandCensusLog(row.level, clients...))
				stdout, stderr, code := h.read(t)
				if row.refuses {
					require.Equal(t, 1, code, stderr)
					require.Empty(t, stdout)
					require.Contains(t, stderr, fmt.Sprintf("login level %d", readLevel))
					if row.client != nil {
						require.Contains(t, stderr, "hub-2")
						require.Contains(t, stderr, "session")
					}
				} else {
					require.Zero(t, code, stderr)
					require.Contains(t, stdout, "Prerequisites passed")
					require.Empty(t, stderr)
				}
				h.requireCensuses(t, 1)
			})
		}
		for _, row := range []struct {
			flag, value string
			censuses    int
		}{{"--deny", "example.unknown", 1}, {"--rule", "example unknown rule", 1}, {"--hold-id", "example-never-held", 0}} {
			t.Run(name+"/"+row.flag+" of something unknown", func(t *testing.T) {
				t.Parallel()
				h := newReadHub(t, binary, name)
				h.SetLog(commandCensusLog(readLevel))
				stdout, _, code := h.read(t, row.flag, row.value)
				require.Equal(t, 1, code)
				require.Empty(t, stdout)
				h.requireCensuses(t, row.censuses)
			})
		}
		t.Run(name+"/a stack without a census", func(t *testing.T) {
			t.Parallel()
			h := newReadHub(t, binary, name)
			h.SetLog(commandCensusLog(readLevel))
			h.SetKubernetesReadStatus("cronjob", http.StatusNotFound)
			stdout, stderr, code := h.read(t)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, "nats-census")
			h.requireCensuses(t, 0)
		})
	}
}

func commandCensusLog(level int, clients ...census.Connection) string {
	body := fmt.Sprintf(`reading start=2026-12-23T11:59:58Z hub=hub/hub
census-json-v1 {"schemaVersion":1,"startedAt":"2026-12-23T11:59:58Z","finishedAt":"2026-12-23T12:00:00Z","servers":[{"name":"hub-2","id":"SERVER2","varzBefore":{"version":"2.15.4","gitCommit":"","now":"2026-12-23T11:59:58Z","start":"2026-12-23T10:00:00Z","configLoadTime":"2026-12-23T10:00:00Z","configDigest":"sha256:example"},"varzAfter":{"version":"2.15.4","gitCommit":"","now":"2026-12-23T12:00:00Z","start":"2026-12-23T10:00:00Z","configLoadTime":"2026-12-23T10:00:00Z","configDigest":"sha256:example"},"healthz":{"ok":true,"message":"ok"},"closedWindow":{"complete":true,"since":"2026-12-23T10:00:00Z"},"connections":[]}],"unknown":[]}
census-files-v1 {"servers":[{"name":"hub-2","level":%d,"loaded":"2026-12-23T10:00:00Z","auth":[],"authEnded":[],"tags":{},"named":[]}]}
`, level)
	if clients != nil {
		machine := slices.Clone(clients)
		tags := map[string][]string{}
		named := []string{}
		for i, client := range clients {
			if client.LoginLevel != nil {
				tags[client.CID] = []string{fmt.Sprintf("envoy-login-level:%d", *client.LoginLevel)}
			}
			if client.Named && client.State == "closed" {
				named = append(named, client.CID)
			}
			machine[i].LoginLevel, machine[i].Named = nil, false
		}
		rows, _ := json.Marshal(machine)
		tagJSON, _ := json.Marshal(tags)
		namedJSON, _ := json.Marshal(named)
		body = strings.NewReplacer(`"connections":[]`, `"connections":`+string(rows), `"tags":{}`, `"tags":`+string(tagJSON), `"named":[]`, `"named":`+string(namedJSON)).Replace(body)
	}
	return censusfixturetest.FramedLog(body, "PASS")
}
