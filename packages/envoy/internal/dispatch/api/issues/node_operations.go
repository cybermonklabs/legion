package issues

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type operationsCaller struct {
	proving, reader, stating, pointing model.Actor
	unlocked                           issuekit.UnlockedDocuments
}

func (s *Server) operationsCallerOf(w http.ResponseWriter, r *http.Request, proving, writer model.Actor, input requestkit.NodeOperationsInput) (caller operationsCaller, checks []string, ok bool) {
	caller = operationsCaller{proving: proving, stating: writer, pointing: writer}
	if !slices.ContainsFunc(input.Ops, conversationnodes.NodeOperation.NamesAnyKind) {
		return caller, nil, true
	}
	reader, err := s.GraphReader(r.Context(), proving)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return operationsCaller{}, nil, false
	}
	caller.reader = reader.Reader()
	points := false
	for _, op := range input.Ops {
		if op.Op == conversationnodes.OpPointers {
			points, checks = true, append(checks, pointerInputOf(op).checks()...)
		}
	}
	if points && proving.Credential.Holds(model.ScopePerson) {
		if caller.pointing, ok = s.RequireActor(w, r, input.Actor); !ok {
			return operationsCaller{}, nil, false
		}
	}
	return caller, checks, true
}

func (s *Server) findOperationNode(issue string, caller operationsCaller) conversationnodes.FindNode {
	return func(ctx context.Context, tx pgx.Tx, op conversationnodes.NodeOperation) (conversationnodes.FoundNode, error) {
		if op.Op == conversationnodes.OpPointers {
			return findPointerNode(ctx, tx, pointerChange{
				issue: issue, node: op.Node, input: pointerInputOf(op), reader: caller.reader, recorded: caller.pointing, unlocked: caller.unlocked,
			})
		}
		rule := moveRule(op.State)
		if op.State == graphstore.StateSettled {
			rule = settleRule()
		}
		return s.findStateNode(ctx, tx, nodeStateChange{
			issue: issue, node: op.Node, asked: op.State, proving: caller.proving, reader: caller.reader, writer: caller.stating, rule: rule,
		})
	}
}

func (s *Server) findStateNode(ctx context.Context, tx pgx.Tx, change nodeStateChange) (conversationnodes.FoundNode, error) {
	if err := graphstore.CheckAttributeValue(graphstore.AttributeState, change.asked); err != nil {
		return conversationnodes.FoundNode{}, err
	}
	target, held, err := findStateTarget(ctx, tx, change)
	if err != nil {
		return conversationnodes.FoundNode{}, err
	}
	return conversationnodes.FoundNode{
		Kind: target.end.Kind, ID: target.end.Id, Address: target.address,
		Write: func(ctx context.Context, through graphstore.WriteFunc, at time.Time) error {
			_, _, err := s.changeNodeState(ctx, tx, through, at, change, target, held)
			return err
		},
	}, nil
}

func findPointerNode(ctx context.Context, tx pgx.Tx, change pointerChange) (conversationnodes.FoundNode, error) {
	if err := change.input.refusal(); err != nil {
		return conversationnodes.FoundNode{}, err
	}
	node, end, err := findWrittenNode(ctx, tx, change.reader, change.issue, change.node)
	if err != nil {
		return conversationnodes.FoundNode{}, err
	}
	stored := end.Stored()
	return conversationnodes.FoundNode{
		Kind: stored.Kind, ID: stored.Id, Address: cmp.Or(node.Ref, change.node),
		Write: func(ctx context.Context, through graphstore.WriteFunc, at time.Time) error {
			_, err := change.write(ctx, tx, through, at, node, end)
			return err
		},
	}, nil
}

func pointerInputOf(op conversationnodes.NodeOperation) pointerInput {
	return pointerInput{Kind: op.Kind, Action: op.Action, To: op.To, From: op.From}
}

var withholdsStoredNodeOperations = graphkit.WithholdsStoredGraphNodes(nodesOfOperations)

func nodesOfOperations(written *core.NodeOperationsWritten) (live, gone []string) {
	for _, node := range written.Nodes {
		switch _, _, ofConversation := conversationnodes.NamedNode("", node.Address); {
		case ofConversation:
		case node.State == graphstore.StateGone:
			gone = append(gone, node.Address)
		default:
			live = append(live, node.Address)
		}
	}
	return live, gone
}
