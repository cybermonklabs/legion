package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type markRequirementsInput struct{}

type markedRequirements struct {
	RequirementsAsNodes bool `json:"requirements_as_nodes"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/requirements-as-nodes", Auth: authAny, Versions: onlyV2,
		Scope: scopeProject, ProjectOf: projectPathIssue, Sight: sightPath,
		Description: "Make this issue's requirements and checks nodes permanently. A person with approval authority can do this after removing all requirement and check blocks from its documents.",
		Handler: s.markRequirements, Resource: "requirements-as-nodes", Kind: kindReport,
		Body:  requestBody{Kind: bodyJSON, Type: markRequirementsInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: markedRequirements{}},
		Refusals: []apicode.Refusal{
			{Condition: apicode.MarkNeedsPerson, Code: apicode.MarkNotPermitted},
			{Condition: apicode.SpecificationWriterMissing, Code: apicode.BuildsRolling},
			{Condition: apicode.RequirementBlocksPresent, Code: apicode.IssueHoldsRequirementBlocks},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
		},
	}
})

func (s *server) markRequirements(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPersonWithCredential(w, r)
	if !ok {
		return
	}
	if !graphstore.PersonOwnsCriterion(actor) || !graphstore.MaySettleConversationNode(actor) {
		writeError(w, r, apicode.MarkNotPermitted, "mark this issue personally with a credential that holds approve")
		return
	}
	ctx, issue := r.Context(), r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := s.requireOpenOwner(ctx, tx, issueOwner(issue)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	marked, err := graphstore.Marked(ctx, tx, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !marked {
		var blocks bool
		if err := tx.QueryRow(ctx, `select exists (select from artifacts a join document_blocks b on b.artifact_id=a.id
			where a.issue_key=$1 and b.type in ('requirement','check') and b.position is not null
			and not exists (select from artifact_retirements retired where retired.artifact_id=a.id))`, issue).Scan(&blocks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if blocks {
			writeError(w, r, apicode.IssueHoldsRequirementBlocks, "remove the requirement and check blocks from this issue's documents first")
			return
		}
		ready, err := processes.SpecQueryHeadsReady(ctx, tx)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !ready {
			writeError(w, r, apicode.BuildsRolling, "the database must protect specification writes and every announced and serving build must support specification revisions")
			return
		}
		if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(actor)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := specquery.Initialize(ctx, tx, issue); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
			FromKind: graphstore.KindIssue, FromID: issue, Kind: graphstore.RequirementsAsNodes,
			ToKind: graphstore.KindValue, ToID: "true", Asserted: true, Who: actor.Recorded(), At: time.Now(),
		}}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := s.commitConversationChange(ctx, tx, actor, issue, !marked); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, markedRequirements{RequirementsAsNodes: true})
}
