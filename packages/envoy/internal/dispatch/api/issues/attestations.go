package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type AttestationInput struct {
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

func (input AttestationInput) write(r *http.Request) (workflowstore.AttestationWrite, error) {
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
	report := ""
	if input.Report != nil {
		report = *input.Report
	}
	return workflowstore.AttestationWrite{
		Issue: r.PathValue("key"), Generation: generation, Task: r.PathValue("task"), Attester: r.PathValue("attester"),
		TaskBlockID: input.TaskBlockID, AttesterBlockID: input.AttesterBlockID,
		Place: place, Step: *input.Step, Entry: *input.Entry, Attempt: *input.Attempt,
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: report,
	}, nil
}

func (s *Attestations) Put(w http.ResponseWriter, r *http.Request) {
	s.record(w, r, false)
}

func (s *Attestations) PutPullRequest(w http.ResponseWriter, r *http.Request) {
	s.record(w, r, true)
}

func (s *Attestations) record(w http.ResponseWriter, r *http.Request, named bool) {
	if !s.deps.RequireAuthenticated(w, r) || !s.deps.RequireIssue(w, r, r.PathValue("key")) {
		return
	}
	input := s.deps.Input(r)
	actor, key, ok := s.deps.RequireIssueDaemon(w, r, input.Actor, "an attestation record")
	if !ok {
		return
	}
	write, err := input.write(r)
	if err != nil {
		s.deps.WriteError(w, r, apicode.StepInput, err.Error())
		return
	}
	if named {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || number < 1 {
			s.deps.WriteError(w, r, apicode.StepInput, "pull_request must be a whole number from 1")
			return
		}
		write.PullRequest = &workflowstore.StepPullRequest{Repo: r.PathValue("owner") + "/" + r.PathValue("repo"), Number: number}
	}
	tx, err := s.deps.Begin(r.Context())
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.deps.LockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
	write.Project = project
	written, err := workflowstore.PutAttestation(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrAttestationInput):
		s.deps.WriteError(w, r, apicode.StepInput, err.Error())
		return
	case err != nil:
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, written.Record())
}

func (s *Attestations) List(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.deps.RequireAuthenticated(w, r) || !s.deps.RequireIssue(w, r, key) {
		return
	}
	attestations, err := workflowstore.IssueAttestations(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	records := make([]model.AttestationRecord, len(attestations))
	for index, attestation := range attestations {
		records[index] = attestation.Record()
	}
	s.deps.WriteJSON(w, http.StatusOK, model.IssueAttestations{Issue: key, Attestations: records})
}

type AttestationsDeps struct {
	Store                *store.Store
	RequireAuthenticated apiroute.RequireAuthenticated
	RequireIssue         func(http.ResponseWriter, *http.Request, string) bool
	RequireIssueDaemon   func(http.ResponseWriter, *http.Request, *model.Actor, string) (model.Actor, string, bool)
	LockRecordedIssue    func(http.ResponseWriter, *http.Request, pgx.Tx, string) (string, bool)
	Begin                func(context.Context) (pgx.Tx, error)
	Input                func(*http.Request) AttestationInput
	WriteHandlerError    apiroute.WriteHandlerError
	WriteError           func(http.ResponseWriter, *http.Request, apicode.Code, string)
	WriteJSON            apiroute.WriteJSON
}

type Attestations struct {
	deps AttestationsDeps
}

func NewAttestations(deps AttestationsDeps) Attestations { return Attestations{deps: deps} }
