package capacity

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
)

// RequestInputVersion is the schema_version of the request-input sidecar
// (`capacity run --request-input-out`), independent of every other document's.
const RequestInputVersion = 1

// RequestInput is the canonical request-input sidecar a capacity run writes before its events,
// whose SHA-256 is the run header's request_input_digest: the workload it was bound under, the
// traces_workload_head the header carries (null in the two historical modes, where no common head
// exists, and the final workload commit in candidate mode), and each trace input set it read, the
// replay templates and the independent recorded observations (null where none was given). It is a
// catalogue of source bindings and selection rules, not of the jobs a seed or scenario generated:
// an emitted instance names its trace and template, and the catalogue names the binding. Paths are
// no input identity and are not in it.
type RequestInput struct {
	Mode                 string           `json:"mode"`
	RecordedObservations *RequestInputSet `json:"recorded_observations"`
	SchemaVersion        int              `json:"schema_version"`
	Templates            RequestInputSet  `json:"templates"`
	TracesWorkloadHead   *string          `json:"traces_workload_head"`
	Workload             string           `json:"workload"`
}

// RequestInputSet is one trace input set: the digests of its trace manifest, its bindings file and
// its raw reference file, the manifest's source digest and producer revision, and each trace's
// binding as the run bound it.
type RequestInputSet struct {
	BindingsDigest   string              `json:"bindings_digest"`
	ManifestDigest   string              `json:"manifest_digest"`
	ProducerRevision string              `json:"producer_revision"`
	ReferenceDigest  string              `json:"reference_digest"`
	SourceDigest     string              `json:"source_digest"`
	Traces           []RequestInputTrace `json:"traces"`
}

// RequestInputTrace is one trace's complete binding: its identity and selection rule, its source
// job (repository, workflow path, event, job key, matrix, run, attempt and the recorder's job UUID)
// with the inventory job and start its binding names, the source run's execution revision (its head
// commit) and proven workflow revision (each null where the input does not hold it), the state the
// run bound it in with why, and, for a candidate, its workload-content evidence.
type RequestInputTrace struct {
	Content               *RequestInputContent `json:"content"`
	EventName             string               `json:"event_name"`
	ExecutionRevision     *string              `json:"execution_revision"`
	InventoryJobID        *string              `json:"inventory_job_id"`
	InventoryJobStartedAt *time.Time           `json:"inventory_job_started_at"`
	JobKey                string               `json:"job_key"`
	Matrix                map[string]any       `json:"matrix"`
	Reason                string               `json:"reason"`
	Repository            string               `json:"repository"`
	SelectionRule         string               `json:"selection_rule"`
	SourceJobInstanceID   string               `json:"source_job_instance_id"`
	SourceRunAttempt      int                  `json:"source_run_attempt"`
	SourceRunID           string               `json:"source_run_id"`
	Status                string               `json:"status"`
	TraceID               string               `json:"trace_id"`
	WorkflowPath          string               `json:"workflow_path"`
	WorkflowRevision      *string              `json:"workflow_revision"`
}

// RequestInputContent is a candidate trace's workload-content evidence: the execution revision and
// the final workload, each file the job reads with its blob at both, and the proof's state.
type RequestInputContent struct {
	Execution string             `json:"execution"`
	Files     []RequestInputBlob `json:"files"`
	Final     string             `json:"final"`
	Reason    string             `json:"reason"`
	Status    string             `json:"status"`
}

// RequestInputBlob is one file a candidate trace's job reads, with its blob at the execution
// revision and at the final workload, each null where the input does not hold it.
type RequestInputBlob struct {
	Execution *string `json:"execution"`
	Final     *string `json:"final"`
	Path      string  `json:"path"`
}

// TracesWorkloadHead is the run header's traces_workload_head under mode and workload: null in
// recorded_schedule and simulated_historical mode, whose traces come from many historical
// revisions, and the final workload commit in candidate mode.
func TracesWorkloadHead(mode, workload string) *string {
	if mode != modeCandidate {
		return nil
	}
	head := workload
	return &head
}

