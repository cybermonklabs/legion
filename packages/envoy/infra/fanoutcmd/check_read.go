package fanoutcmd

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	container "google.golang.org/api/container/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const checkReadUsage = `usage: envoy-infra fanout marks check-read --owner-serves-label <key> <project>/<location>/<cluster>/<namespace>/<deployment>
  check-read reads one owner's Deployment by the path the turn-on read takes, before an
    owner-serves file names it, in four steps:
    get_cluster     GKE's clusters.get of projects/<project>/locations/<location>/clusters/<cluster>;
                    passes on 200 with an endpoint and a CA certificate
    get_deployment  GET /apis/apps/v1/namespaces/<namespace>/deployments/<deployment> on that
                    endpoint, trusting that CA alone; passes on 200
    label           the Deployment's label under <key>, split on ".", holds restore-last-intent,
                    lane-reader and owner-lane; it makes no request
    other_refused   GET of the Deployment envoy-turn-on-check-absent in the same namespace;
                    passes only on 403 with a Kubernetes Status of reason Forbidden naming it
    get_deployment and other_refused are skipped when get_cluster fails, and label when
    get_deployment fails. It reads no file and no NATS, and writes nothing.
  It prints one JSON object on stdout: mode "check-read", target as given, ok, and steps, the
    four steps in that order, each with name and ok, http_status where the step got an HTTP
    answer, error (a text for people) where it got none, and skipped where it did not run.
    A malformed target or no credential prints ok false, error malformed_target or
    no_credential, and steps [].
  Credentials are Application Default Credentials; the Kubernetes requests carry the same
    credential's access token. No credential is none found, or one that gives no access token
    when asked before the first request. Each request has 30 seconds.
  --owner-serves-label <key>  the key of the label that names the owner-serves rules, a
    Kubernetes label key: an optional DNS subdomain prefix and "/", then a name of 1 to 63
    characters. It is required and has no default.
  --help prints this help.
  Exit codes: 0 every step passed; 1 a step failed, or the report could not be printed;
    2 usage (no --owner-serves-label, a key that is no label key, or not one target), a
    malformed target or no credential, before any read.
