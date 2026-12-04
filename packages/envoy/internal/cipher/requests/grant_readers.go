// grant_readers.go holds the statements that read grants for one enrollment, one request or the
// broker's live grants, each named so its test runs the text the code runs
// (grant_readers_test.go, dispatch://INFRA-7767). Each reads grants through an index and reads no
// grant it does not answer for: an enrollment's live grants through grants_enrollment_live_expiry
// (store/migrations/0056_grants_live_expiry.up.sql), on the expiry grantUnexpiredIndexed writes; a
// request's grant through grants_request; and the broker's live grants through grants_live_expiry
// (store/migrations/0057_grants_request_and_live_expiry.up.sql), on the expiry
// grantUnexpired writes, which no read keyed by an enrollment can match.
package requests

// getRequestQuery is Get's read of request $1 with its record's approver and its unrevoked grant,
// which it reads by request_id through grants_request. A request has at most one grant (insertGrant
// writes one, once, for the request it decides), so `limit 1` picks among at most that one.
const getRequestQuery = `select r.id, r.state, r.enrollment_id, r.lifetime_seconds, r.decided_at, r.decided_by, r.decision_detail, r.record_id, cr.approver,
		(select g.id::text from grants g where g.request_id=r.id and g.revoked_at is null limit 1), r.state='pending' and coalesce(r.judge_until > now(), false)
		from requests r left join credential_requests cr on cr.id = r.record_id where r.id=$1`

// liveGrantsQuery is LiveGrants' statement: enrollment $1's live grants, read through
// grants_enrollment_live_expiry on one range of it (grantUnexpiredIndexed), so the expired grants
// the enrollment has piled up are never read.
var liveGrantsQuery = `select id, request_id, approver, expires_at from grants g
		where enrollment_id=$1 and revoked_at is null and ` + grantUnexpiredIndexed("g") + ` order by expires_at nulls last, created_at`

// proxyGrantsOfEnrollmentQuery is ProxyGrantsOfEnrollment's statement: enrollment $1's live
// grants but $2 that hold a placeholder of one of $3, one row per placeholder, read through
// grants_enrollment_live_expiry on one range of it (grantAndEnrollmentLive's
// grantUnexpiredIndexed).
var proxyGrantsOfEnrollmentQuery = `select g.id, g.request_id, g.expires_at, r.reason, coalesce(r.decided_by, ''),
		p.name, p.slot, p.placeholder,
		e.runtime_id, coalesce(e.session_id, ''), coalesce(e.operator, ''), e.kind, e.operator, e.subject, e.projects, c.service
		from grants g
		join enrollments e on e.id = g.enrollment_id
		join requests r on r.id = g.request_id
		join airlock_placeholders p on p.grant_id = g.id
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where g.enrollment_id = $1 and g.id::text <> $2 and ` + grantAndEnrollmentLive("g", "e") + `
		and exists (select 1 from airlock_placeholders b where b.grant_id = g.id and b.name = any($3))
		order by g.id`

// grantsForApproverQuery is GrantsForApprover's statement, main's text unchanged. Who sees a grant
// is decided by its approver, its enrollment's operator and the session's credential, which no
// index of grants keys, so it reads the broker's live grants: the two ranges of grants_live_expiry
// that grantUnexpired's `expires_at is null or expires_at > now()` reads, rather than all of
// grants.
var grantsForApproverQuery = `select g.id, r.record_id, e.kind, e.runtime_id, coalesce(e.operator,''), e.slot, coalesce(g.approver,''), coalesce(r.decided_by,''), g.expires_at, g.created_at,
		coalesce((select array_agg(rs.name order by rs.name) from request_secrets rs where rs.request_id=r.id and rs.decision<>'deny'), '{}'),
		coalesce(e.projects, '{}'), e.subject, r.reason, ` + credentialColumns + `
		from grants g
		join requests r on r.id=g.request_id
		join enrollments e on e.id=g.enrollment_id
		join launcher_credentials c on c.id=e.launcher_credential_id
		left join credential_requests cr on cr.id=r.record_id
		left join enrollments enr on enr.id=cr.enrollment_id
		where g.revoked_at is null and ` + grantUnexpired("g") + `
		and (g.approver=$1 or e.operator=$1 or g.approver=$2 or g.approver = any($5::text[])
			or (g.approver is null and c.service is not null and (e.operator is null
				or (e.kind='pod' and not exists (select 1 from unnest($3::text[], $4::text[]) as mapped(account, person)
					where mapped.account=e.subject
					and mapped.person=translate(e.operator, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'))))))
		order by g.created_at desc`

// withholdReadQuery is withhold's read: request $2's names of decision $3, the names withheld from
// enrollment $1, and the names of decision $3 that $1's live grants hold. It reads those grants
// through grants_enrollment_live_expiry on one range of it (grantUnexpiredIndexed), and each one's
// names by request_secrets' primary key.
//
// The lateral over request_secrets ends in `offset 0`, which keeps the planner from pulling it up
// into a plain join of the statement. Pulled up, a plan that misjudges how many live grants the
// enrollment holds hashes every name of decision $3 in request_secrets against the grants, which
// reads all of request_secrets for a handful of grants.
var withholdReadQuery = `select
			array(select name from request_secrets where request_id=$2 and decision=$3),
			array(select name from withheld_secrets where enrollment_id=$1),
			array(select distinct a.name from grants g cross join lateral (select s.name from request_secrets s where s.request_id=g.request_id and s.decision=$3 offset 0) a
				where g.enrollment_id=$1 and g.revoked_at is null and ` + grantUnexpiredIndexed("g") + `)`

// withholdWriteQuery is withhold's write: it withholds names $4 from enrollment $1, revokes as $2
// each live grant of $1 whose request got one of $5 by decision $3, and audits each grant it
// revoked. It reads $1's live grants through grants_enrollment_live_expiry on one range of it
// (grantUnexpiredIndexed), and each one's names by request_secrets' primary key.
//
// The exists over request_secrets ends in `offset 0`, which keeps the planner from pulling it up
// into a semi-join of the update, as withholdReadQuery's lateral does for the same reason: pulled
// up, a plan that misjudges how many live grants the enrollment holds reads every name of $5 in
// request_secrets, or all of it, for a handful of grants.
var withholdWriteQuery = `with withheld as (
			insert into withheld_secrets (enrollment_id, name) select $1, unnest($4::text[])
			on conflict do nothing
			returning name
		), ended as (
			update grants g set revoked_at=now(), revoked_by=$2
			where g.enrollment_id=$1 and g.revoked_at is null and ` + grantUnexpiredIndexed("g") + `
			and exists (select 1 from request_secrets a where a.request_id=g.request_id and a.decision=$3 and a.name=any($5::text[]) offset 0)
			returning g.id, g.request_id
		), audited as (
			insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
			select 'grant.revoked', $1, e.request_id, e.id, $2, jsonb_build_object('withheld', (select jsonb_agg(a.name order by a.name)
				from request_secrets a where a.request_id=e.request_id and a.decision=$3 and a.name=any($5::text[])))
			from ended e
			returning grant_id, request_id, detail
		)
		select coalesce((select jsonb_agg(name order by name) from withheld), '[]'::jsonb),
			coalesce((select jsonb_agg(jsonb_build_object('grant', grant_id, 'request', request_id, 'detail', detail) order by grant_id) from audited), '[]'::jsonb)`
