package barrierread

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/infra/census"
)

const usageText = `usage: envoy-infra barrier-read --namespace <ns> --statefulset <name> --configmap <name> <census flags> [--deny <subject>]... [--rule <name>]... [--role-lease-keys]
       envoy-infra step-read --namespace <ns> --statefulset <name> --configmap <name> <census flags> [--deny <subject>]... [--rule <name>]... --render-release <version> --render-floor <commit> --expected-render <file>
       census flags: --kubeconfig <file> --census-namespace <ns> --broker-url <url> --credentials-file <file> --reader-service-account <email> --broker-audience <audience> [--hold-id <id>]
  barrier-read, just before an apply that captures a barrier subject: passes only when the auth.conf
    in the hub's ConfigMap declares a static user, and every one refuses both barrier subjects and
    both flow-control forms; on a stack with a callout, when a census that it starts shows every
    server that the hub's StatefulSet declares at the login level that promises those denies, or
    above, and, but in a hold that is held, no client left that a login service below that level may
    have signed in; and when the StatefulSet's status is current and every pod of it is running, on
    its update revision, whose pod template carries that auth.conf's deny digest. Its refusal of a
    pod of another revision names the remedy, a rollout restart of the hub's pods, which it never
    runs; its refusal of a template without that digest names an apply of the hub's render, which a
    restart does not replace. With --role-lease-keys, every static user must also refuse each
    role-lease key, and a pass names the keys it covered.
  step-read, first in each layout step's apply, on a stack with a callout: passes only when every
    server is at that level too, the release tag envoy-infra-v<version> of --render-release, the
    envoy-infra release that rendered --expected-render, names --render-floor or a later commit, and
    every user of --expected-render, the auth.conf the apply writes, refuses the same four subjects.
  --deny and --rule name a further deny or sign-in rule that the caller rests on, as a login level's
  record names it. --hold-id is the id of the caller's own writer hold, which must stand.
  Each command starts one census, which creates and deletes the Job nats-census-read, and reads the
  hub through the same --kubeconfig; step-read also reads GitHub through gh api. Exit 0 when its
  prerequisites passed, which proves no effective flow-control protection; 1 when it refuses, naming
  the cause; 2 on a usage error.
`

// Stack is what a command reads a stack through: the hub's Kubernetes objects, its releases, and the
// start of a census of the hub.
type Stack struct {
	Source  Source
	Release Release
	Census  func(ctx context.Context, request census.Request) (census.Result, error)
}

// Opener opens the stack whose cluster is the current context of kubeconfig, a kubeconfig file's text.
type Opener func(kubeconfig string) (Stack, error)

// Open is the commands' Opener: the Kubernetes API (OpenKubernetes), GitHub (NewRelease) and census.Start.
func Open(kubeconfig string) (Stack, error) {
	src, err := OpenKubernetes(kubeconfig)
	if err != nil {
		return Stack{}, err
	}
	return Stack{Source: src, Release: NewRelease(), Census: census.Start}, nil
}

type names []string

func (n *names) String() string { return strings.Join(*n, ", ") }

func (n *names) Set(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("an empty name")
	}
	*n = append(*n, name)
	return nil
}

// Command runs `envoy-infra <name>`, barrier-read or step-read, on args, the words after the name,
// reading the stack through what open opens, and returns its exit code.
func Command(ctx context.Context, name string, args []string, stdout, stderr io.Writer, open Opener) int {
	fs := flag.NewFlagSet("envoy-infra "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var in Inputs
	var request census.Request
	var kubeconfigFile, credentialsFile, readerServiceAccount, brokerAudience string
	fs.StringVar(&in.Namespace, "namespace", "", "the hub's namespace")
	fs.StringVar(&in.HubStatefulSet, "statefulset", "", "the hub's StatefulSet")
	fs.StringVar(&in.HubConfigMap, "configmap", "", "the hub's ConfigMap that holds auth.conf")
	fs.StringVar(&kubeconfigFile, "kubeconfig", "", "the kubeconfig file whose current context is the hub's cluster")
	fs.StringVar(&request.CensusNamespace, "census-namespace", "", "the census CronJob's namespace")
	fs.StringVar(&request.BrokerURL, "broker-url", "", "the broker API URL")
	fs.StringVar(&credentialsFile, "credentials-file", "", "the external-account credentials file")
	fs.StringVar(&readerServiceAccount, "reader-service-account", "", "the Google census reader service account")
	fs.StringVar(&brokerAudience, "broker-audience", "", "the broker ID token audience")
	fs.StringVar(&request.HoldID, "hold-id", "", "the id of the caller's own writer hold")
	fs.Var((*names)(&in.Denies), "deny", "a further deny the caller rests on, as a login level's record names it")
	fs.Var((*names)(&in.Rules), "rule", "a further sign-in rule the caller rests on, as a login level's record names it")
	required := []string{"namespace", "statefulset", "configmap", "kubeconfig", "census-namespace", "broker-url", "credentials-file", "reader-service-account", "broker-audience"}
	if name == "barrier-read" {
		fs.BoolVar(&in.RoleLeaseKeys, "role-lease-keys", false, "hold every static user to the role-lease keys too")
	}
	if name == "step-read" {
		fs.StringVar(&in.RenderRelease, "render-release", "", "the envoy-infra release that rendered --expected-render")
		fs.StringVar(&in.RenderFloor, "render-floor", "", "the full commit of main the render release must be at, or after")
		fs.StringVar(&in.ExpectedRender, "expected-render", "", "the file that holds the auth.conf the step's apply writes")
		required = append(required, "render-release", "render-floor", "expected-render")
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
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if fs.NArg() > 0 {
		return usage(fmt.Sprintf("it takes no words after its flags, and was given %d", fs.NArg()))
	}
	for _, required := range required {
		if strings.TrimSpace(fs.Lookup(required).Value.String()) == "" {
			return usage("--" + required + " is required")
		}
	}
	refused := func(err error) int {
		fmt.Fprintf(stderr, "envoy-infra %s: refused: %v\n", name, err)
		return 1
	}
	kubeconfig, err := os.ReadFile(kubeconfigFile)
	if err != nil {
		return refused(fmt.Errorf("the kubeconfig file cannot be read: %w", err))
	}
	request.Kubeconfig, request.HubNamespace, request.StatefulSetName = string(kubeconfig), in.Namespace, in.HubStatefulSet
	if request.Credential, err = census.GoogleReader(credentialsFile, readerServiceAccount, brokerAudience); err != nil {
		return refused(err)
	}
	ctx, cancel := context.WithTimeout(ctx, census.ReadTimeout)
	defer cancel()
	stack, err := open(request.Kubeconfig)
	if err != nil {
		return refused(err)
	}
	counted, err := stack.Census(ctx, request)
	if err != nil {
		return refused(fmt.Errorf("the census could not run: %w", err))
	}
	if counted.Reading == nil {
		return refused(fmt.Errorf("the census gives no reading: %s: %s", counted.NoReading.Code, counted.NoReading.Message))
	}
	var result Result
	if name == "step-read" {
		result, err = StepRead(ctx, stack.Source, stack.Release, *counted.Reading, in)
	} else {
		result, err = Read(ctx, stack.Source, *counted.Reading, in)
	}
	if err != nil {
		return refused(err)
	}
	if _, err := fmt.Fprint(stdout, result.String()); err != nil {
		fmt.Fprintf(stderr, "envoy-infra %s: the prerequisites passed, and the result could not be printed: %v\n", name, err)
		return 1
	}
	return 0
}
