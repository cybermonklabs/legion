package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type KeepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

// KeepDecisionV2 answers an /api/v2 request that keeps the decision which find names, as the text
// that the caller read it at. An equal keep by the person who kept it writes nothing.
func (s *Server) KeepDecisionV2(
	w http.ResponseWriter, r *http.Request, actor model.Actor,
	find func() (document model.Artifact, decision displaymodel.Decision, onNode bool, err error),
) {
	body := V2Body[KeepDecisionStateInput](r)
	if body.TextSHA256 == "" {
		WriteError(w, r, apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, decision, onNode, err := find()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != body.TextSHA256 {
		WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	if kept := decision.Kept; kept != nil {
		present := body
		present.TextSHA256 = kept.TextSHA256
		keeper := apiform.SetBy(apiform.IdentityOf(model.Actor{Kind: "user", ID: kept.KeptBy}))
		if apiform.ChangesNothing(body, present, keeper, apiform.IdentityOf(actor)) {
			WriteJSON(w, http.StatusOK, *kept)
			return
		}
	}
	keep, err := s.WriteDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, keep)
}

func (s *Server) WriteDecisionKeep(
	ctx context.Context, actor model.Actor, document model.Artifact, decision displaymodel.Decision, onNode bool,
) (model.DecisionKeep, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	defer tx.Rollback(ctx)
	var keep model.DecisionKeep
	var event model.Event
	if onNode {
		keep, event, err = s.keepDecisionNode(ctx, tx, actor, document, decision)
	} else {
		// kept for one release: heading-keep
		keep, event, err = s.keepDecisionHeading(ctx, tx, actor, document, decision)
	}
	if err != nil {
		return model.DecisionKeep{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.DecisionKeep{}, err
	}
	s.Publish(ctx, event)
	return keep, nil
}

// kept for one release: heading-keep
func (s *Server) keepDecisionHeading(ctx context.Context, tx pgx.Tx, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, model.Event, error) {
	own := IssueOwner(*document.IssueKey)
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event("", actor, nil)); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	document, err := LoadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	heading, found, err := s.Deps.Docs.DecisionHeading(ctx, tx, document.ID, decision.BlockID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	if !found {
		return model.DecisionKeep{}, model.Event{}, Errorf(apicode.BlockNotFound, "no decision %q in %s", decision.BlockID, document.Name)
	}
	if heading.TextSHA256 != decision.TextSHA256 {
		return model.DecisionKeep{}, model.Event{}, Errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
	}
	keep := model.DecisionKeep{ArtifactID: document.ID}
	if err := tx.QueryRow(ctx, `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1::uuid, $2, $3, $4, $5)
		on conflict (artifact_id, block_id) do update
			set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
				kept_by = excluded.kept_by, kept_at = now()
		returning block_id, text_sha256, changed_version, kept_by, kept_at
	`, document.ID, decision.BlockID, decision.TextSHA256, decision.ChangedVersion,
		model.CanonicalLogin(actor.ID)).
		Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	event, err := s.AppendEvent(ctx, tx, model.DecisionKept.New(own.Event("", actor, nil), actor, model.DecisionKeptEventPayload{
		ArtifactID:     document.ID,
		BlockID:        decision.BlockID,
		ChangedVersion: keep.ChangedVersion,
	}))
	return keep, event, err
}

func (s *Server) keepDecisionNode(ctx context.Context, tx pgx.Tx, actor model.Actor, document model.Artifact, decision displaymodel.Decision) (model.DecisionKeep, model.Event, error) {
	own := IssueOwner(*document.IssueKey)
	if err := s.Deps.Events.LockOwners(ctx, tx, own.Event("", actor, nil)); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	document, err := LoadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	current, found, err := s.ReadDecisionNode(ctx, tx, actor, document, decision.BlockID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	if !found || current.Replaced {
		return model.DecisionKeep{}, model.Event{}, Errorf(apicode.BlockNotFound, "no decision %q in %s", decision.BlockID, document.Name)
	}
	if current.TextSHA256 != decision.TextSHA256 {
		return model.DecisionKeep{}, model.Event{}, Errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
	}
	decision = current
	login := model.CanonicalLogin(actor.ID)
	address := refs.BlockAddress(document.RefKey, decision.BlockID)
	at := time.Now().UTC().Truncate(time.Microsecond)
	earlier, err := graphstore.CurrentOut(ctx, tx, refs.BlockNodeKind, address, []string{refs.TupleKeptBy})
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	var tuples []graphstore.Tuple
	for _, kept := range earlier {
		if kept.ToKind != graphstore.KindPerson || kept.ToID != login {
			tuples = append(tuples, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.TupleKeptBy,
				ToKind: kept.ToKind, ToID: kept.ToID, At: at, Who: actor, Asserted: false,
			})
		}
	}
	tuples = append(tuples,
		graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.TupleKeptBy,
			ToKind: graphstore.KindPerson, ToID: login, At: at, Who: actor, Asserted: true,
		},
		graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.ValueKeptTextSum,
			ToKind: graphstore.KindValue, ToID: decision.TextSHA256, At: at, Who: actor, Asserted: true,
		},
	)
	held := graphstore.PlanUncaused([]graphstore.Node{graphstore.PersonNode(login, actor, at, graphstore.NoEvent)}, tuples)
	keep := model.DecisionKeep{ArtifactID: document.ID}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, held)
		b.Queue("", `
			insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
			values ($1::uuid, $2, $3, $4, $5, $6)
			on conflict (artifact_id, block_id) do update
				set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
					kept_by = excluded.kept_by, kept_at = excluded.kept_at
			returning block_id, text_sha256, changed_version, kept_by, kept_at
		`, document.ID, decision.BlockID, decision.TextSHA256, decision.ChangedVersion, login, at).QueryRow(func(row pgx.Row) error {
			return row.Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt)
		})
		if err := s.Deps.Events.QueueAppend(b, model.DecisionKept.New(own.Event("", actor, nil), actor, model.DecisionKeptEventPayload{
			ArtifactID:     document.ID,
			BlockID:        decision.BlockID,
			ChangedVersion: decision.ChangedVersion,
		}), func(written model.Event) { event = written }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	return keep, event, nil
}

