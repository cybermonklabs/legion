package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// An issue's attestations are the verdicts its Legion daemon's testing and review steps gave on
// the work of each task (workflowstore.PutAttestation), which Dispatch's check of a Legion pull
// request reads to know each task the pull request carries was attested at a commit its head
// holds. The daemon writes each under its key, PUT
// /issues/{key}/attestations/{generation}/{task}/{attester}/{place}, a row /api/v1 and /api/v2
// both serve, and every reader of the project reads them, GET /issues/{key}/attestations, served
// at both too. The write's writer is the issue's daemon alone, as the step records' is
// (requireIssueDaemon): an issue no daemon runs has no attestations. A value outside its form is
// 400 STEP_INPUT, naming the field, as a step write's is; another writer 403 STEP_WRITER; an issue
// Dispatch does not hold 404 ISSUE_NOT_FOUND. The write appends no issue event, as a step write
// appends none, and reads the issue with no open check, since the daemon records the evidence of
// a task whose issue the merge closed.

// attestationInput is the body PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}
// takes: the writer, and the attestation's fact, every member of which each write names: step, the
// attesting run's step record id; entry and attempt, that run's entry and join attempt, 0 or more;
// source_head, the attested task's head the step read; read_head, the head it read it at; verdict,
// pass, fail or read; and report, the handoff the attesting completion named, which alone may be
// left out, null or "" for none.
type attestationInput struct {
	Actor      *model.Actor `json:"actor"`
	Step       *string      `json:"step" required:"true"`
	Entry      *int64       `json:"entry" required:"true"`
	Attempt    *int64       `json:"attempt" required:"true"`
	SourceHead *string      `json:"source_head" required:"true"`
	ReadHead   *string      `json:"read_head" required:"true"`
	Verdict    *string      `json:"verdict" enum:"pass,fail,read" required:"true"`
	Report     *string      `json:"report"`
}

// write is the attestation the request names: its key from the path, its fact from the body, and
// its issue the path's key. It refuses a member the body leaves out and a place of the path that is
// no whole number, naming each; the store judges every other form (workflowstore.PutAttestation).
func (input attestationInput) write(r *http.Request) (workflowstore.AttestationWrite, error) {
	var missing []string
	for _, member := range []struct {
		name   string
		absent bool
	}{
		{"step", input.Step == nil}, {"entry", input.Entry == nil}, {"attempt", input.Attempt == nil},
		{"source_head", input.SourceHead == nil}, {"read_head", input.ReadHead == nil}, {"verdict", input.Verdict == nil},
	} {
		if member.absent {
			missing = append(missing, member.name)
		}
	}
	if len(missing) > 0 {
		return workflowstore.AttestationWrite{}, fmt.Errorf("%s required: every attestation write names step, entry, attempt, source_head, read_head and verdict", strings.Join(missing, ", "))
	}
	generation, err := strconv.ParseInt(r.PathValue("generation"), 10, 64)
	if err != nil {
		return workflowstore.AttestationWrite{}, fmt.Errorf("generation %q is not a whole number: it is the plan's generation, from 1", r.PathValue("generation"))
	}
	place, err := strconv.Atoi(r.PathValue("place"))
	if err != nil {
		return workflowstore.AttestationWrite{}, fmt.Errorf("place %q is not a whole number: it is the place of the attesting step in its task, from 1", r.PathValue("place"))
	}
	return workflowstore.AttestationWrite{
		Issue: r.PathValue("key"), Generation: generation, Task: r.PathValue("task"), Attester: r.PathValue("attester"),
		Place: place, Step: *input.Step, Entry: *input.Entry, Attempt: *input.Attempt,
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: deref(input.Report),
	}, nil
}

// putIssueAttestation answers PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}:
// the issue held to exist first (404 ISSUE_NOT_FOUND), the writer to its daemon
// (requireIssueDaemon), then the write under the issue's lock (lockRecordedIssue), answering the
// attestation as it stands after it. A write whose attempt and entry are below the ones the
// attestation holds answers it as it stands and writes nothing. Its writer is answered as the
// caller may see it (visibleActor): an older write can answer another project's daemon.
func (s *server) putIssueAttestation(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := v2Body[attestationInput](r)
	actor, key, ok := s.requireIssueDaemon(w, r, input.Actor, "an attestation record")
	if !ok {
		return
	}
	write, err := input.write(r)
	if err != nil {
		writeError(w, r, apicode.StepInput, err.Error())
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.lockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
	write.Project = project
	written, err := workflowstore.PutAttestation(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrAttestationInput):
		writeError(w, r, apicode.StepInput, err.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	record := written.Record()
	record.Writer = visibleActor(viewer, record.Writer)
	WriteJSON(w, http.StatusOK, record)
}

// visibleStoredAttestation is the PUT's ReplayFor: the attestation a keyed repeat's key kept, its
// writer as the repeat's caller may see it (visibleActor). The key kept the answer its first
// caller was written, and a repeat can come from another credential of the same login, which may
// not see the project whose daemon that writer is. Only the writer member's value changes: every
// other byte is the kept answer's, its write_recipients among them, as refreshWriteRecipients
// keeps them.
func (s *server) visibleStoredAttestation(r *http.Request, stored []byte) ([]byte, error) {
	start, end, found := topLevelMember(stored, "writer")
	if !found {
		return nil, errors.New("the kept attestation answer holds no writer")
	}
	var writer model.Actor
	if err := json.Unmarshal(stored[start:end], &writer); err != nil {
		return nil, fmt.Errorf("read the kept attestation's writer: %w", err)
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		return nil, err
	}
	visible := visibleActor(viewer, writer)
	if visible == writer {
		return stored, nil
	}
	encoded, err := json.Marshal(visible)
	if err != nil {
		return nil, fmt.Errorf("encode the attestation's writer: %w", err)
	}
	return slices.Concat(stored[:start], encoded, stored[end:]), nil
}

// listIssueAttestations answers GET /issues/{key}/attestations: every attestation of the issue, of
// every generation (workflowstore.IssueAttestations), [] for an issue no daemon attested, and 404
// ISSUE_NOT_FOUND for a key no issue carries, each writer as the caller may see it (visibleActor).
func (s *server) listIssueAttestations(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	attestations, err := workflowstore.IssueAttestations(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	records := make([]model.AttestationRecord, len(attestations))
	for index, attestation := range attestations {
		records[index] = attestation.Record()
		records[index].Writer = visibleActor(viewer, records[index].Writer)
	}
	WriteJSON(w, http.StatusOK, model.IssueAttestations{Issue: key, Attestations: records})
}
