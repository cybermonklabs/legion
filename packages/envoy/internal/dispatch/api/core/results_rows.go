package core

const CheckResultColumnsBeforeObserved = `select id::text, issue_key, check_issue_key, coalesce(check_artifact_id::text, ''), check_block_id,
	check_version, check_revision, check_sha256, role, surface, run, `

const CheckResultColumnsAfterObserved = `, commit_sha, negative_control,
	failed, skipped, excluded, verdict, screenshots, session, actor, check_results.created_at, event_seq, commit_repo,
	coalesce(commit_repository_id, 0),
	check_results.recorded_at, run_branch, check_subject, check_program,
	carried_from, ci_absent, ci_superseded, ci_superseding_run_id,
	check_results.request_id, check_results.attempt_id, check_results.ran,
	coalesce(earlier_result_id::text, ''), coalesce(reason, ''), recorded_by,
	coalesce(earlier_context, '{}'::jsonb), coalesce(later_context, '{}'::jsonb),
	coalesce(legacy_branches_attested, false),
	coalesce(check_result_supersessions.created_at, check_results.created_at), ` + CarriedProjectsColumn + `
	from check_results left join check_result_supersessions on later_result_id = id`

// CarriedProjectsColumn is, for a carry, the projects of the keys that the stamp of check_results gave it, which name each
// pass that it copies, and '!' where a key is not known yet; for any other result, none.
const CarriedProjectsColumn = `case when check_results.carried_from is null then '{}'::text[]
	else coalesce(array_replace(check_results.target_project_keys, null, '!'), array['!']::text[]) end`

const CheckResultSelectWithoutObserved = CheckResultColumnsBeforeObserved + `''` + CheckResultColumnsAfterObserved
