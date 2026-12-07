package compare

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// ReportVersion is the schema_version of a stream report and of the summary report
// (`legion-sim capacity run --report <file> --events-dir <dir>`), independent of every other
// document's.
const ReportVersion = 1

// The api_projection of a run, as event contract v19's header names it: full for every capacity
// run, given its request inputs or not (where not, its API group is incomplete), and not_requested
// for a performance purpose's run given none, which makes no API claim.
const (
	APIProjectionFull         = "full"
	APIProjectionNotRequested = "not_requested"
)

// The evidence of a summary: acceptance where every bindings file the run read names the dedicated
// shared reader App as the identity its reading read with, else diagnostic, which shows its rows
// and costs and proves nothing, so a diagnostic summary is never pass.
const (
	EvidenceAcceptance = "acceptance"
	EvidenceDiagnostic = "diagnostic"
)

// The inputs of a summary's captures: the bindings file beside the replay templates (`--traces`)
// and the one beside the recorded observations (`--recorded-observations`).
const (
	CaptureTraces               = "traces"
	CaptureRecordedObservations = "recorded_observations"
)

// StreamReport is one stream's report, `<run_identity>.report.json` in the events directory, one
// JSON object in canonical key order (capacity.WriteDocument): the stream's run_identity, seed and
// scenario, its mode and api_projection, each group of its comparison's rows with the group's
// verdict, the mode's verdict, the recorded-run counts of its mode's evidence, in simulated
// historical mode the job report (null in every other), each budget's peaks with and without its
// modeled callers, and the mode-report entry of each caller whose target-load contribution rests on
// API-contract v18's model (modeled_callers), that caller's report line: its statement is the
// contract's envelope sentence word for word, and measured is false. A performance purpose's run
// given no request inputs (api_projection not_requested) has no API group, budget or modeled
// caller, and makes no API claim; a capacity run given none is full, its API group incomplete.
type StreamReport struct {
	APIProjection  string             `json:"api_projection"`
	Baseline       *BaselinePolicies  `json:"baseline"`
	Budgets        []BudgetPeaks      `json:"budgets"`
	Groups         []Group            `json:"groups"`
	JobReport      *JobReportDocument `json:"job_report"`
	Mode           string             `json:"mode"`
	ModeledCallers []ModeledCaller    `json:"modeled_callers"`
	Revisions      []RevisionCounts   `json:"revisions"`
	RunIdentity    string             `json:"run_identity"`
	Scenario       string             `json:"scenario"`
	SchemaVersion  int                `json:"schema_version"`
	Seed           string             `json:"seed"`
	Verdict        string             `json:"verdict"`
}

// BudgetDocument names one budget: its owner's kind and id and its rate resource (null where
// GitHub supplied none).
type BudgetDocument struct {
	BudgetOwnerID   string  `json:"budget_owner_id"`
	BudgetOwnerKind string  `json:"budget_owner_kind"`
	RateResource    *string `json:"rate_resource"`
}

func budgetDocument(k capacity.BudgetKey) BudgetDocument {
	d := BudgetDocument{BudgetOwnerID: k.OwnerID, BudgetOwnerKind: k.OwnerKind}
	if k.Resource != "" {
		d.RateResource = new(k.Resource)
	}
	return d
}

// BudgetPeaks is one budget's peaks as the stream's accounting gives them, copied field for field:
// its busiest rolling 60 minutes and its reset-window peaks, its modeled callers, and the same peaks
// without them (null where it has none), each peak API-contract v18's (capacity.Peak.Document).
type BudgetPeaks struct {
	Budget                         BudgetDocument        `json:"budget"`
	ModeledCallers                 []string              `json:"modeled_callers"`
	ResetWindowPeaks               []capacity.ReaderPeak `json:"reset_window_peaks"`
	ResetWindowPeaksWithoutModeled []capacity.ReaderPeak `json:"reset_window_peaks_without_modeled"`
	RollingPeak                    capacity.ReaderPeak   `json:"rolling_peak"`
	RollingPeakWithoutModeled      *capacity.ReaderPeak  `json:"rolling_peak_without_modeled"`
}

