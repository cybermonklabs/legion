package api

import (
	"context"
	"encoding/json"
	"strings"
	"time"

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

var (
	pushArtifactVisible = access.StoredRowReadable("artifacts", "ar", "viewer.visibility")
	pushCommentVisible  = access.StoredRowReadable("comments", "c", "viewer.visibility")
	pushLastReplyJoin   = pushLastReplyJoinSQL()
)

func pushLastReplyJoinSQL() string {
	const anchor = "where c.ask_id = a.id"
	before, after, found := strings.Cut(inboxsql.LastReplyJoin, anchor)
	if !found {
		panic("api: inboxsql.LastReplyJoin no longer filters by c.ask_id = a.id")
	}
	return before + anchor + " and " + pushCommentVisible + after
}

var pushWaitsScope = `
	left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = viewer.login
	where ` + inboxsql.InboxListedAsks("$1", "viewer.visibility")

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
		select a.id::text, viewer.login, coalesce(p.key, ''), i.key, i.title, doc.slug, doc.name,
		       a.question, statement_timestamp(), `+inboxsql.WaitingOnExpression+`, sn.snoozed_until
		from asks a`+inboxsql.AskedOfPersonJoins+`
		join viewers viewer on viewer.login = `+inboxsql.AskedOfPersonExpression+`
		left join lateral (select ar.slug, ar.name where ar.id is not null and `+pushArtifactVisible+`) doc on true`+
		pushLastReplyJoin+pushWaitsScope, "", credentials)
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
