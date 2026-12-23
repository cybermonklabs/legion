package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WaitingPair carries the current question and the person it waits on.
type WaitingPair struct {
	AskID, Login, ProjectKey   string
	IssueKey, IssueTitle       *string
	DocumentSlug, DocumentName *string
	Question                   string
	AsOf                       time.Time
}

// The Inbox and its waiting count are sightUntilPrivate: both refuse restricted viewers.
// Use the same resolved membership bit in the scan and the pre-send recheck.
var pushWaitsScope = `
	left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = viewer.login
	where ` + access.OpenClause("viewer.visibility") + ` and ` + inboxsql.InboxListedAsks("$1", "viewer.visibility")

var pushViewerScope = `viewers as materialized (
	select arg->>'person' as login, ` + access.ResolveArgumentSQL("arg") + ` as visibility
	from unnest($2::jsonb[]) as credentials(arg)
)`

func pushCredentialArgument(login string) (json.RawMessage, error) {
	return access.CredentialArgument(model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
}

// WaitingPairs reads the asks that count as waiting for the given people, across projects.
func WaitingPairs(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]WaitingPair, error) {
	if len(logins) == 0 {
		return nil, nil
	}
	credentials := make([]json.RawMessage, 0, len(logins))
	seen := make(map[string]struct{}, len(logins))
	for _, login := range logins {
		login = model.CanonicalLogin(login)
		if _, found := seen[login]; login == "" || found {
			continue
		}
		credential, err := pushCredentialArgument(login)
		if err != nil {
			return nil, err
		}
		seen[login] = struct{}{}
		credentials = append(credentials, credential)
	}
	if len(credentials) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with `+pushViewerScope+`
		select a.id::text, viewer.login, coalesce(p.key, ''), i.key, i.title, ar.slug, ar.name,
		       a.question, statement_timestamp(), `+inboxsql.WaitingOnExpression+`, sn.snoozed_until
		`+inboxsql.AskReadFrom+`
		join viewers viewer on viewer.login = `+inboxsql.AskedOfPersonExpression+pushWaitsScope, "", credentials)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waiting []WaitingPair
	for rows.Next() {
		var pair WaitingPair
		var count inboxCountRow
		if err := rows.Scan(&pair.AskID, &pair.Login, &pair.ProjectKey, &pair.IssueKey, &pair.IssueTitle,
			&pair.DocumentSlug, &pair.DocumentName, &pair.Question, &pair.AsOf,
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
	credential, err := pushCredentialArgument(login)
	if err != nil {
		return false, err
	}
	count := inboxCountRow{WaitingOnPerson: login}
	err = q.QueryRow(ctx, `with `+pushViewerScope+`
		select `+inboxsql.WaitingOnExpression+`, sn.snoozed_until
		`+inboxsql.AskReadFrom+`
		join viewers viewer on viewer.login = `+inboxsql.AskedOfPersonExpression+pushWaitsScope+`
		  and a.id = $3`, "", []json.RawMessage{credential}, askID).
		Scan(&count.WaitingOn, &count.SnoozedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && count.waitsOn(login, now), err
}
