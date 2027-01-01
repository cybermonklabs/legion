package issuekit

import (
	"context"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/decisionread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// WriteDecisionKeep keeps the decision for actor and appends its event. A keep that stands accepts,
// read under the lock of the document's owner, is answered with nothing written. With a nil stands
// every keep is written.
func (s *Server) WriteDecisionKeep(
	ctx context.Context, actor model.Actor, document model.Artifact, decision displaymodel.Decision,
	stands func(kept *model.DecisionKeep) bool,
) (model.DecisionKeep, error) {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(*document.IssueKey))
	})
	if err != nil {
		return model.DecisionKeep{}, err
	}
	defer tx.Rollback(ctx)
	keep, event, err := s.keepDecisionNode(ctx, tx, actor, document, decision, stands)
	if err != nil {
		return model.DecisionKeep{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.DecisionKeep{}, err
	}
	if event.ID != 0 {
		s.Publish(ctx, event)
	}
	return keep, nil
}

func (s *Server) keepDecisionNode(ctx context.Context, tx pgx.Tx, actor model.Actor, document model.Artifact, decision displaymodel.Decision, stands func(kept *model.DecisionKeep) bool) (model.DecisionKeep, model.Event, error) {
	own := core.IssueOwner(*document.IssueKey)
	document, err := documentkit.LoadLiveArtifactRowByID(ctx, tx, document.ID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	current, found, err := s.ReadDecisionNode(ctx, tx, actor, document, decision.BlockID)
	if err != nil {
		return model.DecisionKeep{}, model.Event{}, err
	}
	if !found || current.Replaced {
		return model.DecisionKeep{}, model.Event{}, core.Errorf(apicode.BlockNotFound, "no decision %q in %s", decision.BlockID, document.Name)
	}
	if current.TextSHA256 != decision.TextSHA256 {
		return model.DecisionKeep{}, model.Event{}, core.Errorf(apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
	}
	if stands != nil && stands(current.Kept) {
		return *current.Kept, model.Event{}, nil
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
		if err := s.Deps.Events.QueueAppend(b, model.DecisionKept.New(own.Event(actor), actor, model.DecisionKeptEventPayload{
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

func (s *Server) KeptDecision(ctx context.Context, who model.Actor, document model.Artifact, blockID string) (displaymodel.Decision, error) {
	notFound := core.Errorf(apicode.BlockNotFound, "no decision %q in %s", blockID, document.Name)
	if document.IssueKey == nil {
		return displaymodel.Decision{}, notFound
	}
	node, found, err := s.ReadDecisionNode(ctx, s.Deps.Store.Pool, who, document, blockID)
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
