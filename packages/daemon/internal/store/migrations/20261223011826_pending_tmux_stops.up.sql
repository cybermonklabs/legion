create table pending_tmux_stops (
    enrollment_id text primary key,
    project text not null,
    locator jsonb not null
);
