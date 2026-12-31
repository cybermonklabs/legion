package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var storedGoneNodeVisibleQuery = sync.OnceValue(func() string {
	return `select exists (select 1 from graph_nodes held where held.kind = $1 and held.id = $2 and ` +
		refs.VisibleGoneRow("held", "$3") + `)`
})

// WithholdsStoredGraphNodes is the WithholdsStoredSuccess of a route whose success names nodes of
// the graph. nodes reads their addresses off a kept success: live, the nodes the answer names as
// they stood, and gone, the nodes the write itself took to gone. A repeat gives its caller no more
// than a fresh read would, so the kept success is withheld where a fresh read for the caller
// answers any live node as missing or refuses it: a block of a document whose block index is owed
// is read as OwedBlock reads it, and is missing where that version does not state it; a lens kind
// is read as LensKindNamed reads it; every other node is read through refs.Nodes, recorded results
// among them, and is missing where it is hidden from the caller, gone, stale or no node at all. The
// kept success is withheld too where a gone node is no node or its visibility does not admit the
// caller's author. An address that does not decode is the server's own fault, and an error.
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
	ctx := refs.WithResultNodes(asof.WithoutCut(r.Context()))
	reader, err := s.GraphReader(ctx, caller)
	if err != nil {
		return false, err
	}
	reader = reader.Reader()
	indexed := make([]refs.Target, 0, len(live))
	for _, address := range live {
		target, err := storedGraphTarget(address)
		if err != nil {
			return false, err
		}
		readable, read, err := s.storedGraphNodeReadable(ctx, reader, address, target)
		if err != nil {
			return false, err
		}
		if !read {
			indexed = append(indexed, target)
		} else if !readable {
			return true, nil
		}
	}
	if len(indexed) > 0 {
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

func (s *Server) storedGraphNodeReadable(ctx context.Context, reader model.Actor, address string, target refs.Target) (readable, read bool, err error) {
	var refused *apicode.Refused
	switch target.Kind {
	case graphstore.KindLensKind:
		_, err = LensKindNamed(ctx, s.Deps.Store.Pool, reader, target.ID)
		if errors.As(err, &refused) {
			return false, true, nil
		}
		return err == nil, true, err
	case refs.BlockNodeKind:
		if ref, parsed := text.ParseRef(address, text.Origins{}); parsed && ref.Pin != 0 {
			return false, false, nil
		}
		_, readable, read, err = OwedBlock(ctx, s.Deps.Store.Pool, reader, "", target.ID)
		if errors.As(err, &refused) && refused.Code == apicode.BlockIndexOwed {
			return false, true, nil
		}
		return readable, read, err
	}
	return false, false, nil
}

func storedGraphTarget(address string) (refs.Target, error) {
	kind, id, valid := DecodeNodeAddress(address)
	if !valid {
		return refs.Target{}, fmt.Errorf("a kept graph answer names %q, which is no node's address", address)
	}
	return refs.Target{Kind: kind, ID: id}, nil
}
