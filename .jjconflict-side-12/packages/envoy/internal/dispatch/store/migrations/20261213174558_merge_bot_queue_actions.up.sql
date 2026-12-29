-- Keep each queue request before it is sent, so another process can reconcile
-- an answer lost to a crash without sending a second entry blindly.
create table merge_bot_queue_actions (
    id bigint generated always as identity primary key,
    repo text not null,
    staging uuid not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    action text not null check (action in ('enqueue', 'dequeue', 'removed')),
    reason text not null default '',
    intended_at timestamptz not null default clock_timestamp(),
    confirmed_at timestamptz,
    response jsonb,
    failure text not null default '',
    foreign key (repo, staging) references merge_bot_stagings (repo, id),
    unique (repo, staging, number, head, action)
);