// ModeledCaller is one entry of a stream report's modeled_callers: the caller, its budget, the unit
// of its arrival_mapping, the model its count rests on as API-contract v18 states it, and measured,
// false, since a model is no measured bound.
type ModeledCaller struct {
	Budget    BudgetDocument `json:"budget"`
	CallerID  string         `json:"caller_id"`
	Measured  bool           `json:"measured"`
	Statement string         `json:"statement"`
	Unit      string         `json:"unit"`
}

// JobReportDocument is simulated historical mode's job report as a stream report writes it: each
// pair with its differences in seconds, each unmatched instance or raw job, each common interval of
// the combined occupancy, and the span's difference in slot-seconds.
type JobReportDocument struct {
	Occupancy   []OccupancyDocument `json:"occupancy"`
	Pairs       []PairDocument      `json:"pairs"`
	SlotSeconds SecondsDocument     `json:"slot_seconds"`
	Unmatched   []UnmatchedDocument `json:"unmatched"`
}

// PairDocument is one JobPair.
type PairDocument struct {
	Differences []DifferenceDocument `json:"differences"`
	Instance    InstanceDocument     `json:"instance"`
	Missing     []string             `json:"missing"`
	Raw         RecordedJobDocument  `json:"raw"`
}

// DifferenceDocument is one TimeDifference: each side's value in integer nanoseconds, and the
// simulated less the raw in exact decimal seconds.
type DifferenceDocument struct {
	Difference  json.Number `json:"difference"`
	Measure     string      `json:"measure"`
	RawNS       int64       `json:"raw_ns"`
	Sign        string      `json:"sign"`
	SimulatedNS int64       `json:"simulated_ns"`
	Unit        string      `json:"unit"`
}

// InstanceDocument is one InstanceIdentity.
type InstanceDocument struct {
	Attempt    int              `json:"attempt"`
	Copy       string           `json:"copy"`
	Event      string           `json:"event"`
	Instance   string           `json:"instance"`
	Matrix     []MatrixDocument `json:"matrix"`
	Name       string           `json:"name"`
	Repository string           `json:"repository"`
	Workflow   string           `json:"workflow"`
}

// MatrixDocument is one value of a matrix leg.
type MatrixDocument struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// RecordedJobDocument is one RecordedJob.
type RecordedJobDocument struct {
	Attempt    int    `json:"attempt"`
	Job        int64  `json:"job"`
	Name       string `json:"name"`
	Repository string `json:"repository"`
	Run        int64  `json:"run"`
}

// UnmatchedDocument is one UnmatchedJob: the instance or the raw job, the other null, and why.
type UnmatchedDocument struct {
	Instance *InstanceDocument    `json:"instance"`
	Raw      *RecordedJobDocument `json:"raw"`
	Reason   string               `json:"reason"`
}

// OccupancyDocument is one OccupancyInterval.
type OccupancyDocument struct {
	Difference int       `json:"difference"`
	From       time.Time `json:"from"`
	Raw        int       `json:"raw"`
	Sign       string    `json:"sign"`
	Simulated  int       `json:"simulated"`
	To         time.Time `json:"to"`
	Unit       string    `json:"unit"`
}

// SecondsDocument is SlotSeconds, its difference in exact decimal slot-seconds.
type SecondsDocument struct {
	Difference json.Number `json:"difference"`
	Sign       string      `json:"sign"`
	Unit       string      `json:"unit"`
}

// Emitted is one stream a capacity run emitted: its run_identity (capacity.RunIdentity), its seed
// and its copy conflict scenario.
type Emitted struct {
	RunIdentity string
	Seed        uint64
	Scenario    string
}

