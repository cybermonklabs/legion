package capacity

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The request inputs of a capacity run are API-contract v18's derived serialization shapes, read
// here, each by a strict decoder of its own (readDocument): the trace manifest, whose jobs and
// requests are one source job's traced requests at signed nanosecond offsets from that job's
// inventory start; the trace bindings file the export writes beside it, which binds each trace to
// the inventory job it was joined to (task cr-trace-export lists its fields); the background
// manifest (background.go); and the limit manifest (background.go). The same trace shape serves
// two roles: replay templates (`--traces`) and independent recorded observations
// (`--recorded-observations`). Every null stays unknown: a nullable member is a pointer, never
// read as 0 or false.

// TraceInputVersion is the schema_version of every replay input document of API-contract v18.
const TraceInputVersion = 1

// The selection rules of a trace: source_job, the trace serves its own source job and, as a
// template, the instances of the same job at the same workload; unbounded, its contribution has no
// usable origin. A missing, null or unsupported rule reads as unbounded, as API-contract v18 says.
const (
	SelectionSourceJob = "source_job"
	SelectionUnbounded = "unbounded"
)

// The budget owner kinds and charge classes of API-contract v18's observation table.
var (
	budgetOwnerKinds = []string{"actions_repository", "anonymous_egress", "app_installation", "unknown"}
	chargeClasses    = []string{"charged_graphql", "charged_rest", "free", "unknown"}
)

// The charge classes a request can be in.
const (
	ChargeFree           = "free"
	ChargeChargedREST    = "charged_rest"
	ChargeChargedGraphQL = "charged_graphql"
	ChargeUnknown        = "unknown"
)

// TraceManifest is API-contract v18's trace manifest: its jobs, each one source job's traced
// requests, with the digest of the observations it was derived from and the producer's revision.
type TraceManifest struct {
	Jobs             []TraceJob `json:"jobs"`
	ProducerRevision string     `json:"producer_revision"`
	SchemaVersion    int        `json:"schema_version"`
	SourceDigest     string     `json:"source_digest"`
}

// TraceJob is one trace: its identity, the source job it was recorded in (its repository, workflow
// path, event, job key and canonical matrix, its run and attempt, and the recorder's own UUID of
// the job, which is no GitHub job id), its duration where known, its selection rule (absent or null
// read as unbounded), and its requests.
type TraceJob struct {
	EventName           string         `json:"event_name"`
	JobDurationNS       *int64         `json:"job_duration_ns"`
	JobKey              string         `json:"job_key"`
	Matrix              map[string]any `json:"matrix"`
	Repository          string         `json:"repository"`
	Requests            []TraceRequest `json:"requests"`
	SelectionRule       *string        `json:"selection_rule,omitzero"`
	SourceJobInstanceID string         `json:"source_job_instance_id"`
	SourceRunAttempt    int            `json:"source_run_attempt"`
	SourceRunID         string         `json:"source_run_id"`
	TraceID             string         `json:"trace_id"`
	WorkflowPath        string         `json:"workflow_path"`
}

// TraceRequest is one traced request: its sequence in its job, its offsets from the job's inventory
// start (each null where the export has none: no response stays null), where it went, the budget it
// is charged to, its one request count, its charge and the evidence of it, its content
// classification and the rate headers GitHub answered.
type TraceRequest struct {
	APIHost          string  `json:"api_host"`
	BudgetOwnerID    string  `json:"budget_owner_id"`
	BudgetOwnerKind  string  `json:"budget_owner_kind"`
	ChargeBasis      *string `json:"charge_basis"`
	ChargeClass      string  `json:"charge_class"`
	ChargeUpperBound *int64  `json:"charge_upper_bound"`
	ChargedUnits     *int64  `json:"charged_units"`
	ContentCreation  *bool   `json:"content_creation"`
	GraphQLCost      *int64  `json:"graphql_cost"`
	Method           string  `json:"method"`
	OffsetNS         *int64  `json:"offset_ns"`
	RateLimit        *int64  `json:"rate_limit"`
	RateReset        *int64  `json:"rate_reset"`
	RateResource     *string `json:"rate_resource"`
	RequestCount     int     `json:"request_count"`
	RequestSeq       int64   `json:"request_seq"`
	ResponseOffsetNS *int64  `json:"response_offset_ns"`
	Route            string  `json:"route"`
}

