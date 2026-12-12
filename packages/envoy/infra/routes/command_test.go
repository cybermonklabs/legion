package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/routes"
)

// opener opens h through the target's context, and records the target.
func opener(h *fakeHub, opened *routes.Target) routes.Opener {
	return func(target routes.Target) (routes.Source, error) {
		*opened = target
		h.context = target.Context
		return h, nil
	}
}

// runRoutes runs `envoy-infra routes` with args over h.
func runRoutes(h *fakeHub, args ...string) (int, string, string, routes.Target) {
	var stdout, stderr bytes.Buffer
	var opened routes.Target
	code := routes.Command(context.Background(), args, &stdout, &stderr, opener(h, &opened))
	return code, stdout.String(), stderr.String(), opened
}

// `routes record` writes the record of a finished roll and `routes check` reads it back: exit 0
// for the clean hub, 1 once another process held a route, 2 once a pod cannot be read, each with
// its verdict's line and the findings above it. Each run opens the hub named by its flags and
// closes it. A record of another hub is refused.
func TestRecordThenCheck(t *testing.T) {
	h := cleanHub()
	h.atEnv()
	out := filepath.Join(t.TempDir(), "routes.json")
	code, stdout, stderr, opened := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out,
		"--context", "example-context", "--kubectl", "/usr/local/bin/kubectl")
	require.Equal(t, 0, code, "stderr %q", stderr)
	require.Contains(t, stdout, `recorded the 3 pods of envoy/envoy-nats through context "example-context" of the cluster at "https://example-context.example.invalid" at `)
	require.Contains(t, stdout, "the record is valid only for a secretKey that has never been under authorization: after a rollback below "+
		"authorization, or any exit 1 of routes check, rotate to a new secretKey")
	require.Equal(t, routes.Target{Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: "/usr/local/bin/kubectl", Context: "example-context", RoutePort: 6222}, opened)
	require.True(t, h.closed, "record closed the hub it opened")
	body, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Contains(t, string(body), `"uid": "`+podUID(2)+`"`)
	require.Contains(t, string(body), `"context": "example-context",`+"\n"+`    "server": "https://example-context.example.invalid"`, "the record names its context and cluster")

	check := func(h *fakeHub) (int, string) {
		t.Helper()
		code, stdout, stderr, opened := runRoutes(h, "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out)
		require.Equal(t, 8222, opened.MonitorPort, "the monitoring port by default")
		require.Equal(t, 6222, opened.RoutePort, "the route port by default")
		require.True(t, h.closed, "check closed the hub it opened")
		require.Empty(t, stderr)
		return code, stdout
	}
	code, stdout = check(cleanHub())
	require.Equal(t, 0, code, "stdout %q", stdout)
	require.Contains(t, stdout, "clean: authorization is in force on the 3 pods of envoy/envoy-nats, every route joins two of the hub's servers")

	impostor := cleanHub()
	impostor.routes["envoy-nats-1"] = append(impostor.routes["envoy-nats-1"], routes.Route{RemoteID: "NIMPOSTOR", RemoteName: "envoy-nats-2", IP: "10.0.0.12"})
	code, stdout = check(impostor)
	require.Equal(t, 1, code, "stdout %q", stdout)
	require.Contains(t, stdout, `envoy-nats-1: password read: has a route to a server that is none of the hub's others: ip 10.0.0.12, remote_id "NIMPOSTOR"`)
	require.Contains(t, stdout, "password read: treat the route password as read")

	refused := cleanHub()
	refused.refused["envoy-nats-0 log"] = errors.New("forbidden")
	code, stdout = check(refused)
	require.Equal(t, 2, code, "stdout %q", stdout)
	require.Contains(t, stdout, "envoy-nats-0: unknown: its nats container's log could not be read: forbidden")
	require.Contains(t, stdout, "unknown: the check could not read all it needs")

	code, _, stderr, _ = runRoutes(cleanHub(), "check", "--namespace", "envoy", "--statefulset", "other", "--record", out)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "is the record of envoy/envoy-nats, not of envoy/other")
}