func (s *Server) KeptDecision(ctx context.Context, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, bool, error) {
	notFound := Errorf(apicode.BlockNotFound, "no decision %q in %s", blockID, document.Name)
	if document.IssueKey == nil {
		return displaymodel.Decision{}, false, notFound
	}
	node, found, err := s.ReadDecisionNode(ctx, s.Deps.Store.Pool, who, document, blockID)
	if err != nil {
		return displaymodel.Decision{}, false, err
	}
	if found {
		if node.Replaced {
			return displaymodel.Decision{}, false, notFound
		}
		return node, true, nil
	}
	// kept for one release: heading-keep
	heading, found, err := s.Deps.Docs.DecisionHeading(ctx, s.Deps.Store.Pool, document.ID, blockID)
	if err != nil {
		return displaymodel.Decision{}, false, err
	}
	if !found {
		return displaymodel.Decision{}, false, notFound
	}
	kept, err := headingKeep(ctx, s.Deps.Store.Pool, document.ID, blockID)
	if err != nil {
		return displaymodel.Decision{}, false, err
	}
	return displaymodel.Decision{
		BlockID: blockID, Text: heading.Text, TextSHA256: heading.TextSHA256,
		ChangedVersion: heading.ChangedVersion, Kind: "agent", Kept: kept,
	}, false, nil
}

// kept for one release: heading-keep
func headingKeep(ctx context.Context, q Queryer, artifactID, blockID string) (*model.DecisionKeep, error) {
	keep := model.DecisionKeep{ArtifactID: artifactID}
	err := q.QueryRow(ctx, `
		select block_id, text_sha256, changed_version, kept_by, kept_at
		from decision_keeps where artifact_id = $1::uuid and block_id = $2
	`, artifactID, blockID).Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the keep of decision %s: %w", blockID, err)
	}
	return &keep, nil
}

func (s *Server) ReadDecisionNode(ctx context.Context, q Queryer, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, bool, error) {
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