// StreamReportOf is the report of the stream e that s is, its comparison r under in.
func StreamReportOf(e Emitted, in Inputs, s Stream, r Report) StreamReport {
	out := StreamReport{APIProjection: APIProjectionFull, Budgets: []BudgetPeaks{}, Groups: []Group{}, Mode: r.Mode, ModeledCallers: []ModeledCaller{},
		Revisions: []RevisionCounts{}, RunIdentity: e.RunIdentity, Scenario: e.Scenario, SchemaVersion: ReportVersion, Seed: strconv.FormatUint(e.Seed, 10),
		Verdict: r.Verdict}
	if in.APINotRequested {
		out.APIProjection = APIProjectionNotRequested
	}
	if in.Candidate != nil {
		out.Baseline = in.Candidate.Policies
	}
	for _, g := range r.Groups {
		if g.Rows == nil {
			g.Rows = []Row{}
		}
		out.Groups = append(out.Groups, g)
	}
	for _, c := range r.Revisions {
		c.Controlled, c.UnprovenRuns = nonNil(c.Controlled), nonNil(c.UnprovenRuns)
		out.Revisions = append(out.Revisions, c)
	}
	if r.Jobs != nil {
		out.JobReport = jobReportDocument(*r.Jobs)
	}
	if in.APINotRequested {
		return out
	}
	for _, b := range s.Budgets {
		peaks := BudgetPeaks{Budget: budgetDocument(b.Budget), ModeledCallers: nonNil(b.ModeledCallers), ResetWindowPeaks: documents(b.ResetWindowPeaks),
			RollingPeak: b.RollingPeak.Document()}
		if b.RollingPeakWithoutModeled != nil {
			peaks.RollingPeakWithoutModeled, peaks.ResetWindowPeaksWithoutModeled = new(b.RollingPeakWithoutModeled.Document()), documents(b.ResetWindowPeaksWithoutModeled)
		}
		out.Budgets = append(out.Budgets, peaks)
	}
	for _, m := range s.Modeled {
		entry := ModeledCaller{Budget: budgetDocument(m.Budget), CallerID: m.CallerID, Measured: m.Measured, Statement: m.Statement}
		if i := slices.IndexFunc(in.Background.Callers, func(c capacity.BackgroundCaller) bool { return c.CallerID == m.CallerID }); i >= 0 {
			if mapping := in.Background.Callers[i].ArrivalMapping; mapping != nil {
				entry.Unit = mapping.Unit
			}
		}
		out.ModeledCallers = append(out.ModeledCallers, entry)
	}
	return out
}

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func documents(peaks []capacity.Peak) []capacity.ReaderPeak {
	out := []capacity.ReaderPeak{}
	for _, p := range peaks {
		out = append(out, p.Document())
	}
	return out
}

func jobReportDocument(r JobReport) *JobReportDocument {
	instance := func(i InstanceIdentity) InstanceDocument {
		d := InstanceDocument{Attempt: i.Attempt, Copy: i.Copy, Event: i.Event, Instance: i.Instance, Matrix: []MatrixDocument{}, Name: i.Name, Repository: i.Repository,
			Workflow: i.Workflow}
		for _, v := range i.Matrix {
			d.Matrix = append(d.Matrix, MatrixDocument{Key: v.Key, Value: v.Value})
		}
		return d
	}
	recorded := func(j RecordedJob) RecordedJobDocument {
		return RecordedJobDocument{Attempt: j.Attempt, Job: j.Job, Name: j.Name, Repository: j.Repository, Run: j.Run}
	}
	out := &JobReportDocument{Occupancy: []OccupancyDocument{}, Pairs: []PairDocument{}, Unmatched: []UnmatchedDocument{},
		SlotSeconds: SecondsDocument{Difference: seconds(r.SlotSeconds.Difference), Sign: r.SlotSeconds.Sign, Unit: r.SlotSeconds.Unit}}
	for _, p := range r.Pairs {
		pair := PairDocument{Differences: []DifferenceDocument{}, Instance: instance(p.Instance), Missing: nonNil(p.Missing), Raw: recorded(p.Raw)}
		for _, d := range p.Differences {
			pair.Differences = append(pair.Differences, DifferenceDocument{Difference: seconds(d.Difference), Measure: d.Measure, RawNS: d.Raw, Sign: d.Sign,
				SimulatedNS: d.Simulated, Unit: d.Unit})
		}
		out.Pairs = append(out.Pairs, pair)
	}
	for _, u := range r.Unmatched {
		d := UnmatchedDocument{Reason: u.Reason}
		if u.Instance != nil {
			d.Instance = new(instance(*u.Instance))
		}
		if u.Raw != nil {
			d.Raw = new(recorded(*u.Raw))
		}
		out.Unmatched = append(out.Unmatched, d)
	}
	for _, o := range r.Occupancy {
		out.Occupancy = append(out.Occupancy, OccupancyDocument{Difference: o.Difference, From: o.From, Raw: o.Raw, Sign: o.Sign, Simulated: o.Simulated, To: o.To, Unit: o.Unit})
	}
	return out
}

