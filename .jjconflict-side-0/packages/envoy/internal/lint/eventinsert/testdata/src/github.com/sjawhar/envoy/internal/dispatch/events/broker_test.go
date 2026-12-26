package events

// seedBacklog inserts events directly, as a test does on purpose.
func seedBacklog(queue func(string, ...any)) {
	queue("insert into events (issue_key, seq) select 'A-1', n from generate_series(1, 500) n") // allowed: a test file is outside the rule
}
