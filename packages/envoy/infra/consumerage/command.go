// Package consumerage runs `envoy-infra consumer-age`, which serves, for each durable it is given,
// the age of the oldest message the durable has not acknowledged as a Prometheus gauge.
package consumerage

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natscred"
)

const usageText = `usage: envoy-infra consumer-age --servers <urls> (--token-file <path> | --seed-file <path>)
           --consumer <stream>/<durable> [--consumer <stream>/<durable>]... [--listen <address>]
  Serves /metrics on --listen. Each scrape reads each durable's acknowledgement floor and filters,
    and the first message the stream stores above the floor on each filter, and serves:
    envoy_consumer_oldest_unacked_age_seconds{stream,consumer}, the scrape's time less the time
      the stream stored the oldest message the durable has not acknowledged, 0 when it has
      acknowledged every message it takes, and no sample after a failed read;
    envoy_consumer_age_read_ok{stream,consumer}, 1 after a read that succeeded and 0 after one
      that was refused or failed.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the consumer-age service's token for the auth service, read again at each
    connect. --seed-file instead holds a static user's nkey seed. Exactly one is required.
  --consumer names one durable as <stream>/<durable>, each a name of letters, digits, - and _;
    give it once for each durable.
  --listen defaults to :9464.
  --help prints this help.
  Exit codes: 0 stopped by a signal; 1 a seed it cannot read or an address it cannot serve on;
    2 usage.
`

// inbox is the prefix of the probe's reply subjects: its grant subscribes this prefix alone.
const inbox = "_INBOX_consumer_age"

// readBound bounds the reads of one durable at a scrape, so a scrape of the two ClickHouse durables
// answers inside the 10 s a Prometheus scrape waits by default.
const readBound = 5 * time.Second

const (
	ageMetric    = "envoy_consumer_oldest_unacked_age_seconds"
	readOKMetric = "envoy_consumer_age_read_ok"
)

// Command runs `envoy-infra consumer-age` with args, the words after "consumer-age", until ctx
// ends, and returns its exit code. now is the clock each age is read against.
func Command(ctx context.Context, args []string, stderr io.Writer, now func() time.Time) int {
	const program = "envoy-infra consumer-age"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the consumer-age service's token file")
	seedFile := flags.String("seed-file", "", "a static user's nkey seed file")
	listen := flags.String("listen", ":9464", "the address /metrics is served on")
	var named consumerFlag
	flags.Var(&named, "consumer", "a durable, as <stream>/<durable>")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		// flag's own error quotes rejected words and values, which may hold a credential.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if (*tokenFile == "") == (*seedFile == "") {
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	consumers, problem := named.consumers()
	if problem != "" {
		return usage(problem)
	}

	log := &logger{w: stderr, program: program}
	conn, err := connect(ctx, *servers, *tokenFile, *seedFile, log)
	if err != nil {
		log.printf("connect: %v", err)
		return 1
	}
	defer conn.Close()
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.printf("--listen: %v", err)
		return 1
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", &probe{conn: conn, consumers: consumers, now: now, log: log})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	log.printf("serving /metrics on %s", listener.Addr())
	select {
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 2*readBound)
		defer cancel()
		if err := server.Shutdown(stop); err != nil {
			log.printf("stop serving: %v", err)
		}
		return 0
	case err := <-served:
		log.printf("serve: %v", err)
		return 1
	}
}

// consumerFlag collects each --consumer as given; consumers checks them once parsing is done, so a
// value that is no durable's name is refused without being echoed: a seed may have been pasted
// there.
type consumerFlag []string

func (f *consumerFlag) String() string { return strings.Join(*f, ",") }

