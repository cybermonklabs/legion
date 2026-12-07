package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
)

// capacityRequestFlags is `capacity run`'s request inputs, API contract v9's derived shapes: the
// replay templates (a trace manifest, its bindings file and its raw reference file), the independent
// recorded observations in the same shape (optional), the background manifest, the limit manifest,
// and the request-input sidecar the run writes before its events. Given at all, the templates, the
// background and limit manifests and the sidecar are given together.
type capacityRequestFlags struct {
	traces, traceBindings, traceReference         string
	recorded, recordedBindings, recordedReference string
	background, limits, requestInputOut           string
}

func (r *capacityRequestFlags) bind(flags *pflag.FlagSet) {
	flags.StringVar(&r.traces, "traces", "", "the replay templates: API contract v9's trace manifest, read strictly")
	flags.StringVar(&r.traceBindings, "trace-bindings", "", "the trace bindings file written beside --traces")
	flags.StringVar(&r.traceReference, "trace-reference", "", "the raw reference file written beside --traces, whose digest the request input names")
	flags.StringVar(&r.recorded, "recorded-observations", "", "the recorded observations, in the trace-manifest shape, an independent comparison source (optional)")
	flags.StringVar(&r.recordedBindings, "recorded-observation-bindings", "", "the trace bindings file written beside --recorded-observations")
	flags.StringVar(&r.recordedReference, "recorded-reference", "", "the raw reference file written beside --recorded-observations")
	flags.StringVar(&r.background, "background", "", "API contract v9's background manifest, read strictly")
	flags.StringVar(&r.limits, "limits", "", "API contract v9's resource-limit manifest, read strictly")
	flags.StringVar(&r.requestInputOut, "request-input-out", "", "the request-input sidecar to write before the runs, whose SHA-256 is request_input_digest")
}

// given says whether the run was given any request input.
func (r capacityRequestFlags) given() bool {
	return r != capacityRequestFlags{}
}

// check refuses request inputs given in part: the templates, the background and limit manifests and
// the sidecar together, and the recorded observations with both their files.
func (r capacityRequestFlags) check() error {
	if !r.given() {
		return nil
	}
	for _, field := range []struct{ flag, value string }{{"--traces", r.traces}, {"--trace-bindings", r.traceBindings}, {"--trace-reference", r.traceReference},
		{"--background", r.background}, {"--limits", r.limits}, {"--request-input-out", r.requestInputOut}} {
		if field.value == "" {
			return usageError{fmt.Errorf("%s is required with the request inputs: --traces, --trace-bindings, --trace-reference, --background, --limits and "+
				"--request-input-out are given together", field.flag)}
		}
	}
	if (r.recorded == "") != (r.recordedBindings == "") || (r.recorded == "") != (r.recordedReference == "") {
		return usageError{errors.New("--recorded-observations, --recorded-observation-bindings and --recorded-reference are given together")}
	}
	return nil
}

// capacityRequests is what a run's request inputs read: the replay templates bound to the capacity
// input, the digest of the request input written, and the project repositories whose job instances
// take traces.
type capacityRequests struct {
	templates          capacity.TraceSet
	requestInputDigest string
	keep               map[string]bool
}

// read reads each request input strictly, binds each trace set to in under workload, holds the
// cancellation policy to the background manifest and trace manifest it read, and writes the
// request-input sidecar.
func (r capacityRequestFlags) read(mode, workload string, in capacity.Inputs, cancellation capacity.CancellationPolicy) (*capacityRequests, error) {
	if !r.given() {
		return nil, nil
	}
	out := &capacityRequests{keep: map[string]bool{}}
	var err error
	if out.templates, err = readTraceSet(in, r.traces, r.traceBindings, workload); err != nil {
		return nil, err
	}
	templateReference, err := fileDigest(r.traceReference)
	if err != nil {
		return nil, err
	}
	var recorded *capacity.TraceSet
	recordedReference := ""
	if r.recorded != "" {
		set, err := readTraceSet(in, r.recorded, r.recordedBindings, workload)
		if err != nil {
			return nil, err
		}
		recorded = &set
		if recordedReference, err = fileDigest(r.recordedReference); err != nil {
			return nil, err
		}
	}
	_, backgroundDigest, err := capacity.ReadBackgroundManifest(r.background)
	if err != nil {
		return nil, err
	}
	if _, _, err := capacity.ReadLimitManifest(r.limits); err != nil {
		return nil, err
	}
	switch {
	case cancellation.BackgroundDigest != nil && *cancellation.BackgroundDigest != backgroundDigest:
		return nil, fmt.Errorf("the cancellation policy read the background manifest %s, not this one (%s)", *cancellation.BackgroundDigest, backgroundDigest)
	case cancellation.TraceManifestDigest != nil && *cancellation.TraceManifestDigest != out.templates.ManifestDigest:
		return nil, fmt.Errorf("the cancellation policy read the trace manifest %s, not this one (%s)", *cancellation.TraceManifestDigest, out.templates.ManifestDigest)
	}
	sidecar, err := capacity.BuildRequestInput(mode, workload, out.templates, templateReference, recorded, recordedReference)
	if err != nil {
		return nil, err
	}
	if out.requestInputDigest, _, err = capacity.WriteRequestInput(r.requestInputOut, sidecar); err != nil {
		return nil, err
	}
	for repo, rec := range in.Repositories {
		if rec != nil && rec.Coverage != nil && !rec.Coverage.OccupancyOnly {
			out.keep[repo] = true
		}
	}
	return out, nil
}

// fileDigest is the lower-case hex SHA-256 of the file's bytes: the digest a raw reference file
// enters the request input by, whose own decoder is the comparison's.
func fileDigest(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// printHeader writes the request input's digest and the traces' workload head.
func (c *capacityRequests) printHeader(stdout io.Writer, mode, workload string) {
	if c == nil {
		fmt.Fprintf(stdout, "api projection: not requested\n")
		return
	}
	head := "null"
	if h := capacity.TracesWorkloadHead(mode, workload); h != nil {
		head = *h
	}
	fmt.Fprintf(stdout, "request_input_digest: %s\ntraces_workload_head: %s\n", c.requestInputDigest, head)
}

// printRun places each project job instance of report on the run's clock from its trace
// (capacity.TraceSet.Place) and writes the count of placed requests, of those not generated after an
// effective stop, of instances whose contribution is incomplete, and the first of their reasons.
func (c *capacityRequests) printRun(stdout io.Writer, mode string, report *sim.CapacityReport) error {
	if c == nil {
		return nil
	}
	contributions, err := c.templates.Place(mode, jobs.TracedInstances(report, c.keep))
	if err != nil {
		return err
	}
	placed, after, incomplete := 0, 0, 0
	var reasons []string
	for _, contribution := range contributions {
		placed, after = placed+len(contribution.Requests), after+contribution.AfterStop
		if contribution.Status != capacity.ContributionComplete {
			incomplete++
			reasons = append(reasons, contribution.Reasons...)
		}
	}
	fmt.Fprintf(stdout, "  traced requests: %d placed, %d after an effective stop not generated, %d of %d instances incomplete\n", placed, after, incomplete,
		len(contributions))
	for _, reason := range reasons[:min(len(reasons), shownReasons)] {
		fmt.Fprintf(stdout, "  trace gap: %s\n", reason)
	}
	if len(reasons) > shownReasons {
		fmt.Fprintf(stdout, "  trace gaps not shown: %d more\n", len(reasons)-shownReasons)
	}
	return nil
}
