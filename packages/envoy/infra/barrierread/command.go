package barrierread

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/natsgrant"
)

const usageText = `usage: envoy-infra barrier-read --namespace <ns> --statefulset <name> --configmap <name> --auth-deployment <ns>/<name> --auth-floor <commit> [--role-lease-keys] [--context <kubeconfig context>] [--kubectl <path>]
       envoy-infra step-read --namespace <ns> --statefulset <name> --configmap <name> --auth-deployment <ns>/<name> --auth-floor <commit> --render-release <version> --expected-render <file> [--context <kubeconfig context>] [--kubectl <path>]
  barrier-read, just before an apply that captures a barrier subject: passes only when every static
    user of the auth.conf in the hub's ConfigMap refuses both barrier subjects and both
    flow-control forms; on a stack with a callout, when every running pod of the auth service's
    Deployment, in its own namespace, runs --auth-floor, a full commit of main, or a later commit,
    once its rollout has ended; and when the hub's StatefulSet status is current and every pod of it
    runs its update revision, whose pod template carries that auth.conf's deny digest, and, with a
    callout, started after the auth service's rollout ended. Its refusal of the pods names the
    remedy, a rollout restart of the hub's pods, which it never runs. With --role-lease-keys, every
    static user must also refuse each role-lease key, and a pass names the keys it covered.
  step-read, first in each layout step's apply, on a stack with a callout: passes only when the auth
    service passes the same floor rule, the release tag envoy-infra-v<version> of --render-release,
    the envoy-infra plugin the apply runs, names --auth-floor or a later commit, and every user of
    --expected-render, the auth.conf the apply writes, refuses the same four subjects.
  Each reads the cluster through kubectl, writing nothing, the auth image's revision through docker
  buildx imagetools, and GitHub through gh api. Exit 0 when its prerequisites passed, which proves
  no effective flow-control protection; 1 when it refuses, naming the cause; 2 on a usage error.
`

// passed is what a command prints when its read passes.
const passed = "Prerequisites passed. Effective flow-control protection is not verified. Post-apply proof is required before dependent operations or hold release."

// Opener opens what a command reads target's stack through: its Kubernetes objects and its
// releases.
type Opener func(ctx context.Context, target routes.Target) (Source, Release, error)

// Open is the commands' Opener: kubectl (OpenKubectl), and the registry and GitHub (NewRelease).
func Open(ctx context.Context, target routes.Target) (Source, Release, error) {
	src, err := OpenKubectl(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	return src, NewRelease(), nil
}

// timeout bounds a command's reads.
const timeout = 5 * time.Minute

// Command runs `envoy-infra <name>`, barrier-read or step-read, on args, the words after the name,
// reading the stack through what open opens, and returns its exit code.
func Command(ctx context.Context, name string, args []string, stdout, stderr io.Writer, open Opener) int {
	read := Read
	if name == "step-read" {
		read = StepRead
	}
	fs := flag.NewFlagSet("envoy-infra "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var in Inputs
	var target routes.Target
	fs.StringVar(&in.Namespace, "namespace", "", "the hub's namespace")
	fs.StringVar(&in.HubStatefulSet, "statefulset", "", "the hub's StatefulSet")
	fs.StringVar(&in.HubConfigMap, "configmap", "", "the hub's ConfigMap that holds auth.conf")
	fs.StringVar(&in.AuthDeployment, "auth-deployment", "", "the auth service's Deployment, <namespace>/<name>")
	fs.StringVar(&in.AuthFloor, "auth-floor", "", "the full commit of main the auth service must run, or a later one")
	fs.StringVar(&target.Context, "context", "", "the kubeconfig context")
	fs.StringVar(&target.Kubectl, "kubectl", "kubectl", "the kubectl to run")
	required := []string{"namespace", "statefulset", "configmap", "auth-deployment", "auth-floor"}
	if name == "barrier-read" {
		fs.BoolVar(&in.RoleLeaseKeys, "role-lease-keys", false, "hold every static user to the role-lease keys too")
	}
	if name == "step-read" {
		fs.StringVar(&in.RenderRelease, "render-release", "", "the version of the envoy-infra plugin the step's apply runs")
		fs.StringVar(&in.ExpectedRender, "expected-render", "", "the file that holds the auth.conf the step's apply writes")
		required = append(required, "render-release", "expected-render")
	}
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "envoy-infra %s: %s\n", name, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		// The flag package's message quotes the word or value it refused; this one does not.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if fs.NArg() > 0 {
		return usage(fmt.Sprintf("it takes no words after its flags, and was given %d", fs.NArg()))
	}
	for _, required := range required {
		if fs.Lookup(required).Value.String() == "" {
			return usage("--" + required + " is required")
		}
	}
	if namespace, deployment, ok := strings.Cut(in.AuthDeployment, "/"); !ok || namespace == "" || deployment == "" || strings.Contains(deployment, "/") {
		return usage("--auth-deployment is <namespace>/<name>")
	}
	target.Namespace, target.StatefulSet = in.Namespace, in.HubStatefulSet
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	src, rel, err := open(ctx, target)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra %s: refused: %v\n", name, err)
		return 1
	}
	result, err := read(ctx, src, rel, in)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-infra %s: refused: %v\n", name, err)
		return 1
	}
	report := passed + "\n"
	if result == PrerequisitesOnlyWithRoleLeaseKeys {
		report += "Every static user refuses the role-lease keys " + strings.Join(natsgrant.RoleLeaseKeys(), ", ") + ".\n"
	}
	if _, err := fmt.Fprint(stdout, report); err != nil {
		fmt.Fprintf(stderr, "envoy-infra %s: the prerequisites passed, and the result could not be printed: %v\n", name, err)
		return 1
	}
	return 0
}
