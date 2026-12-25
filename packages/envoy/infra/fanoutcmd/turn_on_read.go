package fanoutcmd

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strings"

	"github.com/nats-io/nats.go"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	container "google.golang.org/api/container/v1"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

const turnOnReadUsage = `usage: envoy-infra fanout marks turn-on-read --nats-url <url> --nats-creds <path>
    --applied-commit <sha> --owner-serves <commit>:<path> --owner-serves-label <commit>:<key>
    --hub-release <commit>:<release> --stack <commit>:<project_id>/<cluster>/<namespace>
    --host-users <commit>:<users> --mark-owners <commit>:<owners>
    --marks-on-object <commit>:gs://<bucket>/<name> --population <commit>:<path>
  turn-on-read reads whether the stack may turn marks on, and writes nothing: the mark stores'
    settings and room, each partition's end-reader durable, ENVOY_NOTIFICATIONS' capture of the
    mark families, fan-out's series and the other services' readiness from Managed Prometheus, the
    alert policies, their severity, their condition against the rules this binary was built with
    and their channels, the stack's host users, each owner's declaration of the rules it serves on
    the cluster its entry names (reached through GKE alone), fan-out's Deployment's
    ENVOY_MARKS_ON_OBJECT and ENVOY_FANOUT_OWNER_LANES, the marks-on object, and, where the object
    reads absent, the planted keys a first turn-on refuses.
  --nats-url        the NATS servers, comma-separated
  --nats-creds      the NATS credential file of the read's user
  --applied-commit  the applied commit, 40 lower-case hexadecimal digits
  Each other input is <commit>:<value>, its commit the applied commit:
  --owner-serves    the stack's owner-serves file: {"controller": {"state": "on" or "off",
                    "project", "location", "cluster", "namespace", "deployment"}}
  --owner-serves-label
                    the key of the label on an owner's Deployment that declares the rules it
                    serves, a Kubernetes label key
  --hub-release     the hub's release, from which the scrape jobs follow: <release>-fanout,
                    <release>-roles and <release>-listener; fan-out's Deployment is
                    <release>-fanout
  --stack           the stack's project_id, cluster and namespace, the labels its series carry,
                    each a DNS label
  --host-users      the broker stack's rendered host users, comma-separated, none to pass
  --mark-owners     the owners whose accounts import notifications.envoy.mark.owner.<owner>.*,
                    comma-separated
  --marks-on-object the stack's marks-on object
  --population      a file {"live": L, "starts_per_minute": S}; S is rounded up to a whole start
  It prints one JSON report on stdout: applied_commit, owners (the owners whose state is on, by
    key), checks (each name, result pass or fail, and detail), and marks_on_object (name, the
    --marks-on-object value as given, and state absent, present or unreadable). An input at
    another commit, or whose file does not decode, is a failed check named for its flag.
  Google reads use Application Default Credentials and its project; fan-out's Deployment is read
    in the read's own namespace through the in-cluster service account. Each request has 30
    seconds.
  --help prints this help.
  Exit codes: 0 every check passed; 1 a check failed, or the read could not run; 2 usage, a
    malformed input, a missing file or no credential, before any read.
`

