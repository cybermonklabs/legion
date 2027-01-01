package issues

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type nodeStateWrite struct {
	issue   string
	target  stateTarget
	state   string
	who     model.Actor
	at      time.Time
	allowed func(stored graphstore.Node) error
}

var errNodeNotHeld = errors.New("the store holds no row of the node")

// ARTIFACT_DELETED (refuseDeletedStandingDocument), read under the issue's owner lock once the
func writeNodeState(ctx context.Context, tx pgx.Tx, write nodeStateWrite) (graphstore.Node, string, error) {
	if _, err := issuekit.LockIssueOwner(ctx, tx, write.issue); err != nil {
		return graphstore.Node{}, "", err
	}
	node, held, err := graphstore.ReadAnyNode(ctx, tx, write.target.end.Kind, write.target.end.Id)
	switch {
	case err != nil:
		return graphstore.Node{}, "", err
	case !held:
		return graphstore.Node{}, "", errNodeNotHeld
	}
	if gone, err := issuekit.StoredGone(ctx, tx, write.target.end); err != nil {
		return graphstore.Node{}, "", err
	} else if gone {
		return graphstore.Node{}, "", graphkit.NodeGone(write.target.kind, write.target.address)
	}
	if err := issuekit.RefuseDeletedStandingDocument(ctx, tx, write.target.end); err != nil {
		return graphstore.Node{}, "", err
	}
	if err := write.allowed(node); err != nil {
		return graphstore.Node{}, "", err
	}
	previous := node.State
	if previous == write.state {
		return node, previous, nil
	}
	moved, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, write.state, write.at, write.who)
	if err != nil {
		return graphstore.Node{}, "", err
	}
	return moved[0], previous, nil
}
