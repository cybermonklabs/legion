package main

//ci:reads packages/daemon/cmd/legion-sim/testdata/request-gap-scope/cases.json TestRequestTimingGapsStayScoped and TestRequestGapScopeKeepsUnscopedUnknowns execute the literal cases through capacityRunFlags.play

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/compare"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// Not parallel: sets linkedSimulatorCommit for in-process writer execution.
func TestRequestTimingGapsStayScoped(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	table := readRequestGapTable(t)
	for _, c := range slices.Concat(table.CompleteControls, table.TimingGaps) {
		t.Run(c.Name, func(t *testing.T) { checkRequestGapCase(t, table, c, true) })
	}
}

// Not parallel: sets linkedSimulatorCommit for in-process writer execution.
func TestRequestGapScopeKeepsUnscopedUnknowns(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	table := readRequestGapTable(t)
	for _, c := range table.Conservative {
		t.Run(c.Name, func(t *testing.T) { checkRequestGapCase(t, table, c, false) })
	}
	for _, r := range table.ReusedChecks {
		t.Logf("%s: %s %s proves %s; does not prove %s", r.Member, r.File, r.Test, r.Proves, r.DoesNotProve)
	}
}

type requestGapTable struct {
	Synthetic            string                        `json:"synthetic"`
	CountBasis           string                        `json:"count_basis"`
	GapTrace             string                        `json:"gap_trace"`
	GapSeq               int64                         `json:"gap_seq"`
	CompanionSeq         int64                         `json:"companion_seq"`
	SecondSourceRevision string                        `json:"second_source_revision"`
	RecordedPulls        []requestGapPull              `json:"recorded_pulls"`
	Timings              map[string]requestGapTiming   `json:"timings"`
	Layouts              map[string]requestGapLayout   `json:"layouts"`
	BudgetSets           map[string][]requestGapBudget `json:"budget_sets"`
	CompleteControls     []requestGapCase              `json:"complete_controls"`
	TimingGaps           []requestGapCase              `json:"timing_gaps"`
	Conservative         []requestGapCase              `json:"conservative"`
	ReusedChecks         []requestGapReusedCheck       `json:"reused_checks"`
}

type requestGapPull struct {
	Number      int       `json:"number"`
	HeadRef     string    `json:"head_ref"`
	HeadSHA     string    `json:"head_sha"`
	MergedAt    time.Time `json:"merged_at"`
	MergeCommit string    `json:"merge_commit"`
}

type requestGapTiming struct {
	Note             string `json:"note"`
	Diagnostic       string `json:"diagnostic"`
	OffsetNS         int64  `json:"offset_ns"`
	ResponseOffsetNS int64  `json:"response_offset_ns"`
	RequestStarted   bool   `json:"request_started"`
	ResponseReceived bool   `json:"response_received"`
}

type requestGapLayout struct {
	Note      string             `json:"note"`
	Gap       requestGapRequest  `json:"gap_request"`
	Companion requestGapRequest  `json:"companion_request"`
	Callers   []requestGapCaller `json:"background_callers"`
	Limits    []requestGapLimit  `json:"limits"`
}

type requestGapRequest struct {
	OwnerKind        string  `json:"owner_kind"`
	OwnerID          string  `json:"owner_id"`
	RateResource     *string `json:"rate_resource"`
	Method           string  `json:"method"`
	Route            string  `json:"route"`
	ChargeClass      string  `json:"charge_class"`
	ChargedUnits     *int64  `json:"charged_units"`
	GraphQLCost      *int64  `json:"graphql_cost"`
	OffsetNS         int64   `json:"offset_ns"`
	ResponseOffsetNS int64   `json:"response_offset_ns"`
}

type requestGapCaller struct {
	CallerID         string                   `json:"caller_id"`
	OwnerKind        string                   `json:"owner_kind"`
	OwnerID          string                   `json:"owner_id"`
	RateResource     *string                  `json:"rate_resource"`
	Coverage         requestGapCoverage       `json:"coverage"`
	ObservedEvents   []capacity.ObservedEvent `json:"observed_events"`
	EvidenceArtifact string                   `json:"evidence_artifact"`
}

type requestGapCoverage struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Basis string `json:"basis"`
}

