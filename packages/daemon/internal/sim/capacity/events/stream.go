// Package events writes a capacity run's event stream, event contract v19's JSON Lines: one file
// for each seed and scenario, `<run_identity>.jsonl` in the events directory, whose first line is
// the stream's header and each later line one of the run's records, as the run makes it
// (sim.EventSink). It writes each record while the run goes, so no stream is held whole in memory,
// and it writes a field only where the contract names it: a field the contract gives no null form
// that the run did not supply leaves the stream incomplete, and the writer then removes what it
// wrote rather than leave a stream that claims to be complete (Writer.Close).
package events

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// StreamFile is the name of a stream's file in the events directory.
func StreamFile(identity string) string { return identity + ".jsonl" }

// Writer writes one capacity run's stream into the events directory (sim.EventSink): the header of
// the run's immutable inputs and of what its start fixes, then each record the run makes, numbered
// as the run numbered it. It writes into a file of its own beside the stream's name and gives it
// that name only when the run has supplied every field the contract requires (Close).
type Writer struct {
	dir      string
	inputs   capacity.RunInputs
	identity string
	file     *os.File
	out      *bufio.Writer
	enc      *json.Encoder
	branches map[string]string
	missing  []Missing
	written  int
	err      error
}

// Missing is one field of the contract the run did not supply, which leaves its stream incomplete:
// the record kind it is a field of ("header" for the header's), the field, and why.
type Missing struct {
	Kind   string
	Field  string
	Reason string
}

// String is the missing field as a summary names it.
func (m Missing) String() string { return m.Kind + "." + m.Field + ": " + m.Reason }

// NewWriter is the writer of the stream of inputs, a run's canonical immutable input manifest,
// into dir: it names the stream by the manifest's digest (capacity.RunIdentity) and opens the file
// it writes into there.
func NewWriter(dir string, inputs capacity.RunInputs) (*Writer, error) {
	identity, err := capacity.RunIdentity(inputs)
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, StreamFile(identity)+".*.partial")
	if err != nil {
		return nil, fmt.Errorf("the stream %s: %w", identity, err)
	}
	w := &Writer{dir: dir, inputs: inputs, identity: identity, file: file, out: bufio.NewWriter(file), branches: map[string]string{}}
	w.enc = json.NewEncoder(w.out)
	w.enc.SetEscapeHTML(false)
	return w, nil
}

// Identity is the stream's run_identity.
func (w *Writer) Identity() string { return w.identity }

// Begin writes the stream's header: each member of the run's input manifest, its run_identity,
// and what the run's start fixes, the queue settings in force at simulation_from, the predecessor
// links its copies drop and whether it reads jumps from the record, with why not.
func (w *Writer) Begin(start sim.CapacityStart) {
	for _, s := range start.InitialSettings {
		w.branches[s.Repository] = s.BaseBranch
	}
	data, err := json.Marshal(w.inputs)
	if err != nil {
		w.fail(err)
		return
	}
	header := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&header); err != nil {
		w.fail(err)
		return
	}
	settings := make([]any, 0, len(start.InitialSettings))
	for _, s := range start.InitialSettings {
		settings = append(settings, map[string]any{"repository": s.Repository, "base_branch": s.BaseBranch, "version": orNull(s.Version),
			"params": paramsOf(s.Params)})
	}
	header["record_type"], header["run_identity"] = "header", w.identity
	header["initial_queue_settings"] = settings
	header["dropped_predecessor_link_count"] = start.DroppedPredecessorLinks
	header["jump_inference_status"] = map[string]any{"enabled": start.JumpInference.Enabled, "reason": orNull(start.JumpInference.Reason)}
	w.headerMissing()
	w.line(header)
}

