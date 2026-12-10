package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
)

// capacityRequestFlags is `capacity run`'s request inputs, API-contract v18's derived shapes: the
// replay templates (a trace manifest, its bindings file and its raw reference file), the independent
// recorded observations in the same shape (optional), the background manifest, the limit manifest,
// the request-input sidecar the run writes before its events, and the reader report a target-load
// run writes (optional). Given at all, the templates, the background and limit manifests and the
// sidecar are given together.
type capacityRequestFlags struct {
	traces, traceBindings, traceReference         string
	recorded, recordedBindings, recordedReference string
	background, limits, requestInputOut           string
	readerReport                                  string
}

func (r *capacityRequestFlags) bind(flags *pflag.FlagSet) {
	flags.StringVar(&r.traces, "traces", "", "the replay templates: API-contract v18's trace manifest, read strictly")
	flags.StringVar(&r.traceBindings, "trace-bindings", "", "the trace bindings file written beside --traces")
	flags.StringVar(&r.traceReference, "trace-reference", "", "the raw reference file written beside --traces, whose digest the request input names")
	flags.StringVar(&r.recorded, "recorded-observations", "", "the recorded observations, in the trace-manifest shape, an independent comparison source (optional)")
	flags.StringVar(&r.recordedBindings, "recorded-observation-bindings", "", "the trace bindings file written beside --recorded-observations")
	flags.StringVar(&r.recordedReference, "recorded-reference", "", "the raw reference file written beside --recorded-observations")
	flags.StringVar(&r.background, "background", "", "API-contract v18's background manifest, read strictly")
	flags.StringVar(&r.limits, "limits", "", "API-contract v18's resource-limit manifest, read strictly")
	flags.StringVar(&r.requestInputOut, "request-input-out", "", "the request-input sidecar to write before the runs, whose SHA-256 is request_input_digest")
	flags.StringVar(&r.readerReport, "reader-report", "", "the reader App's report a target-load run writes before the runs: its placed reads, last completion and "+
		"each resource's busiest hour against its measured limit (optional; a recorded-load run writes none)")
}

// given says whether the run was given any request input.
func (r capacityRequestFlags) given() bool {
	return r != capacityRequestFlags{}
}

// check refuses request inputs given in part: the templates, the background and limit manifests and
// the sidecar together, the recorded observations with both their files, and the reader report
// with them.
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

// requestRun is what a run's accounting reads beside its records: its mode and load, the replay
// span, the cohort week, and the arrival manifest's copies, whose highest count of one source is
// the m of an open_copy_per_hour caller's count.
type requestRun struct {
	mode                  string
	target                bool
	from, end             time.Time
	cohortFrom, cohortEnd time.Time
	arrivals              []sim.CapacityArrival
}

// capacityRequests is what a run's request inputs read: the replay templates bound to the capacity
// input, the recorded observations bound the same way (nil where none were given), the digest of the
// request input written, the project repositories whose job instances take traces, the background
// and limit manifests with their digests, the cancellation policy, the installation the bindings name
// as the dedicated shared reader's, the run it accounts, and the reader report it wrote (nil for
// none) where one is asked for.
type capacityRequests struct {
	templates          capacity.TraceSet
	recorded           *capacity.TraceSet
	requestInputDigest string
	keep               map[string]bool
	background         capacity.BackgroundManifest
	backgroundDigest   string
	limits             capacity.LimitManifest
	limitsDigest       string
	cancellation       capacity.CancellationPolicy
	reader             string
	run                requestRun
	readerReport       string
	readerReportDoc    *capacity.ReaderReport
}