type requestGapLimit struct {
	OwnerKind          string  `json:"owner_kind"`
	OwnerID            string  `json:"owner_id"`
	RateResource       *string `json:"rate_resource"`
	PrimaryHourlyLimit *int64  `json:"primary_hourly_limit"`
	ContentMinuteLimit *int64  `json:"content_minute_limit"`
	ContentHourLimit   *int64  `json:"content_hour_limit"`
	EvidenceArtifact   string  `json:"evidence_artifact"`
}

type requestGapCase struct {
	Name              string               `json:"name"`
	Member            string               `json:"member"`
	Producer          string               `json:"producer"`
	Mode              string               `json:"mode"`
	Layout            string               `json:"layout"`
	Timing            string               `json:"timing"`
	CandidateRevision *string              `json:"candidate_revision"`
	OtherTrace        *requestGapTraceEdit `json:"other_trace"`
	Run               requestGapRun        `json:"run"`
	Budgets           string               `json:"budgets"`
	ExistingChecks    []string             `json:"existing_checks"`
}

type requestGapTraceEdit struct {
	TraceID string `json:"trace_id"`
	Change  string `json:"change"`
}

type requestGapRun struct {
	Verdict   *string  `json:"verdict"`
	Reasons   []string `json:"reasons"`
	TraceGaps []string `json:"trace_gaps"`
}

// Verdicts are overall, primary and content; counts are raw, free, REST units, GraphQL points,
// unknown and bounded units, in printAccounting's order. The budget identity is its printed key.
type requestGapBudget struct {
	Role     string              `json:"role"`
	Budget   string              `json:"budget"`
	Verdicts [3]string           `json:"verdicts"`
	Counts   [6]int64            `json:"counts"`
	Missing  []requestGapMissing `json:"missing"`
}

type requestGapMissing struct {
	Source string `json:"source"`
	Names  string `json:"names"`
}

type requestGapReusedCheck struct {
	Member       string `json:"member"`
	File         string `json:"file"`
	Test         string `json:"test"`
	Proves       string `json:"proves"`
	DoesNotProve string `json:"does_not_prove"`
}

func readRequestGapTable(t *testing.T) requestGapTable {
	t.Helper()
	var table requestGapTable
	readRequestGapJSON(t, "testdata/request-gap-scope/cases.json", &table)
	return table
}

