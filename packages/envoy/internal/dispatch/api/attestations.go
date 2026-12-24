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

type attestationInput struct {
	Actor           *model.Actor `json:"actor"`
	TaskBlockID     string       `json:"task_block_id,omitempty"`
	AttesterBlockID string       `json:"attester_block_id,omitempty"`
	Step            *string      `json:"step" required:"true"`
	Entry           *int64       `json:"entry" required:"true"`
	Attempt         *int64       `json:"attempt" required:"true"`
	SourceHead      *string      `json:"source_head" required:"true"`
	ReadHead        *string      `json:"read_head" required:"true"`
	Verdict         *string      `json:"verdict" enum:"pass,fail,read" required:"true"`
	Report          *string      `json:"report"`
}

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
		TaskBlockID: input.TaskBlockID, AttesterBlockID: input.AttesterBlockID,
		Place: place, Step: *input.Step, Entry: *input.Entry, Attempt: *input.Attempt,
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: deref(input.Report),
	}, nil
}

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
