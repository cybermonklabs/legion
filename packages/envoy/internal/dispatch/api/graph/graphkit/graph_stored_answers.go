package graphkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var storedGoneNodeVisibleQuery = sync.OnceValue(func() string {
	return `select exists (select 1 from graph_nodes held where held.kind = $1 and held.id = $2 and ` +
		refs.VisibleGoneRow("held", "$3") + `)`
})

// WithholdsStoredGraphNodes is the WithholdsStoredSuccess of a route whose success names nodes of
// the graph. nodes reads their addresses off a kept success: live, the nodes the answer names as
// they stood, and gone, the nodes the write itself took to gone. A repeat gives its caller no more
// than a fresh read would, so the kept success is withheld where a live node does not read for the
// caller. A live node without a pin reads as NodeOf reads it with no issue key, which is how the
// fresh lens read reads every node but a document: a block of a document that owes its block index
// through OwedBlock (SplitOwedBlocks), and every other node through refs.Node. A pinned block reads
// through refs.Node too, and the refs.Node reads are one refs.Nodes call. The kept success is
// withheld too where a gone node is no node or its visibility does not admit the caller's author.
// An address that does not decode is the server's own fault, and an error.
func WithholdsStoredGraphNodes[T any](nodes func(*T) (live, gone []string)) func(*core.Server, *http.Request, []byte) (bool, error) {
	return func(s *core.Server, r *http.Request, stored []byte) (bool, error) {
		var answer T
		if err := json.Unmarshal(stored, &answer); err != nil {
			return false, fmt.Errorf("read the nodes a kept graph answer names: %w", err)
		}
		caller, _, ok := core.AdmittedCallerOf(r)
		if !ok {
			return false, core.ErrNoAdmittedCaller
		}
		live, gone := nodes(&answer)
		return Of(s).StoredGraphNodesUnread(r.Context(), caller, live, gone)
	}
}

// StoredGraphNodesUnread is whether caller may not read now a node that a kept success names, as
// WithholdsStoredGraphNodes says of live and gone.
func (s *Server) StoredGraphNodesUnread(ctx context.Context, caller model.Actor, live, gone []string) (bool, error) {
	ctx = refs.WithResultNodes(asof.WithoutCut(ctx))
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return false, err
	}
	reader = reader.Reader()
	targets := make([]refs.Target, 0, len(live))
	var pinned []refs.Target
	for _, address := range live {
		target, pin, err := storedGraphTarget(address)
		if err != nil {
			return false, err
		}
		if pin {
			pinned = append(pinned, target)
		} else {
			targets = append(targets, target)
		}
	}
	indexed, unread, err := SplitOwedBlocks(ctx, s.Deps.Store.Pool, reader, targets)
	if err != nil {
		return false, fmt.Errorf("read the owed blocks a kept graph answer names for the caller of its repeat: %w", err)
	}
	if len(unread) > 0 {
		return true, nil
	}
	if indexed = append(indexed, pinned...); len(indexed) > 0 {
		read, err := refs.Nodes(ctx, s.Deps.Store.Pool, reader, indexed)
		if err != nil {
			return false, fmt.Errorf("read the nodes a kept graph answer names for the caller of its repeat: %w", err)
		}
		for _, target := range indexed {
			if _, found := read[target]; !found {
				return true, nil
			}
		}
	}
	who := refs.VisibilityArg(reader)
	for _, address := range gone {
		target, _, err := storedGraphTarget(address)
		if err != nil {
			return false, err
		}
		var visible bool
		if err := s.Deps.Store.Pool.QueryRow(ctx, storedGoneNodeVisibleQuery(), refs.StoredKindOf(target.Kind), target.ID, who).Scan(&visible); err != nil {
			return false, fmt.Errorf("read whether the caller of a repeat may see the node its write took to gone: %w", err)
		}
		if !visible {
			return true, nil
		}
	}
	return false, nil
}

func storedGraphTarget(address string) (target refs.Target, pinned bool, err error) {
	target, pinned, valid := decodeNodeRef(address)
	if !valid {
		return refs.Target{}, false, fmt.Errorf("a kept graph answer names %q, which is no node's address", address)
	}
	return target, pinned, nil
}