func checkRequestGapCase(t *testing.T, table requestGapTable, c requestGapCase, scoped bool) {
	t.Helper()
	t.Logf("%s, made by %s; existing checks: %v", c.Member, c.Producer, c.ExistingChecks)
	layout, hasLayout := table.Layouts[c.Layout]
	timing, hasTiming := table.Timings[c.Timing]
	budgets, hasBudgets := table.BudgetSets[c.Budgets]
	if !hasLayout || !hasTiming || !hasBudgets {
		t.Fatalf("case %s names unknown layout %q, timing %q or budget set %q", c.Name, c.Layout, c.Timing, c.Budgets)
	}
	if c.Mode != string(sim.ModeSimulatedHistorical) && c.Mode != string(sim.ModeRecordedSchedule) {
		t.Fatalf("unsupported fixture mode %s", c.Mode)
	}
	fix := buildStreamFixture(t, func(in *capacity.Inputs) {
		r, facts := in.Repositories[streamTestRepo], in.Selection[streamTestRepo]
		// RecordedDurations draws across all jobs with the same repository/workflow/event/
		// revision/name. Give run 81002 a distinct synthetic revision with identical workflow
		// bytes, so each run has exactly one source per job name, independent of seed.
		for i := range r.Runs {
			if r.Runs[i].ID == 81002 {
				r.Runs[i].HeadSHA = table.SecondSourceRevision
			}
		}
		for i := range facts.Provenance {
			if facts.Provenance[i].Run == 81002 {
				facts.Provenance[i].WorkflowRevision = &selection.Revision{Commit: table.SecondSourceRevision, Source: selection.SourceSimulated}
			}
		}
		listing := facts.WorkflowListings[0]
		listing.Revision = table.SecondSourceRevision
		facts.WorkflowListings = append(facts.WorkflowListings, listing)
		for _, file := range slices.Clone(r.Sources) {
			file.Revision = table.SecondSourceRevision
			r.Sources = append(r.Sources, file)
		}
		r.Pulls = map[int]raw.PullRequest{}
		for _, p := range table.RecordedPulls {
			r.Pulls[p.Number] = raw.PullRequest{Number: p.Number, State: "closed", HeadRef: p.HeadRef, HeadSHA: p.HeadSHA, BaseRef: r.DefaultBranch,
				BaseRepo: streamTestRepo, DefaultBranch: r.DefaultBranch, HeadRepo: streamTestRepo, Closed: p.MergedAt, Merged: p.MergedAt, MergeCommit: p.MergeCommit}
		}
		if c.CandidateRevision != nil {
			r.Coverage.CandidateRevision = *c.CandidateRevision
		}
	})
	dir := t.TempDir()
	traces, bindings, reference := writeRequestGapTraces(t, fix, dir, table, c, layout, timing)
	background := writeRequestGapBackground(t, fix, dir, layout)
	limits := writeRequestGapLimits(t, fix, dir, layout)
	runner, cancellation := writeRequestGapPolicies(t, fix, dir, background, traces, bindings, reference)
	eventsDir := filepath.Join(dir, "events")
	f := fix.flags(c.Mode, "1", string(sim.CopyScenarioFitted), eventsDir, filepath.Join(dir, "request-input.json"))
	f.runnerPolicy, f.cancellationPolicy = runner, cancellation
	f.requests.traces, f.requests.traceBindings, f.requests.traceReference = traces, bindings, reference
	f.requests.recorded, f.requests.recordedBindings, f.requests.recordedReference = traces, bindings, reference
	f.requests.background, f.requests.limits = background, limits
	var stdout bytes.Buffer
	if err := f.play(&stdout, fixtureRequiredCheckCourse(t)); err != nil {
		t.Fatalf("capacity run: %v\n%s", err, stdout.String())
	}
	printed, err := readPrintedRun(stdout.String())
	if err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	checkRequestGapRun(t, c.Run, printed)
	if timing.Diagnostic != "" {
		for _, reasons := range [][]string{printed.reasons, printed.traceGaps} {
			if !slices.ContainsFunc(reasons, func(r string) bool {
				return strings.Contains(r, table.GapTrace) && strings.Contains(r, timing.Diagnostic)
			}) {
				t.Errorf("no run/trace diagnostic names %s and %q: %q", table.GapTrace, timing.Diagnostic, reasons)
			}
		}
	}
	checkRequestGapBudgets(t, budgets, printed, scoped, table.GapTrace)
	streams, err := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
	if err != nil || len(streams) != 1 {
		t.Fatalf("streams %v (%v), want one\n%s", streams, err, stdout.String())
	}
	checkRequestGapStream(t, table, timing, streams[0])
	if t.Failed() {
		t.Logf("the run printed:\n%s", stdout.String())
	}
}

func requestGapRequestOf(base capacity.TraceRequest, seq int64, r requestGapRequest) capacity.TraceRequest {
	base.RequestSeq, base.OffsetNS, base.ResponseOffsetNS = seq, &r.OffsetNS, &r.ResponseOffsetNS
	base.BudgetOwnerKind, base.BudgetOwnerID, base.RateResource = r.OwnerKind, r.OwnerID, r.RateResource
	base.Method, base.Route = r.Method, r.Route
	base.ChargeClass, base.ChargedUnits, base.GraphQLCost = r.ChargeClass, r.ChargedUnits, r.GraphQLCost
	base.RateLimit, base.RateReset = nil, nil
	return base
}