// headerMissing names each header member the contract requires that the run's inputs left out: in
// a capacity run, its request, background and limit manifests (its api_projection is always full),
// its required-check course, a runner pool whose capacity and competing occupancy are known, and,
// in a simulated mode, its conflict model.
func (w *Writer) headerMissing() {
	in := w.inputs
	need := func(field string, held bool, why string) {
		if !held {
			w.miss(Missing{Kind: "header", Field: field, Reason: why})
		}
	}
	need("simulator_commit", in.SimulatorCommit != "", "the simulator names no commit")
	need("simulator_binary_digest", in.SimulatorBinaryDigest != "", "the simulator's executable was not read")
	need("arrival_manifest_ref", in.ArrivalManifestRef != "", "the arrival manifest reference was not given (--manifest-ref)")
	need("contract_artifact_ref", in.ContractArtifactRef != "", "the contract artifact reference was not given (--contract-ref)")
	need("workflow_input_digest", in.WorkflowInputDigest != "", "the capacity input holds no workflow_input_digest for the repository")
	need("required_check_manifest_digest", in.RequiredCheckManifestDigest != nil, "the required-check course was not collected")
	need("pools", len(in.Pools) > 0, "the runner policy declares no pool whose capacity and competing occupancy are known")
	if in.APIProjection == "full" {
		need("request_input_digest", in.RequestInputDigest != nil, "the request inputs were not given")
		need("background_manifest_digest", in.BackgroundManifestDigest != nil, "the background manifest was not given")
		need("resource_limit_manifest_digest", in.ResourceLimitManifestDigest != nil, "the limit manifest was not given")
		if in.Mode == string(sim.ModeCandidate) {
			need("traces_workload_head", in.TracesWorkloadHead != nil && *in.TracesWorkloadHead != "", "candidate mode with full api_projection requires traces_workload_head")
		}
	}
	if in.Mode != string(sim.ModeRecordedSchedule) {
		need("conflict_model_digest", in.ConflictModelDigest != nil, "the copy conflict model was not fitted")
	}
}

// Event writes one record of the run, a line of the stream: the envelope every record carries and
// the payload of its kind. A record that lacks a field the contract requires is not written, and
// leaves the stream incomplete.
func (w *Writer) Event(ev sim.CapacityEvent) {
	r := &record{w: w, ev: ev}
	line := r.envelope()
	if len(r.missing) > 0 {
		for _, m := range r.missing {
			w.miss(m)
		}
		return
	}
	w.line(line)
}

// Result is what a stream's writer wrote: the stream's file in the events directory ("" where it
// wrote none), its run_identity, how many records it holds after its header, and each field the
// run did not supply, which left it unwritten.
type Result struct {
	Path     string
	Identity string
	Records  int
	Missing  []Missing
}

// Close ends the stream once the run has ended. A stream the run supplied every required field of
// takes its name, `<run_identity>.jsonl`; any other is removed, so no stream that claims to be
// complete stands, and the result names each field that was missing, once each.
func (w *Writer) Close() (Result, error) {
	result := Result{Identity: w.identity, Missing: w.missing}
	err := errors.Join(w.err, w.out.Flush(), w.file.Close())
	if err != nil || len(w.missing) > 0 {
		return result, errors.Join(err, os.Remove(w.file.Name()))
	}
	path := filepath.Join(w.dir, StreamFile(w.identity))
	if err := os.Rename(w.file.Name(), path); err != nil {
		return result, errors.Join(err, os.Remove(w.file.Name()))
	}
	result.Path, result.Records = path, w.written
	return result, nil
}

// Abort discards a failed run's partial stream without flushing or publishing it.
func (w *Writer) Abort() error {
	return errors.Join(w.err, w.file.Close(), os.Remove(w.file.Name()))
}

// line writes one line of the stream, unless an earlier record made it incomplete or a write failed.
func (w *Writer) line(v any) {
	if w.err != nil || len(w.missing) > 0 {
		return
	}
	if err := w.enc.Encode(v); err != nil {
		w.fail(err)
		return
	}
	if _, header := v.(map[string]any)["sequence"]; header {
		w.written++
	}
}

// fail keeps the first write error of the stream.
func (w *Writer) fail(err error) {
	if w.err == nil {
		w.err = fmt.Errorf("the stream %s: %w", w.identity, err)
	}
}

// miss keeps a field the run did not supply, once for each kind and field.
func (w *Writer) miss(m Missing) {
	if !slices.ContainsFunc(w.missing, func(each Missing) bool { return each.Kind == m.Kind && each.Field == m.Field }) {
		w.missing = append(w.missing, m)
	}
}

// eventID is the event_id of the record at place: the stream's run_identity, then its sequence.
func (w *Writer) eventID(place int) string {
	return w.identity + "/" + strconv.Itoa(place+1)
}

// ns is a moment's offset from simulation_from in nanoseconds, as a decimal string.
func (w *Writer) ns(at time.Time) string {
	return strconv.FormatInt(int64(at.Sub(w.inputs.SimulationFrom)), 10)
}

// record is one record of the run as the writer encodes it, with each required field it lacks.
type record struct {
	w       *Writer
	ev      sim.CapacityEvent
	missing []Missing
}

// need names field of the record's kind missing, for why, where held is false.
func (r *record) need(field string, held bool, why string) {
	if !held {
		r.missing = append(r.missing, Missing{Kind: string(r.ev.Kind), Field: field, Reason: why})
	}
}

