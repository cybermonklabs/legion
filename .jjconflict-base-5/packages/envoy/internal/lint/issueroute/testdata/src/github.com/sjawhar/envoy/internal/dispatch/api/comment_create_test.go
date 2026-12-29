package api

// moveTheRoute writes a route directly, as a fixture does on purpose.
func moveTheRoute(exec func(string, ...any)) {
	exec("update issues set route = $2 where key = $1", "A-1", "session:s1") // allowed: a test file is outside the rule
	set := func(column string, value any) {}
	set("route", "session:s1") // allowed: a test file is outside the rule
}
