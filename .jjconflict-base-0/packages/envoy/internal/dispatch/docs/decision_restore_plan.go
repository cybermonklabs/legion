package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: decisions-step
func (r *issueRestore) planRestores(ctx context.Context, work []graphcensus.RestoreWork) error {
	for _, item := range work {
		row, held := r.rows[item.Ask]
		if !held || row.BlockID == nil || *row.BlockID != item.BlockID || row.BlockArtifactID == nil ||
			item.Shape == graphcensus.RestoreReturns && row.State != asks.StateAnswered {
			r.service.log().Warn("dispatch: the decisions step leaves an ask whose row moved since it was read to its next pass",
				"issue", r.issue, "ask", item.Ask)
			continue
		}
		restore := &restoredBlock{work: item, row: row, id: item.BlockID}
		switch item.Shape {
		case graphcensus.RestoreReturns:
			if *row.BlockArtifactID != r.spec.id {
				continue
			}
			if r.askBlocks[r.spec.id][item.BlockID] != "" {
				r.service.log().Warn("dispatch: the decisions step leaves an ask whose block its spec holds again since it was read",
					"issue", r.issue, "ask", item.Ask)
				continue
			}
			if r.removed[item.Ask] {
				continue
			}
			declined, read, held, err := r.removalOf(ctx, item.Ask, item.BlockID)
			if err != nil {
				return err
			}
			if declined != nil {
				r.decline(declined)
				continue
			}
			restore.read, restore.held = read, held
		case graphcensus.RestoreMoves:
			if r.decisions == nil || *row.BlockArtifactID != r.decisions.id {
				continue
			}
			if r.removed[item.Ask] {
				if _, held := r.roomRemovals[item.Ask]; held {
					continue
				}
				declined, err := r.nodeRemoval(ctx, item.Ask)
				if err != nil {
					return err
				}
				r.decline(declined)
				continue
			}
			restore.from, restore.indexed = item.Address, r.askBlocks[r.decisions.id][item.BlockID]
		}
		if r.specBlocks[item.BlockID] || r.specRowHolds(item.BlockID, row.ID) {
			id, err := r.freshBlockID(ctx)
			if err != nil {
				return err
			}
			restore.id = id
		}
		r.restores = append(r.restores, restore)
	}
	if r.decisions != nil {
		if err := r.planDocumentMoves(ctx); err != nil {
			return err
		}
	}
	sort.SliceStable(r.restores, func(a, b int) bool {
		return answeredAt(r.restores[a].row).Before(answeredAt(r.restores[b].row))
	})
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) planDocumentMoves(ctx context.Context) error {
	for _, id := range slices.Sorted(maps.Keys(r.askBlocks[r.decisions.id])) {
		if r.movesBlock(id) {
			continue
		}
		row, named := r.decisionsRow(id)
		if named && r.removed[row.ID] {
			continue
		}
		restore := &restoredBlock{id: id, indexed: r.askBlocks[r.decisions.id][id], work: graphcensus.RestoreWork{
			Shape: graphcensus.RestoreMoves, Issue: r.issue, BlockID: id, Spec: r.spec.refKey,
		}}
		if named {
			restore.row, restore.work.Ask = row, row.ID
			restore.from = refs.BlockAddress(r.decisions.refKey, id)
			restore.work.Address = restore.from
		} else {
			restore.rowless = true
		}
		switch {
		case restore.rowless && r.askBlocks[r.spec.id][id] != "":
			restore.joins = true
		case r.specBlocks[id] || r.specRowHolds(id, restore.row.ID):
			fresh, err := r.freshBlockID(ctx)
			if err != nil {
				return err
			}
			restore.id = fresh
		}
		r.restores = append(r.restores, restore)
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) movesBlock(id string) bool {
	for _, restore := range r.restores {
		if restore.work.BlockID == id && (restore.work.Shape == graphcensus.RestoreMoves || !r.ownedByDecisions(id)) {
			return true
		}
	}
	return false
}

// kept for one release: decisions-step
func (r *issueRestore) decisionsRow(id string) (model.Ask, bool) {
	for _, row := range r.rows {
		if row.BlockArtifactID != nil && *row.BlockArtifactID == r.decisions.id && row.BlockID != nil && *row.BlockID == id {
			return row, true
		}
	}
	return model.Ask{}, false
}

// kept for one release: decisions-step
func (r *issueRestore) removalOf(ctx context.Context, ask, blockID string) (*declinedAsk, string, *pmdoc.Node, error) {
	removal, err := readSpecRemoval(ctx, r.tx, r.issue, r.spec.id, r.rows[ask], blockID)
	if err != nil {
		return nil, "", nil, err
	}
	if removal.person == "" {
		return nil, removal.read, removal.held, nil
	}
	event, err := versionEventID(ctx, r.tx, artifactOwner{IssueKey: &r.issue}, r.spec.id, removal.version)
	if err != nil {
		return nil, "", nil, err
	}
	return &declinedAsk{ask: ask, person: removal.person, version: removal.version, at: removal.at, event: event}, "", nil, nil
}

// kept for one release: decisions-step
func (r *issueRestore) decline(declined *declinedAsk) {
	r.declined = append(r.declined, declined)
	r.removed[declined.ask] = true
	r.result.Declined = append(r.result.Declined, DeclinedAsk{Ask: declined.ask, Person: declined.person, Version: declined.version})
}

// kept for one release: decisions-step
func (r *issueRestore) nodeRemoval(ctx context.Context, ask string) (*declinedAsk, error) {
	declined := &declinedAsk{ask: ask}
	if err := r.tx.QueryRow(ctx, `
		select newest.to_id, newest.at, newest.source_event, coalesce((e.payload->'version'->>'number')::int, 0)
		from (
			select t.to_id, t.at, t.source_event from graph_tuples t
			where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_kind <> $4
			order by t.seq desc limit 1
		) newest
		left join events e on e.id = newest.source_event and e.type = 'artifact.version'
	`, graphstore.KindAsk, ask, graphstore.TupleRemovedBy, graphstore.KindValue).Scan(
		&declined.person, &declined.at, &declined.event, &declined.version); err != nil {
		return nil, fmt.Errorf("read the removal the node of ask %s holds: %w", ask, err)
	}
	return declined, nil
}

type specRemoval struct {
	person  string
	version int
	at      time.Time
	read    string
	held    *pmdoc.Node
}

func readSpecRemoval(ctx context.Context, q store.Queryer, issue, specID string, ask model.Ask, blockID string) (specRemoval, error) {
	rows, err := q.Query(ctx, `select number from artifact_versions where artifact_id = $1::uuid order by number desc`, specID)
	if err != nil {
		return specRemoval{}, fmt.Errorf("read the versions of the spec of %s: %w", issue, err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return specRemoval{}, fmt.Errorf("read the versions of the spec of %s: %w", issue, err)
	}
	removing, holder := 0, 0
	var held *pmdoc.Node
	for _, number := range numbers {
		tree, _, _, readable, err := approvedVersion(ctx, ledgerFrom(ctx).logger(), q, specID, number)
		if err != nil {
			return specRemoval{}, err
		}
		if readable {
			if held = askBlockIn(tree, blockID); held != nil {
				holder = number
				break
			}
		}
		removing = number
	}
	switch {
	case holder == 0:
		return specRemoval{read: restoreReadNeverHeld}, nil
	case removing == 0:
		return specRemoval{read: restoreReadNoPerson, held: held}, nil
	}
	var authors []model.Actor
	var at, previousAt time.Time
	if err := q.QueryRow(ctx, `
		select v.authors, v.created_at, previous.created_at
		from artifact_versions v, artifact_versions previous
		where v.artifact_id = $1::uuid and v.number = $2 and previous.artifact_id = $1::uuid and previous.number = $3
	`, specID, removing, holder).Scan(&authors, &at, &previousAt); err != nil {
		return specRemoval{}, fmt.Errorf("read the authors of version %d of the spec of %s: %w", removing, issue, err)
	}
	if len(authors) == 0 {
		return specRemoval{read: restoreReadNoAuthors, held: held}, nil
	}
	person, _ := versionPerson(authors, answerersVersion(ask, at, previousAt))
	if person == "" {
		return specRemoval{read: restoreReadNoPerson, held: held}, nil
	}
	return specRemoval{person: person, version: removing, at: at}, nil
}

// ReturnDeclined answers whether the restore declines to write back the ask of work, a return of
// the main shape (graphcensus.RestoreReturns): whether a person took its block out of the spec, as
// the restore reads it before it writes one back (readSpecRemoval, removalOf). It reads the ask's
// row and the spec work names through q and writes nothing, so the store census runs it in its
// read-only snapshot (graphcensus.ReturnDeclined), and the dangling counter's returning set holds
// only the asks the restore writes back.
func ReturnDeclined(ctx context.Context, q store.Queryer, work graphcensus.RestoreWork) (bool, error) {
	var specID string
	ask, err := ScanAsk(q.QueryRow(ctx, `
		select `+AskColumns+`, spec.id::text from asks a
		join artifacts spec on spec.ref_key = $2
		where a.id = $1::uuid`, work.Ask, work.Spec), &specID)
	if err != nil {
		return false, fmt.Errorf("read the ask %s the restore returns to %s: %w", work.Ask, work.Spec, err)
	}
	removal, err := readSpecRemoval(ctx, q, work.Issue, specID, ask, work.BlockID)
	if err != nil {
		return false, err
	}
	return removal.person != "", nil
}

func answerersVersion(ask model.Ask, at, previousAt time.Time) string {
	if ask.Answer == nil || !at.After(ask.Answer.At) || !previousAt.Before(ask.Answer.At) {
		return ""
	}
	return model.CanonicalLogin(ask.Answer.User)
}

func versionPerson(authors []model.Actor, excluded string) (string, model.Actor) {
	for _, author := range authors {
		if author.Kind != "user" && (author.Act == nil || !slices.Contains(author.Act.Scopes, model.ScopePerson)) {
			continue
		}
		if login := personOf(author); login != "" && login != excluded && graphstore.AddressFits(login) {
			return login, author
		}
	}
	return "", model.Actor{}
}

func askBlockIn(tree *pmdoc.Node, id string) *pmdoc.Node {
	var held *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) && node.ID() == id {
			held = node
		}
		return held == nil
	})
	return held
}