// Rule is the trace's selection rule as a consumer reads it, and why it is unbounded where it is:
// a missing or null selection_rule, and one this build does not know, read as unbounded.
func (j TraceJob) Rule() (string, string) {
	switch {
	case j.SelectionRule == nil:
		return SelectionUnbounded, "the trace names no selection_rule, which API-contract v18 reads as unbounded"
	case *j.SelectionRule == SelectionSourceJob:
		return SelectionSourceJob, ""
	case *j.SelectionRule == SelectionUnbounded:
		return SelectionUnbounded, "the trace's selection_rule is unbounded"
	}
	return SelectionUnbounded, fmt.Sprintf("the trace's selection_rule %q is no rule this build supports, so it reads as unbounded", *j.SelectionRule)
}

var jobUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ReadTraceManifest reads a trace manifest strictly (readDocument) and answers it with its
// SHA-256, which its bindings file names: an unknown member, a missing member, a null where a value
// is due, a schema_version other than 1 and every rule validate holds refuse it. A missing
// selection_rule does not: that trace is unbounded.
func ReadTraceManifest(path string) (TraceManifest, string, error) {
	var m TraceManifest
	digest, err := readDocument("trace manifest", path, &m)
	if err != nil {
		return TraceManifest{}, "", err
	}
	if err := m.validate(); err != nil {
		return TraceManifest{}, "", fmt.Errorf("trace manifest %s: %w", path, err)
	}
	return m, digest, nil
}

// SourceRuns is each source run the manifest's traces name, by repository, with the attempts they
// name in their order, each once. Trace manifests come from the ci-reading.py bundle's
// --api-replay-traces-out export.
func (m TraceManifest) SourceRuns() map[string]map[int64][]int {
	runs := map[string]map[int64][]int{}
	for _, job := range m.Jobs {
		id, _ := strconv.ParseInt(job.SourceRunID, 10, 64)
		if runs[job.Repository] == nil {
			runs[job.Repository] = map[int64][]int{}
		}
		if !slices.Contains(runs[job.Repository][id], job.SourceRunAttempt) {
			runs[job.Repository][id] = append(runs[job.Repository][id], job.SourceRunAttempt)
		}
	}
	return runs
}

// validate holds a trace manifest to its schema version, its source digest and producer, each
// trace to its identity, its source job and its requests, each trace named once, and each request
// to its sequence, named once in its job, its destination, its budget, its one request, its charge
// class and the evidence a charge needs: a charged GraphQL query with no cost carries its upper
// bound and that bound's basis.
func (m TraceManifest) validate() error {
	if m.SchemaVersion != TraceInputVersion {
		return fmt.Errorf("schema_version %d, want %d", m.SchemaVersion, TraceInputVersion)
	}
	if m.SourceDigest == "" || m.ProducerRevision == "" {
		return errors.New("no source_digest or no producer_revision")
	}
	traces := map[string]bool{}
	for i, job := range m.Jobs {
		at := fmt.Sprintf("jobs[%d]", i)
		switch {
		case job.TraceID == "":
			return fmt.Errorf("%s has no trace_id", at)
		case traces[job.TraceID]:
			return fmt.Errorf("trace %s is listed twice", job.TraceID)
		case !raw.IsRepositoryName(job.Repository) || job.WorkflowPath == "" || job.EventName == "" || job.JobKey == "":
			return fmt.Errorf("trace %s lacks its repository, workflow_path, event_name or job_key", job.TraceID)
		case !isDecimalID(job.SourceRunID) || job.SourceRunAttempt < 1:
			return fmt.Errorf("trace %s's source run %q attempt %d is no GitHub run attempt", job.TraceID, job.SourceRunID, job.SourceRunAttempt)
		case !jobUUID.MatchString(job.SourceJobInstanceID):
			return fmt.Errorf("trace %s's source_job_instance_id %q is no UUID", job.TraceID, job.SourceJobInstanceID)
		case job.JobDurationNS != nil && *job.JobDurationNS < 0:
			return fmt.Errorf("trace %s's job_duration_ns is below zero", job.TraceID)
		}
		traces[job.TraceID] = true
		seqs := map[int64]bool{}
		for _, r := range job.Requests {
			if seqs[r.RequestSeq] {
				return fmt.Errorf("trace %s lists request_seq %d twice", job.TraceID, r.RequestSeq)
			}
			seqs[r.RequestSeq] = true
			if err := r.validate(); err != nil {
				return fmt.Errorf("trace %s request %d: %w", job.TraceID, r.RequestSeq, err)
			}
		}
	}
	return nil
}

