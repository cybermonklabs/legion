
		select issue_key, created_at, payload->>'status'
		from events
		where issue_key = any($1) and type like 'issue.%' and payload->>'status' is not null
		order by created_at, id
	