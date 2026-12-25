package fanoutcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

const waitObjectUsage = `usage: envoy-infra fanout marks wait-object --deadline <duration>
  wait-object waits until every fan-out replica that Managed Prometheus' up lists reads
    envoy_fanout_marks_on_object as 1, reading it again each second, so the planted-key rule holds
    on every replica before the stack's setting goes on. It writes nothing.
  --deadline  how long it waits, a Go duration such as 10m
  It reads the series with Application Default Credentials in their project, in the read's own
    namespace.
  --help prints this help.
  Exit codes: 0 every replica reads 1; 1 the deadline passed first, naming each replica that does
    not; 2 usage or no credential, before any read.
`

func waitObjectCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return waitObject(ctx, args, stdout, stderr, productionAPIs())
}

func waitObject(ctx context.Context, args []string, _, stderr io.Writer, apis turnOnAPIs) int {
	const program = "envoy-infra fanout marks wait-object"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	wait := flags.Duration("deadline", 0, "")
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, program+": "+format+"\n", a...)
		fmt.Fprint(stderr, waitObjectUsage)
		return 2
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, waitObjectUsage)
			return 0
		}
		return usage("%v", err)
	}
	if flags.NArg() != 0 || *wait <= 0 {
		return usage("it takes --deadline, a duration above 0, alone")
	}
	tokens, project, cluster, err := startGoogle(ctx, apis)
	if err != nil {
		return usage("%v", err)
	}
	if err := turnon.WaitObject(ctx, newSeriesReader(apis.prometheusEndpoint, project, cluster.namespace, tokens), time.Now().Add(*wait)); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 1
	}
	return 0
}
