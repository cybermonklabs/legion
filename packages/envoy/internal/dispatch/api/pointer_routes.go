package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var pointerKinds = graphstore.PointerKinds()

type pointerInput struct {
	Actor  *model.Actor `json:"actor"`
	Kind   string       `json:"kind" required:"true" enum:"has_kind,triggered_by,constrained_by,prevented_by"`
	Action string       `json:"action" required:"true" enum:"append,retract,retarget"`
	To     string       `json:"to" required:"true"`
	From   *string      `json:"from,omitempty"`
}

type pointerWritten struct {
	Node   core.ReasoningEnd  `json:"node"`
	Kind   string             `json:"kind"`
	Action string             `json:"action" enum:"append,retract,retarget"`
	To     core.ReasoningEnd  `json:"to"`
	From   *core.ReasoningEnd `json:"from"`
}

func pointerEnd(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, core.StoredEnd, error) {
	return pointerEndWithAdmission(ctx, q, who, key, kind, address, nil)
}

func pointerEndWithAdmission(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string, admitted map[string]bool) (model.GraphNode, core.StoredEnd, error) {
	if kind == graphstore.TupleHasKind {
		node, err := core.LensKindNamed(ctx, q, who, address)
		return node, core.StoredEnd{Kind: graphstore.KindLensKind, Id: node.ID}, err
	}
	decoded, id, ok := core.DecodeNodeAddress(address)
	constraint := kind == graphstore.TupleConstrainedBy && decoded == graphstore.KindConstraint
	if ok && (kind == graphstore.TuplePreventedBy || constraint) {
		node, found, err := readPointerEnd(ctx, q, who, decoded, id, admitted)
		if err != nil {
			return model.GraphNode{}, core.StoredEnd{}, err
		}
		if !found || (constraint && node.IssueKey != nil && *node.IssueKey != key) {
			return model.GraphNode{}, core.StoredEnd{}, core.NodeNotFound(key, address)
		}
		return node, core.FarEndOf(node, address), nil
	}
	return findEndUnderIssue(ctx, q, who, key, address)
}

func readPointerEnd(ctx context.Context, q store.Queryer, who model.Actor, kind, id string, admitted map[string]bool) (model.GraphNode, bool, error) {
	if kind != graphstore.KindMessage || admitted == nil {
		return core.NodeOf(ctx, q, who, "", kind, id)
	}
	read, err := refs.PrepareNode(ctx, q, who, kind, id, true)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	for _, recipient := range read.Recipients() {
		if _, answered := admitted[recipient]; !answered {
			return model.GraphNode{}, false, core.ErrStaleResolution
		}
	}
	node := read.Complete(admitted)
	return node.Node, node.Found, nil
}

func (s *server) preparePreventedByEnds(ctx context.Context, who model.Actor, key, source string, addresses []string) (map[string]bool, error) {
	lastMessage := -1
	for index, address := range slices.Backward(addresses) {
		kind, _, ok := core.DecodeNodeAddress(address)
		if ok && kind == graphstore.KindMessage {
			lastMessage = index
			break
		}
	}
	if lastMessage < 0 {
		return nil, nil
	}
	pool := s.Deps.Store.Pool
	if _, _, err := findWrittenNode(ctx, pool, who, key, source); err != nil {
		return nil, err
	}
	admitted := make(map[string]bool)
	conversations := refs.ConversationsOf(ctx)
	for _, address := range addresses[:lastMessage+1] {
		kind, id, _ := core.DecodeNodeAddress(address)
		if kind != graphstore.KindMessage {
			if _, _, err := pointerEnd(ctx, pool, who, key, graphstore.TuplePreventedBy, address); err != nil {
				return nil, err
			}
			continue
		}
		read, err := refs.PrepareNode(ctx, pool, who, kind, id, true)
		if err != nil {
			return nil, err
		}
		for _, recipient := range read.Recipients() {
			if _, answered := admitted[recipient]; !answered {
				admitted[recipient] = conversations.ResolveRecipients(ctx, []string{recipient})[recipient]
			}
		}
		if !read.Complete(admitted).Found {
			break
		}
	}
	return admitted, nil
}

func preventedByRecipientChanged() error {
	return core.Errorf(apicode.RouteChanged, "the message recipient changed while the write was being checked; send the write again")
}

