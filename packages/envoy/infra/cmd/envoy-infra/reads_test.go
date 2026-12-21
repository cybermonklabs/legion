package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/infra/barrierread"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/natslayout"
)

// The two stream barriers and the three role-lease keys, as the spec names them: the tests'
// expectations, never read from the code they judge.
var (
	readBarriers      = []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}
	readRoleLeaseKeys = []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"}
)

// noStack is an opener the test fails on, for commands that must open no stack.
func noStack(t *testing.T) barrierread.Opener {
	return func(context.Context, routes.Target) (barrierread.Source, barrierread.Release, error) {
		t.Helper()
		t.Fatal("the command opened a stack")
		return nil, nil, nil
	}
}

// The fixture's placeholder commits, image and release.
var (
	readFloor    = strings.Repeat("a", 40)
	readRevision = strings.Repeat("b", 40)
	readCommit   = strings.Repeat("e", 40)
)

const readImage = "registry.example/envoy@sha256:1111111111111111111111111111111111111111111111111111111111111111"

// fakeStack is a clustered hub stack of one hub pod, rolled onto authConf's render, behind an auth
// service of one pod that runs readImage, every name a placeholder. It records each read it
// answers, by its namespace and name.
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

// fakeReleases answers the auth image's revision, the render release's tag, and each comparison
// with the floor as compares holds it.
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

// readsAuthorization is the fixture hub behind its callout, a listener and the auth service, and
// users beside them; in layout step when it names one.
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

// writer is a user of the hub's explicit permissions that can publish a barrier.
var writer = core.User{Name: "example-writer", NKey: "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV", HasSeed: true, Kind: core.KindPermissions,
	Publish: &core.Rules{Allow: []string{"notifications.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}

// readCommand runs args with an opener over stack and releases, and returns the exit code, its
// output, and the target it opened, the zero Target when it opened none.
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

// withoutFlag is args less the flag named and its value.
func withoutFlag(args []string, flag string) []string {
	i := slices.Index(args, flag)
	return slices.Delete(slices.Clone(args), i, i+2)
}

// barrierReadArgs are the flags of barrier-read's usage line, every one given.
func barrierReadArgs() []string {
	return []string{"--namespace", "example-hub", "--statefulset", "example-nats", "--configmap", "example-nats-config",
		"--auth-deployment", "example-auth/example-auth", "--auth-floor", readFloor, "--context", "example-context", "--kubectl", "/example/kubectl"}
}

// readInputs are the Inputs of a read that barrierReadArgs name.
func readInputs() barrierread.Inputs {
	return barrierread.Inputs{Namespace: "example-hub", HubStatefulSet: "example-nats", HubConfigMap: "example-nats-config",
		AuthDeployment: "example-auth/example-auth", AuthFloor: readFloor}
}

// readOf is the read the command name runs.
func readOf(name string) func(context.Context, barrierread.Source, barrierread.Release, barrierread.Inputs) (barrierread.Result, error) {
	if name == "step-read" {
		return barrierread.StepRead
	}
	return barrierread.Read
}

// commandPass runs args, a read's command and its flags, over stack and releases, and requires
// exit 0, no stderr, and on stdout exactly the rendering of the Result the read itself gives on in
// over a copy of the stack, which it returns with the target the command opened.
func commandPass(t *testing.T, args []string, in barrierread.Inputs, stack *fakeStack, releases fakeReleases) (barrierread.Result, routes.Target) {
	t.Helper()
	code, stdout, stderr, opened := readCommand(t, args, stack, releases)
	result, err := readOf(args[0])(context.Background(), &fakeStack{authConf: stack.authConf}, releases, in)
	if err != nil {
		t.Fatalf("the read of the same stack refuses: %v", err)
	}
	if want := result.String(); code != 0 || stdout != want || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0, stdout %q and no stderr", code, stdout, stderr, want)
	}
	return result, opened
}

// commandRefusal runs args, a read's command and its flags, over stack and releases, and requires
// exit 1, no stdout, and on stderr `envoy-infra <command>: refused: ` and the Refusal the read
// itself gives on in over a copy of the stack, which it returns.
func commandRefusal(t *testing.T, args []string, in barrierread.Inputs, stack *fakeStack, releases fakeReleases) *barrierread.Refusal {
	t.Helper()
	code, stdout, stderr, _ := readCommand(t, args, stack, releases)
	_, err := readOf(args[0])(context.Background(), &fakeStack{authConf: stack.authConf}, releases, in)
	var refusal *barrierread.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("the read of the same stack gives %v, no Refusal", err)
	}
	if want := "envoy-infra " + args[0] + ": refused: " + refusal.Error() + "\n"; code != 1 || stdout != "" || stderr != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1, no stdout, and stderr %q", code, stdout, stderr, want)
	}
	return refusal
}

