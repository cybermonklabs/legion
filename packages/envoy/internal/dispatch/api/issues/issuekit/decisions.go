package issuekit

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WriteDecisionKeep records the actor's agreement with the decision, as the text it was read at, and answers r with it. It
// appends decision.kept where the agreement changed, and with eachAct for one that stands already too.
func (s *Server) WriteDecisionKeep(
	w http.ResponseWriter, r *http.Request, actor model.Actor, document model.Artifact, decision displaymodel.Decision, eachAct bool,
) {
	ctx := r.Context()
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(*document.IssueKey))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	document, err = documentkit.LoadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	current, err := s.KeptDecision(ctx, tx, actor, document, decision.BlockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if current.TextSHA256 != decision.TextSHA256 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now"))
		return
	}
	agreement, changed, err := agreements.Agree(ctx, tx, model.CanonicalLogin(actor.ID), agreements.Decision{
		ArtifactID: document.ID, BlockID: current.BlockID, TextSHA256: current.TextSHA256, ChangedVersion: current.ChangedVersion,
	}, agreements.MakerOf(actor))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var appended []model.Event
	if changed || eachAct {
		event, err := s.AppendEvent(ctx, tx, model.DecisionKept.New(core.IssueOwner(*document.IssueKey).Event(actor), actor, model.DecisionKeptEventPayload{
			ArtifactID: document.ID, BlockID: current.BlockID, ChangedVersion: current.ChangedVersion,
		}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	s.CommitAnswer(w, r, tx, http.StatusOK, agreement.Keep(document.ID, current.BlockID), appended...)
}

func (s *Server) KeptDecision(ctx context.Context, q core.Queryer, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, error) {
	notFound := core.Errorf(apicode.BlockNotFound, "no decision %q in %s", blockID, document.Name)
	if document.IssueKey == nil {
		return displaymodel.Decision{}, notFound
	}
	node, found, err := s.ReadDecisionNode(ctx, q, who, document, blockID)
	if err != nil {
		return displaymodel.Decision{}, err
	}
	if !found || node.Replaced {
		return displaymodel.Decision{}, notFound
	}
	return node, nil
}

func (s *Server) ReadDecisionNode(ctx context.Context, q core.Queryer, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, bool, error) {
	if document.IssueKey == nil || document.Kind != "doc" {
		return displaymodel.Decision{}, false, nil
	}
	decisions, err := decisionread.Decisions(ctx, q, who,
		[]decisionread.Node{{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(document.RefKey, blockID)}})
	if err != nil || len(decisions) == 0 || decisions[0].Kind != "agent" {
		return displaymodel.Decision{}, false, err
	}
	return decisions[0], true, nil
}
