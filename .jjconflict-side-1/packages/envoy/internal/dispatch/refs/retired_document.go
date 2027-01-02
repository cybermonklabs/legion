package refs

func DocumentRetired(artifact string) string {
	return `coalesce((select true from artifact_retirements retired
		where retired.artifact_id = ` + artifact + ` limit 1), false)`
}

// DocumentNotRetired is the opposite of DocumentRetired for a read that passes many documents: the
// planner can join a not exists, and it runs DocumentRetired once for each row.
func DocumentNotRetired(artifact string) string {
	return `not exists (select 1 from artifact_retirements retired where retired.artifact_id = ` + artifact + `)`
}
