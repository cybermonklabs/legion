package api

// Conversation compares the stored answer or resolution text without letting a PostgreSQL
// timestamp cast round it to microseconds. The result is numeric Unix seconds.
func preciseThreadActivity(stamp string) string {
	return `(extract(epoch from regexp_replace(` + stamp + `, '(\.\d{6})\d+', '\1')::timestamptz) +
		coalesce(rpad(substring(` + stamp + ` from '\.\d{6}(\d{1,3})'), 3, '0')::numeric / 1000000000, 0))`
}

func selectConversationThreadPage(activity string) string {
	return `, page_positions as (
	 select id, ` + activity + ` as at from threads
	), cursor_position as (
	 select ` + preciseThreadActivity(`$3::text`) + ` as at
	)
	select p.id::text, floor(p.at)::bigint, ((p.at - floor(p.at)) * 1000000000)::integer, count(*) over ()
	from page_positions p cross join cursor_position c
	where c.at is null or p.at < c.at or (p.at = c.at and p.id > $4::uuid)
	order by p.at desc, p.id asc
	limit $5`
}

const conversationThreadOrderDescription = " ?order=conversation is the issue Conversation's opt-in order. It keeps full activity precision and orders equal timestamps by ascending UUID. Its before cursor carries the UTC RFC 3339 timestamp at full precision and the UUID. Other callers retain order=activity and its descending UUID order."
