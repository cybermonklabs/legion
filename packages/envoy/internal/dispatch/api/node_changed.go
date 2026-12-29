package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type conversationKey struct{ kind, id string }

type nodeSnapshot struct {
	state, text, underKind, underID, revision string
	author                                    model.Actor
}

var nodeSnapshotSQL = `
	select key.kind, key.id, node.state, node.made_by,
	       coalesce((select t.to_id from graph_tuples t
	                 where t.from_kind = key.kind and t.from_id = key.id and t.kind = '` + graphstore.AttributeText + `'
	                   and t.to_kind = '` + graphstore.KindValue + `' and t.asserted
	                 order by t.seq desc limit 1), ''),
	       coalesce(place.to_kind, ''), coalesce(place.to_id, ''),
	       coalesce(` + graphstore.NodeRevisionSQL("key.kind", "key.id") + `, '')
	from unnest($1::text[], $2::text[]) with ordinality as key(kind, id, position)
	join graph_nodes node on node.kind = key.kind and node.id = key.id
	left join lateral (
		select placed.to_kind, placed.to_id from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`t.from_kind = key.kind and t.from_id = key.id and t.kind = '`+graphstore.TuplePartOf+`'`) + `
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
	rows, err := q.Query(ctx, nodeSnapshotSQL, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("read the requirements and checks a write changed: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key conversationKey
		var node nodeSnapshot
		var author []byte
		if err := rows.Scan(&key.kind, &key.id, &node.state, &author, &node.text, &node.underKind, &node.underID, &node.revision); err != nil {
			return nil, fmt.Errorf("read a requirement or check a write changed: %w", err)
		}
		if err := json.Unmarshal(author, &node.author); err != nil {
			return nil, fmt.Errorf("decode the author of %s/%s: %w", key.kind, key.id, err)
		}
		read[key] = node
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the requirements and checks a write changed: %w", err)
	}
	return read, nil
}

func namedConversationNode(address string) (conversationKey, bool) {
	rest, ok := strings.CutPrefix(address, "dispatch://")
	if !ok {
		return conversationKey{}, false
	}
	kind, id, ok := strings.Cut(rest, "/")
	if !ok || !graphstore.IsConversationKind(kind) || uuid.Validate(id) != nil || strings.ToLower(id) != id {
		return conversationKey{}, false
	}
	return conversationKey{kind: kind, id: id}, true
}

func (s *server) applyNodeOperations(ctx context.Context, tx pgx.Tx, writer model.Actor, issue string, ops []conversationnodes.NodeOperation) ([]conversationnodes.Written, []model.Event, error) {
	if err := store.LockOwners(ctx, tx, store.IssueOwner(issue)); err != nil {
		return nil, nil, fmt.Errorf("lock the issue %s: %w", issue, err)
	}
	var named []conversationKey
	for _, op := range ops {
		if key, ok := namedConversationNode(op.Node); ok && !slices.Contains(named, key) {
			named = append(named, key)
		}
	}
	before, err := readNodeSnapshots(ctx, tx, named)
	if err != nil {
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

func (s *server) queueNodeStateChanged(ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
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

func (s *server) queueNodeChanged(ctx context.Context, tx pgx.Tx, writer model.Actor, issue string, keys []conversationKey, before map[conversationKey]nodeSnapshot) ([]model.Event, error) {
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
		was, existed := before[key]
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
			Address: conversationnodes.Address(key.kind, key.id), Kind: key.kind, Text: now.text,
			Under: underReference(issue, now.underKind, now.underID), StateAfter: now.state, Act: act, Author: now.author,
		}
		if existed {
			node.StateBefore = new(was.state)
		}
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	cutNodeTexts(nodes)
	event, err := s.appendEvent(ctx, tx, model.Event{
		IssueKey: &issue, Type: model.NodeChangedEventType, Actor: writer,
		Payload: model.NodeChangedEventPayload{Nodes: nodes},
	})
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
	case was.state == now.state && was.revision == now.revision:
		return ""
	case now.state == graphstore.StateGone && was.state != graphstore.StateGone:
		if now.author.SameAs(writer) || !graphstore.MaySettleConversationNode(writer) {
			return model.NodeActWithdrawn
		}
		return model.NodeActRejected
	case was.state == graphstore.StateGone:
		return model.NodeActRestored
	case was.state == graphstore.StateProposed && now.state == graphstore.StateSettled:
		return model.NodeActAccepted
	case was.text != now.text:
		return model.NodeActEdited
	case was.underKind != now.underKind || was.underID != now.underID:
		return model.NodeActMoved
	case was.state != now.state:
		return model.NodeActProposed
	}
	return model.NodeActEdited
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

func cutNodeTexts(nodes []model.ChangedNode) {
	order := make([]int, len(nodes))
	units := make([]int, len(nodes))
	for index := range nodes {
		order[index], units[index] = index, text.Units16(nodes[index].Text)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(units[a], units[b]) })
	left := contracts.DispatchEventBodyMax
	for place, index := range order {
		share := left / (len(order) - place)
		if units[index] > share {
			nodes[index].Text, nodes[index].TextCut = model.EventBodyWithin(nodes[index].Text, share)
			units[index] = text.Units16(nodes[index].Text)
		}
		left -= units[index]
	}
}
