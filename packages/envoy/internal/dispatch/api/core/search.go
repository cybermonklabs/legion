package core

func SearchCommentOwned(alias string) string {
	return "(" + alias + ".issue_key is not null or " + alias + ".artifact_id is not null)"
}

const SearchDefaultPlans = `set local plan_cache_mode to default`