func (f *consumerFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

// consumers parses each --consumer, and names the problem when one is no durable's name, one is
// given twice, or none is given.
func (f consumerFlag) consumers() ([]Consumer, string) {
	if len(f) == 0 {
		return nil, "at least one --consumer is required"
	}
	consumers := make([]Consumer, 0, len(f))
	for _, value := range f {
		stream, durable, found := strings.Cut(value, "/")
		if !found || !natsName(stream) || !natsName(durable) {
			return nil, "--consumer takes <stream>/<durable>, each a name of letters, digits, - and _"
		}
		consumer := Consumer{Stream: stream, Durable: durable}
		for _, earlier := range consumers {
			if earlier == consumer {
				return nil, "--consumer names one durable twice"
			}
		}
		consumers = append(consumers, consumer)
	}
	return consumers, ""
}

// natsName reports whether s may name a stream or durable here. Each name is written unescaped
// into a JetStream API subject token and into a label value of the text format, so it takes
// letters, digits, - and _ alone, within nats-server's 255-byte limit on a name.
func natsName(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// connect dials the hub, retrying for as long as the probe runs: a probe that cannot reach the hub
// serves read_ok 0, which the alert on it reads, rather than exiting. A token file is read again at
// each connect and kept fresh by natscred's Keeper. Seed file errors name the flag and the system's
// reason, never the path: a pasted seed may have been given where the path belongs.
func connect(ctx context.Context, servers, tokenFile, seedFile string, log *logger) (*nats.Conn, error) {
	options := []nats.Option{
		nats.Name("envoy-infra-consumer-age"),
		nats.CustomInboxPrefix(inbox),
		nats.Timeout(10 * time.Second),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if err != nil {
				log.printf("disconnected: %v", err)
			}
		}),
		nats.ReconnectHandler(func(*nats.Conn) { log.printf("reconnected") }),
	}
	var keeper natscred.Keeper
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		var credential nats.Option
		credential, keeper = natscred.Service(natscred.ServiceFile(tokenFile, "--token-file"))
		options = append(options, credential)
	}
	conn, err := nats.Connect(servers, options...)
	if err != nil {
		return nil, err
	}
	if keeper != nil {
		go keeper.Keep(ctx, conn)
	}
	return conn, nil
}

// probe answers each scrape with a fresh read of every durable.
type probe struct {
	conn      *nats.Conn
	consumers []Consumer
	now       func() time.Time
	log       *logger

	// mu holds one scrape's reads at a time. bus.RequestConfirmedOnConn judges each publish by the
	// connection's last error, so a refusal of one read would fail another made beside it.
	mu sync.Mutex
}

// reading is one durable's answer at a scrape: its age, when ok.
type reading struct {
	consumer Consumer
	age      time.Duration
	ok       bool
}

// read reads each durable in turn, each within readBound and ctx.
func (p *probe) read(ctx context.Context) []reading {
	p.mu.Lock()
	defer p.mu.Unlock()
	readings := make([]reading, len(p.consumers))
	for i, consumer := range p.consumers {
		readings[i].consumer = consumer
		readCtx, cancel := context.WithTimeout(ctx, readBound)
		stored, found, err := oldestUnacked(readCtx, p.conn, consumer)
		cancel()
		if err != nil {
			p.log.printf("%v", err)
			continue
		}
		readings[i].ok = true
		if found {
			readings[i].age = p.now().Sub(stored)
		}
	}
	return readings
}

// ServeHTTP serves both gauges of one read: the text is written whole after the reads, so a sample
// of each gauge comes from the same read of its durable.
func (p *probe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	readings := p.read(r.Context())
	var text bytes.Buffer
	text.WriteString("# HELP " + ageMetric + " Seconds since the stream stored the oldest message the durable has not acknowledged; 0 when it has acknowledged every message it takes, and no sample after a failed read.\n")
	text.WriteString("# TYPE " + ageMetric + " gauge\n")
	for _, reading := range readings {
		if reading.ok {
			writeSample(&text, ageMetric, reading.consumer, strconv.FormatFloat(reading.age.Seconds(), 'g', -1, 64))
		}
	}
	text.WriteString("# HELP " + readOKMetric + " 1 when this scrape read the durable, 0 when the read was refused or failed.\n")
	text.WriteString("# TYPE " + readOKMetric + " gauge\n")
	for _, reading := range readings {
		value := "0"
		if reading.ok {
			value = "1"
		}
		writeSample(&text, readOKMetric, reading.consumer, value)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(text.Bytes())
}

// writeSample writes one sample line. The names need no escape (natsName).
func writeSample(text *bytes.Buffer, metric string, consumer Consumer, value string) {
	text.WriteString(metric + `{stream="` + consumer.Stream + `",consumer="` + consumer.Durable + `"} ` + value + "\n")
}

// logger writes whole lines, each stamped with the wall time, from the scrapes and from nats.go's
// callbacks, which run on goroutines of their own.
type logger struct {
	mu      sync.Mutex
	w       io.Writer
	program string
}

func (l *logger) printf(format string, args ...any) {
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + l.program + ": " + fmt.Sprintf(format, args...) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = io.WriteString(l.w, line)
}
