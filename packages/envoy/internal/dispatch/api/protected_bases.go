package api

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type protectedBasesResponse struct {
	BaseRefs []string `json:"base_refs" nullable:"false" description:"Protected branch names, including the seeded GitHub default if one is known."`
}

type protectedBasesLedgerResult struct {
	protectedBasesResponse
	EventIDs []int64 `json:"event_ids"`
}

func (s *server) putProtectedBases(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if _, ok := personLogin(caller); !ok || !caller.Credential.IsPerson() {
		refuseMissingScope(w, r, model.ScopePerson, "only a person can set protected bases")
		return
	}
	ctx := r.Context()
	project, _ := s.callerProject(r)
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		writeError(w, r, apicode.InvalidProject, "expected a GitHub repository as owner/name")
		return
	}
	input := v2Body[engineevent.EngineProtectedBasesRequest](r)
	if !canonicalUUID(input.RequestID) || input.RunEpoch != 0 || input.ModeEpoch != 0 ||
		input.ExpectedRevision != 0 || string(input.AuthorityEpoch) != "null" {
		writeError(w, r, apicode.InvalidBody, "repository protection needs a UUID request_id, zero epochs and revision, and null authority_epoch")
		return
	}
	for _, branch := range input.BaseRefs {
		if branch == "" || branch != strings.TrimSpace(branch) {
			writeError(w, r, apicode.InvalidProject, "base_refs must contain nonempty branch names")
			return
		}
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		s.writeAuthenticationError(w, r, viewerReadRefusal(err))
		return
	}
	if viewer.Restricted {
		writeError(w, r, apicode.RestrictedMember, "a restricted member cannot set protected bases")
		return
	}
	configured, err := delivery.ProjectConfiguresRepository(ctx, tx, project, repo, viewer.Sees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !configured {
		writeError(w, r, apicode.ProjectScope, "no project within this credential's scope configures this repository")
		return
	}
	repo = strings.ToLower(repo)
	requester, err := engineRequestIdentity(caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := lockEngineRequestID(ctx, tx, input.RequestID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	digest := sha256.Sum256(v2BodyBytes(r))
	var result protectedBasesLedgerResult
	var sameRequest bool
	err = tx.QueryRow(ctx, `select coalesce(repository=$2 and kind='protected_bases' and requester=$3::jsonb and payload_digest=$4,false),result
		from engine_requests where request_id=$1`, input.RequestID, repo, requester, digest[:]).Scan(&sameRequest, &result)
	if err == nil {
		if !sameRequest {
			writeError(w, r, apicode.InvalidBody, "request_id already belongs to another request")
			return
		}
		if err := tx.Rollback(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if capture, ok := ctx.Value(writeCaptureKey{}).(*writeEventCapture); ok {
			for _, id := range result.EventIDs {
				capture.observe(id)
			}
		}
		WriteJSON(w, http.StatusOK, result.protectedBasesResponse)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, err)
		return
	}
	bases, appended, err := delivery.PutProtectedBases(ctx, tx, s.deps.Events, s.captureCloseBasis, repo, input.BaseRefs)
	if err == nil {
		result.BaseRefs = bases
		for _, event := range appended {
			result.EventIDs = append(result.EventIDs, event.ID)
		}
		_, err = tx.Exec(ctx, `insert into engine_requests
			(request_id,repository,kind,requester,payload_digest,answer,current_revision,result)
			values ($1,$2,'protected_bases',$3,$4,'committed',0,$5)`, input.RequestID, repo, requester, digest[:], result)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appended...)
	WriteJSON(w, http.StatusOK, result.protectedBasesResponse)
}