// A record file is text a person or a process can edit, and routes check prints its fields to the
// operator's terminal: it refuses, exit 2, a record whose namespace, StatefulSet or pod name is no
// DNS label, whose pod uid is no UUID, or whose CA entry is no SHA-256 in hex, naming the field and
// not its value, so no escape sequence written into the record reaches the terminal. Control: the
// record as routes record wrote it, exit 0.
func TestCheckRefusesARecordWithAFieldOfAnotherForm(t *testing.T) {
	const escape = "\x1b]0;written\x07\x1b[2J"
	for _, row := range []struct {
		name, field string
		edit        func(r *routes.Record)
	}{
		{"control: the record as written", "", func(*routes.Record) {}},
		{"the namespace", "namespace", func(r *routes.Record) { r.Namespace += escape }},
		{"the StatefulSet", "statefulSet", func(r *routes.Record) { r.StatefulSet += escape }},
		{"a pod's name", "pods[1].name", func(r *routes.Record) { r.Pods[1].Name += escape }},
		{"a pod's uid", "pods[1].uid", func(r *routes.Record) { r.Pods[1].UID += escape }},
		{"a CA digest", "cluster.caCertificates[0]", func(r *routes.Record) { r.Cluster.CA = []string{strings.Repeat("a", 60) + escape} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := cleanHub()
			h.atEnv()
			out := filepath.Join(t.TempDir(), "routes.json")
			code, _, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out)
			require.Equal(t, 0, code, stderr)
			body, err := os.ReadFile(out)
			require.NoError(t, err)
			var rec routes.Record
			require.NoError(t, json.Unmarshal(body, &rec))
			row.edit(&rec)
			body, err = json.Marshal(rec)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(out, body, 0o600))

			code, stdout, stderr, _ := runRoutes(cleanHub(), "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out)
			if row.field == "" {
				require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
				return
			}
			require.NotContains(t, stdout+stderr, "\x1b", "no escape byte reaches the terminal")
			require.Equal(t, 2, code, "stdout %q stderr %q", stdout, stderr)
			require.Contains(t, stderr, "its "+row.field+" is ")
		})
	}
}

// The record's context is compared by its name as well as its cluster's server: a context renamed
// in the kubeconfig, its cluster the same, is refused, exit 2, and recording again through it is
// the remedy. Control: the same name and server, exit 0.
func TestCheckRefusesARecordOfARenamedContext(t *testing.T) {
	out := filepath.Join(t.TempDir(), "routes.json")
	h := cleanHub()
	h.server = "https://one.example.invalid"
	h.atEnv()
	code, _, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out, "--context", "staging")
	require.Equal(t, 0, code, stderr)

	check := func(context string) (int, string) {
		t.Helper()
		h := cleanHub()
		h.server = "https://one.example.invalid"
		code, stdout, stderr, _ := runRoutes(h, "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out, "--context", context)
		return code, stdout + stderr
	}
	code, output := check("staging")
	require.Equal(t, 0, code, "control: the context and server the record names: %s", output)
	code, output = check("staging-renamed")
	require.Equal(t, 2, code, "the same cluster through a renamed context: %s", output)
	require.Contains(t, output, `is the record taken through context "staging" of the cluster at "https://one.example.invalid", not through context "staging-renamed" of the cluster at "https://one.example.invalid"`)
}

// A record of a roll that has not finished is not written, and record exits 2; nor is one taken
// once a pod's route port requires authorization.
func TestRecordRefusesAnUnfinishedRoll(t *testing.T) {
	h := cleanHub()
	h.atEnv()
	h.pods[2].Ready = false
	out := filepath.Join(t.TempDir(), "routes.json")
	code, _, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "not recorded: envoy-nats-2 not Ready")
	require.NoFileExists(t, out)

	code, _, stderr, _ = runRoutes(cleanHub(), "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "not recorded: authorization is already in force on envoy-nats-0, envoy-nats-1, envoy-nats-2")
	require.NoFileExists(t, out)
}

type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) {
	return 0, errors.New("write /dev/stdout: no space left on device")
}

func recorded(t *testing.T, h *fakeHub) string {
	t.Helper()
	back := h.atEnv()
	defer back()
	out := filepath.Join(t.TempDir(), "routes.json")
	code, _, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out)
	require.Equal(t, 0, code, stderr)
	return out
}

