alter table pull_request_window_facts add column labels text[];

create table merge_window_label_writes (
    id bigint generated always as identity primary key,
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null check (number > 0),
    head text not null,
    action text not null check (action in ('add', 'remove')),
    written_at timestamptz not null default clock_timestamp(),
    outcome text not null check (outcome in ('written', 'absent', 'failed', 'unknown'))
);

create index merge_window_label_writes_pull on merge_window_label_writes (repo, number, id);
create index merge_window_label_writes_day on merge_window_label_writes (repo, written_at, id);
