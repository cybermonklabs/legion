//go:build testhooks

package apitest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

var capabilityLockStatement = regexp.MustCompile(`(?s)\b(?:pg_(?:try_)?advisory\w*|owner_lock)\b|\bfor\s+(?:(?:no\s+key|key)\s+)?(?:update|share)\b|(?:^|;)\s*lock\b`)

var capabilityTransactionStatement = regexp.MustCompile(`(?s)(?:^|;)\s*(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set|reset|discard)\b|\bset_config"?\s*\(`)

var capabilityReadStatement = regexp.MustCompile(`^(?:\(\s*)*(?:select|with)\b`)

var capabilityEffectStatement = regexp.MustCompile(`\b(?:pg_notify|nextval|setval|pg_logical_emit_message)"?\s*\(`)

var SessionTieWriteStatement = NormalizedStatement(`
	with written as (
		insert into session_owners (session_id, login, first_at)
		select $1, $2, greatest(clock_timestamp(), max(first_at) + interval '1 microsecond')
		from (
			select login, first_at from public.session_owners
			where session_id = $1 order by first_at desc fetch first row with ties
		) newest
		having not coalesce(bool_and(login = $2), false)
		returning 1
	)
	select ` + events.AnnounceSessionAccess + ` from written`)

const CallerSessionStatement = "select generation from user_sessions where login = $1"

var CallerTokenStatement = NormalizedStatement(`
	select token.id::text, token.name, token.owner, token.scopes, token.projects,
	       token.revoked_at is not null, token.expires_at, token.expires_at - now(),
	       token.last_used_at is null or token.last_used_at < now() - interval '1 minute',
	       token.read_only, coalesce(people.email, ''), coalesce(people.held_since > people.signed_in_at, false),
	       coalesce(people.held_earlier_sub, '') <> '', people.refresh_token is not null,
	       coalesce(now() - people.confirmed_at, interval '0'), now()
	from (
		select id, name, owner, scopes, projects, revoked_at, expires_at, last_used_at, false as read_only
		from agent_tokens where token_hash = $1
		union all
		select id, name, owner, scopes, null::text[], revoked_at, expires_at, last_used_at, true
		from agent_read_tokens where token_hash = $1
	) as token
	left join people on people.email = translate(btrim(token.owner, '` +
	"\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006" +
	"\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000" +
	`'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`)

var FenceReadStatement = NormalizedStatement(`select epoch, raised_at, raised_by from legion_fences where project_key = $1`)

var FenceStepGateStatement = NormalizedStatement(`
	select state.wrote, state.isolation,
		(case when state.wrote and state.isolation = 'read committed'
			then pg_advisory_xact_lock_shared($1, hashtext($2::text)) end) is not null as gated
	from (select txid_current_if_assigned() is not null as wrote,
		current_setting('transaction_isolation') as isolation) as state`)

var FenceStepReadStatement = NormalizedStatement(`select coalesce((select epoch from legion_fences where project_key = $1), 0)`)

var CallerProofStatement = NormalizedStatement(`insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
	on conflict (jti, htu) do update set expires_at = excluded.expires_at
	where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
	returning true`)

var PersonRecordStatement = regexp.MustCompile(`(?is)^\s*with\s+created\s+as\s*\(\s*insert\s+into\s+people\s*\(\s*email\s*,\s*last_request_at\s*\)\s+select\s+\$1\s*,\s*now\(\)\s+where\s+not\s+exists\s*\(\s*select\s+1\s+from\s+people\s+where\s+email\s*=\s*\$1\s*\)\s+on\s+conflict\s*\(\s*email\s*\)\s+do\s+nothing\s*\)\s*` +
	`select\s+exists\s*\(\s*select\s+1\s+from\s+people\s+where\s+email\s*=\s*\$1\s+and\s+\(last_request_at\s+is\s+null\s+or\s+last_request_at\s*<\s*now\(\)\s*-\s*interval\s+'1 hour'\)\s*\)\s*$`)

func CheckBegins(statements []RequestTraceStatement) int {
	return slices.IndexFunc(statements, func(statement RequestTraceStatement) bool {
		return !statement.CallerTransaction && strings.HasPrefix(strings.ToLower(strings.TrimSpace(statement.Sql)), "begin")
	})
}

func capabilitySQLHasUnicodeIdentifier(sql string) (escaped bool, err error) {
	if !utf8.ValidString(sql) {
		return false, fmt.Errorf("not valid UTF-8")
	}
	if !strings.Contains(sql, "U&") && !strings.Contains(sql, "u&") {
		return false, nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			escaped, err = false, fmt.Errorf("the SQL scanner panicked: %v", recovered)
		}
	}()
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return false, err
	}
	for _, token := range scanned.GetTokens() {
		if token.GetToken() == pg_query.Token_UIDENT {
			return true, nil
		}
	}
	return false, nil
}

func capabilityStatementHasNoWrites(sql string) bool {
	writes, readable := DriveWritesOf(sql)
	return readable && len(writes) == 0
}