func writeRequestGapTraces(t *testing.T, fix streamFixturePaths, dir string, table requestGapTable, c requestGapCase, layout requestGapLayout,
	timing requestGapTiming) (string, string, string) {
	t.Helper()
	m, digest, err := capacity.ReadTraceManifest(fix.traces)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := capacity.ReadTraceBindings(fix.traceBindings, m, digest)
	if err != nil {
		t.Fatal(err)
	}
	if c.OtherTrace != nil && c.OtherTrace.Change == "removed" {
		m.Jobs = slices.DeleteFunc(m.Jobs, func(j capacity.TraceJob) bool { return j.TraceID == c.OtherTrace.TraceID })
		b.Jobs = slices.DeleteFunc(b.Jobs, func(j capacity.TraceBinding) bool { return j.TraceID == c.OtherTrace.TraceID })
	}
	for i := range m.Jobs {
		j := &m.Jobs[i]
		if c.OtherTrace != nil && j.TraceID == c.OtherTrace.TraceID && c.OtherTrace.Change == "unbounded" {
			rule := capacity.SelectionUnbounded
			j.SelectionRule = &rule
		}
		if j.TraceID == table.GapTrace {
			gap := layout.Gap
			gap.OffsetNS, gap.ResponseOffsetNS = timing.OffsetNS, timing.ResponseOffsetNS
			base := j.Requests[0]
			j.Requests = []capacity.TraceRequest{requestGapRequestOf(base, table.GapSeq, gap), requestGapRequestOf(base, table.CompanionSeq, layout.Companion)}
		}
	}
	for i := range b.Jobs {
		if j := &b.Jobs[i]; j.TraceID == table.GapTrace {
			step := j.RequestSteps[0].StepKey
			j.RequestSteps = []capacity.RequestStep{{RequestSeq: table.GapSeq, StepKey: step}, {RequestSeq: table.CompanionSeq, StepKey: step}}
		}
	}
	// The digest labels these synthetic source jobs, including their identities, charges and
	// offsets. Both the manifest and the regenerated raw-reference header name it.
	data, err := json.Marshal(m.Jobs)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	m.SourceDigest = "sha256:" + hex.EncodeToString(sum[:])
	m.ProducerRevision, b.ProducerRevision = "synthetic-request-gap-scope", "synthetic-request-gap-scope"
	traces, bindings := filepath.Join(dir, "traces.json"), filepath.Join(dir, "trace-bindings.json")
	writeRequestGapJSON(t, traces, m)
	b.TraceManifestDigest, err = fileDigest(traces)
	if err != nil {
		t.Fatal(err)
	}
	writeRequestGapJSON(t, bindings, b)
	return traces, bindings, writeRequestGapReference(t, fix, dir, m, b)
}