// queueKinds are the kinds of a record of a repository's queue, which name the queue's base branch.
var queueKinds = []sim.CapacityEventKind{
	sim.EventReadyArrival, sim.EventPREvent, sim.EventQueueEntered, sim.EventQueueStayEnded, sim.EventCopyOutcome, sim.EventGroupCreated,
	sim.EventGroupReplaced, sim.EventGroupRemoved, sim.EventGroupMerged, sim.EventGroupChecksCompleted, sim.EventConflictEvaluated,
	sim.EventJump, sim.EventSettingsChanged,
}

// envelope is the record's line: the fields every record carries and the payload of its kind. A
// record's cause is null only where it is a recorded fact or a declared input source's root, which
// names its source, or a boundary record; it names an earlier record of the stream.
func (r *record) envelope() map[string]any {
	ev, w := r.ev, r.w
	line := map[string]any{
		"record_type": "event", "schema_version": capacity.StreamSchemaVersion, "run_identity": w.identity, "event_id": w.eventID(ev.Seq),
		"sequence": ev.Seq + 1, "kind": string(ev.Kind), "sim_at_ns": w.ns(ev.At), "recorded_at": timeOrNull(ev.RecordedAt),
		"source_event_id": orNull(ev.Source), "cause_event_id": nil, "provenance": ev.Provenance, "repository": orNull(ev.Repo), "base_branch": nil,
	}
	switch {
	case ev.Cause != nil && *ev.Cause >= 0 && *ev.Cause < ev.Seq:
		line["cause_event_id"] = w.eventID(*ev.Cause)
	case ev.Cause != nil:
		r.need("cause_event_id", false, fmt.Sprintf("the run names record %d as its cause, which is no record before it", *ev.Cause))
	default:
		r.need("cause_event_id", ev.Provenance == sim.ProvenanceBoundary || ev.Source != "",
			"the run names no record whose transition made it, and it is no recorded fact or declared input source")
	}
	if slices.Contains(queueKinds, ev.Kind) {
		branch, held := w.branches[ev.Repo]
		r.need("base_branch", held, "the run plays no queue of "+ev.Repo)
		line["base_branch"] = branch
	}
	r.need("provenance", ev.Provenance != "", "the record names no provenance")
	line["payload"] = r.payload()
	switch {
	case ev.Run != nil && ev.Run.SourceRun != 0:
		payload := line["payload"].(map[string]any)
		payload["source_run_id"] = strconv.FormatInt(ev.Run.SourceRun, 10)
		payload["source_run_attempt"] = ev.Run.SourceAttempt
	case ev.Job != nil && ev.Job.Source != nil:
		payload, source := line["payload"].(map[string]any), ev.Job.Source
		payload["source_run_id"] = strconv.FormatInt(source.RunID, 10)
		payload["source_run_attempt"] = source.RunAttempt
		payload["source_job_id"] = strconv.FormatInt(source.JobID, 10)
	}
	return line
}

