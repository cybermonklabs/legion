package mergewindowtest

func closeIssue(exec func(string, ...any)) {
	exec("update issues set status = $2 where key = $1") // want `^issuecolumns: internal/dispatch/mergewindow/mergewindowtest/other\.go writes an issue's status, labels or parent`
}