// kept for one release: decisions-step
func (r *issueRestore) specRowHolds(id, ask string) bool {
	for _, row := range r.rows {
		if row.ID != ask && row.BlockArtifactID != nil && *row.BlockArtifactID == r.spec.id && row.BlockID != nil && *row.BlockID == id {
			return true
		}
	}
	return false
}

// kept for one release: decisions-step
func answeredAt(ask model.Ask) time.Time {
	if ask.Answer == nil {
		return time.Time{}
	}
	return ask.Answer.At
}

// kept for one release: decisions-step
func (r *issueRestore) freshBlockID(ctx context.Context) (string, error) {
	for {
		id := uuid.NewString()
		var held bool
		if err := r.tx.QueryRow(ctx, `
			select exists (
				select 1 from document_blocks b join artifacts a on a.id = b.artifact_id
				where a.issue_key = $1 and b.block_id = $2
			) or exists (select 1 from asks k where k.issue_key = $1 and k.block_id = $2)
		`, r.issue, id).Scan(&held); err != nil {
			return "", fmt.Errorf("read whether a document of %s holds a block id: %w", r.issue, err)
		}
		if !held {
			return id, nil
		}
	}
}

// kept for one release: decisions-step
func (r *issueRestore) restoreOf(ask string) *restoredBlock {
	for _, restore := range r.restores {
		if !restore.rowless && restore.row.ID == ask {
			return restore
		}
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) askBlockOf(ask string) (issueDocument, string, bool) {
	if restore := r.restoreOf(ask); restore != nil {
		return r.spec, restore.id, true
	}
	row, held := r.rows[ask]
	if !held || row.State != asks.StateAnswered || row.BlockID == nil || row.BlockArtifactID == nil ||
		r.decisions != nil && *row.BlockArtifactID == r.decisions.id || r.askBlocks[*row.BlockArtifactID][*row.BlockID] == "" {
		return issueDocument{}, "", false
	}
	document, stands := r.documents[*row.BlockArtifactID]
	if !stands {
		return issueDocument{}, "", false
	}
	return document, *row.BlockID, true
}

// kept for one release: decisions-step
func (r *issueRestore) ownedByDecisions(id string) bool {
	for _, restore := range r.restores {
		if restore.work.Shape == graphcensus.RestoreMoves && restore.work.BlockID == id {
			return true
		}
	}
	_, named := r.decisionsRow(id)
	return named
}