// seconds is a length of time in exact decimal seconds, its nanoseconds kept.
func seconds(d time.Duration) json.Number {
	sign, ns := "", int64(d)
	if ns < 0 {
		sign, ns = "-", -ns
	}
	whole, frac := ns/int64(time.Second), ns%int64(time.Second)
	if frac == 0 {
		return json.Number(fmt.Sprintf("%s%d", sign, whole))
	}
	return json.Number(strings.TrimRight(fmt.Sprintf("%s%d.%09d", sign, whole, frac), "0"))
}

// ReportFile is the name of stream identity's report in the events directory.
func ReportFile(identity string) string { return identity + ".report.json" }

// WriteStreamReport writes r to its file in dir (ReportFile) through capacity.WriteDocument, and
// answers the file's name.
func WriteStreamReport(dir string, r StreamReport) (string, error) {
	name := ReportFile(r.RunIdentity)
	if _, _, err := capacity.WriteDocument("stream report", filepath.Join(dir, name), r); err != nil {
		return "", err
	}
	return name, nil
}

// Summary is the summary report a capacity run writes at `--report <file>`, one JSON object in
// canonical key order: the run's mode and api_projection, each stream it emitted with its verdict
// and report file, the reader report of task cr-requests copied field for field at the target load
// (null at the recorded load, which writes none), the evidence of the run's capture with each
// bindings file's reader identity and reader_reads, the summary's verdict, and each reason it is not
// pass. Its verdict is fail where a stream fails or, at the target load, the reader report's busiest
// hour of a resource fails; else incomplete where a stream is incomplete or has no report, a
// target-load run with reader windows has no reader report (or one with a resource it could not
// compare), or the evidence is diagnostic; else pass, which needs every emitted stream to pass and at
// least one stream.
type Summary struct {
	APIProjection string                 `json:"api_projection"`
	Baseline      *BaselinePolicies      `json:"baseline"`
	Captures      []Capture              `json:"captures"`
	Evidence      string                 `json:"evidence"`
	Mode          string                 `json:"mode"`
	ReaderReport  *capacity.ReaderReport `json:"reader_report"`
	Reasons       []string               `json:"reasons"`
	SchemaVersion int                    `json:"schema_version"`
	Streams       []SummaryStream        `json:"streams"`
	Verdict       string                 `json:"verdict"`
}

// Capture is one bindings file a run read: the input it is beside (CaptureTraces or
// CaptureRecordedObservations), and the identity its reading read with and that reading's own
// reads, as the file names them.
type Capture struct {
	Input          string                  `json:"input"`
	ReaderIdentity capacity.ReaderIdentity `json:"reader_identity"`
	ReaderReads    map[string]any          `json:"reader_reads"`
}