// payload is the record's payload: the fields event contract v19 names for its kind.
func (r *record) payload() map[string]any {
	ev, w := r.ev, r.w
	switch ev.Kind {
	case sim.EventOpeningSnapshot:
		copies := []any{}
		for _, c := range ev.Snapshot.Copies {
			copies = append(copies, map[string]any{"arrival_copy_id": c.Copy, "source_pr_id": c.SourcePR, "source_head": c.SourceHead,
				"source_class": string(c.SourceClass), "ready_at": timeOrNull(c.ReadyAt)})
		}
		stays := []any{}
		for _, s := range ev.Snapshot.Stays {
			stays = append(stays, map[string]any{"source_pr_id": s.Repo + "#" + strconv.Itoa(s.PullRequest), "recorded_entered_at": timeOrNull(s.Entered),
				"recorded_exited_at": timeOrNull(s.Exited)})
		}
		return map[string]any{"copies": copies, "queue_stays": stays, "groups": []any{}, "running_attempts": []any{}, "occupied_runner_slots": []any{}}
	case sim.EventReadyArrival:
		a := ev.Arrival
		return map[string]any{"arrival_copy_id": ev.Copy, "source_pr_id": a.SourcePR, "source_head": a.SourceHead, "source_class": string(a.SourceClass),
			"ready_at": timeOrNull(a.ReadyAt), "manifest_entry_id": a.ManifestEntry}
	case sim.EventPREvent:
		p := ev.PR
		r.need("event_source_rule", p.Rule != "", "the event names no rule that played it")
		return map[string]any{"arrival_copy_id": orNull(ev.Copy), "source_pr_id": p.SourcePR, "action": orNull(p.Action), "source_head": orNull(p.SourceHead),
			"event_source_rule": p.Rule}
	case sim.EventQueueEntered:
		s := ev.Stay
		r.need("queue_settings_version", s.SettingsVersion != "", "no version of the queue's settings was in force at the entry")
		r.need("priority", s.Priority != "", "the entry names no priority")
		return map[string]any{"arrival_copy_id": orNull(ev.Copy), "queue_stay_id": s.Stay, "source_head": s.SourceHead, "priority": s.Priority,
			"queue_settings_version": s.SettingsVersion}
	case sim.EventQueueStayEnded:
		return r.stayEnded()
	case sim.EventCopyOutcome:
		return map[string]any{"arrival_copy_id": ev.Copy, "outcome": ev.Outcome.Outcome, "outcome_at_ns": w.ns(ev.At), "reason": orNull(ev.Outcome.Reason)}
	case sim.EventGroupCreated:
		return r.groupCreated()
	case sim.EventGroupReplaced:
		g := ev.Group
		r.need("replacement_group_id", g.Replacement != "", "a replaced group must name its replacement_group_id")
		r.need("member_ids", len(g.Members) > 0, "the run names no member of the replaced group")
		return map[string]any{"group_id": g.Group, "replacement_group_id": g.Replacement, "member_ids": listOf(g.Members), "reason": g.Reason}
	case sim.EventGroupRemoved:
		return map[string]any{"group_id": ev.Group.Group, "reason": ev.Group.Reason, "actor": nil}
	case sim.EventGroupMerged:
		g := ev.Group
		r.need("merge_id", g.Merge != "", "the run names no merge the group made")
		r.need("target_branch", g.TargetBranch != "", "the run names no branch the group merged into")
		return map[string]any{"group_id": g.Group, "merged_copy_ids": listOf(g.Merged), "merge_id": g.Merge, "target_branch": g.TargetBranch}
	case sim.EventGroupChecksCompleted:
		return r.checksCompleted()
	case sim.EventSettingsChanged:
		s := ev.Settings
		var interval any
		if !s.KnownFrom.IsZero() || !s.KnownTo.IsZero() {
			interval = map[string]any{"from": timeOrNull(s.KnownFrom), "to": timeOrNull(s.KnownTo)}
		}
		r.need("source", s.Source != "", "the record names no source of the settings")
		return map[string]any{"repository": ev.Repo, "base_branch": s.BaseBranch, "old": paramsOf(s.Old), "new": paramsOf(s.New), "applied_at_ns": w.ns(s.AppliedAt),
			"timing_quality": s.TimingQuality, "known_effective_interval": interval, "source_read_at": timeOrNull(s.SourceReadAt),
			"unchanged_since": timeOrNull(s.UnchangedSince), "source": s.Source}
	case sim.EventJump:
		j := ev.Jump
		over := []any{}
		for _, o := range j.Evidence {
			over = append(over, map[string]any{"pull_request": o.PullRequest, "arrival_copy_id": orNull(o.Copy), "recorded_entered_at": timeOrNull(o.RecordedEntered),
				"recorded_exited_at": timeOrNull(o.RecordedExited)})
		}
		var actor, recorded any
		if j.Actor != nil {
			actor = *j.Actor
		}
		if j.RecordedAt != nil {
			recorded = timeOrNull(*j.RecordedAt)
		}
		return map[string]any{"arrival_copy_id": ev.Copy, "queue_stay_id": j.Stay, "source": j.Source, "actor": actor, "recorded_time": recorded,
			"applied_at_ns": w.ns(ev.At), "previous_position": j.From, "new_position": j.To,
			"inference_evidence": map[string]any{"stay_entered_at": timeOrNull(j.StayEntered), "stay_exited_at": timeOrNull(j.StayExited), "jumped_over": over}}
	case sim.EventWorkflowCreated:
		return r.workflowCreated()
	case sim.EventAttemptStarted:
		run := ev.Run
		var source any
		if run.SourceRun != 0 {
			r.need("source_attempt", run.SourceAttempt > 0, "the run's template names no attempt of its recorded run")
			source = map[string]any{"run_id": strconv.FormatInt(run.SourceRun, 10), "run_attempt": run.SourceAttempt}
		}
		return map[string]any{"workflow_attempt_id": run.Attempt, "workflow_run_id": run.Run, "attempt_number": run.Number, "source_attempt": source}
	case sim.EventRunCancelRequested:
		c := ev.Cancel
		r.need("cancellation_rule", c.Rule != "", "the cancel names no act of the cancellation policy")
		return map[string]any{"workflow_attempt_id": c.Attempt, "reason": c.Reason, "responsible_group_id": orNull(c.Group), "cancellation_rule": c.Rule}
	case sim.EventRunCompleted:
		return map[string]any{"workflow_attempt_id": ev.Run.Attempt, "effective_end_ns": w.ns(ev.At), "outcome": ev.Run.Outcome}
	case sim.EventJobReady:
		j := ev.Job
		return map[string]any{"job_instance_id": j.Instance, "workflow_attempt_id": orNull(j.Attempt), "job_key": orNull(j.Key), "matrix": matrixOf(j.Matrix),
			"dependency_ids": listOf(j.Needs), "required_runner_class": orNull(j.RunnerLabel)}
	case sim.EventJobStarted:
		j := ev.Job
		r.need("pool_id", j.Pool != "", "the job ran in no declared pool")
		r.need("runner_slot_id", j.Slot != "", "the job names no runner slot")
		return map[string]any{"job_instance_id": j.Instance, "runner_slot_id": j.Slot, "pool_id": j.Pool, "repository": ev.Repo, "ready_at_ns": w.ns(j.ReadyAt),
			"started_at_ns": w.ns(j.StartedAt)}
	case sim.EventJobCancelRequested:
		c := ev.Cancel
		return map[string]any{"job_instance_id": c.Instance, "cause": c.Reason, "request_at_ns": w.ns(c.RequestAt)}
	case sim.EventJobEnded:
		j := ev.Job
		r.need("outcome", j.Outcome != "", "the job's end names no outcome")
		return map[string]any{"job_instance_id": j.Instance, "effective_end_ns": w.ns(j.EndedAt), "outcome": j.Outcome, "slot_released": j.SlotReleased,
			"outcome_fit": orNull(j.OutcomeFit), "cancel_class": orNull(j.CancelClass), "flake_ids": []any{}}
	case sim.EventCheckReported:
		c := ev.Check
		return map[string]any{"group_id": orNull(c.Group), "group_head": orNull(c.Head), "context": c.Context, "app_id": appOf(c.AppID),
			"workflow_attempt_id": orNull(c.Attempt), "source_job": sourceOf(c.Source), "observed_state": c.State, "conclusion": orNull(c.Conclusion),
			"reported_at_ns": w.ns(ev.At), "source_policy": c.Policy}
	case sim.EventJobWaitChanged:
		return map[string]any{"job_instance_id": ev.Wait.Instance, "wait_reason": ev.Wait.Reason, "controlling_state": ev.Wait.State,
			"transition_at_ns": w.ns(ev.At)}
	case sim.EventConflictEvaluated:
		c := ev.Conflict
		return map[string]any{"question_id": c.Question, "group_id": orNull(c.Group), "subject_arrival_copy_id": c.Subject, "opposing_id": orNull(c.Opposing),
			"subject_simulated_head": c.SubjectHead, "opposing_simulated_head": orNull(c.OpposingHead), "subject_source_head": c.SubjectSourceHead,
			"opposing_source_head": orNull(c.OpposingSourceHead), "initial_base_commit": orNull(c.InitialBase), "evaluation_point": string(c.Point),
			"conflict": c.Conflict, "decision_source": string(c.Source), "reason": orNull(c.Reason), "reused": c.Reused, "original_question_id": orNull(c.Original)}
	case sim.EventRequestStarted:
		q := ev.Request
		return map[string]any{"job_instance_id": q.Instance, "request_seq": q.RequestSeq, "trace_id": q.TraceID,
			"offset_ns": strconv.FormatInt(q.OffsetNS, 10), "method": q.Method, "normalized_route": q.Route,
			"budget_owner_kind": q.BudgetOwnerKind, "budget_owner_id": q.BudgetOwnerID, "rate_resource": ptrString(q.RateResource)}
	case sim.EventResponseReceived:
		q := ev.Request
		return map[string]any{"job_instance_id": q.Instance, "request_seq": q.RequestSeq,
			"response_offset_ns": ptrInt64String(q.ResponseOffsetNS), "request_count": q.RequestCount, "charge_class": q.ChargeClass,
			"charged_units": ptrInt64(q.ChargedUnits), "charge_upper_bound": ptrInt64(q.ChargeUpperBound),
			"graphql_cost": ptrInt64(q.GraphQLCost), "content_creation": ptrBool(q.ContentCreation),
			"limit_evidence_ref": orNull(q.LimitEvidenceRef)}
	case sim.EventBackgroundAPIActivity:
		b := ev.Background
		r.need("caller_id", b.CallerID != "", "the background activity names no caller")
		r.need("source_manifest_digest", b.SourceManifestDigest != "", "the background activity names no source manifest digest")
		r.need("charged_units", b.ChargeClass != capacity.ChargeChargedREST || b.ChargedUnits == nil || *b.ChargedUnits == b.ChargedCount,
			"known REST units differ from the charged request count; their charged_units field awaits contract agreement")
		return map[string]any{"caller_id": b.CallerID, "source_manifest_digest": b.SourceManifestDigest,
			"point_at_ns": w.nsOrNull(b.PointAt), "interval_start_ns": w.nsOrNull(b.IntervalStart), "interval_end_ns": w.nsOrNull(b.IntervalEnd),
			"budget_owner_kind": b.BudgetOwnerKind, "budget_owner_id": b.BudgetOwnerID, "rate_resource": ptrString(b.RateResource),
			"raw_count": b.RawCount, "free_count": b.FreeCount, "charged_count": b.ChargedCount,
			"graphql_points": ptrInt64(b.GraphQLPoints), "charge_bound": ptrInt64(b.ChargeBound),
			"content_creation": ptrBool(b.ContentCreation), "content_creating_units": ptrInt64(b.ContentCreatingUnits),
			"evidence": orNull(b.Evidence)}
	case sim.EventBoundarySnapshot:
		return r.boundary()
	}
	r.need("kind", false, "the contract names no record of this kind")
	return map[string]any{}
}

