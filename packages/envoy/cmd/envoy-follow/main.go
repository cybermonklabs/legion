// Command envoy-follow follows topics of Envoy for a program that runs beside it, and hands the program each message by
// a POST (package follow). envoy-follow --help has its arguments and settings.
//
// It exits 2 for arguments or settings that it refuses, 1 where it cannot go on, and 0 at SIGTERM or an interrupt.
//
// It never waits for whoever reads its output. A parent that does not read it would else hold up the messages and the
// end at SIGTERM. So a line is left out where a thousand lines wait, and the last ones have a second. Nor does a parent
// that closes its end of the output end the command.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-follow/follow"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	serversSetting = "NATS_URLS"

	usage = `usage: envoy-follow <topic> ... --to http://localhost:<port>/<path>

Follow topics of Envoy for the program that takes POSTs at that address on this machine.
The topics are the whole list: a topic that an earlier start named and this one does not is not followed any more.
Write a topic with * or > between quotes.

Each message comes as a POST with a JSON object, one after the other. An answer with a 2xx status says that the program
has handled it. After any other answer, or none, the same message comes again, and the ones behind it wait.

Settings, from the environment:
  ` + serversSetting + `                     the addresses of Envoy's message server, with commas between them
  ` + natscred.ServiceTokenFileEnvVar + `       in Kubernetes: the file of the pod's token for Envoy
  ` + natscred.ServiceGoogleAudienceEnvVar + `  in Google Cloud: the name for which Google signs the machine's token
`
)

func main() {
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := serviceboot.SignalContext(context.Background())
	stdout, stderr := newLines(os.Stdout, clock.Real()), newLines(os.Stderr, clock.Real())
	code := run(ctx, os.Args[1:], os.LookupEnv, stdout, stderr)
	stop()
	stdout.end()
	stderr.end()
	os.Exit(code)
}

func run(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	s, reader, err := settings(args, lookup)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, usage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "envoy-follow: %v\n\n%s", err, usage)
		return 2
	}
	s.SignIn, s.Out, s.Clock = byToken(reader), stdout, clock.Real()
	s.Log = slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if err := follow.Run(ctx, s); err != nil {
		fmt.Fprintf(stderr, "envoy-follow: %v\n", err)
		return 1
	}
	return 0
}

func settings(args []string, lookup func(string) (string, bool)) (s follow.Settings, reader natscred.TokenReader, err error) {
	flags := flag.NewFlagSet("envoy-follow", flag.ContinueOnError)
	flags.SetOutput(new(bytes.Buffer))
	flags.StringVar(&s.To, "to", "", "")
	for {
		if err := flags.Parse(args); err != nil {
			return s, nil, err
		}
		if flags.NArg() == 0 {
			break
		}
		s.Topics, args = append(s.Topics, flags.Arg(0)), flags.Args()[1:]
	}
	if len(s.Topics) == 0 {
		return s, nil, errors.New("name at least one topic")
	}
	if err := follow.CheckTopics(s.Topics); err != nil {
		return s, nil, err
	}
	if s.To == "" {
		return s, nil, errors.New("--to is missing: it is the address at which the program takes its messages")
	}
	if err := follow.CheckAddress(s.To); err != nil {
		return s, nil, err
	}
	urls, _ := lookup(serversSetting)
	servers, position, why := natsurl.Check(strings.Split(urls, ","))
	switch {
	case why != "":
		return s, nil, fmt.Errorf("the address %d of %s: %s", position, serversSetting, why)
	case len(servers) == 0:
		return s, nil, fmt.Errorf("%s is missing: it has the addresses of Envoy's message server", serversSetting)
	}
	s.Servers = servers
	file, _ := lookup(natscred.ServiceTokenFileEnvVar)
	audience, _ := lookup(natscred.ServiceGoogleAudienceEnvVar)
	switch {
	case (file == "") == (audience == ""):
		return s, nil, fmt.Errorf("set one of %s and %s: the program shows its account to Envoy with that token", natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar)
	case file != "":
		return s, natscred.ServiceFile(file, natscred.ServiceTokenFileEnvVar), nil
	}
	return s, natscred.ServiceGoogle(audience, natscred.ServiceGoogleAudienceEnvVar), nil
}