`

const (
	absentDeployment = "envoy-turn-on-check-absent"
	stepTimeout      = 30 * time.Second
)

var (
	labelKeyName   = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	labelKeyPrefix = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
)

var ownerServesRules = []string{"restore-last-intent", "lane-reader", "owner-lane"}

type checkReadAPIs struct {
	credential  func(context.Context) (oauth2.TokenSource, error)
	gkeEndpoint string
}

func checkReadCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return checkRead(ctx, args, stdout, stderr, checkReadAPIs{credential: applicationDefault})
}

func applicationDefault(ctx context.Context) (oauth2.TokenSource, error) {
	credentials, err := google.FindDefaultCredentials(ctx, container.CloudPlatformScope, "https://www.googleapis.com/auth/userinfo.email")
	if err != nil {
		return nil, err
	}
	return credentials.TokenSource, nil
}

func checkRead(ctx context.Context, args []string, stdout, stderr io.Writer, apis checkReadAPIs) int {
	const program = "envoy-infra fanout marks check-read"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	labelKey := flags.String("owner-serves-label", "", "")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, checkReadUsage)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, checkReadUsage)
			return 0
		}
		return usage("a flag it does not take, or --owner-serves-label with no value")
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "owner-serves-label" })
	if !given {
		return usage("--owner-serves-label is required; it has no default")
	}
	if !isLabelKey(*labelKey) {
		return usage(fmt.Sprintf("--owner-serves-label %q is not a Kubernetes label key", *labelKey))
	}
	if flags.NArg() != 1 {
		return usage("it takes one argument after its flag, the target")
	}
	target := flags.Arg(0)
	parts := strings.Split(target, "/")
	if len(parts) != 5 || slices.Contains(parts, "") {
		fmt.Fprintf(stderr, "%s: the target is <project>/<location>/<cluster>/<namespace>/<deployment>, five parts, none empty\n", program)
		return printReport(program, checkReadRefused(target, malformedTarget), stdout, stderr)
	}
	tokens, err := apis.credential(ctx)
	if err == nil {
		_, err = tokens.Token()
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: no Google credential: %v\n", program, err)
		return printReport(program, checkReadRefused(target, noCredential), stdout, stderr)
	}
	report, err := readOwner(ctx, apis.gkeEndpoint, tokens, *labelKey, target, parts)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	return printReport(program, report, stdout, stderr)
}

func readOwner(ctx context.Context, gkeEndpoint string, tokens oauth2.TokenSource, labelKey, target string, parts []string) (checkReadReport, error) {
	project, location, clusterName, namespace, name := parts[0], parts[1], parts[2], parts[3], parts[4]
	cluster, endpoint, ca := getCluster(ctx, gkeEndpoint, tokens, "projects/"+project+"/locations/"+location+"/clusters/"+clusterName)
	if !clusterPasses(cluster) {
		return checkReadDone(target, cluster, skipped{}, skipped{}, skipped{})
	}
	kube := newKubeAPI(endpoint, ca, tokens)
	deployment, owner := deploymentOutcome(kube.getDeployment(ctx, namespace, name))
	var label labelOutcome = skipped{}
	if deploymentPasses(deployment) {
		label = checked{ok: holdsOwnerServesRules(owner, labelKey)}
	}
	refused, absentBody := deploymentOutcome(kube.getDeployment(ctx, namespace, absentDeployment))
	if a, ok := refused.(answered); ok && a.status == http.StatusForbidden {
		refused = answered{status: a.status, probeForbidden: forbidsAbsentDeployment(absentBody)}
	}
	return checkReadDone(target, cluster, deployment, label, refused)
}

func getCluster(ctx context.Context, gkeEndpoint string, tokens oauth2.TokenSource, name string) (clusterOutcome, string, *x509.CertPool) {
	options := []option.ClientOption{option.WithTokenSource(tokens)}
	if gkeEndpoint != "" {
		options = append(options, option.WithEndpoint(gkeEndpoint))
	}
	service, err := container.NewService(ctx, options...)
	if err != nil {
		return noAnswer{err: err.Error()}, "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	cluster, err := service.Projects.Locations.Clusters.Get(name).Context(ctx).Do()
	var answer *googleapi.Error
	if errors.As(err, &answer) {
		return clusterAnswered{status: answer.Code}, "", nil
	}
	if err != nil {
		return noAnswer{err: err.Error()}, "", nil
	}
	ca := clusterCA(cluster.MasterAuth)
	return clusterAnswered{status: cluster.HTTPStatusCode, endpoint: cluster.Endpoint != "", ca: ca != nil}, cluster.Endpoint, ca
}

func clusterCA(auth *container.MasterAuth) *x509.CertPool {
	if auth == nil {
		return nil
	}
	certificate, err := base64.StdEncoding.DecodeString(auth.ClusterCaCertificate)
	if err != nil {
		return nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certificate) {
		return nil
	}
	return pool
}

func deploymentOutcome(status int, body []byte, err error) (stepOutcome, []byte) {
	if err != nil {
		return noAnswer{err: err.Error()}, nil
	}
	return answered{status: status}, body
}

func isLabelKey(key string) bool {
	name := key
	if prefix, rest, prefixed := strings.Cut(key, "/"); prefixed {
		if len(prefix) > 253 || !labelKeyPrefix.MatchString(prefix) {
			return false
		}
		name = rest
	}
	return labelKeyName.MatchString(name)
}

func holdsOwnerServesRules(body []byte, labelKey string) bool {
	var deployment struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if json.Unmarshal(body, &deployment) != nil {
		return false
	}
	names := strings.Split(deployment.Metadata.Labels[labelKey], ".")
	for _, rule := range ownerServesRules {
		if !slices.Contains(names, rule) {
			return false
		}
	}
	return true
}

func forbidsAbsentDeployment(body []byte) bool {
	var status struct {
		Kind    string `json:"kind"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
		Details *struct {
			Name string `json:"name"`
		} `json:"details"`
	}
	if json.Unmarshal(body, &status) != nil || status.Kind != "Status" || status.Reason != "Forbidden" {
		return false
	}
	if status.Details != nil && status.Details.Name != "" {
		return status.Details.Name == absentDeployment
	}
	return strings.Contains(status.Message, strconv.Quote(absentDeployment))
}

func printReport(program string, report checkReadReport, stdout, stderr io.Writer) int {
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(report); err != nil {
		fmt.Fprintf(stderr, "%s: could not print the report: %v\n", program, err)
		return 1
	}
	return report.exitCode()
}
