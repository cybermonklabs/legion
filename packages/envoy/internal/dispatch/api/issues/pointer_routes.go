package issues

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

func (pointer *pointerWritten) nodes() (live, gone []string) {
	if pointer.From == nil {
		return []string{pointer.Node.Address, pointer.To.Address}, nil
	}
	return []string{pointer.Node.Address, pointer.To.Address, pointer.From.Address}, nil
}

var withholdsStoredPointer = core.WithholdsStoredGraphNodes((*pointerWritten).nodes)

func pointerEnd(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, core.StoredEnd, error) {
	if kind == graphstore.TupleHasKind {
		node, err := core.LensKindNamed(ctx, q, who, address)
		return node, core.StoredEnd{Kind: graphstore.KindLensKind, Id: node.ID}, err
	}
	decoded, id, ok := core.DecodeNodeAddress(address)
	constraint := kind == graphstore.TupleConstrainedBy && decoded == graphstore.KindConstraint
	if ok && (kind == graphstore.TuplePreventedBy || constraint) {
		node, found, err := core.NodeOf(ctx, q, who, "", decoded, id)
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

func (s *Server) writePointer(w http.ResponseWriter, r *http.Request) {
	var input pointerInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writePointerFrom(w, r, input)
}

func (s *Server) writePointerFrom(w http.ResponseWriter, r *http.Request, input pointerInput) {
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
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.Reader
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var unlocked core.UnlockedDocuments
	if input.Kind == graphstore.TuplePreventedBy && input.Action != core.PointerRetract {
		if unlocked, err = core.LockReasoningOwners(ctx, tx, reader, key, []string{input.To}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = core.NodeNotFound(key, r.PathValue("id"))
			}
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	node, nodeEnd, err := findWrittenNode(ctx, tx, reader, key, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if unlocked.Hold(input.To) {
		s.WriteHandlerError(w, r, core.NodeNotFound(key, input.To))
		return
	}
	to, toEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, input.To)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
		from, fromEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, *input.From)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		write.Pointer.ToKind, write.Pointer.ToID = fromEnd.Kind, fromEnd.Id
		write.ToKind, write.ToID = toEnd.Kind, toEnd.Id
		answered := core.EndOf(from)
		answer.From = &answered
	}
	if err := core.WriteReasoningPointer(ctx, tx, write); err != nil {
		refusal, _ := core.RefusalNamed(err, core.NamedEnd{StoredEnd: nodeEnd.Stored(), Address: node.Ref},
			core.NamedEnd{StoredEnd: toEnd, Address: to.Ref})
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