// barrier-read runs the barrier deny's read on the stack its flags name, through the kubectl and
// context they give, the hub in its namespace and the auth service in its own: exit 0 when the read
// passes, 1 when it refuses, naming the cause, and 2, opening nothing, on a usage error.
func TestTheBarrierReadCommandRunsTheRead(t *testing.T) {
	prerequisitesOnly := barrierread.Result{Authority: barrierread.PrerequisitesOnly}
	stack := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone))}
	result, opened := commandPass(t, append([]string{"barrier-read"}, barrierReadArgs()...), readInputs(), stack, passingReleases())
	if !reflect.DeepEqual(result, prerequisitesOnly) {
		t.Errorf("the pass is %+v, want %+v", result, prerequisitesOnly)
	}
	if want := (routes.Target{Namespace: "example-hub", StatefulSet: "example-nats", Context: "example-context", Kubectl: "/example/kubectl"}); opened != want {
		t.Errorf("opened %+v, want %+v", opened, want)
	}
	for _, read := range []string{"configmap example-hub/example-nats-config", "statefulset example-hub/example-nats", "deployment example-auth/example-auth", "pods example-auth/"} {
		if !slices.Contains(stack.reads, read) {
			t.Errorf("the read made no %s read: %q", read, stack.reads)
		}
	}

	refusing := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone, writer))}
	refusal := commandRefusal(t, append([]string{"barrier-read"}, barrierReadArgs()...), readInputs(), refusing, passingReleases())
	if want := []barrierread.AdmittingUser{{Name: "example-writer", Subjects: readBarriers}}; refusal.Rule != barrierread.RuleUserAdmitsRequiredDeny ||
		!reflect.DeepEqual(refusal.Users, want) {
		t.Errorf("the refusal is %s of %+v; want %s of %+v", refusal.Rule, refusal.Users, barrierread.RuleUserAdmitsRequiredDeny, want)
	}

	// --role-lease-keys: a static user that admits a role-lease key is refused, naming the key, and
	// a pass names each key it covered; without the flag the same stack passes and names none.
	leaseWriter := core.User{Name: "example-lease-writer", NKey: writer.NKey, HasSeed: true, Kind: core.KindPermissions,
		Publish: &core.Rules{Allow: []string{"$KV.envoy_role_leases.accounts.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}}
	leasing := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone, leaseWriter))}
	withKeys := append([]string{"barrier-read", "--role-lease-keys"}, barrierReadArgs()...)
	leaseInputs := readInputs()
	leaseInputs.RoleLeaseKeys = true
	refusal = commandRefusal(t, withKeys, leaseInputs, leasing, passingReleases())
	if want := []barrierread.AdmittingUser{{Name: "example-lease-writer", Subjects: readRoleLeaseKeys[2:]}}; refusal.Rule != barrierread.RuleUserAdmitsRoleLeaseKey ||
		!reflect.DeepEqual(refusal.Users, want) {
		t.Errorf("with --role-lease-keys: the refusal is %s of %+v; want %s of %+v", refusal.Rule, refusal.Users, barrierread.RuleUserAdmitsRoleLeaseKey, want)
	}
	result, _ = commandPass(t, append([]string{"barrier-read"}, barrierReadArgs()...), readInputs(), leasing, passingReleases())
	if !reflect.DeepEqual(result, prerequisitesOnly) {
		t.Errorf("without --role-lease-keys: the pass is %+v, want %+v, which covers no key", result, prerequisitesOnly)
	}
	result, _ = commandPass(t, withKeys, leaseInputs, stack, passingReleases())
	if want := (barrierread.Result{Authority: barrierread.PrerequisitesOnly, RoleLeaseKeys: readRoleLeaseKeys}); !reflect.DeepEqual(result, want) {
		t.Errorf("with --role-lease-keys: the pass is %+v, want %+v", result, want)
	}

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
	stepInputs := readInputs()
	stepInputs.RenderRelease, stepInputs.ExpectedRender = "9.9.9", expected
	stack := &fakeStack{authConf: []byte(readsAuthorization(t, natslayout.StepNone))}
	result, opened := commandPass(t, args, stepInputs, stack, passingReleases())
	if want := (barrierread.Result{Authority: barrierread.PrerequisitesOnly}); !reflect.DeepEqual(result, want) {
		t.Errorf("the pass is %+v, want %+v", result, want)
	}
	if opened.Namespace != "example-hub" || opened.Context != "example-context" || opened.Kubectl != "/example/kubectl" {
		t.Errorf("opened %+v", opened)
	}

	behind := passingReleases()
	behind.compares[readFloor+"..."+readCommit] = barrierread.Behind
	refusal := commandRefusal(t, args, stepInputs, stack, behind)
	if refusal.Rule != barrierread.RuleRenderReleaseBeforeFloor || refusal.Object != "envoy-infra-v9.9.9" || refusal.Compared != barrierread.Behind {
		t.Errorf("the refusal is %s of %s compared %s; want %s of envoy-infra-v9.9.9 compared behind", refusal.Rule, refusal.Object, refusal.Compared,
			barrierread.RuleRenderReleaseBeforeFloor)
	}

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