// read reads each request input strictly, binds each trace set to in under workload, holds the
// cancellation policy to the background manifest and trace manifest it read, writes the
// request-input sidecar and, at target load, accounts the reader App's windows and writes the
// reader report where one is asked for.
func (r capacityRequestFlags) read(run requestRun, workload string, in capacity.Inputs, cancellation capacity.CancellationPolicy) (*capacityRequests, error) {
	if !r.given() {
		return nil, nil
	}
	out := &capacityRequests{keep: map[string]bool{}, cancellation: cancellation, run: run, readerReport: r.readerReport}
	var err error
	if out.templates, err = readTraceSet(in, r.traces, r.traceBindings, workload); err != nil {
		return nil, err
	}
	templateReference, err := fileDigest(r.traceReference)
	if err != nil {
		return nil, err
	}
	var recordedReference string
	if r.recorded != "" {
		set, err := readTraceSet(in, r.recorded, r.recordedBindings, workload)
		if err != nil {
			return nil, err
		}
		out.recorded = &set
		if recordedReference, err = fileDigest(r.recordedReference); err != nil {
			return nil, err
		}
	}
	if out.background, out.backgroundDigest, err = capacity.ReadBackgroundManifest(r.background); err != nil {
		return nil, err
	}
	if out.limits, out.limitsDigest, err = capacity.ReadLimitManifest(r.limits); err != nil {
		return nil, err
	}
	switch {
	case cancellation.BackgroundDigest != nil && *cancellation.BackgroundDigest != out.backgroundDigest:
		return nil, fmt.Errorf("the cancellation policy read the background manifest %s, not this one (%s)", *cancellation.BackgroundDigest, out.backgroundDigest)
	case cancellation.TraceManifestDigest != nil && *cancellation.TraceManifestDigest != out.templates.ManifestDigest:
		return nil, fmt.Errorf("the cancellation policy read the trace manifest %s, not this one (%s)", *cancellation.TraceManifestDigest, out.templates.ManifestDigest)
	}
	if identity := out.templates.Bindings.ReaderIdentity; identity.DedicatedSharedReader {
		out.reader = identity.InstallationID
	}
	sidecar, err := capacity.BuildRequestInput(run.mode, workload, out.templates, templateReference, out.recorded, recordedReference)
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

// accounting is the API accounting of a run's contributions, cancels and gaps under the request
// inputs, with the population of copies it played.
func (c *capacityRequests) accounting(contributions []capacity.TraceContribution, cancels []capacity.SimulatedCancel, gaps []string,
	population capacity.Population) (capacity.Accounting, error) {
	return capacity.Account(capacity.AccountingInputs{Mode: c.run.mode, Target: c.run.target, From: c.run.from, End: c.run.end, CohortFrom: c.run.cohortFrom,
		CohortEnd: c.run.cohortEnd, Contributions: contributions, Cancels: cancels, RunGaps: gaps, Background: c.background, Limits: c.limits,
		Cancellation: c.cancellation, ReaderInstallation: c.reader, Population: population})
}

// printHeader writes the request input's digest, the traces' workload head and the reader report:
// at target load the reader App's windows are accounted and checked before any run, and the
// report is written where one is asked for; a recorded-load run plays no window and writes none.
// A run given no request inputs prints its api_projection: full and incomplete, naming the inputs
// it lacks (missing), for a capacity-purpose run; not requested for a performance purpose's.
func (c *capacityRequests) printHeader(stdout io.Writer, workload string, missing []string) error {
	if c == nil {
		if len(missing) == 0 {
			fmt.Fprintf(stdout, "api projection: not requested\n")
		} else {
			fmt.Fprintf(stdout, "api projection: full, incomplete without %s\n", strings.Join(missing, ", "))
		}
		return nil
	}
	head := "null"
	if h := capacity.TracesWorkloadHead(c.run.mode, workload); h != nil {
		head = *h
	}
	fmt.Fprintf(stdout, "request_input_digest: %s\ntraces_workload_head: %s\n", c.requestInputDigest, head)
	if !c.run.target {
		if c.readerReport != "" {
			fmt.Fprintf(stdout, "reader report: none, since a recorded-load run plays no reader window\n")
		}
		return nil
	}
	windows, err := c.accounting(nil, nil, nil, capacity.Population{})
	if err != nil {
		return err
	}
	report := capacity.BuildReaderReport(windows)
	fmt.Fprintf(stdout, "reader windows: %d, under installation %s\n", len(windows.Reader), report.BudgetOwnerID)
	if c.readerReport == "" {
		return nil
	}
	digest, err := capacity.WriteReaderReport(c.readerReport, *report)
	if err != nil {
		return err
	}
	c.readerReportDoc = report
	fmt.Fprintf(stdout, "reader report: %s\n", digest)
	return nil
}

// placedRun is one run's traced requests on its clock, each project job instance's contribution
// (capacity.TraceSet.Place), and the run's API accounting of them (capacity.Account).
type placedRun struct {
	contributions []capacity.TraceContribution
	accounting    capacity.Accounting
}

// place accounts the run's API use from contributions (built from the requests emitted on the run's
// clock and read from the emission seam through played), which every gap of the run's whole play
// (runGaps, sim.CapacityReport.RunGaps), the inputs' gaps given among them, leaves incomplete; a
// traced request's own gap reaches the accounting through its contribution alone. A run given no
// request inputs places nothing.
func (c *capacityRequests) place(contributions []capacity.TraceContribution, played *jobs.Played, runGaps, gaps []string) (placedRun, error) {
	if c == nil {
		return placedRun{}, nil
	}
	accounting, err := c.accounting(contributions, played.Cancels(), append(slices.Clone(gaps), runGaps...), played.Population(c.run.arrivals))
	if err != nil {
		return placedRun{}, err
	}
	return placedRun{contributions: contributions, accounting: accounting}, nil
}

// backgroundSchedule is the background API schedule the job model puts on sim.Run's clock at the
// run's start; nil where the run was given no request inputs.
func (c *capacityRequests) backgroundSchedule() *jobs.BackgroundSchedule {
	if c == nil {
		return nil
	}
	canceller := ""
	if c.cancellation.CancellerCaller != nil {
		canceller = *c.cancellation.CancellerCaller
	}
	return &jobs.BackgroundSchedule{
		Manifest:        c.background,
		ManifestDigest:  c.backgroundDigest,
		Target:          c.run.target,
		CancellerCaller: canceller,
		From:            c.run.from,
		End:             c.run.end,
	}
}

// played is a reader of a run's records for its placement and accounting (jobs.Played), of the
// repositories whose traces the request inputs place; nil for a run given no request inputs.
func (c *capacityRequests) played() *jobs.Played {
	if c == nil {
		return nil
	}
	return jobs.NewPlayed(c.keep)
}

// at is the request inputs of the same templates for run, another load's.
func (c *capacityRequests) at(run requestRun) *capacityRequests {
	if c == nil {
		return nil
	}
	out := *c
	out.run, out.readerReport, out.readerReportDoc = run, "", nil
	return &out
}

// historical is the request inputs of the simulated historical baseline of a candidate run: the
// recorded observations as its replay templates, as the historical modes read them, under the
// historical workload's cancellation policy, for run; nil where no recorded observations were
// given, so the baseline places no traced request.
func (c *capacityRequests) historical(run requestRun, cancellation capacity.CancellationPolicy) *capacityRequests {
	if c == nil || c.recorded == nil {
		return nil
	}
	out := *c
	out.templates, out.cancellation, out.run, out.readerReport, out.readerReportDoc, out.reader = *c.recorded, cancellation, run, "", nil, ""
	if identity := c.recorded.Bindings.ReaderIdentity; identity.DedicatedSharedReader {
		out.reader = identity.InstallationID
	}
	return &out
}

// printRun writes the count of a run's placed requests, of those not generated after an
// effective stop, of instances whose contribution is incomplete, and the first of their reasons;
// then the run's API accounting (printAccounting).
func (c *capacityRequests) printRun(stdout io.Writer, p placedRun) {
	if c == nil {
		return
	}
	placed, after, incomplete := 0, 0, 0
	var reasons []string
	for _, contribution := range p.contributions {
		placed, after = placed+len(contribution.Requests), after+contribution.AfterStop
		if contribution.Status != capacity.ContributionComplete {
			incomplete++
			reasons = append(reasons, contribution.Reasons...)
		}
	}
	fmt.Fprintf(stdout, "  traced requests: %d placed, %d after an effective stop not generated, %d of %d instances incomplete\n", placed, after, incomplete,
		len(p.contributions))
	printReasons(stdout, "  ", "trace gap", reasons)
	printAccounting(stdout, p.accounting)
}

// printReasons writes the first shownReasons of reasons, each after indent and label, and the
// count of the rest.
func printReasons(stdout io.Writer, indent, label string, reasons []string) {
	for _, reason := range reasons[:min(len(reasons), shownReasons)] {
		fmt.Fprintf(stdout, "%s%s: %s\n", indent, label, reason)
	}
	printReasonsNotShown(stdout, indent, label, len(reasons))
}

// printReasonsNotShown writes the count beyond shownReasons, if any.
func printReasonsNotShown(stdout io.Writer, indent, label string, total int) {
	if total > shownReasons {
		fmt.Fprintf(stdout, "%s%ss not shown: %d more\n", indent, label, total-shownReasons)
	}
}

// printAccounting writes each budget of a run's API accounting: its verdict with its primary and
// content comparisons', its counts, its busiest hour against its primary limit with the ratio,
// its reset windows, both again without its modeled callers where it has any, its content peaks
// against their limits, an installation's cancellation calls in its busiest hour, and the first of
// the contributions it lacks; then each modeled caller's mode-report entry, its model stated as a
// model and not a measured bound.
func printAccounting(stdout io.Writer, a capacity.Accounting) {
	for _, b := range a.Budgets {
		fmt.Fprintf(stdout, "  api budget %s: %s (primary %s, content %s); %d raw, %d free, %d REST units, %d GraphQL points, %d unknown, %d bounded units\n",
			b.Budget, b.Verdict, b.PrimaryVerdict, b.ContentVerdict, b.RawRequests, b.FreeRequests, b.ChargedRESTUnits, b.GraphQLPoints, b.UnknownRequests, b.BoundedUnits)
		fmt.Fprintf(stdout, "    busiest hour: %s\n", peakText(b.RollingPeak, b.Limits.PrimaryHourly))
		if b.ResetPhaseKnown {
			for _, p := range b.ResetWindowPeaks {
				fmt.Fprintf(stdout, "    reset window: %s\n", peakText(p, b.Limits.PrimaryHourly))
			}
		} else {
			fmt.Fprintf(stdout, "    reset windows: no reset observed, so the busiest hour bounds them\n")
		}
		if len(b.ModeledCallers) > 0 {
			fmt.Fprintf(stdout, "    modeled callers: %s\n", strings.Join(b.ModeledCallers, ", "))
			fmt.Fprintf(stdout, "    busiest hour without modeled callers: %s\n", peakText(*b.RollingPeakWithoutModeled, b.Limits.PrimaryHourly))
			if b.ResetPhaseKnown {
				for _, p := range b.ResetWindowPeaksWithoutModeled {
					fmt.Fprintf(stdout, "    reset window without modeled callers: %s\n", peakText(p, b.Limits.PrimaryHourly))
				}
			}
		}
		fmt.Fprintf(stdout, "    content: busiest minute %s; busiest hour %s\n", peakText(b.ContentMinutePeak, b.Limits.ContentMinute), peakText(b.ContentHourPeak, b.Limits.ContentHour))
		if b.Budget.OwnerKind == "app_installation" {
			fmt.Fprintf(stdout, "    cancellation calls in the busiest hour: %d\n", b.CancellationCalls)
		}
		for _, m := range b.MissingContributions[:min(len(b.MissingContributions), shownReasons)] {
			fmt.Fprintf(stdout, "    missing contribution: %s: %s\n", m.Source, m.Reason)
		}
		printReasonsNotShown(stdout, "    ", "missing contribution", len(b.MissingContributions))
	}
	for _, m := range a.Modeled {
		fmt.Fprintf(stdout, "  modeled caller %s of %s, measured %t: %s\n", m.CallerID, m.Budget, m.Measured, m.Statement)
	}
}

// peakText is a peak's window, its units (an exact fraction where a modeled count makes one) and
// its share of limit (unknown where limit is nil).
func peakText(p capacity.Peak, limit *int64) string {
	text := p.UnitsText()
	if p.Total().Sign() > 0 {
		text = fmt.Sprintf("[%s, %s) %s", p.Start.UTC().Format(time.RFC3339Nano), p.End.UTC().Format(time.RFC3339Nano), text)
	}
	if limit == nil {
		return text + " of an unknown limit"
	}
	return fmt.Sprintf("%s of %d (%s)", text, *limit, p.Ratio(*limit))
}
