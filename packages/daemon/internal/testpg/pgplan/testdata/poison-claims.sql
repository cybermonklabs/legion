update claims set locator = '{"runtime":"tmux","claim":"poisoned","incarnation":"1:2"}'::jsonb
	where token in (select token from claims where project = 'legion' and state = 'queued' and issue >= 'LEGION-1000' order by token limit 500);
analyze claims