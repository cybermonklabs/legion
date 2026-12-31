package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var storedGoneNodeVisibleQuery = sync.OnceValue(func() string {
	return `select exists (select 1 from graph_nodes held where held.kind = $1 and held.id = $2 and ` +
		refs.VisibleGoneRow("held", "$3") + `)`
})

// WithholdsStoredGraphNodes is the WithholdsStoredSuccess of a route whose success names nodes of
// the graph. nodes reads their addresses off a kept success: live, the nodes the answer names as
// they stood, and gone, the nodes the write itself took to gone. A repeat gives its caller no more
// than a fresh read would, so the kept success is withheld from a caller to whom a fresh read
// (refs.Nodes, one read for each kind) answers any live node as missing, whether it is hidden from
// that caller, gone or stale, and from a caller whose author a gone node's visibility does not
// admit. An address that names no node is the server's own fault, and an error.
func WithholdsStoredGraphNodes[T any](nodes func(*T) (live, gone []string)) func(*Server, *http.Request, []byte) (bool, error) {
	return func(s *Server, r *http.Request, stored []byte) (bool, error) {
		var answer T
		if err := json.Unmarshal(stored, &answer); err != nil {
			return false, fmt.Errorf("read the nodes a kept graph answer names: %w", err)
		}
		live, gone := nodes(&answer)
		return s.storedGraphNodesUnread(r, live, gone)
	}
}

func (s *Server) storedGraphNodesUnread(r *http.Request, live, gone []string) (bool, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return false, ErrNoAdmittedCaller
	}
	ctx := asof.WithoutCut(r.Context())
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return false, err
	}
	reader = reader.Reader()
	targets := make([]refs.Target, len(live))
	for index, address := range live {
		if targets[index], err = storedGraphTarget(address); err != nil {
			return false, err
		}
	}
	if len(targets) > 0 {
		read, err := refs.Nodes(ctx, s.Deps.Store.Pool, reader, targets)
		if err != nil {
			return false, fmt.Errorf("read the nodes a kept graph answer names for the caller of its repeat: %w", err)
		}
		for _, target := range targets {
			if _, found := read[target]; !found {
				return true, nil
			}
		}
	}
	who := refs.VisibilityArg(reader)
	for _, address := range gone {
		target, err := storedGraphTarget(address)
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

func storedGraphTarget(address string) (refs.Target, error) {
	kind, id, valid := DecodeNodeAddress(address)
	if !valid {
		return refs.Target{}, fmt.Errorf("a kept graph answer names %q, which is no node's address", address)
	}
	return refs.Target{Kind: kind, ID: id}, nil
}
