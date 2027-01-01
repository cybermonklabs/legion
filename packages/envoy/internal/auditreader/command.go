package auditreader

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

// Command is the envoy-audit-reader program: its lines go to Stdout, and its own log to Stderr.
// Listening, where it is set, is told the address that serves /readyz.
type Command struct {
	Stdout, Stderr io.Writer
	Timing         Timing
	Listening      func(address string)
}

const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
)

type arguments struct {
	servers   []string
	tokenFile string
	subject   string
	askInfo   bool
	replica   string
	listen    string
	makers    Makers
	digest    bool
}

var errFlags = errors.New("the flags could not be read")

type byteCount int

func (n *byteCount) Write(text []byte) (int, error) {
	*n += byteCount(len(text))
	return len(text), nil
}

func (c Command) parse(args []string) (arguments, error) {
	var given arguments
	flags := flag.NewFlagSet("envoy-audit-reader", flag.ContinueOnError)
	flags.SetOutput(c.Stderr)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma separated")
	flags.StringVar(&given.tokenFile, "service-token-file", "", "the file of the platform token the hub admits the reader by")
	flags.StringVar(&given.subject, "audit-subject", natsgrant.AuditSubject, "the subject the reader hears the audit events on; a wildcard takes those of several accounts")
	flags.BoolVar(&given.askInfo, "ask-account-info", false, "ask the hub for its account's JetStream usage every 30 seconds, so that a hub that nobody else asks publishes an audit event too")
	flags.StringVar(&given.replica, "replica", "", "the name each line gives this reader")
	flags.StringVar(&given.listen, "listen", ":8080", "the address that serves /readyz")
	flags.BoolVar(&given.digest, "digest", false, "print the digest of the set of makers and exit")
	var users []string
	flags.Func("maker", "an identity that may write a stream, as the hub names it in client.user; repeat it for each one", func(user string) error {
		users = append(users, user)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return arguments{}, err
		}
		return arguments{}, errFlags
	}
	var err error
	switch given.makers, err = NewMakers(users); {
	case err != nil:
		return arguments{}, fmt.Errorf("--maker: %w", err)
	case flags.NArg() > 0:
		return arguments{}, fmt.Errorf("the argument %q belongs to no flag", flags.Arg(0))
	case given.digest:
		return given, nil
	case *servers == "" || given.tokenFile == "" || given.replica == "":
		return arguments{}, errors.New("--servers, --service-token-file and --replica are required")
	case !subscribable(given.subject):
		return arguments{}, fmt.Errorf("--audit-subject %q is no subject that a client can subscribe to", given.subject)
	}
	var replicaSize byteCount
	if err := writeTo(&replicaSize, given.replica); err != nil {
		return arguments{}, fmt.Errorf("--replica cannot be encoded as JSON: %w", err)
	}
	if replicaSize-byteCount(len("\n")) > replicaBytes {
		return arguments{}, fmt.Errorf("--replica must fit within %d bytes of JSON", replicaBytes)
	}
	listed := strings.Split(*servers, ",")
	urls, position, why := natsurl.Check(listed)
	if why != "" {
		return arguments{}, fmt.Errorf("--servers: NATS server URL %d of %d cannot be read: %s", position, len(listed), why)
	}
	if len(urls) == 0 {
		return arguments{}, errors.New("--servers must name at least one server")
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil {
			return arguments{}, fmt.Errorf("--servers: NATS server URL %d of %d cannot be read", i+1, len(urls))
		}
		if parsed.Hostname() == "" {
			return arguments{}, fmt.Errorf("--servers: NATS server URL %d of %d must include a hostname", i+1, len(urls))
		}
		if parsed.User != nil {
			return arguments{}, fmt.Errorf("--servers: NATS server URL %d of %d must not include credentials", i+1, len(urls))
		}
	}
	given.servers = urls
	return given, nil
}

func subscribable(subject string) bool {
	tokens := strings.Split(subject, ".")
	return !strings.ContainsFunc(subject, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) &&
		!slices.Contains(tokens, "") && !slices.Contains(tokens[:len(tokens)-1], ">")
}

// Run runs the program with args until ctx ends, and answers its exit code.
func (c Command) Run(ctx context.Context, args []string) int {
	given, err := c.parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitDone
	case errors.Is(err, errFlags):
		return exitUsage
	case err != nil:
		_, _ = fmt.Fprintf(c.Stderr, "envoy-audit-reader: %v\n", err)
		return exitUsage
	case given.digest:
		if _, err := fmt.Fprintln(c.Stdout, given.makers.Digest()); err != nil {
			return exitFailed
		}
		return exitDone
	}
	log := slog.New(logging.NewCloudHandler(c.Stderr))
	listener, err := net.Listen("tcp", given.listen)
	if err != nil {
		log.Error("the audit reader could not listen", "error", err)
		return exitFailed
	}
	reader := New(Config{
		Servers: given.servers, Token: natscred.ServiceFile(given.tokenFile, "--service-token-file"), Subject: given.subject,
		AskAccountInfo: given.askInfo, Replica: given.replica, Makers: given.makers, Out: c.Stdout, Log: log, Timing: c.Timing,
	})
	server := &http.Server{Handler: readyz(reader), ReadHeaderTimeout: readyTimeout}
	defer func() { _ = server.Close() }()
	go func() { _ = server.Serve(listener) }()
	if c.Listening != nil {
		c.Listening(listener.Addr().String())
	}
	if err := reader.Run(ctx); err != nil {
		log.Error("the audit reader could not write a line", "error", err)
		return exitFailed
	}
	return exitDone
}

const readyTimeout = time.Second

func readyz(reader *Reader) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, request *http.Request) {
		ctx, cancel := context.WithTimeout(request.Context(), readyTimeout)
		defer cancel()
		if err := reader.Ready(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}
