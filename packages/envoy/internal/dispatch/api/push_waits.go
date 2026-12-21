package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WaitingPair carries the current question and the person it waits on.
type WaitingPair struct {
	AskID, Login, ProjectKey   string
	IssueKey, IssueTitle       *string
	SessionID                  *string
	DocumentSlug, DocumentName *string
	Question                   string
	EditedAt                   *time.Time
}

var pushWaitsScope = `
	left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = viewer.login
	where ` + inboxListedAsks + `
	  and ` + access.OwnedRowClause(inboxAskProject, "ar.session_id", "viewer.visibility")

// WaitingPairs reads the asks that count as waiting for the given people, across projects.
func WaitingPairs(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
	if len(logins) == 0 {
		return nil, nil
	}
	viewers := make(map[string]json.RawMessage, len(logins))
	for _, login := range logins {
		login = model.CanonicalLogin(login)
		if login == "" || viewers[login] != nil {
			continue
		}
		viewer, err := access.RecordedViewer(ctx, q, model.Actor{Kind: "user", ID: login})
		if err != nil {
			return nil, err
		}
		viewers[login] = access.VisibilityArgument(viewer)
	}
	if len(viewers) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, viewer.login, coalesce(p.key, ''), i.key, i.title, ar.session_id, ar.slug, ar.name,
		       a.question, a.edited_at, `+waitingOnExpression+`, sn.snoozed_until
		`+askReadFrom+`
		join jsonb_each($2::jsonb) viewer(login, visibility)
		  on viewer.login = `+askedOfPersonExpression+pushWaitsScope, "", viewers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waiting []WaitingPair
	for rows.Next() {
		var pair WaitingPair
		var count inboxCountRow
		if err := rows.Scan(&pair.AskID, &pair.Login, &pair.ProjectKey, &pair.IssueKey, &pair.IssueTitle,
			&pair.SessionID, &pair.DocumentSlug, &pair.DocumentName, &pair.Question, &pair.EditedAt,
			&count.WaitingOn, &count.SnoozedUntil); err != nil {
			return nil, err
		}
		count.WaitingOnPerson = pair.Login
		if count.waitsOn(pair.Login, now) {
			waiting = append(waiting, pair)
		}
	}
	return waiting, rows.Err()
}

// AskWaitsOn rechecks one ask and recipient before a delivery is sent.
func AskWaitsOn(ctx context.Context, q store.Queryer, askID, login string, now time.Time) (bool, error) {
	login = model.CanonicalLogin(login)
	if login == "" {
		return false, nil
	}
	viewer, err := access.RecordedViewer(ctx, q, model.Actor{Kind: "user", ID: login})
	if err != nil {
		return false, err
	}
	count := inboxCountRow{WaitingOnPerson: login}
	err = q.QueryRow(ctx, `
		select `+waitingOnExpression+`, sn.snoozed_until
		`+askReadFrom+`
		join (select $2::text as login, $3::jsonb as visibility) viewer
		  on viewer.login = `+askedOfPersonExpression+pushWaitsScope+`
		  and a.id = $4`, "", login, access.VisibilityArgument(viewer), askID).
		Scan(&count.WaitingOn, &count.SnoozedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && count.waitsOn(login, now), err
}