func (r TraceRequest) validate() error {
	switch {
	case r.RequestSeq < 1:
		return errors.New("request_seq is not a positive sequence")
	case r.RequestCount != 1:
		return fmt.Errorf("request_count %d, and API-contract v18 makes it exactly 1", r.RequestCount)
	case r.APIHost == "" || r.Route == "" || r.Method == "" || strings.ToUpper(r.Method) != r.Method:
		return errors.New("no api_host, no route, or no upper-case method")
	case !slices.Contains(budgetOwnerKinds, r.BudgetOwnerKind) || r.BudgetOwnerID == "":
		return fmt.Errorf("budget owner %q %q is not one of API-contract v18's", r.BudgetOwnerKind, r.BudgetOwnerID)
	case r.RateResource != nil && *r.RateResource == "":
		return errors.New("rate_resource is empty, where GitHub supplying none is null")
	case !slices.Contains(chargeClasses, r.ChargeClass):
		return fmt.Errorf("charge_class %q is not one of API-contract v18's", r.ChargeClass)
	case negative(r.ChargedUnits) || negative(r.ChargeUpperBound) || negative(r.GraphQLCost):
		return errors.New("a charge below zero")
	case r.ChargeBasis != nil && *r.ChargeBasis == "":
		return errors.New("charge_basis is empty")
	case r.ChargeClass == ChargeChargedGraphQL && r.GraphQLCost == nil && (r.ChargeUpperBound == nil || r.ChargeBasis == nil):
		return errors.New("a charged GraphQL query with no graphql_cost carries no charge_upper_bound or no charge_basis")
	}
	return nil
}

func negative(v *int64) bool { return v != nil && *v < 0 }

// The joins a trace's inventory match can be, the statuses of its timing, and the bases of its
// events' offsets, in the reading's own words.
var (
	traceJoins  = []string{"ambiguous", "none", "unambiguous"}
	timingBases = []string{"absent", "anchor", "unmapped", "utc_fallback"}
)

// The values of a binding a source_job trace needs.
const (
	JoinUnambiguous  = "unambiguous"
	CoverageComplete = "complete"
	TimingComplete   = "complete"
	TimingIncomplete = "incomplete"
)

// TraceBindings is the trace bindings file the export writes beside a trace manifest: the manifest
// it pairs with by its SHA-256, the reading's revision, the identity it read with and its own reads,
// and one binding of each trace.
type TraceBindings struct {
	Jobs                []TraceBinding `json:"jobs"`
	ProducerRevision    string         `json:"producer_revision"`
	ReaderIdentity      ReaderIdentity `json:"reader_identity"`
	ReaderReads         map[string]any `json:"reader_reads"`
	SchemaVersion       int            `json:"schema_version"`
	TraceManifestDigest string         `json:"trace_manifest_digest"`
}