// CaptureOf is the capture of a bindings file beside input.
func CaptureOf(input string, b capacity.TraceBindings) Capture {
	return Capture{Input: input, ReaderIdentity: b.ReaderIdentity, ReaderReads: b.ReaderReads}
}

// SummaryStream is one emitted stream in a summary: its run_identity, seed and scenario, its report
// file and verdict (each null where it has no report), and how many of its report's rows fail and
// how many it could not compare, the first summaryRows of each named by its group and class.
type SummaryStream struct {
	Failing        []string `json:"failing"`
	FailingRows    int      `json:"failing_rows"`
	Incomplete     []string `json:"incomplete"`
	IncompleteRows int      `json:"incomplete_rows"`
	Report         *string  `json:"report"`
	RunIdentity    string   `json:"run_identity"`
	Scenario       string   `json:"scenario"`
	Seed           string   `json:"seed"`
	Verdict        *string  `json:"verdict"`
}

// summaryRows is how many failing and how many uncompared rows of a stream its summary entry names.
const summaryRows = 20

// Entry is the report's entry in a summary, its file named file.
func (r StreamReport) Entry(file string) SummaryStream {
	e := SummaryStream{Failing: []string{}, Incomplete: []string{}, Report: new(file), RunIdentity: r.RunIdentity, Scenario: r.Scenario, Seed: r.Seed, Verdict: new(r.Verdict)}
	for _, g := range r.Groups {
		for _, row := range g.Rows {
			switch row.Verdict {
			case VerdictFail:
				if e.FailingRows++; len(e.Failing) < summaryRows {
					e.Failing = append(e.Failing, g.Name+": "+row.Class)
				}
			case VerdictIncomplete:
				if e.IncompleteRows++; len(e.Incomplete) < summaryRows {
					e.Incomplete = append(e.Incomplete, g.Name+": "+row.Class)
				}
			}
		}
	}
	return e
}

// Unreported is the entry of an emitted stream that has no report.
func Unreported(e Emitted) SummaryStream {
	return SummaryStream{Failing: []string{}, Incomplete: []string{}, RunIdentity: e.RunIdentity, Scenario: e.Scenario, Seed: strconv.FormatUint(e.Seed, 10)}
}

// SummaryInputs is what a summary reads: the run's mode, whether it was given no request inputs,
// the entry of each stream it emitted in their order, whether it plays the target load with reader
// windows, the reader report it wrote (nil for none), and the captures of the bindings files it read.
type SummaryInputs struct {
	Mode            string
	APINotRequested bool
	Streams         []SummaryStream
	ReaderWindows   bool
	ReaderReport    *capacity.ReaderReport
	Captures        []Capture
	Baseline        *BaselinePolicies
}

