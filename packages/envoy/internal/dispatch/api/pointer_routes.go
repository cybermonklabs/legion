package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

type reasoningEnd struct {
	Address    string `json:"address"`
	Kind       string `json:"kind"`
	State      string `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string `json:"visibility" enum:"project,author"`
}

func endOf(node model.GraphNode) reasoningEnd {
	return reasoningEnd{Address: node.Ref, Kind: node.Kind, State: node.State, Visibility: node.Visibility}
}

type pointerWritten struct {
	Node   reasoningEnd  `json:"node"`
	Kind   string        `json:"kind"`
	Action string        `json:"action" enum:"append,retract,retarget"`
	To     reasoningEnd  `json:"to"`
	From   *reasoningEnd `json:"from"`
}

func pointerEnd(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, storedEnd, error) {
	if kind == graphstore.TupleHasKind {
		node, err := lensKindNamed(ctx, q, who, address)
		return node, storedEnd{kind: graphstore.KindLensKind, id: node.ID}, err
	}
	decoded, id, ok := decodeNodeAddress(address)
	constraint := kind == graphstore.TupleConstrainedBy && decoded == graphstore.KindConstraint
	if ok && (kind == graphstore.TuplePreventedBy || constraint) {
		unseen, err := farEndUnseen(ctx, q, decoded, id)
		if err != nil {
			return model.GraphNode{}, storedEnd{}, err
		}
		if unseen {
			return model.GraphNode{}, storedEnd{}, nodeNotFound(key, address)
		}
		node, found, err := nodeOf(ctx, q, who, "", decoded, id)
		if err != nil {
			return model.GraphNode{}, storedEnd{}, err
		}
		if !found || !nodeSeenBy(ctx, node) || (constraint && node.IssueKey != nil && *node.IssueKey != key) {
			return model.GraphNode{}, storedEnd{}, nodeNotFound(key, address)
		}
		return node, farEndOf(node, address), nil
	}
	return findEndUnderIssue(ctx, q, who, key, address)
}

// ARTIFACT_DELETED (refuseDeletedStandingDocument). A far end is no node the write writes on, so
func (s *server) writePointer(w http.ResponseWriter, r *http.Request) {
	var input pointerInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	caller, ok := s.reasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	switch {
	case input.Kind == graphstore.TuplePartOf:
		writeError(w, r, apicode.PointerInput,
			"this route writes no part_of tuple: a part_of tuple is a node's place under its parent, which moves through its parent route")
		return
	case !slices.Contains(pointerKinds, input.Kind):
		writeError(w, r, apicode.PointerInput, fmt.Sprintf(
			"kind %q is no pointer this route writes: one of %s", input.Kind, strings.Join(pointerKinds, ", ")))
		return
	case input.Action != pointerAppend && input.Action != pointerRetract && input.Action != pointerRetarget:
		writeError(w, r, apicode.PointerInput, fmt.Sprintf(
			"action %q is none of %s, %s, %s", input.Action, pointerAppend, pointerRetract, pointerRetarget))
		return
	case blankText(input.To):
		writeError(w, r, apicode.PointerInput, "to is required: the address of the tuple's far end")
		return
	case input.Action == pointerRetarget && (input.From == nil || blankText(*input.From)):
		writeError(w, r, apicode.PointerInput, "a retarget names from, the far end the node's tuple is at now, beside to, the far end it moves to")
		return
	case input.Action != pointerRetarget && input.From != nil:
		writeError(w, r, apicode.PointerInput, "from goes with a retarget alone: an "+input.Action+" names its far end in to")
		return
	}
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.reader()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(caller.recorded)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The owner locks come before the first read of a node, where the store's lock order
	// (api/inbox_read.go's markInboxReadThreads) puts them. An append and a retarget assert a
	// prevented_by at to, and take the issue's lock and the lock of to's document in one sorted
	// call (lockReasoningOwners); a retraction asserts nothing, and it and a write of any other kind
	// take the issue's alone, which reads no row, so an issue nobody holds is still
	// findWrittenNode's 404.
	if input.Kind == graphstore.TuplePreventedBy && input.Action != pointerRetract {
		if err := lockReasoningOwners(ctx, tx, key, []string{input.To}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	at, err := transactionNow(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	node, nodeEnd, err := findWrittenNode(ctx, tx, reader, key, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	to, toEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, input.To)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	write := reasoningPointer{issue: key, action: input.Action, pointer: graphstore.Tuple{
		FromKind: refs.StoredKindOf(nodeEnd.kind), FromID: nodeEnd.id, Kind: input.Kind, ToKind: toEnd.kind, ToID: toEnd.id,
		At: at, Who: caller.recorded, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	if input.Kind == graphstore.TupleTriggeredBy || input.Kind == graphstore.TupleConstrainedBy {
		write.farEnds = []namedEnd{{storedEnd: toEnd, address: input.To}}
	}
	answer := pointerWritten{Node: endOf(node), Kind: input.Kind, Action: input.Action, To: endOf(to)}
	if input.Action == pointerRetarget {
		from, fromEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, *input.From)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		write.pointer.ToKind, write.pointer.ToID = fromEnd.kind, fromEnd.id
		write.toKind, write.toID = toEnd.kind, toEnd.id
		answered := endOf(from)
		answer.From = &answered
	}
	if err := writeReasoningPointer(ctx, tx, write); err != nil {
		refusal, _ := refusalNamed(err, namedEnd{storedEnd: nodeEnd.stored(), address: node.Ref},
			namedEnd{storedEnd: toEnd, address: to.Ref})
		s.writeHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