// ReaderIdentity is the App and installation the reading read with, and whether that App is the
// dedicated shared reader App.
type ReaderIdentity struct {
	App                   string `json:"app"`
	DedicatedSharedReader bool   `json:"dedicated_shared_reader"`
	InstallationID        string `json:"installation_id"`
}

// TraceBinding binds one trace to its inventory job: GitHub's numeric job id, its rendered name and
// its start at the inventory's one-second precision (each null unless the join is unambiguous), the
// source of the job's and its run attempt's starts, the join, the reading's coverage of the job
// (complete, or its own reason), the job's clock anchor, the step each request was sent from, and
// its timing as the reading derived it.
type TraceBinding struct {
	ClockAnchor               *ClockAnchor  `json:"clock_anchor"`
	Coverage                  string        `json:"coverage"`
	InventoryJobID            *string       `json:"inventory_job_id"`
	InventoryJobStartedAt     *time.Time    `json:"inventory_job_started_at"`
	Join                      string        `json:"join"`
	JobName                   *string       `json:"job_name"`
	JobStartedAtSource        *string       `json:"job_started_at_source"`
	RequestSteps              []RequestStep `json:"request_steps"`
	RunAttemptStartedAt       *time.Time    `json:"run_attempt_started_at"`
	RunAttemptStartedAtSource *string       `json:"run_attempt_started_at_source"`
	Timing                    BindingTiming `json:"timing"`
	TraceID                   string        `json:"trace_id"`
}

// RequestStep is the step one request of the trace was sent from, as the recorder's normalized
// observation names it: its step_key, the sending step's GITHUB_ACTION, null where the
// observation names none.
type RequestStep struct {
	RequestSeq int64   `json:"request_seq"`
	StepKey    *string `json:"step_key"`
}

// stepKeyOf is the step_key the binding records for the request with seq.
func (b TraceBinding) stepKeyOf(seq int64) *string {
	i := slices.IndexFunc(b.RequestSteps, func(s RequestStep) bool { return s.RequestSeq == seq })
	if i < 0 {
		return nil
	}
	return b.RequestSteps[i].StepKey
}

// ClockAnchor is a job's one shared clock anchor (API-contract v18's clock_anchor): W, M and O, the
// UTC source with its resolution, and the sampling gap, each INT64 a decimal string.
type ClockAnchor struct {
	MonoNS             string `json:"mono_ns"`
	OffsetOriginMonoNS string `json:"offset_origin_mono_ns"`
	SampleGapNS        string `json:"sample_gap_ns"`
	UTCNS              string `json:"utc_ns"`
	UTCResolutionNS    string `json:"utc_resolution_ns"`
	UTCSource          string `json:"utc_source"`
}

// BindingTiming is a job's timing as the reading derived it: complete or incomplete with its
// reasons, the join it rests on, and the sorted set of its events' offset bases.
type BindingTiming struct {
	Bases   []string `json:"bases"`
	Join    string   `json:"join"`
	Reasons []string `json:"reasons"`
	Status  string   `json:"status"`
}

// ReadTraceBindings reads the bindings file path holds strictly (readDocument), paired with the
// trace manifest m whose SHA-256 is manifestDigest, and answers it with its own SHA-256. It refuses
// an unknown member, a schema_version other than 1, a trace_manifest_digest that is not
// manifestDigest, a trace missing from either file or listed twice, a source_job trace whose
// binding is not unambiguous, whose coverage is not complete or whose timing is not complete, and
// request_steps that do not name each request of the trace once in request_seq order. An ambiguous
// or unjoined binding of an unbounded trace is accepted: its contribution is incomplete.
func ReadTraceBindings(path string, m TraceManifest, manifestDigest string) (TraceBindings, string, error) {
	var b TraceBindings
	digest, err := readDocument("trace bindings", path, &b)
	if err != nil {
		return TraceBindings{}, "", err
	}
	if err := b.validate(m, manifestDigest); err != nil {
		return TraceBindings{}, "", fmt.Errorf("trace bindings %s: %w", path, err)
	}
	return b, digest, nil
}

