// Package mergewindowtest seeds synthetic issues for the merge window's tests, the fixture writer
// issuecolumns.Writers names by its exact file.
package mergewindowtest

func seedIssue(exec func(string, ...any)) {
	exec("insert into issues (key, project_key, number, title, status) values ($1, $2, $3, $4, $5)") // allowed: the fixture's own file, which issuecolumns.Writers names
}
