-- 20261230040354_ci_repair_outbox.up.sql
--
-- The CI repair stores each answer it is about to publish here, but for one GitHub gave with a
-- server error, in the transaction that ends its claim's lease (ci_receipt_debts.claimed_at set to
-- 'infinity'), before the publish, and deletes the row once the broker has stored the answer. Each
-- pass first publishes the rows it finds, under the message ids they hold, which the notification
-- stream's 72-hour duplicate window keeps to one copy each. So a process that stops after its read's
-- answer is stored here, before or after the broker stores it, costs no second GitHub read of the
-- object. A row names the claim it ended: the receipt's object, epoch and copy stream, and
-- claimed_through.
--
-- The release before this one neither reads nor writes the table, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"): a row this release
-- stores is published by the next pass of a process of this release. The release before never reads a
-- claimed object again, nor a range of the copies that is finished. So an image rollback alone loses
-- each object whose answer waits here, and each whose claim still has its lease because its read
-- stored no answer: run the down file once no process of this release serves. The read role
-- (dispatch_reader) reads every column, none of which holds a credential.
create table ci_repair_outbox (
    message_id text primary key,
    subject text not null,
    answer bytea not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    stream_epoch bigint not null,
    raw_stream text not null,
    claimed_through bigint not null,
    stored_at timestamptz not null default now()
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch,
      raw_stream, claimed_through, stored_at) on public.ci_repair_outbox to dispatch_reader;
  end if;
end
$$;