func TestRecordReportsASummaryItCannotPrint(t *testing.T) {
	h := cleanHub()
	h.atEnv()
	out := filepath.Join(t.TempDir(), "routes.json")
	var stderr bytes.Buffer
	var opened routes.Target
	code := routes.Command(context.Background(), []string{"record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out},
		brokenStdout{}, &stderr, opener(h, &opened))
	require.Equal(t, 0, code, "stderr %q", stderr.String())
	require.FileExists(t, out)
	require.Equal(t, "envoy-infra routes record: recorded in "+out+", but could not print its summary and the record's limits: "+
		"write /dev/stdout: no space left on device\n", stderr.String())
}

func TestCheckReportsAVerdictItCannotPrint(t *testing.T) {
	out := recorded(t, cleanHub())
	impostor := cleanHub()
	impostor.routes["envoy-nats-1"] = append(impostor.routes["envoy-nats-1"], routes.Route{RemoteID: "NIMPOSTOR", RemoteName: "envoy-nats-2", IP: "10.0.0.12"})
	for _, row := range []struct {
		name string
		hub  *fakeHub
		code int
	}{
		{"clean", cleanHub(), 0},
		{"password read", impostor, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stderr bytes.Buffer
			var opened routes.Target
			code := routes.Command(context.Background(), []string{"check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out},
				brokenStdout{}, &stderr, opener(row.hub, &opened))
			require.Equal(t, row.code, code, "stderr %q", stderr.String())
			require.Equal(t, fmt.Sprintf("envoy-infra routes check: the verdict is %s, exit %d, but its findings and its line could not be printed: "+
				"write /dev/stdout: no space left on device\n", row.name, row.code), stderr.String())
		})
	}
}

func TestRecordAndCheckReportAHubTheyCannotClose(t *testing.T) {
	stuck := errors.New("stop the port-forward to envoy-nats-0/6222: operation not permitted")
	h := cleanHub()
	h.atEnv()
	h.closeErr = stuck
	out := filepath.Join(t.TempDir(), "routes.json")
	code, stdout, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out)
	require.Equal(t, 0, code, "stderr %q", stderr)
	require.Contains(t, stdout, "recorded the 3 pods of envoy/envoy-nats")
	require.Equal(t, "envoy-infra routes record: "+stuck.Error()+"\n", stderr)

	h = cleanHub()
	h.closeErr = stuck
	code, stdout, stderr, _ = runRoutes(h, "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out)
	require.Equal(t, 0, code, "stdout %q stderr %q", stdout, stderr)
	require.Contains(t, stdout, "clean: authorization is in force")
	require.Equal(t, "envoy-infra routes check: "+stuck.Error()+"\n", stderr)
}

// The command's usage: a missing subcommand or flag is a usage error, exit 2, and so is a word or
// flag it does not take, which it does not echo, as no word given to envoy-infra is echoed; --help
// is the usage alone, exit 0. None opens the hub.
func TestRoutesUsage(t *testing.T) {
	const canary = "SUCANARYNOTASEED"
	for _, row := range []struct {
		args    []string
		code    int
		problem string
	}{
		{nil, 2, "envoy-infra routes: the subcommand is record or check\n"},
		{[]string{""}, 2, "envoy-infra routes: the subcommand is record or check\n"},
		{[]string{canary}, 2, "envoy-infra routes: the subcommand is record or check\n"},
		{[]string{"--help"}, 0, ""},
		{[]string{"check", "--help"}, 0, ""},
		{[]string{"record", "--namespace", "envoy"}, 2, "--namespace and --statefulset are required"},
		{[]string{"record", "--namespace", "envoy", "--statefulset", "envoy-nats"}, 2, "--out is required"},
		{[]string{"check", "--namespace", "envoy", "--statefulset", "envoy-nats"}, 2, "--record is required"},
		{[]string{"check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", "r", "--monitor-port", "0"}, 2, "--monitor-port is a port"},
		{[]string{"check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", "r", "--route-port", "65536"}, 2, "--route-port is a port"},
		{[]string{"check", "--" + canary, "x"}, 2, "a flag it does not take, or a value it cannot parse"},
		{[]string{"record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", "o", canary}, 2, "it takes no words after its flags"},
	} {
		t.Run(strings.Join(row.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := routes.Command(context.Background(), row.args, &stdout, &stderr, func(routes.Target) (routes.Source, error) {
				t.Fatal("the usage opened the hub")
				return nil, nil
			})
			require.Equal(t, row.code, code, "stderr %q", stderr.String())
			require.Contains(t, stderr.String(), "usage: envoy-infra routes record --namespace <ns> --statefulset <name> --out <file>")
			require.Contains(t, stderr.String(), row.problem)
			require.NotContains(t, stderr.String()+stdout.String(), canary)
		})
	}
}
