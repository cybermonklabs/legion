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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

var capabilityLockStatement = regexp.MustCompile(`(?s)\b(?:pg_(?:try_)?advisory\w*|owner_lock)\b|\bfor\s+(?:(?:no\s+key|key)\s+)?(?:update|share)\b|(?:^|;)\s*lock\b`)

var capabilityTransactionStatement = regexp.MustCompile(`(?s)(?:^|;)\s*(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set|reset|discard)\b|\bset_config"?\s*\(`)

var capabilityReadStatement = regexp.MustCompile(`^(?:\(\s*)*(?:select|with)\b`)

var capabilityEffectStatement = regexp.MustCompile(`\b(?:pg_notify|nextval|setval|pg_logical_emit_message)"?\s*\(`)

var SessionTieWriteStatement = NormalizedStatement(`
	with held as (
		select coalesce(bool_and(login = $2), false) as tied, coalesce(bool_and(login = $2), true) or $3 as newest,
			max(first_at) as at
		from (
			select login, first_at from public.session_owners
			where session_id = $1 order by first_at desc fetch first row with ties
		) newest
	), written as (
		insert into session_owners (session_id, login, first_at)
		select $1, $2, case when newest then greatest(clock_timestamp(), at + interval '1 microsecond')
			else at - interval '1 microsecond' end
		from held
		where not tied and (newest or $4 and not exists (
			select 1 from session_owners where session_id = $1 and login = $2))
		returning 1
	)
	select newest, (select ` + events.AnnounceSessionAccess + `::text from written) from held`)

const CallerSessionStatement = "select generation from user_sessions where login = $1"

var CallerTokenStatement = NormalizedStatement(`
	select id::text, name, owner, scopes, projects, revoked_at is not null, expires_at, expires_at - now(),
	       last_used_at is null or last_used_at < now() - interval '1 minute', false
	from agent_tokens
	where token_hash = $1
	union all
	select id::text, name, owner, scopes, null::text[], revoked_at is not null, expires_at, expires_at - now(),
	       last_used_at is null or last_used_at < now() - interval '1 minute', true
	from agent_read_tokens
	where token_hash = $1`)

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
