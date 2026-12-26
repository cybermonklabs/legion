package api

func seedRecord(exec func(string, ...any)) {
	exec("insert into ci_check_runs (check_run_id) values (1)") // allowed: a test file is outside the rule
}