// stayEnded is a queue_stay_ended payload: a merged stay's removal, re-entry and source-removal
// fields are null, since it has none.
func (r *record) stayEnded() map[string]any {
	s := r.ev.Stay
	out := map[string]any{"queue_stay_id": s.Stay, "arrival_copy_id": orNull(r.ev.Copy), "source_class": string(s.SourceClass), "reason": s.Reason,
		"removal_index": nil, "run_cause": nil, "run_cause_class": nil, "source_recorded_cause": nil, "source_cause_class": nil, "source_removal_id": nil,
		"matched": nil, "source_terminal_state": nil, "source_terminal_at": nil, "source_censored": nil, "reentry_origin": nil, "reentry_delay_ns": nil,
		"fit_scope": nil, "class_wait_sample_count": nil, "fallback_reason": nil, "reentry_allowed": false, "replacement_queue_stay_id": nil}
	if s.Reason == sim.OutcomeMerged {
		return out
	}
	out["removal_index"], out["run_cause"], out["run_cause_class"] = s.RemovalIndex, string(s.RunCause), string(s.RunCause)
	out["source_recorded_cause"], out["source_cause_class"], out["source_removal_id"] = orNull(s.SourceRecordedCause), orNull(string(s.SourceCauseClass)), orNull(s.SourceRemovalID)
	out["matched"], out["source_terminal_state"], out["source_terminal_at"] = s.Matched, orNull(s.SourceTerminalState), timeOrNull(s.SourceTerminalAt)
	out["source_censored"], out["reentry_origin"], out["fallback_reason"] = s.SourceCensored, orNull(s.ReEntryOrigin), orNull(s.FallbackReason)
	out["reentry_allowed"], out["replacement_queue_stay_id"], out["fit_scope"] = s.ReEntryAllowed, orNull(s.ReplacementStay), orNull(s.FitScope)
	if s.ReEntryAllowed {
		out["reentry_delay_ns"] = strconv.FormatInt(int64(s.ReEntryDelay), 10)
	}
	if s.FitScope != "" {
		out["class_wait_sample_count"] = s.ClassWaitSampleCount
	}
	return out
}

