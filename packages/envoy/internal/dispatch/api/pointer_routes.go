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
	return pointerEndWithAdmission(ctx, q, who, key, kind, address, nil)
}

func pointerEndWithAdmission(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string, admitted map[string]bool) (model.GraphNode, storedEnd, error) {
	if kind == graphstore.TupleHasKind {
		node, err := lensKindNamed(ctx, q, who, address)
		return node, storedEnd{kind: graphstore.KindLensKind, id: node.ID}, err
	}
	decoded, id, ok := decodeNodeAddress(address)
	constraint := kind == graphstore.TupleConstrainedBy && decoded == graphstore.KindConstraint
	if ok && (kind == graphstore.TuplePreventedBy || constraint) {
		node, found, err := readPointerEnd(ctx, q, who, decoded, id, admitted)
		if err != nil {
			return model.GraphNode{}, storedEnd{}, err
		}
		if !found || (constraint && node.IssueKey != nil && *node.IssueKey != key) {
			return model.GraphNode{}, storedEnd{}, nodeNotFound(key, address)
		}
		return node, farEndOf(node, address), nil
	}
	return findEndUnderIssue(ctx, q, who, key, address)
}

func readPointerEnd(ctx context.Context, q store.Queryer, who model.Actor, kind, id string, admitted map[string]bool) (model.GraphNode, bool, error) {
	if kind != graphstore.KindMessage || admitted == nil {
		return nodeOf(ctx, q, who, "", kind, id)
	}
	read, err := refs.PrepareNode(ctx, q, who, kind, id, true)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	for _, recipient := range read.Recipients() {
		if _, answered := admitted[recipient]; !answered {
			return model.GraphNode{}, false, errStaleResolution
		}
	}
	node := read.Complete(admitted)
	return node.Node, node.Found, nil
}

func (s *server) preparePreventedByEnds(ctx context.Context, who model.Actor, key, source string, addresses []string) (map[string]bool, error) {
	lastMessage := -1
	for index, address := range slices.Backward(addresses) {
		kind, _, ok := decodeNodeAddress(address)
		if ok && kind == graphstore.KindMessage {
			lastMessage = index
			break
		}
	}
	if lastMessage < 0 {
		return nil, nil
	}
	pool := s.deps.Store.Pool
	if _, _, err := findWrittenNode(ctx, pool, who, key, source); err != nil {
		return nil, err
	}
	admitted := make(map[string]bool)
	conversations := refs.ConversationsOf(ctx)
	for _, address := range addresses[:lastMessage+1] {
		kind, id, _ := decodeNodeAddress(address)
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
	return errorf(apicode.RouteChanged, "the message recipient changed while the write was being checked; send the write again")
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
	ctx, key, source := r.Context(), r.PathValue("key"), r.PathValue("id")
	var ends []string
	if input.Kind == graphstore.TuplePreventedBy {
		ends = []string{input.To}
		if input.From != nil {
			ends = append(ends, *input.From)
		}
	}
	answer, err := resolveThenLock(ctx,
		func(ctx context.Context) (map[string]bool, error) {
			return s.preparePreventedByEnds(ctx, caller.reader, key, source, ends)
		},
		func(ctx context.Context, admitted map[string]bool) (pointerWritten, error) {
			return s.applyPointer(ctx, caller, key, source, input, admitted)
		},
		preventedByRecipientChanged(),
	)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) applyPointer(ctx context.Context, caller reasoningCaller, key, source string, input pointerInput, admitted map[string]bool) (pointerWritten, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return pointerWritten{}, err
	}
	defer tx.Rollback(ctx)
	if input.Kind == graphstore.TuplePreventedBy && (input.Action != pointerRetract || admitted != nil) {
		if err := lockReasoningOwners(ctx, tx, key, []string{input.To}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = nodeNotFound(key, source)
			}
			return pointerWritten{}, err
		}
	}
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return pointerWritten{}, err
	}
	node, nodeEnd, err := findWrittenNode(ctx, tx, caller.reader, key, source)
	if err != nil {
		return pointerWritten{}, err
	}
	to, toEnd, err := pointerEndWithAdmission(ctx, tx, caller.reader, key, input.Kind, input.To, admitted)
	if err != nil {
		return pointerWritten{}, err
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
		from, fromEnd, err := pointerEndWithAdmission(ctx, tx, caller.reader, key, input.Kind, *input.From, admitted)
		if err != nil {
			return pointerWritten{}, err
		}
		write.pointer.ToKind, write.pointer.ToID = fromEnd.kind, fromEnd.id
		write.toKind, write.toID = toEnd.kind, toEnd.id
		answered := endOf(from)
		answer.From = &answered
	}
	if err := writeReasoningPointer(ctx, tx, write); err != nil {
		refusal, _ := refusalNamed(err, namedEnd{storedEnd: nodeEnd.stored(), address: node.Ref},
			namedEnd{storedEnd: toEnd, address: to.Ref})
		return pointerWritten{}, refusal
	}
	if err := tx.Commit(ctx); err != nil {
		return pointerWritten{}, err
	}
	return answer, nil
}
