package conversationkit

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var underNodeKinds = []string{graphstore.KindRequirement, graphstore.KindCheck}

var UnderRefusal = apicode.Refusal{Condition: apicode.UnderNamesNoNode, Code: apicode.UnderInput}

var AfterRefusal = apicode.Refusal{Condition: apicode.AfterNamesNoSibling, Code: apicode.UnderInput}

type underPlace struct{ kind, id, ref string }

func (p *underPlace) tuples(kind, id string, who model.Actor, at time.Time) []graphstore.Tuple {
	if p == nil {
		return nil
	}
	return []graphstore.Tuple{graphstore.PlacedUnder(kind, id, p.kind, p.id, who, at, graphstore.NoEvent)}
}

func (p *underPlace) address() string {
	if p == nil {
		return ""
	}
	return p.ref
}

func (s *Server) underReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	caller, ok := s.ActingReader(w, r)
	if !ok {
		return model.Actor{}, false
	}
	reader, err := s.UnderReaderOf(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return reader, true
}

func (s *Server) UnderReaderOf(ctx context.Context, caller model.Actor) (model.Actor, error) {
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return model.Actor{}, err
	}
	return reader.Reader(), nil
}

func CommentRespondsToInput(owner core.Owner, input core.CommentInput) error {
	if input.RespondsTo == nil {
		return nil
	}
	if owner.IssueKey == nil {
		return core.Errorf(apicode.InvalidComment,
			"responds_to links a comment to an ask or a comment of its issue's conversation tree, and a comment on a project document stands in no tree: send it without responds_to")
	}
	for _, member := range []struct {
		name string
		set  bool
	}{
		{"anchor", input.Anchor != nil}, {"reply_to", input.ReplyTo != nil}, {"ask_id", input.AskID != nil},
		{"reply_to_block", input.ReplyToBlock != nil}, {"suggestion", input.Suggestion != nil},
	} {
		if member.set {
			return core.Errorf(apicode.InvalidComment,
				"%[1]s says where the comment stands, and responds_to stands it beside the row it names: send responds_to, with under where you need it, or %[1]s alone", member.name)
		}
	}
	return nil
}

func CommentRespondsTo(ctx context.Context, q store.Queryer, reader model.Actor, owner core.Owner, input core.CommentInput) (core.CommentInput, error) {
	if input.RespondsTo == nil {
		return input, nil
	}
	responds, err := readRespondsTo(ctx, q, reader, core.Deref(owner.IssueKey), input.RespondsTo, "the comment")
	if err != nil {
		return input, err
	}
	if input.Under != nil {
		return input, responds.refuseUnder(*input.Under)
	}
	input.Under = &responds.parentAddress
	return CommentUnderInput(owner, input)
}

func CommentUnderInput(owner core.Owner, input core.CommentInput) (core.CommentInput, error) {
	if input.After != nil && input.Under == nil {
		return input, core.Errorf(apicode.InvalidComment, "after places the comment among the nodes under its under: send under with it")
	}
	if input.Under == nil {
		return input, nil
	}
	if owner.IssueKey == nil {
		return input, core.Errorf(apicode.InvalidComment,
			"under places a comment in its issue's conversation tree, and a comment on a project document stands in no tree: send it without under")
	}
	for _, member := range []struct {
		name string
		set  bool
	}{
		{"anchor", input.Anchor != nil}, {"reply_to", input.ReplyTo != nil}, {"ask_id", input.AskID != nil},
		{"reply_to_block", input.ReplyToBlock != nil}, {"suggestion", input.Suggestion != nil},
	} {
		if member.set {
			return input, core.Errorf(apicode.InvalidComment, "under and %s each say where the comment stands: send one of them", member.name)
		}
	}
	switch kind, id, _, _ := underTarget(*input.Under, underNodeKinds); kind {
	case graphstore.KindComment:
		input.ReplyTo = &id
	case graphstore.KindAsk:
		input.AskID = &id
	}
	return input, nil
}

func askUnderPlace(ctx context.Context, q store.Queryer, reader model.Actor, issue string, under *string) (*underPlace, error) {
	if under == nil {
		return nil, nil
	}
	place, err := resolveUnder(ctx, q, reader, issue, *under, underNodeKinds)
	if err == nil && place == nil {
		err = askUnderRefused(issue)
	}
	return place, err
}

func commentUnderPlace(ctx context.Context, q store.Queryer, reader model.Actor, issue string, under *string) (*underPlace, error) {
	if under == nil {
		return nil, nil
	}
	place, err := resolveUnder(ctx, q, reader, issue, *under, underNodeKinds)
	switch {
	case err != nil:
		return nil, err
	case place == nil:
		return nil, commentUnderRefused(issue)
	case place.kind == graphstore.KindMessage:
		return nil, commentUnderMessageRefused(issue, place.id)
	case place.kind == graphstore.KindAsk || place.kind == graphstore.KindComment:
		return nil, nil
	}
	return place, nil
}

func CommentTreePlace(ctx context.Context, q store.Queryer, reader model.Actor, owner core.Owner, input core.CommentInput) (*underPlace, *respondsTo, error) {
	issue := core.Deref(owner.IssueKey)
	place, err := commentUnderPlace(ctx, q, reader, issue, input.Under)
	if err != nil {
		return nil, nil, err
	}
	responds, err := readRespondsTo(ctx, q, reader, issue, input.RespondsTo, "the comment")
	if err == nil {
		err = responds.refuseUnder(core.Deref(input.Under))
	}
	return place, responds, err
}