// ARTIFACT_DELETED (refuseDeletedStandingDocument). A far end is no node the write writes on, so
func (s *server) writePointer(w http.ResponseWriter, r *http.Request) {
	var input pointerInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, ok := s.ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	switch {
	case input.Kind == graphstore.TuplePartOf:
		core.WriteError(w, r, apicode.PointerInput,
			"this route writes no part_of tuple: a part_of tuple is a node's place under its parent, which moves through its parent route")
		return
	case !slices.Contains(pointerKinds, input.Kind):
		core.WriteError(w, r, apicode.PointerInput, fmt.Sprintf(
			"kind %q is no pointer this route writes: one of %s", input.Kind, strings.Join(pointerKinds, ", ")))
		return
	case input.Action != core.PointerAppend && input.Action != core.PointerRetract && input.Action != core.PointerRetarget:
		core.WriteError(w, r, apicode.PointerInput, fmt.Sprintf(
			"action %q is none of %s, %s, %s", input.Action, core.PointerAppend, core.PointerRetract, core.PointerRetarget))
		return
	case core.BlankText(input.To):
		core.WriteError(w, r, apicode.PointerInput, "to is required: the address of the tuple's far end")
		return
	case input.Action == core.PointerRetarget && (input.From == nil || core.BlankText(*input.From)):
		core.WriteError(w, r, apicode.PointerInput, "a retarget names from, the far end the node's tuple is at now, beside to, the far end it moves to")
		return
	case input.Action != core.PointerRetarget && input.From != nil:
		core.WriteError(w, r, apicode.PointerInput, "from goes with a retarget alone: an "+input.Action+" names its far end in to")
		return
	}
	ctx, key, source := r.Context(), r.PathValue("key"), r.PathValue("id")
	var ends []string
	if input.Kind == graphstore.TuplePreventedBy {
		ends = []string{input.To}
		if input.From != nil {
			ends = append(ends, *input.From)
		}
	}
	answer, err := core.ResolveThenLock(ctx,
		func(ctx context.Context) (map[string]bool, error) {
			return s.preparePreventedByEnds(ctx, caller.Reader, key, source, ends)
		},
		func(ctx context.Context, admitted map[string]bool) (pointerWritten, error) {
			return s.applyPointer(ctx, caller, key, source, input, admitted)
		},
		preventedByRecipientChanged(),
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) applyPointer(ctx context.Context, caller core.ReasoningCaller, key, source string, input pointerInput, admitted map[string]bool) (pointerWritten, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return pointerWritten{}, err
	}
	defer tx.Rollback(ctx)
	if input.Kind == graphstore.TuplePreventedBy && (input.Action != core.PointerRetract || admitted != nil) {
		if err := core.LockReasoningOwners(ctx, tx, key, []string{input.To}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = core.NodeNotFound(key, source)
			}
			return pointerWritten{}, err
		}
	}
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		return pointerWritten{}, err
	}
	node, nodeEnd, err := findWrittenNode(ctx, tx, caller.Reader, key, source)
	if err != nil {
		return pointerWritten{}, err
	}
	to, toEnd, err := pointerEndWithAdmission(ctx, tx, caller.Reader, key, input.Kind, input.To, admitted)
	if err != nil {
		return pointerWritten{}, err
	}
	write := core.ReasoningPointer{Issue: key, Action: input.Action, Pointer: graphstore.Tuple{
		FromKind: refs.StoredKindOf(nodeEnd.Kind), FromID: nodeEnd.Id, Kind: input.Kind, ToKind: toEnd.Kind, ToID: toEnd.Id,
		At: at, Who: caller.Recorded, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	if input.Kind == graphstore.TupleTriggeredBy || input.Kind == graphstore.TupleConstrainedBy {
		write.FarEnds = []core.NamedEnd{{StoredEnd: toEnd, Address: input.To}}
	}
	answer := pointerWritten{Node: core.EndOf(node), Kind: input.Kind, Action: input.Action, To: core.EndOf(to)}
	if input.Action == core.PointerRetarget {
		from, fromEnd, err := pointerEndWithAdmission(ctx, tx, caller.Reader, key, input.Kind, *input.From, admitted)
		if err != nil {
			return pointerWritten{}, err
		}
		write.Pointer.ToKind, write.Pointer.ToID = fromEnd.Kind, fromEnd.Id
		write.ToKind, write.ToID = toEnd.Kind, toEnd.Id
		answered := core.EndOf(from)
		answer.From = &answered
	}
	if err := core.WriteReasoningPointer(ctx, tx, write); err != nil {
		refusal, _ := core.RefusalNamed(err, core.NamedEnd{StoredEnd: nodeEnd.Stored(), Address: node.Ref},
			core.NamedEnd{StoredEnd: toEnd, Address: to.Ref})
		return pointerWritten{}, refusal
	}
	if err := tx.Commit(ctx); err != nil {
		return pointerWritten{}, err
	}
	return answer, nil
}
