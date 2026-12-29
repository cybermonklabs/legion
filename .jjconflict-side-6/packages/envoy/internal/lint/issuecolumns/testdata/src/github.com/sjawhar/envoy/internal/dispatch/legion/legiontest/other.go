package legiontest

func Reparent(exec func(string, ...any)) {
	exec("update issues set parent_key = $2 where key = $1") // want `^issuecolumns: internal/dispatch/legion/legiontest/other\.go writes an issue's status, labels or parent`
}
