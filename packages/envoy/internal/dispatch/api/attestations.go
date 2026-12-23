package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// attestationInput is the body PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}
// takes: the writer, and the attestation's fact, every member of which each write names: step, the
// attesting run's step record id; entry and attempt, that run's entry and join attempt, 0 or more;
// source_head, the attested task's head the step read; read_head, the head it read it at; verdict,
// pass, fail or read; and report, the handoff the attesting completion named, which alone may be
// left out, null or "" for none. task_block_id and attester_block_id name the block identities of
// the attested and the attesting task, part of the key; a write of the release before names
// neither, and a Dispatch of the release before drops them, so the deploy order is Dispatch before
// the daemon (docs/site/src/content/docs/dispatch/server/processes.md, "Request bodies"). repo and
// pull_request name the pull request whose head read_head is; they are stated together or not at
// all, and when stated they are part of the key.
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
	Repo            *string      `json:"repo"`
	PullRequest     *int         `json:"pull_request"`
}

// write takes the issue, generation, task slugs and place from the path, and the optional block
// IDs, the optional pull request and the whole fact from the body. It refuses missing required
// members, a pull request stated by half, and generation or place values that are not whole
// numbers. The store checks the remaining forms and ranges (workflowstore.PutAttestation).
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
	if (input.Repo == nil) != (input.PullRequest == nil) {
		return workflowstore.AttestationWrite{}, errors.New("repo and pull_request must be stated together or not at all")
	}
	var pull *workflowstore.StepPullRequest
	if input.Repo != nil {
		pull = &workflowstore.StepPullRequest{Repo: *input.Repo, Number: *input.PullRequest}
	}
	return workflowstore.AttestationWrite{
		Issue: r.PathValue("key"), Generation: generation, Task: r.PathValue("task"), Attester: r.PathValue("attester"),
		TaskBlockID: input.TaskBlockID, AttesterBlockID: input.AttesterBlockID,
		Place: place, PullRequest: pull, Step: *input.Step, Entry: *input.Entry, Attempt: *input.Attempt,
		SourceHead: *input.SourceHead, ReadHead: *input.ReadHead, Verdict: *input.Verdict, Report: deref(input.Report),
	}, nil
}

// putIssueAttestation answers PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}
// on /api/v1 and /api/v2. It checks that the issue exists (404 ISSUE_NOT_FOUND), admits the
// writers requireIssueDaemon allows (403 STEP_WRITER for another writer), and holds the issue
// lock through the store write (lockRecordedIssue). Invalid input is 400 STEP_INPUT, as for a
// step record. The reply is the held attestation, even if the submitted attempt and entry are
// stale (workflowstore.PutAttestation).
//
// An issue's attestations are the verdicts its Legion daemon's testing and review steps gave on
// the work of each task. Dispatch serves this evidence to the Legion pull request check so it
// can tell whether the pull request contains a commit at which each task it carries was attested.
// A write appends no issue event and does not require the issue to be open. The daemon can still
// report the task's evidence after its merge closes the issue.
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
	WriteJSON(w, http.StatusOK, written.Record())
}

// listIssueAttestations answers GET /issues/{key}/attestations on /api/v1 and /api/v2. Project
// readers see the evidence selected for each generation (workflowstore.IssueAttestations).
// A missing issue is 404 ISSUE_NOT_FOUND, not the empty list a known issue with no visible
// evidence gets.
func (s *server) listIssueAttestations(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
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
	}
	WriteJSON(w, http.StatusOK, model.IssueAttestations{Issue: key, Attestations: records})
}
