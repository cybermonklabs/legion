create table checkpoint_frames (
    session_id uuid not null references sessions (id),
    checkpoint_seq bigint not null,
    n integer not null,
    png bytea not null,
    primary key (session_id, checkpoint_seq, n)
);

create index if not exists events_session_kind_seq on events (session_id, kind, seq desc);

revoke update on checkpoint_frames from agentsession_driver;
grant select, insert on checkpoint_frames to agentsession_driver;
grant select on checkpoint_frames to agentsession_gateway, agentsession_reader;
