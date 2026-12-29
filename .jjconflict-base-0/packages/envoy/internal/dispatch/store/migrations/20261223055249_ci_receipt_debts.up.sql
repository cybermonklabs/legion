create table ci_receipt_debts (
    repo text not null,
    repository_id bigint not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    -- The receipt intake bounds GitHub's attempt number to a signed 32-bit integer.
    -- squawk-ignore prefer-bigint-over-int
    attempt int not null,
    delivery_guid text not null,
    stream_epoch bigint not null,
    raw_seq bigint not null,
    received_at timestamptz not null,
    -- A claim precedes the HTTP request. A process dying before the answer is applied is not a success.
    claimed_through bigint not null default 0,
    answered_through bigint not null default 0,
    receipt_seq bigint,
    recovery_checked boolean not null default false,
    primary key (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid)
);

create index ci_receipt_debts_loss_scan on ci_receipt_debts
    (stream_epoch, raw_seq, (coalesce(receipt_seq, 0)), delivery_guid)
    where raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked;
create index ci_receipt_debts_claimed_object on ci_receipt_debts
    (stream_epoch, repo, kind, object_id, context, attempt, claimed_through)
    where claimed_through > 0;
create index ci_receipt_debts_delivery on ci_receipt_debts (delivery_guid);

create view ci_receipt_uncovered as
select d.* from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));