// BuildRequestInput is the request-input sidecar of a run under mode and workload: templates, the
// replay template set, with the digest of its raw reference file; recorded, the recorded-observation
// set with its own reference file's digest, nil where none was given.
func BuildRequestInput(mode, workload string, templates TraceSet, templateReference string, recorded *TraceSet, recordedReference string) (RequestInput, error) {
	if _, err := ParseMode(mode); err != nil {
		return RequestInput{}, err
	}
	if (mode == modeCandidate) == (workload == selection.WorkloadHistorical) {
		return RequestInput{}, fmt.Errorf("request input: a %s run cannot play the workload %q", mode, workload)
	}
	in := RequestInput{Mode: mode, SchemaVersion: RequestInputVersion, TracesWorkloadHead: TracesWorkloadHead(mode, workload), Workload: workload,
		Templates: requestInputSet(templates, templateReference)}
	if recorded != nil {
		set := requestInputSet(*recorded, recordedReference)
		in.RecordedObservations = &set
	}
	return in, in.validate()
}

func requestInputSet(s TraceSet, reference string) RequestInputSet {
	out := RequestInputSet{BindingsDigest: s.BindingsDigest, ManifestDigest: s.ManifestDigest, ProducerRevision: s.Manifest.ProducerRevision,
		ReferenceDigest: reference, SourceDigest: s.Manifest.SourceDigest, Traces: []RequestInputTrace{}}
	for _, t := range s.Traces {
		trace := RequestInputTrace{EventName: t.Job.EventName, InventoryJobID: t.Binding.InventoryJobID, InventoryJobStartedAt: t.Binding.InventoryJobStartedAt,
			JobKey: t.Job.JobKey, Matrix: t.Job.Matrix, Reason: t.Reason, Repository: t.Job.Repository, SelectionRule: t.Rule,
			SourceJobInstanceID: t.Job.SourceJobInstanceID, SourceRunAttempt: t.Job.SourceRunAttempt, SourceRunID: t.Job.SourceRunID, Status: t.Status,
			TraceID: t.Job.TraceID, WorkflowPath: t.Job.WorkflowPath}
		if t.Run != nil {
			head := t.Run.HeadSHA
			trace.ExecutionRevision = &head
		}
		if t.Revision != "" {
			revision := t.Revision
			trace.WorkflowRevision = &revision
		}
		if p := t.Content; p != nil {
			content := &RequestInputContent{Execution: p.Execution, Files: []RequestInputBlob{}, Final: p.Final, Reason: p.Reason, Status: p.Status}
			for _, f := range p.Files {
				content.Files = append(content.Files, RequestInputBlob{Execution: orNull(f.Execution), Final: orNull(f.Final), Path: f.Path})
			}
			trace.Content = content
		}
		out.Traces = append(out.Traces, trace)
	}
	return out
}

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// validate holds the sidecar to its version, its mode's traces_workload_head, and each set to the
// digests of its three files and its manifest's source digest and producer.
func (in RequestInput) validate() error {
	if in.SchemaVersion != RequestInputVersion {
		return fmt.Errorf("request input: schema_version %d, want %d", in.SchemaVersion, RequestInputVersion)
	}
	if head := TracesWorkloadHead(in.Mode, in.Workload); (head == nil) != (in.TracesWorkloadHead == nil) || head != nil && *head != *in.TracesWorkloadHead {
		return errors.New("request input: its traces_workload_head is not its mode's")
	}
	sets := []RequestInputSet{in.Templates}
	if in.RecordedObservations != nil {
		sets = append(sets, *in.RecordedObservations)
	}
	for _, s := range sets {
		if !inputDigest(s.ManifestDigest) || !inputDigest(s.BindingsDigest) || !inputDigest(s.ReferenceDigest) || s.SourceDigest == "" || s.ProducerRevision == "" {
			return errors.New("request input: a trace input set lacks the digest of its manifest, bindings or reference file, or its source digest or producer")
		}
	}
	return nil
}

// WriteRequestInput writes the sidecar to path as one JSON object in canonical key order
// (writeDocument), through window.WriteFile's atomic replacement, and answers its SHA-256, the run
// header's request_input_digest, and its size.
func WriteRequestInput(path string, in RequestInput) (string, int64, error) {
	if err := in.validate(); err != nil {
		return "", 0, err
	}
	return writeDocument("request input", path, in)
}
