package api

import (
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/acceptance-standing", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory, Resource: "acceptance-standing", Kind: kindReport,
		Description: "Read the current standing of the acceptances for this issue's bound tasks.",
		Handler:     s.getAcceptanceStanding, Shape: routeShape{Status: http.StatusOK, Response: []engineevent.EngineAcceptanceStanding{}},
	}
})

func (s *server) allowsEvidenceRead(w http.ResponseWriter, r *http.Request) bool {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if _, ok := personLogin(actor); ok {
		return true
	}
	if !actor.Proven || !credentialProvesSession(actor) || actor.Credential == nil || actor.Credential.Delegated || actor.Credential.Holds(model.ScopeLegionStatus) {
		writeError(w, r, apicode.StatusWriteNotPermitted, "only a person or a session assigned to this issue may read standing")
		return false
	}
	var allowed bool
	err = s.deps.Store.Pool.QueryRow(r.Context(), `select exists(select 1 from issues i where i.key=$1 and i.project_key=$2 and
		(i.claimed_by->>'kind'='session' and i.claimed_by->>'id'=$3 or exists (
			select 1 from work_session_requests w where w.issue_key=i.key and w.session_id=$3
			and w.run_epoch=i.run_epoch and w.mode_epoch=i.mode_epoch and w.state<>'cancelled')))`,
		r.PathValue("key"), projectOfWorkActor(actor), actor.ID).Scan(&allowed)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !allowed {
		writeError(w, r, apicode.StatusWriteNotPermitted, "the session does not hold assigned work on this issue")
	}
	return allowed
}

func (s *server) getAcceptanceStanding(w http.ResponseWriter, r *http.Request) {
	if !s.allowsEvidenceRead(w, r) {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	rows, err := readWorkAcceptances(ctx, s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	gate := GateReader{s: s, worker: s.deps.ConflictWorker}
	standing := make([]engineevent.EngineAcceptanceStanding, 0, len(rows))
	for _, row := range rows {
		row.Standing.Standing = gate.acceptanceStandingOf(ctx, key, row.Repo, row.Head, row.BaseRef, row.Standing.AcceptedCommit)
		standing = append(standing, row.Standing)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, standing)
}