// groupCreated is a group_created payload. The required-check manifest's version and digest, the
// settings version, the check response timeout and the deadline have no null form.
func (r *record) groupCreated() map[string]any {
	g, w := r.ev.Group, r.w
	r.need("required_check_manifest_version", g.ChecksVersion != "", "no version of a collected required-check course was in force at the group's creation")
	r.need("required_check_manifest_digest", g.ChecksDigest != "", "the group holds no collected required-check course")
	r.need("group_head", g.Head != "", "the run names no head of the group")
	r.need("base", g.Base != "", "the run names no base of the queue's branch the group was built on")
	r.need("settings_version", g.SettingsVersion != "", "no version of the queue's settings was in force at the group's creation")
	r.need("check_response_timeout_minutes", g.TimeoutMinutes > 0, "the queue settings in force give no check response timeout")
	r.need("check_deadline_ns", !g.CheckDeadline.IsZero(), "the group has no check deadline")
	checks := []any{}
	for _, c := range g.Checks {
		checks = append(checks, map[string]any{"context": c.Context, "app_id": appOf(c.AppID), "workflow_attempt_ids": listOf(c.Attempts),
			"job_instance_ids": listOf(c.Jobs), "ambiguous": c.Ambiguous})
	}
	return map[string]any{"group_id": g.Group, "member_ids": listOf(g.Members), "group_head": g.Head, "base": g.Base,
		"required_check_manifest_version": g.ChecksVersion, "required_check_manifest_digest": g.ChecksDigest, "required_checks": checks,
		"settings_version": g.SettingsVersion, "check_response_timeout_minutes": g.TimeoutMinutes, "check_deadline_ns": w.ns(g.CheckDeadline)}
}

