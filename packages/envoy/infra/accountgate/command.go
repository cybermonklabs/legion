package accountgate

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/flagerr"
)

const (
	command      = "accounts-compare"
	linePrefix   = "envoy-infra " + command + ": "
	resultPrefix = command + "-digest: "
	compareBound = 5 * time.Minute
	monitorPort  = 8222
)

var resultForm = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(resultPrefix) + `([0-9a-f]{64})$`)

const usageText = `usage: envoy-infra ` + command + ` --namespace <ns> --statefulset <name> --service <name> [--stores <file>] [--monitor-port <port>] [--timeout <duration>]
  Compares the accounts that each server of a clustered hub runs with those that the hub's file declares,
  and looks for a reader that delivers to a subject that a store of its account takes. --stores gives it the
  stores that a deploy makes, as "` + storesList + `"
  of that deploy's release prints them.
  It runs in a pod of the hub's cluster, whose ServiceAccount needs get on the StatefulSet, on the ConfigMaps
  of the volume that holds the file and on the Endpoints of the Service, and whose pod may reach the servers' monitoring
  port. It signs in nowhere and writes nothing.
  Exit 0 when every server runs exactly these accounts and no store takes what a reader delivers, 1 when one
  of these does not hold, when a server runs that the StatefulSet does not declare, or when the comparison
  cannot be made before --timeout, and 2 for a wrong command line. The output names servers, accounts, stores
  and kinds of difference, and counts readers. It names no reader and no subject. On exit 0 its last
  line is "` + resultPrefix + `" and the digest of the accounts.
`

// Opener opens the cluster that holds the hub.
type Opener func() (kubernetes.Interface, error)

// Command is envoy-infra accounts-compare. Gate starts it in a Job and reads its output.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, open Opener) int {
	flags := flag.NewFlagSet("envoy-infra "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var hub Hub
	flags.StringVar(&hub.Namespace, "namespace", "", "the hub's namespace")
	flags.StringVar(&hub.StatefulSet, "statefulset", "", "the hub's StatefulSet")
	flags.StringVar(&hub.Service, "service", "", "a Service that selects the hub's pods")
	list := flags.String(storesFlag, "", "a file that lists the stores that the deploy makes")
	port := flags.Int("monitor-port", monitorPort, "the servers' monitoring port")
	bound := flags.Duration("timeout", compareBound, "how long to wait for each server to run the hub's file")
	usage := func(problem string) int {
		write(stderr, problem)
		_, _ = io.WriteString(stderr, usageText)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		if name := flagerr.Malformed(flags, err); name != "" {
			return usage("--" + name + " has a value of another form")
		}
		return usage("a flag that it does not take, or one without a value")
	}
	switch {
	case flags.NArg() > 0:
		return usage("it takes no words beside its flags")
	case hub.Namespace == "" || hub.StatefulSet == "" || hub.Service == "":
		return usage("--namespace, --statefulset and --service are required")
	case *port < 1 || *port > 65535:
		return usage("--monitor-port is a port, 1 to 65535")
	case *bound <= 0:
		return usage("--timeout is more than 0")
	}
	stores, err := storesAfterDeploy(*list)
	if err != nil {
		write(stderr, err.Error())
		return 1
	}
	client, err := open()
	if err != nil {
		write(stderr, err.Error())
		return 1
	}
	bounded, cancel := context.WithTimeout(ctx, *bound)
	defer cancel()
	digest, err := hub.compare(bounded, client, *port, stores)
	if err != nil {
		write(stderr, err.Error())
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%severy server runs exactly the accounts of the hub's file, and no store takes what a reader delivers\n%s%s\n", linePrefix, resultPrefix, digest); err != nil {
		write(stderr, "could not print the result")
		return 1
	}
	return 0
}

func write(out io.Writer, text string) {
	for line := range strings.Lines(text) {
		_, _ = fmt.Fprintln(out, linePrefix+strings.TrimSuffix(line, "\n"))
	}
}

func resultOf(output string) (digest, findings string) {
	if result := resultForm.FindStringSubmatch(output); result != nil {
		return result[1], ""
	}
	var lines []string
	for line := range strings.Lines(output) {
		if finding, ok := strings.CutPrefix(line, linePrefix); ok {
			lines = append(lines, strings.TrimSuffix(finding, "\n"))
		}
	}
	return "", strings.Join(lines, "\n")
}