// Summarize is the summary of in (Summary). It refuses two streams of one run_identity, so no
// stream's result stands for another's.
func Summarize(in SummaryInputs) (Summary, error) {
	s := Summary{APIProjection: APIProjectionFull, Baseline: in.Baseline, Captures: nonNil(in.Captures), Mode: in.Mode, ReaderReport: in.ReaderReport, Reasons: []string{},
		SchemaVersion: ReportVersion, Streams: nonNil(in.Streams)}
	if in.APINotRequested {
		s.APIProjection = APIProjectionNotRequested
	}
	var fail, incomplete bool
	seen := map[string]bool{}
	for _, e := range s.Streams {
		if seen[e.RunIdentity] {
			return Summary{}, fmt.Errorf("two streams name the run_identity %s, and each emitted stream is one run of its own", e.RunIdentity)
		}
		seen[e.RunIdentity] = true
		name := fmt.Sprintf("stream %s (seed %s, scenario %s)", e.RunIdentity, e.Seed, e.Scenario)
		switch {
		case e.Verdict == nil:
			incomplete = true
			s.Reasons = append(s.Reasons, name+" has no report, so its result is not known")
		case *e.Verdict == VerdictFail:
			fail = true
			s.Reasons = append(s.Reasons, fmt.Sprintf("%s fails: %d rows, first %s", name, e.FailingRows, strings.Join(e.Failing[:min(len(e.Failing), 3)], "; ")))
		case *e.Verdict == VerdictIncomplete:
			incomplete = true
			s.Reasons = append(s.Reasons, fmt.Sprintf("%s is incomplete: %d rows not compared, first %s", name, e.IncompleteRows,
				strings.Join(e.Incomplete[:min(len(e.Incomplete), 3)], "; ")))
		}
	}
	if len(s.Streams) == 0 {
		incomplete = true
		s.Reasons = append(s.Reasons, "the run emitted no stream")
	}
	switch r := in.ReaderReport; {
	case in.ReaderWindows && r == nil:
		incomplete = true
		s.Reasons = append(s.Reasons, "the run plays the target load with the reader App's windows and wrote no reader report (--reader-report), so the reader's budget is not shown")
	case r != nil:
		for _, res := range r.Resources {
			switch res.Verdict {
			case VerdictFail:
				fail = true
				s.Reasons = append(s.Reasons, fmt.Sprintf("the reader report's busiest hour of %s fails: %d of %s", res.RateResource, res.RollingPeak.UnitsOrBound, orNull(res.Ratio)))
			case VerdictIncomplete:
				incomplete = true
				s.Reasons = append(s.Reasons, fmt.Sprintf("the reader report's %s is incomplete: %s", res.RateResource, strings.Join(res.MissingContributions, "; ")))
			}
		}
	}
	var why string
	s.Evidence, why = evidenceOf(s.Captures)
	if s.Evidence == EvidenceDiagnostic {
		incomplete = true
		s.Reasons = append(s.Reasons, "the evidence is diagnostic, which proves nothing: "+why)
	}
	switch {
	case fail:
		s.Verdict = VerdictFail
	case incomplete:
		s.Verdict = VerdictIncomplete
	default:
		s.Verdict = VerdictPass
	}
	return s, nil
}

// evidenceOf is the evidence of a run's captures, and why it is diagnostic: acceptance where the
// run read a bindings file and every one names the dedicated shared reader App, one App and one
// installation, as the identity its reading read with.
func evidenceOf(captures []Capture) (string, string) {
	if len(captures) == 0 {
		return EvidenceDiagnostic, "the run read no bindings file, so no capture shows the dedicated shared reader App read its evidence"
	}
	first := captures[0].ReaderIdentity
	for _, c := range captures {
		id := c.ReaderIdentity
		switch {
		case !id.DedicatedSharedReader:
			return EvidenceDiagnostic, fmt.Sprintf("the %s bindings file names the reader identity %s (installation %s), which is not the dedicated shared reader App", c.Input, id.App,
				id.InstallationID)
		case id != first:
			return EvidenceDiagnostic, fmt.Sprintf("the %s bindings file names the reader %s (installation %s), and the %s one %s (installation %s): the shared reader App is one", c.Input,
				id.App, id.InstallationID, captures[0].Input, first.App, first.InstallationID)
		}
	}
	return EvidenceAcceptance, ""
}

// WriteSummary writes s to path through capacity.WriteDocument, and answers its SHA-256.
func WriteSummary(path string, s Summary) (string, error) {
	digest, _, err := capacity.WriteDocument("summary report", path, s)
	return digest, err
}

// BaselinePolicies names the baseline a candidate-mode stream's differences are explained against:
// the simulated historical mode of the same seed and scenario at the recorded load, under the
// historical workload, and the SHA-256 of the runner and the cancellation policy it played under,
// the canonical bytes `capacity policies --workload historical` of the same simulator binary (its
// own commit the producer) would write of each.
type BaselinePolicies struct {
	CancellationPolicyDigest string `json:"cancellation_policy_digest"`
	Mode                     string `json:"mode"`
	RunnerPolicyDigest       string `json:"runner_policy_digest"`
	Workload                 string `json:"workload"`
}