// checksCompleted is a group_checks_completed payload: each required check's observed state at the
// resolution, with its conclusion and completion event null where it is pending or missing, the
// timeout evidence where the deadline resolved it, and the record that resolved it, which for a
// resolution at the group's creation or deadline is the group's creation.
func (r *record) checksCompleted() map[string]any {
	g, w, ev := r.ev.Group, r.w, r.ev
	r.need("required_check_manifest_version", g.ChecksVersion != "", "the group holds no collected required-check course")
	r.need("required_check_manifest_digest", g.ChecksDigest != "", "the group holds no collected required-check course")
	r.need("check_deadline_ns", !g.CheckDeadline.IsZero(), "the group has no check deadline")
	checks := []any{}
	var open []string
	for _, c := range g.Checks {
		var completion any
		if c.Report >= 0 && c.State == sim.CheckConcluded {
			completion = w.eventID(c.Report)
		} else {
			open = append(open, c.Context)
		}
		checks = append(checks, map[string]any{"context": c.Context, "app_id": appOf(c.AppID), "workflow_attempt_ids": listOf(c.Attempts),
			"job_instance_ids": listOf(c.Jobs), "observed_state": c.State, "conclusion": orNull(c.Conclusion), "completion_event_id": completion})
	}
	var timeout any
	if g.TimedOut {
		timeout = map[string]any{"check_deadline_ns": w.ns(g.CheckDeadline), "unconcluded_contexts": listOf(open)}
	}
	var resolving any
	switch {
	case g.ResolvingEvent >= 0:
		resolving = w.eventID(g.ResolvingEvent)
	case ev.Cause != nil:
		resolving = w.eventID(*ev.Cause)
	default:
		r.need("resolving_event_id", false, "the run names no record that resolved the group")
	}
	return map[string]any{"group_id": g.Group, "required_check_manifest_version": g.ChecksVersion, "required_check_manifest_digest": g.ChecksDigest,
		"check_deadline_ns": w.ns(g.CheckDeadline), "required_checks": checks, "timeout_evidence": timeout, "resolved_at_ns": w.ns(ev.At),
		"resolving_event_id": resolving, "timed_out": g.TimedOut, "group_outcome": g.Outcome}
}

// workflowCreated keeps a recorded run's revision proof, or a simulated run's selected exact
// workload commit and the recorded template's proof separately.
func (r *record) workflowCreated() map[string]any {
	run, ev, w := r.ev.Run, r.ev, r.w
	recorded := ev.Provenance == sim.ProvenanceRecorded
	revision := r.workflowRevision("workflow_revision", run.Revision, run.RevisionStatus, run.RevisionProof, recorded)
	var trigger, template any
	if ev.Cause != nil && *ev.Cause >= 0 && *ev.Cause < ev.Seq {
		trigger = w.eventID(*ev.Cause)
	}
	if run.SourceRun != 0 {
		r.need("source_run_template", run.SourceAttempt > 0, "the run's source names no recorded attempt")
		templateRevision, templateStatus := revision, run.RevisionStatus
		if !recorded {
			templateRevision = r.workflowRevision("source_run_template.revision", run.TemplateRevision, run.TemplateStatus, run.TemplateProof, true)
			templateStatus = run.TemplateStatus
		}
		template = map[string]any{"run_id": strconv.FormatInt(run.SourceRun, 10), "run_attempt": run.SourceAttempt,
			"revision": templateRevision, "revision_status": templateStatus}
	}
	return map[string]any{"workflow_run_id": run.Run, "triggering_event_id": trigger, "workflow_path": run.Workflow, "workflow_revision": revision,
		"revision_status": run.RevisionStatus, "event_name": run.Event, "source_run_template": template}
}

