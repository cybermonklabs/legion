update claims set locator = '{"runtime":"tmux","claim":"poisoned","incarnation":"1:2"}'::jsonb
	where token in (select token from claims where project = 'legion' and state = 'retired' order by token limit 500);
analyze claims