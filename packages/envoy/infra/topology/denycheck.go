package topology

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type denyCheckRun struct {
	program        string
	stdout, stderr io.Writer
	stores         []topology.Store
	pod            podInput
	levels         loginLevels
	configMap      func(configMapName) configMaps
}

func (r denyCheckRun) run(ctx context.Context, conn *nats.Conn) int {
	added, err := reconcile.AddedCaptures(ctx, conn, r.stores, reconcile.Options{Hold: r.pod.hold, BeforeCut: r.pod.expect == preCut})
	if err != nil {
		printErrors(r.stderr, r.program, requestError(ctx, err))
		return 1
	}
	read := &denyRead{table: releasedFamilies(), pod: r.pod, configMap: r.configMap}
	code, covered := 0, false
	var printErr error
	say := func(format string, args ...any) {
		if printErr == nil {
			_, printErr = fmt.Fprintf(r.stdout, format+"\n", args...)
		}
	}
	for _, capture := range added {
		families := gatedBy(capture.Subjects)
		if len(families) == 0 {
			continue
		}
		covered = true
		wait := r.levels.wait(ctx, read.table, families)
		for _, verdict := range read.judge(ctx, capture.Subjects) {
			switch {
			case len(verdict.reasons) > 0:
				stderrf(r.stderr, "%s: family %s of stream %s refused: %s\n", r.program, verdict.family, capture.Stream, strings.Join(verdict.reasons, "; "))
				code = 1
			case wait.waits():
				say("family %s of stream %s: not judged: %s", verdict.family, capture.Stream, wait.naming(verdict.family))
			default:
				say("family %s of stream %s: denied to each client that is no writer of it", verdict.family, capture.Stream)
			}
		}
	}
	if !covered {
		say("the run adds no capture of a protected family")
	}
	printOutputError(r.stderr, r.program, "its verdicts", printErr)
	return code
}
