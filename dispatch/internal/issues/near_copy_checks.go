package issues

// InsertNearCopyCheck inserts a row of near_copy_checks. Its user adds what a stored row with that id gets: nothing, or an update.
const InsertNearCopyCheck = `
	insert into near_copy_checks
		(id, kind, project_key, actor_kind, actor_id, outcome, reason, force, title, spec, spec_sha256,
		 parent_key, issue_key, candidates, refuse_score, nudge_score, build_commit, read_ms, read_stage, detail)
	values ($1::uuid, $2, $3, $4, $5, $6, nullif($7, ''), $8, $9, $10, $11,
		nullif($12, ''), nullif($13, ''), $14, $15, $16, nullif($17, ''), $18, nullif($19, ''), $20)
	on conflict (id) do `
