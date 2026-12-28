-- Retain the project's original wake activation and its project durable's contiguous acknowledgement floor.
-- An older daemon does not read these tables or the new intake failure column.
-- Leave the record in place on rollback so a later upgrade cannot replace the original boundary.
--
-- It carries no way back.
create table wake_trust (
    project text not null,
    stream_id text not null,
    boundary bigint not null check (boundary >= 0),
    private boolean not null,
    primary key (project, stream_id)
);

create table wake_ack_floors (
    consumer text not null,
    stream_id text not null,
    stream_seq bigint not null check (stream_seq >= 0),
    primary key (consumer, stream_id)
);

alter table intake_failures add column wake_stream_id text not null default '';