func underTarget(address string, kinds []string) (kind, id, issue string, ok bool) {
	rest, addressed := strings.CutPrefix(address, "dispatch://")
	if !addressed {
		return "", "", "", false
	}
	if named, node, found := strings.Cut(rest, "/"); found && slices.Contains(kinds, named) {
		parsed, err := uuid.Parse(node)
		return named, node, "", err == nil && parsed.String() == node
	}
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !parsed {
		return "", "", "", false
	}
	target, targeted := refs.TargetOf(ref)
	switch target.Kind {
	case graphstore.KindIssue:
		return target.Kind, target.ID, target.ID, targeted && address == "dispatch://"+target.ID
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		return target.Kind, target.ID, ref.IssueKey, targeted && address == "dispatch://"+ref.IssueKey+"/"+target.Kind+"/"+target.ID
	}
	return "", "", "", false
}

func resolveUnder(ctx context.Context, q store.Queryer, reader model.Actor, issue, address string, kinds []string) (*underPlace, error) {
	kind, id, named, ok := underTarget(address, kinds)
	switch {
	case !ok:
		return nil, nil
	case slices.Contains(kinds, kind):
		return underGraphNode(ctx, q, issue, kind, id)
	case named != issue:
		return nil, nil
	}
	stop := core.AuthTimeOf(ctx).Span()
	node, found, err := refs.Node(ctx, q, reader, kind, id, true)
	stop()
	if err != nil || !found {
		return nil, err
	}
	if node.IssueKey == nil || *node.IssueKey != issue || node.DeletedAt != nil || node.State == graphstore.StateGone {
		return nil, nil
	}
	return &underPlace{kind: kind, id: node.ID, ref: node.Ref}, nil
}

func underGraphNode(ctx context.Context, q store.Queryer, issue, kind, id string) (*underPlace, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from graph_nodes n
			join issues i on i.key = $3 and i.project_key = n.project_key
			where n.kind = $1 and n.id = $2 and (n.state <> $4 or $8) and n.visibility = $5
			  and coalesce(cardinality(n.parties), 0) = 0
			  and coalesce((
				select t.asserted from graph_tuples t
				where t.from_kind = n.kind and t.from_id = n.id and t.kind = $6 and t.to_kind = $7 and t.to_id = $3
				order by t.seq desc limit 1
			  ), false)
		)
	`, kind, id, issue, graphstore.StateGone, graphstore.VisibilityProject, graphstore.TupleOfIssue, graphstore.KindIssue,
		graphstore.IsConversationKind(kind)).Scan(&held); err != nil {
		return nil, fmt.Errorf("read the %s node %s under %s: %w", kind, id, issue, err)
	}
	if !held {
		return nil, nil
	}
	return &underPlace{kind: kind, id: id, ref: "dispatch://" + kind + "/" + id}, nil
}

func underParent(under string) (kind, id string) {
	kind, id, _, _ = underTarget(under, underNodeKinds)
	return kind, id
}

func afterKey(ctx context.Context, q store.Queryer, issue, under string, after *string, kind, id string, at time.Time) (string, error) {
	if after == nil {
		return "", nil
	}
	what := "an " + kind
	if kind == graphstore.KindComment {
		what = "a " + kind
	}
	refused := core.Errorf(apicode.UnderInput, "%s", conversationnodes.AfterRefused(what, under, *after))
	parentKind, parentID := underParent(under)
	place := graphstore.TreePlace{ParentKind: parentKind, ParentID: parentID}
	if afterKind, afterID := underParent(*after); afterKind == parentKind && afterID == parentID {
		place.AfterKind, place.AfterID = parentKind, parentID
	} else {
		afterKind, afterID, ok, err := conversationnodes.AfterNode(ctx, q, issue, *after)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", refused
		}
		place.AfterKind, place.AfterID = afterKind, afterID
	}
	key, found, err := graphstore.PlaceRank(ctx, q, place, kind, id, at)
	if err != nil {
		return "", err
	}
	if !found {
		return "", refused
	}
	return key, nil
}

func underNodeNames(items []string, kinds []string) string {
	for _, kind := range kinds {
		items = append(items, "a "+kind)
	}
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

func askUnderRefused(issue string) error {
	return core.Errorf(apicode.UnderInput,
		"under names no node an ask of %[1]s can stand under: give the issue itself, dispatch://%[1]s, or the "+
			"dispatch:// address of %[2]s of %[1]s that you can read; a deleted ask, comment or message does not count",
		issue, underNodeNames([]string{"an ask", "a comment", "a message"}, underNodeKinds))
}

func commentUnderRefused(issue string) error {
	return core.Errorf(apicode.UnderInput,
		"under names no node a comment of %[1]s can stand under: give the issue itself, dispatch://%[1]s, or the "+
			"dispatch:// address of %[2]s of %[1]s that you can read; a deleted ask or comment does not count, and under "+
			"an ask or a comment the comment is a reply to it",
		issue, underNodeNames([]string{"an ask", "a comment"}, underNodeKinds))
}

func commentUnderMessageRefused(issue, message string) error {
	return core.Errorf(apicode.UnderInput,
		"under names a message of %[1]s, and a comment cannot stand under a message: reply to the message with "+
			"POST /api/v2/issues/%[1]s/messages and in_reply_to %[2]s", issue, message)
}
