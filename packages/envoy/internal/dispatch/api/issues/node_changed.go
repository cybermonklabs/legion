package issues

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type conversationKey struct{ kind, id string }

type nodeSnapshot struct {
	state, text, underKind, underID, place, revision string
	author                                           model.Actor
	fields                                           map[string]string
	serves, informedBy                               []string
	siblings                                         []graphstore.Sibling
	wording                                          graphstore.ConversationWording
}

func (n nodeSnapshot) parent(issue string) conversationKey {
	if n.underKind == "" {
		return conversationKey{graphstore.KindIssue, issue}
	}
	return conversationKey{n.underKind, n.underID}
}

var nodeSnapshotSQL = `
	select key.kind, key.id, node.state, coalesce(post.author, node.made_by),
	       coalesce((select t.to_id from graph_tuples t
	                 where t.from_kind = key.kind and t.from_id = key.id and t.kind = '` + graphstore.AttributeText + `'
	                   and t.to_kind = '` + graphstore.KindValue + `' and t.asserted
	                 order by t.seq desc limit 1), post.words, ''),
	       coalesce(place.to_kind, ''), coalesce(place.to_id, ''),
	       coalesce((select r.to_id from graph_tuples r
	                 where r.from_kind = key.kind and r.from_id = key.id and r.kind = '` + graphstore.AttributePlace + `'
	                   and r.to_kind = '` + graphstore.KindValue + `' and r.asserted
	                 order by r.seq desc limit 1), ''),
	       coalesce((select jsonb_object_agg(f.kind, f.to_id) from (
	                 select distinct on (t.kind) t.kind, t.to_id, t.asserted from graph_tuples t
	                 where t.from_kind = key.kind and t.from_id = key.id and t.kind = any($3::text[])
	                   and t.to_kind = '` + graphstore.KindValue + `'
	                 order by t.kind, t.seq desc) f where f.asserted), '{}'::jsonb),
	       coalesce((select array_agg(s.to_id order by s.to_id) from (
	                 select distinct on (t.to_id) t.to_id, t.asserted from graph_tuples t
	                 where t.from_kind = key.kind and t.from_id = key.id and t.kind = '` + graphstore.TupleServes + `'
	                   and t.to_kind = '` + graphstore.KindRequirement + `'
	                 order by t.to_id, t.seq desc) s where s.asserted), '{}'::text[]),
	       coalesce((select array_agg(i.source order by i.source) from (
	                 select distinct on (t.to_kind, t.to_id) t.to_kind || '/' || t.to_id as source, t.asserted from graph_tuples t
	                 where t.from_kind = key.kind and t.from_id = key.id and t.kind = '` + graphstore.TupleInformedBy + `'
	                 order by t.to_kind, t.to_id, t.seq desc) i where i.asserted), '{}'::text[]),
	       coalesce(` + graphstore.NodeRevisionSQL("key.kind", "key.id") + `, ''),
	       case when key.kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
	            then ` + graphstore.ConversationLogSQL("key.kind", "key.id") + ` end
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	join graph_nodes node on node.kind = key.kind and node.id = key.id
	left join lateral (
		select c.body as words, c.author from comments c
		where c.id = (case when key.kind = '` + graphstore.KindComment + `' then key.id end)::uuid
		union all
		select a.question, a.author from ` + askrows.Judged(askrows.ID, askrows.Question, askrows.Author) + ` a
		where a.id = (case when key.kind = '` + graphstore.KindAsk + `' then key.id end)::uuid
	) post on true
	left join lateral (
		select placed.to_kind, placed.to_id from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`t.from_kind = key.kind and t.from_id = key.id and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind in (`+graphstore.TreeUnderKindsSQL+`)`) + `
		) placed
		where placed.asserted
		order by placed.seq desc
		limit 1
	) place on true
	order by key.position`

func readNodeSnapshots(ctx context.Context, q store.Queryer, keys []conversationKey) (map[conversationKey]nodeSnapshot, error) {
	read := make(map[conversationKey]nodeSnapshot, len(keys))
	if len(keys) == 0 {
		return read, nil
	}
	kinds, ids := make([]string, len(keys)), make([]string, len(keys))
	for index, key := range keys {
		kinds[index], ids[index] = key.kind, key.id
	}
	rows, err := q.Query(ctx, nodeSnapshotSQL, kinds, ids, append(conversationnodes.FieldNames(), graphstore.AttributeOf))
	if err != nil {
		return nil, fmt.Errorf("read the nodes a write changed: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key conversationKey
		var node nodeSnapshot
		var author, fields, log []byte
		if err := rows.Scan(&key.kind, &key.id, &node.state, &author, &node.text, &node.underKind, &node.underID, &node.place,
			&fields, &node.serves, &node.informedBy, &node.revision, &log); err != nil {
			return nil, fmt.Errorf("read a node a write changed: %w", err)
		}
		if log != nil {
			if node.wording, err = graphstore.ReadConversationWording(log); err != nil {
				return nil, fmt.Errorf("read what is in force of %s/%s: %w", key.kind, key.id, err)
			}
		}
		if err := json.Unmarshal(author, &node.author); err != nil {
			return nil, fmt.Errorf("decode the author of %s/%s: %w", key.kind, key.id, err)
		}
		if err := json.Unmarshal(fields, &node.fields); err != nil {
			return nil, fmt.Errorf("decode the fields of %s/%s: %w", key.kind, key.id, err)
		}
		read[key] = node
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the nodes a write changed: %w", err)
	}
	return read, nil
}

func (s *Server) ApplyNodeOperations(ctx context.Context, tx pgx.Tx, writer model.Actor, issue string, ops []conversationnodes.NodeOperation) ([]conversationnodes.Written, []model.Event, error) {
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return nil, nil, fmt.Errorf("lock the issue %s: %w", issue, err)
	}
	var named []conversationKey
	for _, op := range ops {
		if kind, id, ok := conversationnodes.NamedNode(issue, op.Node); ok && !slices.Contains(named, conversationKey{kind, id}) {
			named = append(named, conversationKey{kind, id})
		}
	}
	before, err := readNodeSnapshots(ctx, tx, named)
	if err != nil {
		return nil, nil, err
	}
	if err := readSiblingsOfMoves(ctx, tx, issue, ops, before); err != nil {
		return nil, nil, err
	}
	written, err := conversationnodes.Apply(ctx, tx, writer, issue, ops)
	if err != nil {
		return nil, nil, err
	}
	var keys []conversationKey
	for _, node := range written {
		if key := (conversationKey{kind: node.Kind, id: node.ID}); !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	changed, err := s.queueNodeChanged(ctx, tx, writer, issue, keys, before)
	return written, changed, err
}

func readSiblingsOfMoves(ctx context.Context, q store.Queryer, issue string, ops []conversationnodes.NodeOperation, held map[conversationKey]nodeSnapshot) error {
	var moved []conversationKey
	for _, op := range ops {
		if kind, id, ok := conversationnodes.NamedNode(issue, op.Node); ok && op.Op == conversationnodes.OpMove {
			moved = append(moved, conversationKey{kind, id})
		}
	}
	if len(moved) < 2 {
		return nil
	}
	for _, key := range moved {
		node, found := held[key]
		if !found || node.siblings != nil {
			continue
		}
		parent := node.parent(issue)
		siblings, err := graphstore.Siblings(ctx, q, parent.kind, parent.id)
		if err != nil {
			return err
		}
		node.siblings = siblings
		held[key] = node
	}
	return nil
}

func standsAsBefore(before, after []graphstore.Sibling, key conversationKey) bool {
	was, now := siblingPlaces(before), siblingPlaces(after)
	for sibling, place := range was {
		if other, stays := now[sibling]; stays && (place < was[key]) != (other < now[key]) {
			return false
		}
	}
	return true
}

func siblingPlaces(siblings []graphstore.Sibling) map[conversationKey]string {
	places := make(map[conversationKey]string, len(siblings))
	for _, sibling := range siblings {
		places[conversationKey{sibling.Kind, sibling.ID}] = sibling.Place
	}
	return places
}

func (s *Server) queueNodeStateChanged(ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	key := conversationKey{kind: kind, id: id}
	held, err := readNodeSnapshots(ctx, tx, []conversationKey{key})
	if err != nil {
		return nil, err
	}
	was, found := held[key]
	if !found {
		return nil, nil
	}
	was.state = previous
	return s.queueNodeChanged(ctx, tx, writer, issue, []conversationKey{key}, map[conversationKey]nodeSnapshot{key: was})
}

func (s *Server) queueNodeChanged(ctx context.Context, tx pgx.Tx, writer model.Actor, issue string, keys []conversationKey, snapshots map[conversationKey]nodeSnapshot) ([]model.Event, error) {
	after, err := readNodeSnapshots(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	nodes := make([]model.ChangedNode, 0, len(keys))
	for _, key := range keys {
		now, held := after[key]
		if !held {
			continue
		}
		was, existed := snapshots[key]
		if was.siblings != nil && was.place != now.place && was.parent(issue) == now.parent(issue) {
			parent := now.parent(issue)
			siblings, err := graphstore.Siblings(ctx, tx, parent.kind, parent.id)
			if err != nil {
				return nil, err
			}
			if standsAsBefore(was.siblings, siblings, key) {
				was.underKind, was.underID, was.place = now.underKind, now.underID, now.place
			}
		}
		var act string
		if existed {
			act = nodeAct(&was, now, writer)
		} else {
			act = nodeAct(nil, now, writer)
		}
		if act == "" {
			continue
		}
		node := model.ChangedNode{
			Address: conversationnodes.Written{Kind: key.kind, ID: key.id, Issue: issue}.Address(), Kind: key.kind, Text: now.text,
			Under: underReference(issue, now.underKind, now.underID), StateAfter: now.state, Act: act, Author: now.author,
		}
		if node.Under == "" && !graphstore.IsConversationKind(key.kind) {
			node.Under = underReference(issue, graphstore.KindIssue, issue)
		}
		var before nodeSnapshot
		if existed {
			node.StateBefore = new(was.state)
			before = was
		}
		node.Fields, node.Serves = changedFields(before, now)
		addAccepted(&node, issue, was.state, now)
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	cutNodeTexts(nodes)
	event, err := s.AppendEvent(ctx, tx, model.NodeChanged.New(model.Event{IssueKey: &issue}, writer,
		model.NodeChangedEventPayload{Nodes: nodes, ByPerson: graphstore.MaySettleConversationNode(writer)}))
	if err != nil {
		return nil, fmt.Errorf("append the node.changed of %s: %w", issue, err)
	}
	return []model.Event{event}, nil
}

func nodeAct(was *nodeSnapshot, now nodeSnapshot, writer model.Actor) string {
	switch {
	case was == nil && now.state == graphstore.StateGone:
		return ""
	case was == nil && now.state == graphstore.StateSettled:
		return model.NodeActAccepted
	case was == nil:
		return model.NodeActProposed
	case was.state == now.state && (was.revision == now.revision || now.state == graphstore.StateGone || sameContent(*was, now)):
		return ""
	case now.state == graphstore.StateGone && was.state != graphstore.StateGone:
		return removalAct(now.author, writer)
	case was.state == graphstore.StateGone:
		return model.NodeActRestored
	case was.state == graphstore.StateProposed && now.state == graphstore.StateSettled:
		if change := now.wording.Decided; change != nil && now.wording.Current.Same(change.Accepted) &&
			!(graphstore.MaySettleConversationNode(writer) && change.Proposed.Same(change.Accepted)) {
			return removalAct(change.By, writer)
		}
		return model.NodeActAccepted
	case was.state == graphstore.StateSettled && now.wording.Waiting != nil && graphstore.MaySettleConversationNode(writer):
		return model.NodeActRestored
	case was.text != now.text:
		return model.NodeActEdited
	case was.underKind != now.underKind || was.underID != now.underID || was.place != now.place:
		return model.NodeActMoved
	case was.state != now.state:
		return model.NodeActProposed
	}
	return model.NodeActEdited
}

func removalAct(author, writer model.Actor) string {
	if graphstore.SameWriter(author, writer) {
		return model.NodeActWithdrawn
	}
	return model.NodeActRejected
}

func addAccepted(node *model.ChangedNode, issue, before string, now nodeSnapshot) {
	change := now.wording.Waiting
	if before == graphstore.StateProposed && now.state == graphstore.StateSettled {
		change = now.wording.Decided
	}
	if change == nil {
		return
	}
	accepted, proposed := versionSnapshot(change.Accepted), versionSnapshot(change.Proposed)
	node.ChangeAuthor = &change.By
	node.Accepted = &model.AcceptedVersion{Text: accepted.text, Under: underReference(issue, accepted.underKind, accepted.underID)}
	node.Accepted.Fields, node.Accepted.Serves = changedFields(proposed, accepted)
	if change == now.wording.Decided {
		node.Text, node.Under = proposed.text, underReference(issue, proposed.underKind, proposed.underID)
		node.Fields, node.Serves = changedFields(accepted, proposed)
	}
}

func versionSnapshot(version graphstore.ConversationVersion) nodeSnapshot {
	snapshot := nodeSnapshot{text: version.Text(), fields: map[string]string{}, serves: slices.Sorted(slices.Values(version.Serves()))}
	snapshot.underKind, snapshot.underID = version.Parent()
	for name, value := range version.Values {
		snapshot.fields[name] = value.Value
	}
	return snapshot
}

func sameContent(was, now nodeSnapshot) bool {
	return was.text == now.text && was.underKind == now.underKind && was.underID == now.underID && was.place == now.place &&
		maps.Equal(was.fields, now.fields) && slices.Equal(was.serves, now.serves) && slices.Equal(was.informedBy, now.informedBy)
}

func underReference(issue, kind, id string) string {
	switch kind {
	case "":
		return ""
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		return "dispatch://" + issue + "/" + kind + "/" + id
	case graphstore.KindIssue:
		return "dispatch://" + id
	}
	return "dispatch://" + kind + "/" + id
}

func changedFields(was, now nodeSnapshot) (map[string]string, []string) {
	var fields map[string]string
	for _, name := range conversationnodes.FieldNames() {
		if value := now.fields[name]; value != was.fields[name] {
			if fields == nil {
				fields = map[string]string{}
			}
			fields[name] = value
		}
	}
	if of := now.fields[graphstore.AttributeOf]; of != "" {
		fields = map[string]string{graphstore.AttributeOf: of}
	}
	if slices.Equal(was.serves, now.serves) {
		return fields, nil
	}
	serves := make([]string, len(now.serves))
	for index, id := range now.serves {
		serves[index] = conversationnodes.Address(graphstore.KindRequirement, id)
	}
	return fields, serves
}

type cutPiece struct {
	words string
	put   func(words string, cut bool)
}

func cutPieces(text *string, textCut *bool, fields map[string]string, fieldsCut *bool) []cutPiece {
	pieces := []cutPiece{{words: *text, put: func(words string, cut bool) { *text, *textCut = words, cut }}}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		pieces = append(pieces, cutPiece{words: fields[name], put: func(words string, cut bool) {
			if cut {
				fields[name], *fieldsCut = words, true
			}
		}})
	}
	return pieces
}

func cutNodeTexts(nodes []model.ChangedNode) {
	var pieces []cutPiece
	for index := range nodes {
		node := &nodes[index]
		pieces = append(pieces, cutPieces(&node.Text, &node.TextCut, node.Fields, &node.FieldsCut)...)
		if accepted := node.Accepted; accepted != nil {
			pieces = append(pieces, cutPieces(&accepted.Text, &accepted.TextCut, accepted.Fields, &accepted.FieldsCut)...)
		}
	}
	order := make([]int, len(pieces))
	units := make([]int, len(pieces))
	for index, piece := range pieces {
		order[index], units[index] = index, text.Units16(piece.words)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(units[a], units[b]) })
	left := contracts.DispatchEventBodyMax
	for place, index := range order {
		if share := left / (len(order) - place); units[index] > share {
			words, cut := model.EventBodyWithin(pieces[index].words, share)
			units[index] = text.Units16(words)
			pieces[index].put(words, cut)
		}
		left -= units[index]
	}
}
