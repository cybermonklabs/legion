package issues

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
	if err := input.refusal(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	tx, unlocked, err := issuekit.Of(s.Server).BeginCheckedWrite(ctx, caller.Reader, key, input.checks())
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
	change := pointerChange{issue: key, node: r.PathValue("id"), input: input, reader: caller.Reader, recorded: caller.Recorded, unlocked: unlocked}
	node, nodeEnd, err := findWrittenNode(ctx, tx, change.reader, change.issue, change.node)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := change.write(ctx, tx, graphstore.Writing(ctx, tx), at, node, nodeEnd)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (input pointerInput) refusal() error {
	switch {
	case input.Kind == graphstore.TuplePartOf:
		return core.Errorf(apicode.PointerInput,
			"this route writes no part_of tuple: a part_of tuple is a node's place under its parent, which moves through its parent route")
	case !slices.Contains(pointerKinds, input.Kind):
		return core.Errorf(apicode.PointerInput, "kind %q is no pointer this route writes: one of %s", input.Kind, strings.Join(pointerKinds, ", "))
	case input.Action != issuekit.PointerAppend && input.Action != issuekit.PointerRetract && input.Action != issuekit.PointerRetarget:
		return core.Errorf(apicode.PointerInput,
			"action %q is none of %s, %s, %s", input.Action, issuekit.PointerAppend, issuekit.PointerRetract, issuekit.PointerRetarget)
	case issuekit.BlankText(input.To):
		return core.Errorf(apicode.PointerInput, "to is required: the address of the tuple's far end")
	case input.Action == issuekit.PointerRetarget && (input.From == nil || issuekit.BlankText(*input.From)):
		return core.Errorf(apicode.PointerInput, "a retarget names from, the far end the node's tuple is at now, beside to, the far end it moves to")
	case input.Action != issuekit.PointerRetarget && input.From != nil:
		return core.Errorf(apicode.PointerInput, "from goes with a retarget alone: an %s names its far end in to", input.Action)
	}
	return nil
}

func (input pointerInput) checks() []string {
	if input.Kind == graphstore.TuplePreventedBy && input.Action != issuekit.PointerRetract {
		return []string{input.To}
	}
	return nil
}

type pointerChange struct {
	issue, node      string
	input            pointerInput
	reader, recorded model.Actor
	unlocked         issuekit.UnlockedDocuments
}

func (change pointerChange) write(ctx context.Context, tx pgx.Tx, through graphstore.WriteFunc, at time.Time, node model.GraphNode, nodeEnd graphkit.StoredEnd) (pointerWritten, error) {
	input, key, reader := change.input, change.issue, change.reader
	if change.unlocked.Hold(input.To) {
		return pointerWritten{}, graphkit.NodeNotFound(key, input.To)
	}
	to, toEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, input.To)
	if err != nil {
		return pointerWritten{}, err
	}
	link, _ := graphstore.DeclaredLink(input.Kind)
	write := issuekit.ReasoningPointer{Issue: key, Action: input.Action, Pointer: graphstore.Tuple{
		FromKind: refs.StoredKindOf(nodeEnd.Kind), FromID: nodeEnd.Id, Kind: link, ToKind: toEnd.Kind, ToID: toEnd.Id,
		At: at, Who: change.recorded, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	if input.Kind == graphstore.TupleTriggeredBy || input.Kind == graphstore.TupleConstrainedBy {
		write.FarEnds = []issuekit.NamedEnd{{StoredEnd: toEnd, Address: input.To}}
	}
	answer := pointerWritten{Node: graphkit.EndOf(node), Kind: input.Kind, Action: input.Action, To: graphkit.EndOf(to)}
	if input.Action == issuekit.PointerRetarget {
		from, fromEnd, err := pointerEnd(ctx, tx, reader, key, input.Kind, *input.From)
		if err != nil {
			return pointerWritten{}, err
		}
		write.Pointer.ToKind, write.Pointer.ToID = fromEnd.Kind, fromEnd.Id
		write.ToKind, write.ToID = toEnd.Kind, toEnd.Id
		answered := graphkit.EndOf(from)
		answer.From = &answered
	}
	if err := issuekit.WriteReasoningPointer(ctx, tx, through, write); err != nil {
		refusal, _ := issuekit.RefusalNamed(err, issuekit.NamedEnd{StoredEnd: nodeEnd.Stored(), Address: node.Ref},
			issuekit.NamedEnd{StoredEnd: toEnd, Address: to.Ref})
		return pointerWritten{}, refusal
	}
	return answer, nil
}