// This is synthetic reference data, not evidence acquired from a recorder. Keep the base fixture's
// anchored clock convention (W = I, M = O) and regenerate every identity, sequence, signed offset
// and stored timestamp from the rewritten source jobs. Removed traces contribute no rows.
func writeRequestGapReference(t *testing.T, fix streamFixturePaths, dir string, m capacity.TraceManifest, b capacity.TraceBindings) string {
	t.Helper()
	base, err := compare.ReadReference(fix.traceRef)
	if err != nil {
		t.Fatal(err)
	}
	header := base.Header
	header.SourceDigest, header.ProducerRevision = m.SourceDigest, m.ProducerRevision
	header.Scope.InventoryCapture = "synthetic-request-gap-scope"
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	if err := enc.Encode(header); err != nil {
		t.Fatal(err)
	}
	for _, j := range m.Jobs {
		binding := b.Jobs[slices.IndexFunc(b.Jobs, func(v capacity.TraceBinding) bool { return v.TraceID == j.TraceID })]
		anchor := binding.ClockAnchor
		for _, q := range j.Requests {
			for _, event := range []struct {
				kind, tag string
				offset    *int64
			}{{compare.EventRequest, "start", q.OffsetNS}, {compare.EventResponse, "response", q.ResponseOffsetNS}} {
				if event.offset == nil {
					continue
				}
				seq, offset := strconv.FormatInt(q.RequestSeq, 10), strconv.FormatInt(*event.offset, 10)
				stored := binding.InventoryJobStartedAt.Add(time.Duration(*event.offset)).UTC().Format("2006-01-02T15:04:05.000000Z")
				precision := "1000000000"
				line := compare.ReferenceLine{
					Basis: compare.BasisAnchored, Event: event.kind, InventoryJobID: binding.InventoryJobID,
					InventoryJobStartedAt: binding.InventoryJobStartedAt, InventoryJobStartedAtPrecisionNS: &precision,
					JobInstanceID: j.SourceJobInstanceID, Join: binding.Join, MonoNS: &anchor.MonoNS,
					ObservationID: j.SourceJobInstanceID + "/" + seq + "/" + event.tag, OffsetOriginMonoNS: &anchor.OffsetOriginMonoNS,
					RawOffsetNS: &offset, Repository: j.Repository, RequestSeq: seq, RunAttempt: strconv.Itoa(j.SourceRunAttempt),
					RunID: j.SourceRunID, StoredAt: &stored, TraceID: j.TraceID, UTCNS: &anchor.UTCNS,
				}
				if err := enc.Encode(line); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	path := filepath.Join(dir, "trace-reference.jsonl")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeRequestGapBackground(t *testing.T, fix streamFixturePaths, dir string, layout requestGapLayout) string {
	t.Helper()
	var doc map[string]any
	readRequestGapJSON(t, fix.background, &doc)
	callers := doc["callers"].([]any)
	for _, c := range layout.Callers {
		evidence := requestGapEvidence(c.EvidenceArtifact)
		callers = append(callers, map[string]any{
			"arrival_mapping": nil, "bound": nil, "budget_owner_id": c.OwnerID, "budget_owner_kind": c.OwnerKind, "caller_id": c.CallerID,
			"content_creating_units": nil, "evidence_ref": evidence, "load_relation": capacity.RelationFixed,
			"observation_coverage": []any{map[string]any{"basis": c.Coverage.Basis, "end": c.Coverage.End, "evidence_ref": evidence, "gaps": []any{},
				"start": c.Coverage.Start, "status": capacity.CoverageStatusComplete}},
			"observed_events": c.ObservedEvents, "rate_resource": c.RateResource,
		})
	}
	doc["callers"] = callers
	path := filepath.Join(dir, "background.json")
	writeRequestGapJSON(t, path, doc)
	return path
}

func writeRequestGapLimits(t *testing.T, fix streamFixturePaths, dir string, layout requestGapLayout) string {
	t.Helper()
	var doc map[string]any
	readRequestGapJSON(t, fix.limits, &doc)
	budgets := doc["budgets"].([]any)
	for _, l := range layout.Limits {
		budgets = append(budgets, map[string]any{
			"budget_owner_id": l.OwnerID, "budget_owner_kind": l.OwnerKind, "content_hour_limit": l.ContentHourLimit,
			"content_minute_limit": l.ContentMinuteLimit, "evidence_ref": requestGapEvidence(l.EvidenceArtifact),
			"primary_hourly_limit": l.PrimaryHourlyLimit, "rate_resource": l.RateResource, "reset_observations": []any{},
		})
	}
	doc["budgets"] = budgets
	path := filepath.Join(dir, "limits.json")
	writeRequestGapJSON(t, path, doc)
	return path
}

// Rebuild both policies over the changed inputs, following streamBackgroundFixture.
func writeRequestGapPolicies(t *testing.T, fix streamFixturePaths, dir, background, traces, bindings, reference string) (string, string) {
	t.Helper()
	in, digest, err := capacity.ReadInputs(fix.capacityInput, "")
	if err != nil {
		t.Fatal(err)
	}
	bg, bgDigest, err := capacity.ReadBackgroundManifest(background)
	if err != nil {
		t.Fatal(err)
	}
	set, err := readTraceSet(in, traces, bindings, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	checkRequestGapReference(t, set, in, reference)
	runner, err := capacity.BuildRunnerPolicy(in, digest, &bgDigest, selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	cancellation, err := capacity.BuildCancellationPolicy(in, digest, capacity.PolicyInputs{Background: &bg, BackgroundDigest: &bgDigest, Traces: &set},
		selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	runnerPath, cancellationPath := filepath.Join(dir, "runner-policy.json"), filepath.Join(dir, "cancellation-policy.json")
	if _, _, err := capacity.WriteRunnerPolicy(runnerPath, runner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := capacity.WriteCancellationPolicy(cancellationPath, cancellation); err != nil {
		t.Fatal(err)
	}
	return runnerPath, cancellationPath
}

// Exercise the real reference decoder, identity pairing and independent clock resolver. Unlike
// Pair alone, also require exact event membership, so stale rows of removed traces cannot survive.
func checkRequestGapReference(t *testing.T, set capacity.TraceSet, in capacity.Inputs, path string) {
	t.Helper()
	ref, err := compare.ReadReference(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compare.Pair(set.Manifest, set.Bindings, ref); err != nil {
		t.Fatal(err)
	}
	resolved, err := compare.Resolve(ref, in)
	if err != nil {
		t.Fatal(err)
	}
	events := 0
	for _, job := range set.Manifest.Jobs {
		binding := set.Bindings.Jobs[slices.IndexFunc(set.Bindings.Jobs, func(b capacity.TraceBinding) bool { return b.TraceID == job.TraceID })]
		if r := resolved.Jobs[job.TraceID]; r == nil || len(r.Incomplete) != 0 {
			t.Fatalf("synthetic reference timing incomplete for %s: %+v", job.TraceID, r)
		}
		for _, q := range job.Requests {
			for _, event := range []struct {
				kind   string
				offset *int64
			}{{compare.EventRequest, q.OffsetNS}, {compare.EventResponse, q.ResponseOffsetNS}} {
				if event.offset == nil {
					continue
				}
				events++
				key := compare.EventKey{TraceID: job.TraceID, RequestSeq: q.RequestSeq, Event: event.kind}
				got, held := resolved.Event(key)
				want := binding.InventoryJobStartedAt.Add(time.Duration(*event.offset)).UnixNano()
				if !held || !got.Known || got.Floor != "" || got.Instant != want {
					t.Fatalf("synthetic reference %s: %+v (present %t), want exact instant %d", key, got, held, want)
				}
			}
		}
	}
	if len(ref.Lines) != events {
		t.Fatalf("synthetic reference has %d events, want exactly %d of the rewritten trace jobs", len(ref.Lines), events)
	}
}

// As in buildStreamFixture, hash the files array's canonical plain-string JSON. The file digest
// hashes its synthetic artifact name; it makes no claim to captured evidence.
func requestGapEvidence(artifact string) map[string]any {
	name := sha256.Sum256([]byte(artifact))
	files := []map[string]any{{"artifact": artifact, "digest": "sha256:" + hex.EncodeToString(name[:]), "version": "1"}}
	data, _ := json.Marshal(files)
	sum := sha256.Sum256(data)
	return map[string]any{"digest": "sha256:" + hex.EncodeToString(sum[:]), "files": files}
}

func readRequestGapJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func writeRequestGapJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

type printedRun struct {
	runs      int
	verdict   string
	reasons   []string
	traceGaps []string
	budgets   map[string]*printedBudget
}

type printedBudget struct {
	verdicts [3]string
	counts   [6]int64
	missing  []string
	lines    []string
}

var printedBudgetHeader = regexp.MustCompile(`^  api budget (.+?): (\S+) \(primary (\S+), content (\S+)\); (\d+) raw, (\d+) free, (\d+) REST units, ` +
	`(\d+) GraphQL points, (\d+) unknown, (\d+) bounded units$`)

// A budget block ends at the next line not indented by four spaces. Neither run-level reasons
// nor another budget's missing contributions can satisfy a budget assertion.
func readPrintedRun(stdout string) (printedRun, error) {
	out := printedRun{budgets: map[string]*printedBudget{}}
	var block *printedBudget
	for line := range strings.SplitSeq(stdout, "\n") {
		if strings.Contains(line, " not shown: ") {
			return out, fmt.Errorf("a diagnostic list is cut short: %s", line)
		}
		if block != nil && strings.HasPrefix(line, "    ") {
			block.lines = append(block.lines, line)
			if reason, held := strings.CutPrefix(line, "    missing contribution: "); held {
				block.missing = append(block.missing, reason)
			}
			continue
		}
		block = nil
		switch {
		case strings.HasPrefix(line, "run: seed "):
			out.runs++
		case strings.HasPrefix(line, "  verdict: "):
			out.verdict = strings.TrimPrefix(line, "  verdict: ")
		case strings.HasPrefix(line, "  reason: "):
			out.reasons = append(out.reasons, strings.TrimPrefix(line, "  reason: "))
		case strings.HasPrefix(line, "  trace gap: "):
			out.traceGaps = append(out.traceGaps, strings.TrimPrefix(line, "  trace gap: "))
		case strings.HasPrefix(line, "  api budget "):
			m := printedBudgetHeader.FindStringSubmatch(line)
			if m == nil {
				return out, fmt.Errorf("unrecognized budget line: %s", line)
			}
			if out.budgets[m[1]] != nil {
				return out, fmt.Errorf("budget %s is printed twice", m[1])
			}
			block = &printedBudget{verdicts: [3]string{m[2], m[3], m[4]}, lines: []string{line}}
			for i := range block.counts {
				n, err := strconv.ParseInt(m[5+i], 10, 64)
				if err != nil {
					return out, fmt.Errorf("%s: %w", line, err)
				}
				block.counts[i] = n
			}
			out.budgets[m[1]] = block
		}
	}
	if out.runs != 1 {
		return out, fmt.Errorf("summary holds %d runs, want one", out.runs)
	}
	return out, nil
}

func checkRequestGapRun(t *testing.T, want requestGapRun, printed printedRun) {
	t.Helper()
	if want.Verdict != nil {
		if verdict, _, _ := strings.Cut(printed.verdict, ","); verdict != *want.Verdict {
			t.Errorf("run verdict %q, want %s (reasons %q)", printed.verdict, *want.Verdict, printed.reasons)
		}
	}
	for _, check := range []struct {
		name string
		want []string
		got  []string
	}{{"run reasons", want.Reasons, printed.reasons}, {"trace gaps", want.TraceGaps, printed.traceGaps}} {
		if check.want != nil && len(check.want) == 0 && len(check.got) > 0 {
			t.Errorf("unexpected %s: %q", check.name, check.got)
		}
		for _, phrase := range check.want {
			if !slices.ContainsFunc(check.got, func(r string) bool { return strings.Contains(r, phrase) }) {
				t.Errorf("no %s names %q: %q", check.name, phrase, check.got)
			}
		}
	}
}

func checkRequestGapBudgets(t *testing.T, want []requestGapBudget, printed printedRun, scoped bool, gapTrace string) {
	t.Helper()
	byKey := map[string]requestGapBudget{}
	for _, b := range want {
		if _, twice := byKey[b.Budget]; twice {
			t.Fatalf("case expects budget %s twice", b.Budget)
		}
		byKey[b.Budget] = b
	}
	if got, wanted := slices.Sorted(maps.Keys(printed.budgets)), slices.Sorted(maps.Keys(byKey)); !slices.Equal(got, wanted) {
		t.Errorf("budgets %q, want exactly %q: none invented or lost", got, wanted)
	}
	for _, b := range want {
		p := printed.budgets[b.Budget]
		if p == nil {
			continue
		}
		block := strings.Join(p.lines, "\n")
		if p.verdicts != b.Verdicts || p.counts != b.Counts {
			t.Errorf("%s %s: verdicts %v, counts %v; want verdicts %v, counts %v:\n%s", b.Role, b.Budget, p.verdicts, p.counts, b.Verdicts, b.Counts, block)
		}
		if b.Verdicts[0] == capacity.VerdictPass && len(p.missing) > 0 {
			t.Errorf("passing budget %s lists missing contributions:\n%s", b.Budget, block)
		}
		for _, m := range b.Missing {
			if !slices.ContainsFunc(p.missing, func(r string) bool {
				return strings.Contains(r, m.Names) && (m.Source == "any" || strings.HasPrefix(r, "instance "))
			}) {
				t.Errorf("%s lacks %s-scoped contribution naming %q:\n%s", b.Budget, m.Source, m.Names, block)
			}
		}
		if scoped {
			for _, reason := range p.missing {
				if strings.HasPrefix(reason, "the run: ") && strings.Contains(reason, gapTrace) {
					t.Errorf("%s repeats a known-budget timing gap as run-scoped: %s", b.Budget, reason)
				}
			}
		}
	}
}

func checkRequestGapStream(t *testing.T, table requestGapTable, timing requestGapTiming, stream string) {
	t.Helper()
	_, records := readStreamLines(t, stream)
	instances := map[string]bool{}
	started, answered := map[string]int{}, map[string]int{}
	for _, rec := range records {
		p, _ := rec["payload"].(map[string]any)
		if rec["kind"] == string(sim.EventRequestStarted) && p["trace_id"] == table.GapTrace {
			instances[p["job_instance_id"].(string)] = true
			started[fmt.Sprint(p["request_seq"])]++
		}
	}
	for _, rec := range records {
		p, _ := rec["payload"].(map[string]any)
		if id, _ := p["job_instance_id"].(string); rec["kind"] == string(sim.EventResponseReceived) && instances[id] {
			answered[fmt.Sprint(p["request_seq"])]++
		}
	}
	once := func(held bool) int {
		if held {
			return 1
		}
		return 0
	}
	for _, q := range []struct {
		seq               int64
		starts, responses int
	}{{table.GapSeq, once(timing.RequestStarted), once(timing.ResponseReceived)}, {table.CompanionSeq, 1, 1}} {
		seq := strconv.FormatInt(q.seq, 10)
		if started[seq] != q.starts || answered[seq] != q.responses {
			t.Errorf("request %s of %s: %d starts, %d responses; want %d and %d", seq, table.GapTrace, started[seq], answered[seq], q.starts, q.responses)
		}
	}
}
