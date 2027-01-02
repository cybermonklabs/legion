package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type attestationInput struct {
	Actor *model.Actor `json:"actor"`
	report.AttestationWrite
}

type attestationAddress struct {
	issue, generation, task, attester, place string
	pullRequest                              *attestedPullRequest
}

type attestedPullRequest struct{ owner, repo, number string }

func (input attestationInput) write(at attestationAddress) (workflowstore.AttestationWrite, error) {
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
	generation, err := strconv.ParseInt(at.generation, 10, 64)
	if err != nil {
		return workflowstore.AttestationWrite{}, fmt.Errorf("generation %q is not a whole number: it is the plan's generation, from 1", at.generation)
	}
	place, err := strconv.Atoi(at.place)
	if err != nil {
		return workflowstore.AttestationWrite{}, fmt.Errorf("place %q is not a whole number: it is the place of the attesting step in its task, from 1", at.place)
	}
	write := workflowstore.AttestationWrite{
		Issue: at.issue, Generation: generation, Task: at.task, Attester: at.attester,
		TaskBlockID: input.TaskBlockID, AttesterBlockID: input.AttesterBlockID,
		Place: place, Step: *input.Step, Entry: *input.Entry, Attempt: *input.Attempt,
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: core.Deref(input.Report),
	}
	if pull := at.pullRequest; pull != nil {
		number, err := strconv.Atoi(pull.number)
		if err != nil || number < 1 {
			return workflowstore.AttestationWrite{}, errors.New("pull_request must be a whole number from 1")
		}
		write.PullRequest = &workflowstore.StepPullRequest{Repo: pull.owner + "/" + pull.repo, Number: number}
	}
	return write, nil
}

func attestationAddressOf(r *http.Request) attestationAddress {
	return attestationAddress{
		issue: r.PathValue("key"), generation: r.PathValue("generation"), task: r.PathValue("task"),
		attester: r.PathValue("attester"), place: r.PathValue("place"),
	}
}

func (s *Server) putIssueAttestation(w http.ResponseWriter, r *http.Request) {
	s.recordIssueAttestation(w, r, attestationAddressOf(r))
}

func (s *Server) putIssuePullRequestAttestation(w http.ResponseWriter, r *http.Request) {
	at := attestationAddressOf(r)
	at.pullRequest = &attestedPullRequest{owner: r.PathValue("owner"), repo: r.PathValue("repo"), number: r.PathValue("number")}
	s.recordIssueAttestation(w, r, at)
}

func (s *Server) recordIssueAttestation(w http.ResponseWriter, r *http.Request, at attestationAddress) {
	if !s.RequireIssueV2(w, r, at.issue) {
		return
	}
	input := core.V2Body[attestationInput](r)
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	record, err := s.recordAttestation(r.Context(), actor, at, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, record)
}

func (s *Server) recordAttestation(ctx context.Context, actor model.Actor, at attestationAddress, input attestationInput) (model.AttestationRecord, error) {
	write, err := input.write(at)
	if err != nil {
		return model.AttestationRecord{}, core.Errorf(apicode.StepInput, "%s", err)
	}
	tx, project, err := s.beginRecord(ctx, at.issue)
	if err != nil {
		return model.AttestationRecord{}, err
	}
	defer tx.Rollback(ctx)
	write.Project = project
	written, err := workflowstore.PutAttestation(ctx, tx, write, actor, time.Now())
	if errors.Is(err, workflowstore.ErrAttestationInput) {
		err = core.Errorf(apicode.StepInput, "%s", err)
	}
	if err != nil {
		return model.AttestationRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.AttestationRecord{}, err
	}
	return shownAttestation(ctx, written), nil
}

func shownAttestation(ctx context.Context, attestation workflowstore.Attestation) model.AttestationRecord {
	record := attestation.Record()
	record.Writer = core.VisibleActor(ctx, "", record.Writer)
	return record
}

func (s *Server) listIssueAttestations(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	attestations, err := workflowstore.IssueAttestations(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	records := make([]model.AttestationRecord, len(attestations))
	for index, attestation := range attestations {
		records[index] = shownAttestation(r.Context(), attestation)
	}
	routing.WriteJSON(w, http.StatusOK, model.IssueAttestations{Issue: key, Attestations: records})
}
