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