func (b TraceBindings) validate(m TraceManifest, manifestDigest string) error {
	switch {
	case b.SchemaVersion != TraceInputVersion:
		return fmt.Errorf("schema_version %d, want %d", b.SchemaVersion, TraceInputVersion)
	case b.TraceManifestDigest != manifestDigest:
		return fmt.Errorf("trace_manifest_digest %s is not the paired trace manifest's SHA-256 %s", b.TraceManifestDigest, manifestDigest)
	case b.ProducerRevision == "":
		return errors.New("no producer_revision")
	case b.ReaderIdentity.App == "" || !isDecimalID(b.ReaderIdentity.InstallationID):
		return errors.New("its reader_identity names no App or no installation id")
	}
	rules := map[string]string{}
	requests := map[string][]int64{}
	for _, job := range m.Jobs {
		rules[job.TraceID], _ = job.Rule()
		for _, r := range job.Requests {
			requests[job.TraceID] = append(requests[job.TraceID], r.RequestSeq)
		}
		slices.Sort(requests[job.TraceID])
	}
	bound := map[string]bool{}
	for _, binding := range b.Jobs {
		rule, inManifest := rules[binding.TraceID]
		switch {
		case !inManifest:
			return fmt.Errorf("trace %q is bound here and missing from the trace manifest", binding.TraceID)
		case bound[binding.TraceID]:
			return fmt.Errorf("trace %s is bound twice", binding.TraceID)
		}
		bound[binding.TraceID] = true
		if err := binding.validate(); err != nil {
			return fmt.Errorf("trace %s: %w", binding.TraceID, err)
		}
		if err := binding.validateSteps(requests[binding.TraceID]); err != nil {
			return fmt.Errorf("trace %s: %w", binding.TraceID, err)
		}
		if rule != SelectionSourceJob {
			continue
		}
		switch {
		case binding.Join != JoinUnambiguous:
			return fmt.Errorf("trace %s is source_job, and its binding's join is %s, not unambiguous", binding.TraceID, binding.Join)
		case binding.Coverage != CoverageComplete:
			return fmt.Errorf("trace %s is source_job, and its binding's coverage is %q, not complete", binding.TraceID, binding.Coverage)
		case binding.Timing.Status != TimingComplete:
			return fmt.Errorf("trace %s is source_job, and its binding's timing is %s, not complete", binding.TraceID, binding.Timing.Status)
		}
	}
	for _, job := range m.Jobs {
		if !bound[job.TraceID] {
			return fmt.Errorf("trace %s of the trace manifest is missing from the bindings", job.TraceID)
		}
	}
	return nil
}

