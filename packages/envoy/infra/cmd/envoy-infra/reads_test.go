package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/infra/barrierread"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/routes"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

var roleLeaseKeys = []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"}

func noStack(t *testing.T) barrierread.Opener {
	return func(context.Context, routes.Target) (barrierread.Source, barrierread.Release, error) {
		t.Helper()
		t.Fatal("the command opened a stack")
		return nil, nil, nil
	}
}

var (
	readFloor    = strings.Repeat("a", 40)
	readRevision = strings.Repeat("b", 40)
	readCommit   = strings.Repeat("e", 40)
)

const readImage = "registry.example/envoy@sha256:1111111111111111111111111111111111111111111111111111111111111111"

type fakeStack struct {
	authConf []byte
	reads    []string
}

func (f *fakeStack) read(what, namespace, name string) {
	f.reads = append(f.reads, what+" "+namespace+"/"+name)
}

func (f *fakeStack) AuthConf(_ context.Context, namespace, configMap string) ([]byte, error) {
	f.read("configmap", namespace, configMap)
	return f.authConf, nil
}

func (f *fakeStack) StatefulSet(_ context.Context, namespace, name string) (barrierread.StatefulSet, error) {
	f.read("statefulset", namespace, name)
	return barrierread.StatefulSet{Generation: 1, ObservedGeneration: 1, Replicas: 1, UpdateRevision: "example-nats-1"}, nil
}

func (f *fakeStack) ControllerRevision(_ context.Context, namespace, name string) (barrierread.ControllerRevision, error) {
	f.read("controllerrevision", namespace, name)
	digest, err := core.DenyRenderDigestOf(f.authConf)
	if err != nil {
		return barrierread.ControllerRevision{}, err
	}
	return barrierread.ControllerRevision{TemplateAnnotations: map[string]string{core.DenyRenderAnnotation: digest}}, nil
}

func (f *fakeStack) Pod(_ context.Context, namespace, name string) (barrierread.Pod, error) {
	f.read("pod", namespace, name)
	if name != "example-nats-0" {
		return barrierread.Pod{}, barrierread.ErrNotFound
	}
	return barrierread.Pod{Name: name, Labels: map[string]string{"controller-revision-hash": "example-nats-1"}, Phase: "Running",
		StartTime: time.Date(2026, 11, 2, 10, 5, 0, 0, time.UTC)}, nil
}

func (f *fakeStack) Deployment(_ context.Context, namespace, name string) (barrierread.Deployment, error) {
	f.read("deployment", namespace, name)
	return barrierread.Deployment{Generation: 1, ObservedGeneration: 1, Revision: "1", Selector: map[string]string{"app": "example-auth"}, GracePeriod: 30 * time.Second,
		Progressing: barrierread.Condition{Status: "True", Reason: "NewReplicaSetAvailable", LastUpdateTime: time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)}}, nil
}

func (f *fakeStack) ReplicaSets(_ context.Context, namespace string, _ map[string]string) ([]barrierread.ReplicaSet, error) {
	f.read("replicasets", namespace, "")
	return []barrierread.ReplicaSet{{Name: "example-auth-1", Revision: "1", Controller: barrierread.Owner{Kind: "Deployment", Name: "example-auth"}}}, nil
}

func (f *fakeStack) Pods(_ context.Context, namespace string, _ map[string]string) ([]barrierread.Pod, error) {
	f.read("pods", namespace, "")
	return []barrierread.Pod{{Name: "example-auth-1-a", Controller: barrierread.Owner{Kind: "ReplicaSet", Name: "example-auth-1"}, Phase: "Running",
		ImageIDs: []string{readImage}}}, nil
}

type fakeReleases struct {
	compares map[string]barrierread.CompareStatus
}

func (fakeReleases) Revisions(_ context.Context, imageID string) ([]string, error) {
	if imageID != readImage {
		return nil, errors.New("no such image")
	}
	return []string{readRevision}, nil
}

