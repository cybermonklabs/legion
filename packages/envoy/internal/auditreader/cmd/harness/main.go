// Command harness runs two audit readers on a hub of three in-process servers, does writes of a
// stream as each identity that a deployment's hub knows, asks for streams that the hub lacks, stops and
// starts servers, and keeps each reader's lines beside its own steps. The README.md beside it says how
// to use it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader/audithub"
)

const usage = `usage: harness keys
       harness run --out <directory> [--services <entries>] [--outage 3m] [--after 3m] -- <the reader's arguments>
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := command(ctx, os.Args[1:], os.Stdout, auditreader.Deployed()); err != nil {
		fmt.Fprintf(os.Stderr, "harness: %v\n", err)
		os.Exit(1)
	}
}

const exampleServices = "dispatch/dispatch/*=system:serviceaccount:example:dispatch" +
	" webhook-listener/gke/*=system:serviceaccount:example:webhook-listener" +
	" listener/envoy-hub/*=system:serviceaccount:example:listener" +
	" audit-read/-/*=system:serviceaccount:example:audit-reader" +
	" audit-drill/-/*=system:serviceaccount:example:worker" +
	" audit-drill-control/-/*=system:serviceaccount:example:worker"

func command(ctx context.Context, args []string, stdout io.Writer, timing auditreader.Timing) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "keys":
		steps := &stepLog{out: stdout}
		steps.keys()
		return steps.err
	case "run":
		r, err := parseRun(args[1:])
		if err != nil {
			return err
		}
		r.timing = timing
		return r.do(ctx, stdout)
	default:
		return errors.New(usage)
	}
}

func parseRun(args []string) (*run, error) {
	flags := flag.NewFlagSet("harness run", flag.ContinueOnError)
	r := &run{limit: time.Minute}
	flags.StringVar(&r.out, "out", "", "the directory that takes a.jsonl, b.jsonl and steps.jsonl")
	services := flags.String("services", exampleServices, "the callout's entries, as BROKER_NATS_SERVICES lists them, one of each kind the harness connects as; an issuer name in an entry is left out")
	flags.DurationVar(&r.outage, "outage", 3*time.Minute, "how long all three servers are down")
	flags.DurationVar(&r.after, "after", 3*time.Minute, "how long the readers run on after the outage")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	if r.out == "" {
		return nil, errors.New("--out is required")
	}
	r.reader = flags.Args()
	var err error
	if r.services, err = parseServices(*services); err != nil {
		return nil, err
	}
	return r, nil
}

var staticUsers = []string{"gke", "dispatch", "envoy-hub"}

type stepLog struct {
	out   io.Writer
	steps []step
	err   error
}

type step struct {
	At   time.Time `json:"at"`
	Step string    `json:"step"`

	NATSServer   string   `json:"nats_server,omitempty"`
	Text         string   `json:"text,omitempty"`
	User         string   `json:"production_user,omitempty"`
	Key          string   `json:"key,omitempty"`
	Server       string   `json:"server,omitempty"`
	Instances    []string `json:"instances,omitempty"`
	Identity     string   `json:"identity,omitempty"`
	ClientName   string   `json:"client_name,omitempty"`
	Verb         string   `json:"verb,omitempty"`
	Request      string   `json:"request,omitempty"`
	Stream       string   `json:"stream,omitempty"`
	ClientServer string   `json:"client_server,omitempty"`
	Answer       string   `json:"answer,omitempty"`
	ErrorCode    int      `json:"error_code,omitempty"`
	Error        string   `json:"error,omitempty"`
}

func (s *stepLog) write(of step) {
	if of.At.IsZero() {
		of.At = time.Now()
	}
	of.At = of.At.UTC()
	s.steps = append(s.steps, of)
	if s.err == nil {
		s.err = json.NewEncoder(s.out).Encode(of)
	}
}

func (s *stepLog) keys() {
	for _, user := range staticUsers {
		s.write(step{Step: "key", User: user, Key: audithub.StaticPublic(user)})
	}
}
