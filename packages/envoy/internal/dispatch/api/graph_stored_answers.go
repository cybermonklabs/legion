package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"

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

var storedGraphProjectionVisibleQuery = sync.OnceValue(func() string {
	return storedGraphRowVisibleQuery() + ` or (
		select coalesce(` + refs.VisibleNode("target.kind", "target.id", "$3") + `, false)
		from (select $1::text as kind, $2::text as id) target
	)`
})

func (s *server) authorizeStoredLensInvocation(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer lensInvoked
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	addresses := make([]string, 0, 4+2*len(answer.Findings))
	addresses = append(addresses, answer.Address, refs.StoreRef(graphstore.KindLensKind, answer.Kind), answer.On)
	if answer.TriggeredBy != nil {
		addresses = append(addresses, *answer.TriggeredBy)
	}
	for _, finding := range answer.Findings {
		addresses = append(addresses, finding.Address, finding.Lens)
	}
	return s.authorizeStoredGraphAddresses(w, r, status, addresses)
}

func (s *server) authorizeStoredLensFinding(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer lensFinding
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return s.authorizeStoredGraphAddresses(w, r, status, []string{answer.Address, answer.Lens})
}

func (s *server) authorizeStoredRiskWrite(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer riskWritten
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	addresses := make([]string, 0, 2+len(answer.PreventedBy))
	addresses = append(addresses, answer.Address, answer.Lens)
	addresses = append(addresses, answer.PreventedBy...)
	return s.authorizeStoredGraphAddresses(w, r, status, addresses)
}

func (s *server) authorizeStoredConstraintWrite(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer constraintRead
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return s.authorizeStoredGraphAddresses(w, r, status, []string{answer.Address})
}

func (s *server) authorizeStoredPointerWrite(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer pointerWritten
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	addresses := []string{answer.Node.Address, answer.To.Address}
	if answer.From != nil {
		addresses = append(addresses, answer.From.Address)
	}
	return s.authorizeStoredGraphAddresses(w, r, status, addresses)
}

func (s *server) authorizeStoredNodeStateWrite(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer nodeStateWritten
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return s.authorizeStoredGraphAddresses(w, r, status, []string{answer.Node.Address})
}

func (s *server) authorizeStoredPremortemConvert(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return true
	}
	var answer PremortemReport
	if err := json.Unmarshal(body, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	addresses := []string{answer.Document.Address, refs.StoreRef(graphstore.KindLensKind, answer.Lens.Kind), answer.Lens.On}
	if answer.Document.MovedTo != nil {
		addresses = append(addresses, *answer.Document.MovedTo)
	}
	if answer.Lens.Address != nil {
		addresses = append(addresses, *answer.Lens.Address)
	}
	for _, risk := range answer.Risks {
		if risk.Address != nil {
			addresses = append(addresses, *risk.Address)
		}
		addresses = append(addresses, risk.PreventedBy...)
	}
	return s.authorizeStoredGraphAddresses(w, r, status, addresses)
}

func (s *server) authorizeStoredGraphAddresses(w http.ResponseWriter, r *http.Request, status int, addresses []string) bool {
	if !s.callerMissesRows(r) {
		return true
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	r, _, _, err = s.requestViewerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	ctx, _, err = snapshotViewerOf(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	who := refs.VisibilityArg(actor)
	seen := make(map[refs.Target]struct{}, len(addresses))
	for _, address := range addresses {
		kind, id, valid := decodeNodeAddress(address)
		if !valid {
			withholdStoredAnswer(w, r, status)
			return false
		}
		target := refs.Target{Kind: refs.StoredKindOf(kind), ID: id}
		if _, duplicate := seen[target]; duplicate {
			continue
		}
		seen[target] = struct{}{}
		var query string
		switch kind {
		case graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk, graphstore.KindConstraint, graphstore.KindLensKind:
			query = storedGraphRowVisibleQuery()
		default:
			query = storedGraphProjectionVisibleQuery()
		}
		var visible bool
		if err := tx.QueryRow(ctx, query, target.Kind, target.ID, who).Scan(&visible); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("read a saved graph answer's node protection: %w", err))
			return false
		}
		if !visible {
			withholdStoredAnswer(w, r, status)
			return false
		}
	}
	return true
}