func (f fakeReleases) Compare(_ context.Context, base, head string) (barrierread.CompareStatus, error) {
	status, ok := f.compares[base+"..."+head]
	if !ok {
		return "", errors.New("gh: Not Found (HTTP 404)")
	}
	return status, nil
}

func (fakeReleases) TagCommit(_ context.Context, tag string) (string, error) {
	if tag != "envoy-infra-v9.9.9" {
		return "", errors.New("gh: No commit found (HTTP 422)")
	}
	return readCommit, nil
}

func passingReleases() fakeReleases {
	return fakeReleases{compares: map[string]barrierread.CompareStatus{
		readFloor + "...main": barrierread.Ahead, readFloor + "..." + readRevision: barrierread.Ahead, readFloor + "..." + readCommit: barrierread.Ahead,
	}}
}

func readsAuthorization(t *testing.T, step natslayout.Step, users ...core.User) string {
	t.Helper()
	listener := core.ListenerPermissions("example-listener")
	a := core.Authorization{
		Users: append([]core.User{
			{Name: "example-listener", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true},
			{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", HasSeed: true,
				Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
		}, users...),
		Callout: &core.AuthCallout{Issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
			XKey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", ServiceUser: "example-auth"},
		Layout: step,
	}
	text, err := a.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

var writer = core.User{Name: "example-writer", NKey: "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV", HasSeed: true, Kind: core.KindPermissions,
	Publish: &core.Rules{Allow: []string{"notifications.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}

func readCommand(t *testing.T, args []string, stack *fakeStack, releases fakeReleases) (int, string, string, routes.Target) {
	t.Helper()
	var opened routes.Target
	open := func(_ context.Context, target routes.Target) (barrierread.Source, barrierread.Release, error) {
		opened = target
		return stack, releases, nil
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, &stdout, &stderr, noStore(t), noHub(t), open)
	return code, stdout.String(), stderr.String(), opened
}

func withoutFlag(args []string, flag string) []string {
	i := slices.Index(args, flag)
	return slices.Delete(slices.Clone(args), i, i+2)
}

func barrierReadArgs() []string {
	return []string{"--namespace", "example-hub", "--statefulset", "example-nats", "--configmap", "example-nats-config",
		"--auth-deployment", "example-auth/example-auth", "--auth-floor", readFloor, "--context", "example-context", "--kubectl", "/example/kubectl"}
}

func commandPass(t *testing.T, args []string, stack *fakeStack, releases fakeReleases, keys ...string) routes.Target {
	t.Helper()
	code, stdout, stderr, opened := readCommand(t, args, stack, releases)
	if code != 0 || stdout == "" || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0, a pass on stdout and no stderr", code, stdout, stderr)
	}
	for _, key := range keys {
		if !strings.Contains(stdout, key) {
			t.Errorf("stdout %q names no %s", stdout, key)
		}
	}
	if len(keys) == 0 && strings.Contains(stdout, "$KV.") {
		t.Errorf("stdout %q names a $KV. subject from a read that covered no role-lease key", stdout)
	}
	return opened
}

func commandRefusal(t *testing.T, args []string, stack *fakeStack, releases fakeReleases, facts ...string) {
	t.Helper()
	code, stdout, stderr, _ := readCommand(t, args, stack, releases)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and no stdout", code, stdout, stderr)
	}
	for _, fact := range facts {
		if !strings.Contains(stderr, fact) {
			t.Errorf("stderr %q names no %s", stderr, fact)
		}
	}
}

// barrier-read runs the barrier deny's read on the stack its flags name, through the kubectl and
// context they give, the hub in its namespace and the auth service in its own: exit 0 when the read
// passes, 1 when it refuses, naming the cause, and 2, opening nothing, on a usage error.
func TestTheBarrierReadCommandRunsTheRead(t *testing.T) {
	stack := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone))}
	opened := commandPass(t, append([]string{"barrier-read"}, barrierReadArgs()...), stack, passingReleases())
	if want := (routes.Target{Namespace: "example-hub", StatefulSet: "example-nats", Context: "example-context", Kubectl: "/example/kubectl"}); opened != want {
		t.Errorf("opened %+v, want %+v", opened, want)
	}
	for _, read := range []string{"configmap example-hub/example-nats-config", "statefulset example-hub/example-nats", "deployment example-auth/example-auth", "pods example-auth/"} {
		if !slices.Contains(stack.reads, read) {
			t.Errorf("the read made no %s read: %q", read, stack.reads)
		}
	}

	refusing := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone, writer))}
	commandRefusal(t, append([]string{"barrier-read"}, barrierReadArgs()...), refusing, passingReleases(),
		"example-writer", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier")

	leaseWriter := core.User{Name: "example-lease-writer", NKey: writer.NKey, HasSeed: true, Kind: core.KindPermissions,
		Publish: &core.Rules{Allow: []string{"$KV.envoy_role_leases.accounts.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	leasing := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone, leaseWriter))}
	withKeys := append([]string{"barrier-read", "--role-lease-keys"}, barrierReadArgs()...)
	commandRefusal(t, withKeys, leasing, passingReleases(), "example-lease-writer", "$KV.envoy_role_leases.accounts.moved")
	commandPass(t, append([]string{"barrier-read"}, barrierReadArgs()...), leasing, passingReleases())
	commandPass(t, withKeys, stack, passingReleases(), roleLeaseKeys...)

	for _, flag := range []string{"--namespace", "--statefulset", "--configmap", "--auth-deployment", "--auth-floor"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), append([]string{"barrier-read"}, withoutFlag(barrierReadArgs(), flag)...), &stdout, &stderr, noStore(t), noHub(t), noStack(t)); code != 2 {
			t.Errorf("without %s: exit %d, want 2; stderr %q", flag, code, stderr.String())
		}
	}
}

// step-read runs the step's read with the barrier read's flags, the render release and the
// expected render: exit 0 when the read passes, 1 when it refuses, naming the cause, and 2,
// opening nothing, on a usage error, such as no --expected-render.
func TestTheStepReadCommandRunsTheRead(t *testing.T) {
	expected := filepath.Join(t.TempDir(), "auth.conf")
	if err := os.WriteFile(expected, []byte(readsAuthorization(t, natslayout.StepFirstHold)), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"step-read"}, append(barrierReadArgs(), "--render-release", "9.9.9", "--expected-render", expected)...)
	stack := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone))}
	opened := commandPass(t, args, stack, passingReleases())
	if opened.Namespace != "example-hub" || opened.Context != "example-context" || opened.Kubectl != "/example/kubectl" {
		t.Errorf("opened %+v", opened)
	}

	behind := passingReleases()
	behind.compares[readFloor+"..."+readCommit] = barrierread.Behind
	commandRefusal(t, args, stack, behind, "envoy-infra-v9.9.9", readCommit, readFloor, "behind")

	for _, flag := range []string{"--expected-render", "--render-release", "--auth-floor", "--auth-deployment"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), withoutFlag(args, flag), &stdout, &stderr, noStore(t), noHub(t), noStack(t)); code != 2 {
			t.Errorf("without %s: exit %d, want 2; stderr %q", flag, code, stderr.String())
		}
	}
	var stderrBuf bytes.Buffer
	bad := slices.Clone(args)
	bad[slices.Index(bad, "--auth-deployment")+1] = "example-auth"
	if code := run(context.Background(), bad, &bytes.Buffer{}, &stderrBuf, noStore(t), noHub(t), noStack(t)); code != 2 {
		t.Errorf("an --auth-deployment that is not <namespace>/<name>: exit %d, want 2; stderr %q", code, stderrBuf.String())
	}
	if code := run(context.Background(), append(slices.Clone(args), "--role-lease-keys"), &bytes.Buffer{}, &bytes.Buffer{}, noStore(t), noHub(t), noStack(t)); code != 2 {
		t.Errorf("step-read takes no --role-lease-keys: exit %d, want 2", code)
	}
}
