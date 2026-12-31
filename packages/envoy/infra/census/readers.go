package census

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const readersUsage = `usage: envoy-infra census readers --server <name>=<monitoring URL> [--server <name>=<monitoring URL> ...]
  Names each JetStream consumer that delivers to a subject that a stream of its own account stores,
  now or only after a deploy of this release. It changes nothing and needs no credential.
  --server is one NATS server of the hub and the URL of its own monitoring port, such as
    n-0=http://n-0.nats:8222. Name every server, and never an address that several servers share.
  Prints each server that answered, then each consumer found, then the count.
  --help prints this help.
  Exit codes: 0 every server answered, whether or not a consumer was found; 1 a server did not
  answer or its answer leaves something out, and nothing is said of the consumers; 2 usage.
`

const (
	readersProgram     = "envoy-infra census readers"
	readersAnswerLimit = 30 * time.Second
	readersQuery       = "accounts=true&streams=true&consumers=true&direct-consumers=true&config=true"
)

type monitoredServer struct{ name, url string }

func readers(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(readersProgram, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var values []string
	flags.Func("server", "one server of the hub, as <name>=<monitoring URL>", func(value string) error {
		values = append(values, value)
		return nil
	})
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n%s", readersProgram, problem, readersUsage)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, readersUsage)
			return 0
		}
		return usage("a flag it does not take, or a flag with no value")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if len(values) == 0 {
		return usage("--server is required, once for each server of the hub")
	}
	servers := make([]monitoredServer, len(values))
	names := make([]string, len(values))
	for i, value := range values {
		server, ok := parseMonitoredServer(value)
		if !ok {
			return usage("--server takes <name>=<monitoring URL>, the URL as http://<host>:<port> with nothing after it")
		}
		servers[i], names[i] = server, server.name
	}

	found, err := natscensus.FindStoredReaders(names, askJetStreams(ctx, servers, stderr), storesAfterDeploy())
	if err != nil && !errors.Is(err, natscensus.ErrStoredReader) {
		fmt.Fprintf(stderr, "%s: the reading is not complete, so it says nothing of the consumers: %v\n", readersProgram, err)
		return 1
	}
	if _, err := io.WriteString(stdout, describeReaders(found)); err != nil {
		fmt.Fprintf(stderr, "%s: could not write stdout: %v\n", readersProgram, err)
		return 1
	}
	return 0
}

func parseMonitoredServer(value string) (monitoredServer, bool) {
	name, address, _ := strings.Cut(value, "=")
	at, err := url.Parse(address)
	if err != nil || name == "" || at.Scheme != "http" && at.Scheme != "https" || at.Hostname() == "" ||
		at.User != nil || at.Path != "" && at.Path != "/" || at.RawQuery != "" || at.Fragment != "" {
		return monitoredServer{}, false
	}
	return monitoredServer{name: name, url: at.Scheme + "://" + at.Host + "/jsz?" + readersQuery}, true
}

func askJetStreams(ctx context.Context, servers []monitoredServer, stderr io.Writer) []natscensus.JSZ {
	client := redirects.Refused(&http.Client{Timeout: readersAnswerLimit})
	data, errs := make([][]byte, len(servers)), make([]error, len(servers))
	var asks sync.WaitGroup
	for i, server := range servers {
		asks.Go(func() { data[i], errs[i] = server.jsz(ctx, client) })
	}
	asks.Wait()
	answers := make([]natscensus.JSZ, 0, len(servers))
	for i, server := range servers {
		if errs[i] != nil {
			fmt.Fprintf(stderr, "%s: %q did not answer: %v\n", readersProgram, server.name, errs[i])
			continue
		}
		answers = append(answers, natscensus.JSZ{Server: server.name, Data: data[i]})
	}
	return answers
}

func (s monitoredServer) jsz(ctx context.Context, client *http.Client) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", s.url, response.Status)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", s.url, err)
	}
	return data, nil
}

func storesAfterDeploy() []natscensus.Store {
	stores := []natscensus.Store{{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects()}}
	for _, store := range topology.Declared() {
		stores = append(stores, natscensus.Store{Name: store.Name(), Subjects: store.Config().Subjects})
	}
	return stores
}

func describeReaders(found natscensus.StoredReaders) string {
	var out strings.Builder
	for _, server := range found.Servers {
		fmt.Fprintf(&out, "answered: server %q, id %q\n", server.Name, server.ID)
	}
	later := 0
	for _, reader := range found.Readers {
		when, kind := "now", "consumer"
		if reader.AfterDeploy {
			when = "only after the deploy"
			later++
		}
		if reader.Direct {
			kind = "direct consumer"
		}
		fmt.Fprintf(&out, "found, %s: account %q, store %q takes %q, where the %s %q of stream %q delivers; seen on server %q\n",
			when, reader.Account, reader.Store, reader.DeliverSubject, kind, reader.Name, reader.Stream, reader.Server)
	}
	fmt.Fprintf(&out, "total: %d found, %d now and %d only after the deploy\n", len(found.Readers), len(found.Readers)-later, later)
	return out.String()
}
