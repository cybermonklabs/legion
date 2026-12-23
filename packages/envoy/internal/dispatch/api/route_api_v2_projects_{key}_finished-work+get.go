package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/finished-work", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, Read: readNoHistory, Resource: "finished-work", Kind: kindReport,
		Description: "Read finished engine work, its session requests, failed reports and retro ratings.",
		Handler:     s.getFinishedWork, Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineFinishedWork{}},
	}
})

func (s *server) getFinishedWork(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	project := r.PathValue("key")
	if _, person := personLogin(actor); !person && (!actor.Proven || !credentialProvesSession(actor) || actor.Credential == nil ||
		actor.Credential.Delegated || actor.Credential.Holds(model.ScopeLegionStatus) || projectOfWorkActor(actor) != project) {
		writeError(w, r, apicode.StatusWriteNotPermitted, "only a person or a session assigned to this project may read finished work")
		return
	}
	ctx := r.Context()
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select i.key,
		(select (e.payload->>'plan_revision')::bigint from events e where e.issue_key=i.key and e.type='work.plan_selected' order by e.seq desc limit 1),
		(select to_char(min(e.created_at) at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') from events e
		 where e.issue_key=i.key and e.type='admission.granted'),
		to_char(i.closed_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from issues i join work_records w on w.issue_key=i.key
		where i.project_key=$1 and i.closed_at is not null order by i.closed_at desc,i.key`, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (engineevent.EngineFinishedIssue, error) {
		item := engineevent.EngineFinishedIssue{Ratings: []engineevent.EngineReportRating{}, FailedReports: []engineevent.EngineWorkReport{}, SessionRequests: []engineevent.EngineWorkSessionRequest{}}
		err := row.Scan(&item.IssueKey, &item.PlanRevision, &item.AdmittedAt, &item.ClosedAt)
		return item, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for i := range items {
		item := &items[i]
		var record engineevent.EngineWorkRecord
		record.IssueKey = item.IssueKey
		if err := readWorkRecordFacts(ctx, tx, &record); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := readWorkRequests(ctx, tx, &record); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		item.SessionRequests = workList(record.SessionRequests)
		for _, report := range record.Reports {
			if report.Outcome == "fail" {
				item.FailedReports = append(item.FailedReports, report)
			}
		}
		if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(r.payload->'rating' order by r.payload->>'recorded_at',r.report_id),'[]'::jsonb)
			from work_reports r join work_session_requests q on q.request_id=r.session_request_id
			where r.issue_key=$1 and r.state='credited' and q.role='retro' and r.payload->'rating' <> 'null'::jsonb`, item.IssueKey).
			Scan(&item.Ratings); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, items)
}
