package legiontest

func closeInATest(exec func(string, ...any)) {
	exec("update issues set status = 'done' where key = $1") // allowed: a test file is outside the rule
}
