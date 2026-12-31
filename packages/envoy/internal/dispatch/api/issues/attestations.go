package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: core.Deref(input.Report),
	}, nil
}

func (s *Server) putIssueAttestation(w http.ResponseWriter, r *http.Request) {
	s.recordIssueAttestation(w, r, false)
}

func (s *Server) putIssuePullRequestAttestation(w http.ResponseWriter, r *http.Request) {
	s.recordIssueAttestation(w, r, true)
}

func (s *Server) recordIssueAttestation(w http.ResponseWriter, r *http.Request, named bool) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[attestationInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	write, err := input.write(r)
	if err != nil {
		core.WriteError(w, r, apicode.StepInput, err.Error())
		return
	}
	if named {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || number < 1 {
			core.WriteError(w, r, apicode.StepInput, "pull_request must be a whole number from 1")
			return
		}
		write.PullRequest = &workflowstore.StepPullRequest{Repo: r.PathValue("owner") + "/" + r.PathValue("repo"), Number: number}
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
		core.WriteError(w, r, apicode.StepInput, err.Error())
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	records, err := workflowstore.AttestationRecords(ctx, tx, key, []workflowstore.Attestation{written}, core.ReferenceSeen(ctx))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, records[0])
}

func (s *Server) authorizeStoredAttestation(w http.ResponseWriter, r *http.Request, body []byte) bool {
	var kept model.AttestationRecord
	if err := json.Unmarshal(body, &kept); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept attestation reply: %w", err))
		return false
	}
	key := r.PathValue("key")
	var number int64
	err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := attestationReadContext(r, tx, key)
		if err != nil {
			return err
		}
		records, err := workflowstore.AttestationRecords(ctx, tx, key, []workflowstore.Attestation{
			{Step: kept.Step, Attempt: kept.Attempt},
		}, core.ReferenceSeen(ctx))
		if err == nil {
			number = records[0].Attempt
		}
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return false
	}
	if number != kept.Attempt {
		core.WriteError(w, r, apicode.KeyCommitted, "the write landed and will not be run again. Read the current attestation to see its visible attempt number")
		return false
	}
	return true
}

func attestationReadContext(r *http.Request, tx pgx.Tx, key string) (context.Context, error) {
	ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
	if err != nil {
		return ctx, err
	}
	project, _, err := core.IssueProject(ctx, tx, key)
	if err != nil {
		return ctx, err
	}
	if project == "" || !core.ProjectSeen(ctx)(project) {
		return ctx, pgx.ErrNoRows
	}
	return ctx, nil
}

func (s *Server) listIssueAttestations(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var answer model.IssueAttestations
	err := s.InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := attestationReadContext(r, tx, key)
		if err != nil {
			return err
		}
		attestations, err := workflowstore.IssueAttestations(ctx, tx, key)
		if err != nil {
			return err
		}
		answer.Issue = key
		answer.Attestations, err = workflowstore.AttestationRecords(ctx, tx, key, attestations, core.ReferenceSeen(ctx))
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
