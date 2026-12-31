package platform

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// WaitingPair carries the current question and the person it waits on.
type WaitingPair struct {
	AskID, Login, ProjectKey   string
	IssueKey, IssueTitle       *string
	DocumentSlug, DocumentName *string
	Question                   string
	AsOf                       time.Time
}

var pushWaits = `
	from viewers viewer
	join lateral ` + askrows.Seen("viewer.visibility", askrows.ID, askrows.IssueKey, askrows.ProjectKey, askrows.Question,
	askrows.Open, askrows.IssueOpen, askrows.Turn, askrows.Person, askrows.IssueTitle, askrows.DocumentSlug, askrows.DocumentName) + ` a on a.person = viewer.login
	left join ` + askrows.SnoozedUnchecked + ` sn on sn.ask_id = a.id and sn.login = viewer.login
	where a.open and a.issue_open and ` + access.OpenClause("viewer.visibility")

var pushViewerScope = `viewers as materialized (
	select arg->>'person' as login, ` + access.ResolveArgumentSQL("arg") + ` as visibility
	from unnest($1::jsonb[]) as credentials(arg)
)`

func pushCredentialArgument(login string) (json.RawMessage, error) {
	return access.CredentialArgument(model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
}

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
		select a.id::text, viewer.login, coalesce(a.project_key, ''), a.issue_key, a.issue_title, a.document_slug, a.document_name,
		       a.question, statement_timestamp(), a.turn, sn.snoozed_until`+pushWaits, credentials)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waiting []WaitingPair
	for rows.Next() {
		var pair WaitingPair
		var count core.InboxCountRow
		if err := rows.Scan(&pair.AskID, &pair.Login, &pair.ProjectKey, &pair.IssueKey, &pair.IssueTitle,
			&pair.DocumentSlug, &pair.DocumentName, &pair.Question, &pair.AsOf,
			&count.WaitingOn, &count.SnoozedUntil); err != nil {
			return nil, err
		}
		count.WaitingOnPerson = pair.Login
		if count.WaitsOn(pair.Login, now) {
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
	count := core.InboxCountRow{WaitingOnPerson: login}
	err = q.QueryRow(ctx, `with `+pushViewerScope+`
		select a.turn, sn.snoozed_until`+pushWaits+`
		  and a.id = $2`, []json.RawMessage{credential}, askID).
		Scan(&count.WaitingOn, &count.SnoozedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && count.WaitsOn(login, now), err
}