// releasePattern is a hub release's name: a DNS label short enough that <release>-listener, the
// longest name the read derives, stays a DNS label of at most 63 bytes.
var releasePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,52}[a-z0-9])?$`)

// stackPartPattern is each part of --stack: a DNS label, the form GKE, Kubernetes and Google
// project ids each keep within.
var stackPartPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// parseStack reads value, <project_id>/<cluster>/<namespace>, each part a DNS label.
func parseStack(value string) (turnon.Stack, bool) {
	parts := strings.Split(value, "/")
	if len(parts) != 3 {
		return turnon.Stack{}, false
	}
	for _, part := range parts {
		if !stackPartPattern.MatchString(part) {
			return turnon.Stack{}, false
		}
	}
	return turnon.Stack{ProjectID: parts[0], Cluster: parts[1], Namespace: parts[2]}, true
}

// ErrAnotherCommit is wrapped by ParseCommittedInput's error for an input at a commit other than the
// applied one.
var ErrAnotherCommit = errors.New("the input is at another commit than the applied one")

// errNotStarted is wrapped by buildSources' error where the read cannot start: no credential, or no
// in-cluster configuration.
var errNotStarted = errors.New("the read cannot start")

var (
	commitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ownerTokenPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
)

// ParseCommittedInput splits raw, the value of flag, at its first colon into a commit and a value.
// A value with no commit and a commit that is not 40 lower-case hexadecimal digits are malformed; a
// commit other than applied is ErrAnotherCommit, returned beside the value.
func ParseCommittedInput(flag, raw, applied string) (string, error) {
	commit, value, ok := strings.Cut(raw, ":")
	switch {
	case !ok || commit == "":
		return "", fmt.Errorf("%s %q: want <commit>:<value>", flag, raw)
	case !commitPattern.MatchString(commit):
		return "", fmt.Errorf("%s: its commit %q is not 40 lower-case hexadecimal digits", flag, commit)
	case commit != applied:
		return value, fmt.Errorf("%s is given at commit %s, not the applied commit %s: %w", flag, commit, applied, ErrAnotherCommit)
	}
	return value, nil
}

// maxStartsPerMinute bounds S, far above any stack's starts, so the sizing functions' products stay
// within a uint64.
const maxStartsPerMinute = 1 << 32

// DecodePopulation reads a --population file, {"live": L, "starts_per_minute": S}: L a whole number,
// S a number of at least 0, which it rounds up to a whole start a minute, as the sizing functions
// take it. It refuses a file without both figures, with another field, or with anything after its
// one object.
func DecodePopulation(raw []byte) (turnon.Population, error) {
	var file struct {
		Live   *uint64  `json:"live"`
		Starts *float64 `json:"starts_per_minute"`
	}
	if err := decodeOne(raw, &file); err != nil {
		return turnon.Population{}, err
	}
	switch {
	case file.Live == nil:
		return turnon.Population{}, errors.New("the population file has no live figure")
	case file.Starts == nil:
		return turnon.Population{}, errors.New("the population file has no starts_per_minute figure")
	case *file.Starts < 0 || *file.Starts > maxStartsPerMinute:
		return turnon.Population{}, fmt.Errorf("the population file's starts_per_minute %v is not from 0 to %d", *file.Starts, maxStartsPerMinute)
	}
	return turnon.Population{Live: *file.Live, StartsPerMinute: uint64(math.Ceil(*file.Starts))}, nil
}

// DecodeOwnerServes reads a stack's owner-serves file, whose one form names the controller with its
// state, on or off, and its project, location, cluster, namespace and Deployment. It refuses a field
// missing or empty, a field or entry it does not know, a Legion daemon among them, another state,
// and anything after the file's one object.
func DecodeOwnerServes(raw []byte) (turnon.Owners, error) {
	type entry struct {
		State      *string `json:"state"`
		Project    *string `json:"project"`
		Location   *string `json:"location"`
		Cluster    *string `json:"cluster"`
		Namespace  *string `json:"namespace"`
		Deployment *string `json:"deployment"`
	}
	var file struct {
		Controller *entry `json:"controller"`
	}
	if err := decodeOne(raw, &file); err != nil {
		return nil, err
	}
	c := file.Controller
	if c == nil {
		return nil, errors.New("the owner-serves file names no controller")
	}
	for _, field := range []struct {
		name  string
		value *string
	}{{"state", c.State}, {"project", c.Project}, {"location", c.Location}, {"cluster", c.Cluster}, {"namespace", c.Namespace}, {"deployment", c.Deployment}} {
		if field.value == nil || *field.value == "" {
			return nil, fmt.Errorf("the owner-serves file's controller has no %s", field.name)
		}
	}
	if *c.State != "on" && *c.State != "off" {
		return nil, fmt.Errorf("the owner-serves file's controller has the state %q, want on or off", *c.State)
	}
	owner := turnon.Owner{Key: "controller", Project: *c.Project, Location: *c.Location, Cluster: *c.Cluster, Namespace: *c.Namespace, Deployment: *c.Deployment}
	return turnon.Owners{{Owner: owner, On: *c.State == "on"}}, nil
}

// decodeOne decodes raw, one JSON object with no field v does not have and nothing after it, into v.
func decodeOne(raw []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("the file holds more than one JSON value")
	}
	return nil
}

// inClusterConfig is the read's own cluster as its service account reaches it: the API server's
// endpoint and CA, the account's token and the namespace the read runs in, Envoy's.
type inClusterConfig struct {
	endpoint  string
	ca        *x509.CertPool
	tokens    oauth2.TokenSource
	namespace string
}

// turnOnAPIs are what the read reaches: the Google credential with its project, each Google API's
// endpoint ("" for its own), the in-cluster configuration and the NATS reads.
type turnOnAPIs struct {
	credential         func(context.Context) (oauth2.TokenSource, string, error)
	gkeEndpoint        string
	monitoringEndpoint string
	prometheusEndpoint string
	storageEndpoint    string
	inCluster          func() (inClusterConfig, error)
	stores             func(urls []string, creds string) (turnon.StoreReader, func(), error)
}

func turnOnReadCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return turnOnRead(ctx, args, stdout, stderr, productionAPIs())
}

func productionAPIs() turnOnAPIs {
	return turnOnAPIs{credential: googleCredential, inCluster: readInCluster, stores: connectStores}
}

// googleCredential is the Job's Application Default Credentials and their project.
func googleCredential(ctx context.Context) (oauth2.TokenSource, string, error) {
	credentials, err := google.FindDefaultCredentials(ctx, container.CloudPlatformScope)
	if err != nil {
		return nil, "", err
	}
	return credentials.TokenSource, credentials.ProjectID, nil
}

// connectStores connects to urls as the user creds names, with no subject discovery, since the read
// asks only the stream reads its grant gives.
func connectStores(urls []string, creds string) (turnon.StoreReader, func(), error) {
	client, err := bus.Connect(urls, bus.WithName("envoy-infra fanout marks turn-on-read"), bus.WithCredential(nats.UserCredentials(creds), nil), bus.WithoutStreamSubjects(), bus.WithRemoteNATSAuthorization(true))
	if err != nil {
		return nil, nil, err
	}
	return turnon.BusStores(client), client.Close, nil
}

// turnOnSettings are the inputs buildSources opens the readers with.
type turnOnSettings struct {
	natsURLs []string
	creds    string
	object   string
	release  string
	stack    turnon.Stack
}

// buildSources opens the read's readers on apis.
func buildSources(ctx context.Context, apis turnOnAPIs, s turnOnSettings) (turnon.Sources, func(), error) {
	tokens, project, cluster, err := startGoogle(ctx, apis)
	if err != nil {
		return turnon.Sources{}, nil, err
	}
	policies, err := newPolicyReader(ctx, apis.monitoringEndpoint, tokens, project)
	if err != nil {
		return turnon.Sources{}, nil, err
	}
	objectOptions := []option.ClientOption{option.WithTokenSource(tokens)}
	if apis.storageEndpoint != "" {
		objectOptions = append(objectOptions, option.WithEndpoint(apis.storageEndpoint))
	}
	object, err := marksobject.New(s.object, objectOptions...)
	if err != nil {
		return turnon.Sources{}, nil, err
	}
	stores, closeStores, err := apis.stores(s.natsURLs, s.creds)
	if err != nil {
		_ = object.Close()
		return turnon.Sources{}, nil, fmt.Errorf("connect to NATS: %w", err)
	}
	src := turnon.Sources{
		NATS:        stores,
		MarksObject: object,
		Series:      newSeriesReader(apis.prometheusEndpoint, project, s.stack, tokens),
		Policies:    policies,
		Owners:      gkeOwners{gkeEndpoint: apis.gkeEndpoint, tokens: tokens},
		Deployment:  fanoutDeployment{kube: newKubeAPI(cluster.endpoint, cluster.ca, cluster.tokens), namespace: cluster.namespace, name: turnon.FanoutJob(s.release)},
	}
	return src, func() { closeStores(); _ = object.Close() }, nil
}

// startGoogle is the Google credential, which must give an access token, its project and the
// in-cluster configuration, each a failure errNotStarted.
func startGoogle(ctx context.Context, apis turnOnAPIs) (oauth2.TokenSource, string, inClusterConfig, error) {
	tokens, project, err := apis.credential(ctx)
	if err == nil {
		_, err = tokens.Token()
	}
	if err != nil {
		return nil, "", inClusterConfig{}, fmt.Errorf("%w: no Google credential: %w", errNotStarted, err)
	}
	if project == "" {
		return nil, "", inClusterConfig{}, fmt.Errorf("%w: the Google credential names no project", errNotStarted)
	}
	cluster, err := apis.inCluster()
	if err != nil {
		return nil, "", inClusterConfig{}, fmt.Errorf("%w: no in-cluster configuration: %w", errNotStarted, err)
	}
	return tokens, project, cluster, nil
}

func turnOnRead(ctx context.Context, args []string, stdout, stderr io.Writer, apis turnOnAPIs) int {
	const program = "envoy-infra fanout marks turn-on-read"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	natsURL := flags.String("nats-url", "", "")
	creds := flags.String("nats-creds", "", "")
	applied := flags.String("applied-commit", "", "")
	inputs := []string{"owner-serves", "owner-serves-label", "hub-release", "stack", "host-users", "mark-owners", "marks-on-object", "population"}
	committed := map[string]*string{}
	for _, name := range inputs {
		committed[name] = flags.String(name, "", "")
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, program+": "+format+"\n", a...)
		fmt.Fprint(stderr, turnOnReadUsage)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, turnOnReadUsage)
			return 0
		}
		return usage("%v", err)
	}
	if flags.NArg() != 0 {
		return usage("it takes no argument but its flags, and was given %q", flags.Args())
	}
	var missing []string
	flags.VisitAll(func(f *flag.Flag) {
		if f.Value.String() == "" {
			missing = append(missing, "--"+f.Name)
		}
	})
	if len(missing) > 0 {
		return usage("missing %s", strings.Join(missing, ", "))
	}
	if !commitPattern.MatchString(*applied) {
		return usage("--applied-commit %q is not 40 lower-case hexadecimal digits", *applied)
	}
	in := turnon.Inputs{AppliedCommit: *applied}
	values := map[string]string{}
	refused := map[string]bool{}
	for _, name := range inputs {
		value, err := ParseCommittedInput("--"+name, *committed[name], *applied)
		switch {
		case errors.Is(err, ErrAnotherCommit):
			refused[name] = true
			in.Refused = append(in.Refused, turnon.Refusal{Name: strings.ReplaceAll(name, "-", "_"), Detail: err.Error()})
		case err != nil:
			return usage("%v", err)
		}
		values[name] = value
	}
	if _, err := os.Stat(*creds); err != nil {
		return usage("--nats-creds names no file that can be read: %v", err)
	}
	if setting, err := marksobject.ParseSetting(values["marks-on-object"]); err != nil || setting.None {
		return usage("--marks-on-object %q is not gs://<bucket>/<name>", values["marks-on-object"])
	}
	in.MarksOnObject = values["marks-on-object"]
	if !isLabelKey(values["owner-serves-label"]) {
		return usage("--owner-serves-label %q is not a Kubernetes label key", values["owner-serves-label"])
	}
	in.OwnerServesLabel = values["owner-serves-label"]
	if !releasePattern.MatchString(values["hub-release"]) {
		return usage("--hub-release %q is not a release name of 1 to 54 bytes of [a-z0-9-]", values["hub-release"])
	}
	in.HubRelease = values["hub-release"]
	stack, ok := parseStack(values["stack"])
	if !ok {
		return usage("--stack %q is not <project_id>/<cluster>/<namespace>, each a DNS label", values["stack"])
	}
	in.Stack = stack
	for _, owner := range splitList(values["mark-owners"]) {
		if !ownerTokenPattern.MatchString(owner) {
			return usage("--mark-owners holds %q, not an owner token of 1 to 64 bytes of [a-z0-9-]", owner)
		}
		in.MarkOwners = append(in.MarkOwners, owner)
	}
	in.HostUsers = splitList(values["host-users"])
	ownerServes, err := os.ReadFile(values["owner-serves"])
	if err != nil {
		return usage("--owner-serves names no file that can be read: %v", err)
	}
	population, err := os.ReadFile(values["population"])
	if err != nil {
		return usage("--population names no file that can be read: %v", err)
	}
	if !refused["owner-serves"] {
		if in.Owners, err = DecodeOwnerServes(ownerServes); err != nil {
			in.Refused = append(in.Refused, turnon.Refusal{Name: turnon.InputOwnerServes, Detail: values["owner-serves"] + ": " + err.Error()})
		}
	}
	if !refused["population"] {
		if in.Population, err = DecodePopulation(population); err != nil {
			in.Refused = append(in.Refused, turnon.Refusal{Name: turnon.InputPopulation, Detail: values["population"] + ": " + err.Error()})
		}
	}
	if in.Rules, err = alertrules.Parse(alerts.DeliveryRules); err != nil {
		fmt.Fprintf(stderr, "%s: the rules this binary was built with do not parse: %v\n", program, err)
		return 1
	}

	src, closeSources, err := buildSources(ctx, apis, turnOnSettings{natsURLs: splitList(*natsURL), creds: *creds, object: in.MarksOnObject, release: in.HubRelease, stack: in.Stack})
	if errors.Is(err, errNotStarted) {
		return usage("%v", err)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	defer closeSources()
	reading, err := turnon.Read(ctx, src, in)
	if err != nil {
		fmt.Fprintf(stderr, "%s: the read ended: %v\n", program, err)
		return 1
	}
	report := turnon.Judge(reading)
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(report); err != nil {
		fmt.Fprintf(stderr, "%s: could not print the report: %v\n", program, err)
		return 1
	}
	if !report.Passed() {
		return 1
	}
	return 0
}

// splitList is the comma-separated items of value, each trimmed, empty items left out.
func splitList(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}
