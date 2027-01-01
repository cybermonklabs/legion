create index sessions_active_descendants on sessions (root_id)
    where parent_id is not null and state = 'open';
