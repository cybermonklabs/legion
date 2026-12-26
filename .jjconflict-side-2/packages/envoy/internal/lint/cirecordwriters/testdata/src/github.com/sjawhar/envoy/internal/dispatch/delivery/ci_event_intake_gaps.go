package delivery

func watch(exec func(string, ...any)) {
	exec("insert into ci_event_gaps (stream_epoch) values ($1)")              // allowed: the watch's gaps
	exec("update ci_event_positions set fetched_seq = $2 where durable = $1") // allowed: the watch's position
}