// validate holds one binding to its join: an inventory job id, a job start of whole UTC seconds and
// its source only where the join is unambiguous, each value one of the reading's words, a coverage
// that says something, a clock anchor of decimal strings, and a timing whose bases are a sorted set.
func (b TraceBinding) validate() error {
	joined := b.Join == JoinUnambiguous
	switch {
	case !slices.Contains(traceJoins, b.Join) || !slices.Contains(traceJoins, b.Timing.Join):
		return fmt.Errorf("join %q or timing join %q is none of %s", b.Join, b.Timing.Join, strings.Join(traceJoins, ", "))
	case joined != (b.InventoryJobID != nil):
		return fmt.Errorf("its join is %s, and it names inventory job %s: an id is named exactly where the join is unambiguous", b.Join, nullable(b.InventoryJobID))
	case b.InventoryJobID != nil && !isDecimalID(*b.InventoryJobID):
		return fmt.Errorf("inventory_job_id %q is no GitHub job id", *b.InventoryJobID)
	case b.InventoryJobStartedAt != nil && (!joined || !isUTC(*b.InventoryJobStartedAt) || !isSecond(*b.InventoryJobStartedAt)):
		return errors.New("inventory_job_started_at is given where the join is not unambiguous, or is no whole UTC second")
	case b.RunAttemptStartedAt != nil && !isUTC(*b.RunAttemptStartedAt):
		return errors.New("run_attempt_started_at is not UTC")
	case !startSource(b.JobStartedAtSource) || !startSource(b.RunAttemptStartedAtSource) || b.RunAttemptStartedAtSource != nil && b.RunAttemptStartedAt == nil:
		return errors.New("a start's source is neither job_context nor inventory, or the run attempt's is given without its start")
	case b.Coverage == "":
		return errors.New("its coverage says nothing")
	case b.Timing.Status != TimingComplete && b.Timing.Status != TimingIncomplete:
		return fmt.Errorf("timing status %q is neither complete nor incomplete", b.Timing.Status)
	case b.Timing.Reasons == nil || b.Timing.Bases == nil || !ascending(b.Timing.Bases, strings.Compare):
		return errors.New("its timing's reasons or bases are missing, or its bases are no sorted set")
	case slices.ContainsFunc(b.Timing.Bases, func(basis string) bool { return !slices.Contains(timingBases, basis) }):
		return fmt.Errorf("its timing's bases %v are not the reading's words", b.Timing.Bases)
	case b.JobName != nil && *b.JobName == "":
		return errors.New("job_name is empty")
	}
	if a := b.ClockAnchor; a != nil {
		for _, value := range []string{a.UTCNS, a.MonoNS, a.OffsetOriginMonoNS} {
			if _, ok := DecimalInt64(value); !ok {
				return fmt.Errorf("clock anchor value %q is no decimal INT64 string", value)
			}
		}
		resolution, okResolution := DecimalInt64(a.UTCResolutionNS)
		gap, okGap := DecimalInt64(a.SampleGapNS)
		if !okResolution || resolution < 1 || !okGap || gap < 0 || a.UTCSource == "" {
			return errors.New("its clock anchor has no positive utc_resolution_ns, no sample_gap_ns of zero or more, or no utc_source")
		}
	}
	return nil
}

// validateSteps holds the binding's request_steps to the trace's requests, whose sequences are
// seqs in ascending order: one entry for each request, in request_seq order, none for a request
// the trace does not hold, and a step_key that says something where it is not null.
func (b TraceBinding) validateSteps(seqs []int64) error {
	for i, step := range b.RequestSteps {
		switch {
		case !slices.Contains(seqs, step.RequestSeq):
			return fmt.Errorf("request_steps names request %d, which the trace does not hold", step.RequestSeq)
		case i > 0 && step.RequestSeq == b.RequestSteps[i-1].RequestSeq:
			return fmt.Errorf("request_steps names request %d twice", step.RequestSeq)
		case i > 0 && step.RequestSeq < b.RequestSteps[i-1].RequestSeq:
			return fmt.Errorf("request_steps lists request %d after request %d, out of request_seq order", step.RequestSeq, b.RequestSteps[i-1].RequestSeq)
		case step.StepKey != nil && *step.StepKey == "":
			return fmt.Errorf("request %d's step_key is empty, where none is null", step.RequestSeq)
		}
	}
	if len(b.RequestSteps) != len(seqs) {
		for _, seq := range seqs {
			if !slices.ContainsFunc(b.RequestSteps, func(s RequestStep) bool { return s.RequestSeq == seq }) {
				return fmt.Errorf("request_steps omits request %d of the trace", seq)
			}
		}
	}
	return nil
}

// DecimalInt64 is the INT64 a canonical decimal string spells, as API-contract v18 writes one: no
// sign but a leading minus, no leading zero.
func DecimalInt64(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && strconv.FormatInt(n, 10) == s
}

// startSource says whether a start's source is null or one of the reading's two words.
func startSource(source *string) bool {
	return source == nil || *source == "job_context" || *source == "inventory"
}

func nullable(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

// bindingOf is the binding of the trace named id.
func (b TraceBindings) bindingOf(id string) TraceBinding {
	i := slices.IndexFunc(b.Jobs, func(binding TraceBinding) bool { return binding.TraceID == id })
	return b.Jobs[i]
}