// workflowRevision writes one exact commit, or a recorded pull-request run's existing complete
// proof over its bound. It never substitutes the recorded head for a missing workflow revision.
func (r *record) workflowRevision(field, revision, status string, proof *selection.Proof, recorded bool) any {
	switch status {
	case selection.Exact:
		r.need(field, revision != "", "the exact revision names no commit")
		r.need(field, proof == nil, "an exact revision must not carry a non-exact proof")
		return revision
	case selection.ContentProven, selection.SelectionDetermined:
		r.need(field, recorded && slices.Contains([]string{"pull_request", "pull_request_review", "pull_request_target"}, r.ev.Run.Event),
			"only a recorded pull-request event can carry a non-exact revision proof")
		r.need(field, revision == "", "a non-exact revision proof must not name a commit")
		complete := proof != nil && proof.Status == status && proof.SameSelection && !proof.Bound.Opens.IsZero() &&
			!proof.Bound.Closes.IsZero() && len(proof.Bound.Tips) > 0 && len(proof.Candidates) > 0
		if complete {
			complete = status == selection.ContentProven && len(proof.InputSets) == 1 ||
				status == selection.SelectionDetermined && len(proof.InputSets) >= 2
		}
		r.need(field, complete, "the non-exact revision lacks its complete bound and input-set proof")
		return proof
	default:
		r.need(field, false, fmt.Sprintf("the run's workflow revision is not proven (%s)", status))
		return nil
	}
}

// boundary is a boundary_snapshot payload: what stands open at the run's end, and each competitor's
// contribution over a part of the span its record leaves uncovered.
func (r *record) boundary() map[string]any {
	b, w := r.ev.Boundary, r.w
	jobs := []any{}
	for _, j := range b.Jobs {
		var until any
		if !j.Until.IsZero() {
			until = w.ns(j.Until)
		}
		jobs = append(jobs, map[string]any{"job_instance_id": j.Instance, "state": j.State, "pool_id": orNull(j.Pool), "runner_slot_id": orNull(j.Slot),
			"until_ns": until, "remaining_ns": strconv.FormatInt(int64(j.Remaining), 10)})
	}
	contributions := []any{}
	for _, c := range b.Contributions {
		var bound any
		if c.Bound != nil {
			bound = map[string]any{"value": c.Bound.Value, "unit": c.Bound.Unit, "justification": c.Bound.Justification}
		}
		contributions = append(contributions, map[string]any{"competitor": c.Competitor, "kind": c.Kind, "status": c.Status, "from": timeOrNull(c.From),
			"to": timeOrNull(c.To), "bound": bound})
	}
	requests := []any{}
	for _, q := range b.Requests {
		requests = append(requests, map[string]any{"job_instance_id": q.Instance, "request_seq": q.RequestSeq, "trace_id": q.TraceID,
			"started_at_ns": w.ns(q.StartedAt), "response_at_ns": w.nsOrNull(q.ResponseAt)})
	}
	return map[string]any{"boundary_at_ns": w.ns(r.ev.At), "open_copies": listOf(b.Copies), "open_queue_stays": listOf(b.Stays), "open_groups": listOf(b.Groups),
		"open_attempts": listOf(b.Attempts), "open_jobs": jobs, "open_requests": requests, "remaining_contributions": contributions}
}

// orNull is s, or null where it is empty.
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// timeOrNull is t as a UTC RFC 3339 nanosecond timestamp, or null for the zero time.
func timeOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// listOf is items as a list that is never null.
func listOf(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

// paramsOf is a whole version of a queue's settings in the window's own spelling, null for none.
func paramsOf(p *window.QueueParams) any {
	if p == nil {
		return nil
	}
	return *p
}

// appOf is the App a required check must come from, null where any App's will do.
func appOf(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// sourceOf is the recorded source job of an instance, null for none.
func sourceOf(s *sim.JobSource) any {
	if s == nil {
		return nil
	}
	return map[string]any{"run_id": strconv.FormatInt(s.RunID, 10), "run_attempt": s.RunAttempt, "job_id": strconv.FormatInt(s.JobID, 10)}
}

// matrixOf is a job's matrix leg, each value in GitHub's axis order.
func matrixOf(values []sim.MatrixValue) []any {
	out := []any{}
	for _, v := range values {
		out = append(out, map[string]any{"key": v.Key, "value": v.Value})
	}
	return out
}

// nsOrNull is a moment's nanosecond offset from simulation_from as a decimal string, or null for
// the zero time.
func (w *Writer) nsOrNull(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return w.ns(at)
}

func ptrString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func ptrInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func ptrInt64String(p *int64) any {
	if p == nil {
		return nil
	}
	return strconv.FormatInt(*p, 10)
}

func ptrBool(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}
