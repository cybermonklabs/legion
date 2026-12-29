package api

// createIssue writes the new issue's parent and labels.
func createIssue(exec func(string, ...any)) {
	exec(`insert into issues (key, project_key, parent_key, labels)
		values ($1, $2, $3, $4)`) // allowed: the creation of an issue, which issuecolumns.Writers names
}
