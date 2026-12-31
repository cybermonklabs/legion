package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var storedGraphRowVisibleQuery = sync.OnceValue(func() string {
	return `select exists (
		select 1 from graph_nodes held
		where held.kind = $1 and held.id = $2
		  and (` + refs.VisibleRow("held", "$3") + ` or ` + refs.VisibleGoneRow("held", "$3") + `)
	)`
})

var storedGraphNodeVisibleQuery = sync.OnceValue(func() string {
	return storedGraphRowVisibleQuery() + ` or (
		select coalesce(` + refs.VisibleNode("target.kind", "target.id", "$3") + `, false)
		from (select $1::text as kind, $2::text as id) target
	)`
})

var storedGraphRowKinds = []string{
	graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk, graphstore.KindConstraint, graphstore.KindLensKind,
}

// AuthorizeStoredGraphNodes is the AuthorizeStoredSuccess of a route whose success names nodes of
// the graph, whose addresses nodes reads off a kept success. A repeat gives its caller no more than
// a fresh read would: each node is read for the caller of the repeat, one statement for each, and
// a node the caller may not read now answers the repeat ANSWER_NOT_KEPT at the route's success
// status, naming no node, so the caller neither sees it nor writes again. A lens, a finding, a
// risk, a constraint or a lens kind the store holds no row of answers the same. A gone node counts
// as read where its visibility admits the caller, so the repeat of a write that took it to gone
// keeps its answer.
func AuthorizeStoredGraphNodes[T any](nodes func(*T) []string) func(*Server, http.ResponseWriter, *http.Request, []byte) bool {
	return func(s *Server, w http.ResponseWriter, r *http.Request, stored []byte) bool {
		var answer T
		if err := json.Unmarshal(stored, &answer); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the nodes a kept graph answer names: %w", err))
			return false
		}
		readable, err := s.readsStoredGraphNodes(r, nodes(&answer))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		if !readable {
			route, _ := MountedRoute(r.Context())
			w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
			writeErrorAt(w, r, apicode.AnswerNotKept, route.Shape.Status, fmt.Sprintf(
				"Dispatch ran this request and answered %d, but that answer is not replayed, since it names a node of the graph that the caller may not read now: what the request wrote stands, and it is not run again",
				route.Shape.Status))
		}
		return readable
	}
}

func (s *Server) readsStoredGraphNodes(r *http.Request, addresses []string) (bool, error) {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return false, ErrNoAdmittedCaller
	}
	ctx, who := asof.WithoutCut(r.Context()), refs.VisibilityArg(caller)
	read := make(map[refs.Target]bool, len(addresses))
	for _, address := range addresses {
		kind, id, valid := DecodeNodeAddress(address)
		if !valid {
			return false, nil
		}
		target := refs.Target{Kind: refs.StoredKindOf(kind), ID: id}
		if read[target] {
			continue
		}
		query := storedGraphNodeVisibleQuery()
		if slices.Contains(storedGraphRowKinds, kind) {
			query = storedGraphRowVisibleQuery()
		}
		var readable bool
		if err := s.Deps.Store.Pool.QueryRow(ctx, query, target.Kind, target.ID, who).Scan(&readable); err != nil {
			return false, fmt.Errorf("read whether the caller of a repeat reads a node its kept answer names: %w", err)
		}
		if !readable {
			return false, nil
		}
		read[target] = true
	}
	return true, nil
}
