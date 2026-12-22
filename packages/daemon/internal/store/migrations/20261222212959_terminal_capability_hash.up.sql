alter table claims
    add column terminal_capability_hash bytea,
    add column terminal_capability_generation bigint not null default 0;
