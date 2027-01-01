package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	Node   graphkit.ReasoningEnd  `json:"node"`
	Kind   string                 `json:"kind"`
	Action string                 `json:"action" enum:"append,retract,retarget"`
	To     graphkit.ReasoningEnd  `json:"to"`
	From   *graphkit.ReasoningEnd `json:"from"`
}

func (pointer *pointerWritten) nodes() (live, gone []string) {
	if pointer.From == nil {
		return []string{pointer.Node.Address, pointer.To.Address}, nil
	}
	return []string{pointer.Node.Address, pointer.To.Address, pointer.From.Address}, nil
}

var withholdsStoredPointer = graphkit.WithholdsStoredGraphNodes((*pointerWritten).nodes)

func pointerEnd(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, graphkit.StoredEnd, error) {
	if kind == graphstore.TupleHasKind {
		node, err := issuekit.LensKindNamed(ctx, q, who, address)
		return node, graphkit.StoredEnd{Kind: graphstore.KindLensKind, Id: node.ID}, err
	}
	decoded, id, ok := graphkit.DecodeNodeAddress(address)
	constraint := kind == graphstore.TupleConstrainedBy && decoded == graphstore.KindConstraint
	if ok && (kind == graphstore.TuplePreventedBy || constraint) {
		node, found, err := graphkit.NodeOf(ctx, q, who, "", decoded, id)
		if err != nil {
			return model.GraphNode{}, graphkit.StoredEnd{}, err
		}
		if !found || (constraint && node.IssueKey != nil && *node.IssueKey != key) {
			return model.GraphNode{}, graphkit.StoredEnd{}, graphkit.NodeNotFound(key, address)
		}
		return node, graphkit.FarEndOf(node, address), nil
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
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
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
	case input.Action != issuekit.PointerAppend && input.Action != issuekit.PointerRetract && input.Action != issuekit.PointerRetarget:
		core.WriteError(w, r, apicode.PointerInput, fmt.Sprintf(
			"action %q is none of %s, %s, %s", input.Action, issuekit.PointerAppend, issuekit.PointerRetract, issuekit.PointerRetarget))
		return
	case issuekit.BlankText(input.To):
		core.WriteError(w, r, apicode.PointerInput, "to is required: the address of the tuple's far end")
		return
	case input.Action == issuekit.PointerRetarget && (input.From == nil || issuekit.BlankText(*input.From)):
		core.WriteError(w, r, apicode.PointerInput, "a retarget names from, the far end the node's tuple is at now, beside to, the far end it moves to")
		return
	case input.Action != issuekit.PointerRetarget && input.From != nil:
		core.WriteError(w, r, apicode.PointerInput, "from goes with a retarget alone: an "+input.Action+" names its far end in to")
		return
	}
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.Reader
	var checks []string
	if input.Kind == graphstore.TuplePreventedBy && input.Action != issuekit.PointerRetract {
		checks = append(checks, input.To)
	}
	tx, unlocked, err := issuekit.Of(s.Server).BeginCheckedWrite(ctx, reader, key, checks)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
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
		s.WriteHandlerError(w, r, graphkit.NodeNotFound(key, input.To))
		return
	}
	to, toEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, input.To)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	write := issuekit.ReasoningPointer{Issue: key, Action: input.Action, Pointer: graphstore.Tuple{
		FromKind: refs.StoredKindOf(nodeEnd.Kind), FromID: nodeEnd.Id, Kind: input.Kind, ToKind: toEnd.Kind, ToID: toEnd.Id,
		At: at, Who: caller.Recorded, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	if input.Kind == graphstore.TupleTriggeredBy || input.Kind == graphstore.TupleConstrainedBy {
		write.FarEnds = []issuekit.NamedEnd{{StoredEnd: toEnd, Address: input.To}}
	}
	answer := pointerWritten{Node: graphkit.EndOf(node), Kind: input.Kind, Action: input.Action, To: graphkit.EndOf(to)}
	if input.Action == issuekit.PointerRetarget {
		from, fromEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, *input.From)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		write.Pointer.ToKind, write.Pointer.ToID = fromEnd.Kind, fromEnd.Id
		write.ToKind, write.ToID = toEnd.Kind, toEnd.Id
		answered := graphkit.EndOf(from)
		answer.From = &answered
	}
	if err := issuekit.WriteReasoningPointer(ctx, tx, write); err != nil {
		refusal, _ := issuekit.RefusalNamed(err, issuekit.NamedEnd{StoredEnd: nodeEnd.Stored(), Address: node.Ref},
			issuekit.NamedEnd{StoredEnd: toEnd, Address: to.Ref})
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
