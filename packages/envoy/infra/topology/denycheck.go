package topology

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type denyCheckRun struct {
	program        string
	stdout, stderr io.Writer
	stores         []topology.Store
	pod            podInput
	configMap      func(topologyrecord.Name) topologyrecord.ConfigMap
	families       familyTable
}

func (r denyCheckRun) run(ctx context.Context, conn *nats.Conn) int {
	added, err := reconcile.AddedCaptures(ctx, conn, r.stores, reconcile.Options{Hold: r.pod.hold, BeforeCut: r.pod.expect == preCut})
	if err != nil {
		printErrors(r.stderr, r.program, requestError(ctx, err))
		return 1
	}
	read := &denyRead{table: r.families, pod: r.pod, configMap: r.configMap}
	code, judged := 0, false
	var printErr error
	say := func(format string, args ...any) {
		if printErr == nil {
			_, printErr = fmt.Fprintf(r.stdout, format+"\n", args...)
		}
	}
	for _, capture := range added {
		j := read.judge(ctx, capture.Subjects)
		for _, verdict := range j.families {
			judged = true
			switch {
			case j.waiting:
				say("family %s of stream %s: not judged: waiting for the auth service: %s is %s, so the deny of %s is not read yet",
					verdict.family, capture.Stream, deniedEnv, r.pod.denied.input, verdict.family)
			case len(verdict.reasons) == 0:
				say("family %s of stream %s: passed", verdict.family, capture.Stream)
			default:
				stderrf(r.stderr, "%s: family %s of stream %s refused: %s\n", r.program, verdict.family, capture.Stream, strings.Join(verdict.reasons, "; "))
				code = 1
			}
		}
	}
	if !judged {
		say("the run adds no capture of a protected family")
	}
	printOutputError(r.stderr, r.program, "its verdicts", printErr)
	return code
}
