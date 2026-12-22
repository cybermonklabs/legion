create table parked_resumes (
    issue text primary key references issues(key) on delete cascade,
    generation bigint not null,
    park_seq bigint not null check (park_seq > 0),
    gate_artifact text not null,
    gate_version integer not null check (gate_version >= 0)
);
