-- 20261230125723_readmitted_approval_step_key.up.sql — one kept approval for each design step of a root.
--
-- A root that is admitted again can owe its architect the approval of its criteria and the approval of its
-- spec. Its rows of readmitted_approvals had the root as their key, so one of the two was lost. The key is
-- now the root and the step (record.Postgres.KeepReadmittedApproval). Each row keeps its claim and its hold.
--
-- The retired step decisions names no gate, so no message can name such a row, and it would hold the place
-- of a root's approval on the older key. The migration deletes these rows.
--
-- A task can name an approval that has no row. The release before deletes the row when the architect confirms
-- the task, and does not put it back when a provider error takes the task back. This release tells only what a
-- task holds, so the migration writes the row that each unconfirmed task of a root's architect names, held by
-- that task. It writes none where the root has a row of that step, or where an admission after the task's run
-- has decided on the step. It writes none for a task without a run: a task launch took that start over, and its
-- brief tells no approval.
--
-- Each approval that a run owes leaves a row of processed_events (source kept-approval-owed,
-- record.MarkApprovalsOwed), which nothing deletes. The migration writes one for each row that it finds. The
-- way back of 20261229143831_kept_forgotten reads them, because a release before that one can lose one of
-- two approvals that one run owed, also after this way back has run.
--
-- The release before this one does not run on the new key: its upserts name the conflict target (issue), and
-- PostgreSQL takes a target only where a unique index has exactly those columns (SQLSTATE 42P10). So the
-- daemons of every project on the database move to this release together, and a rollback runs the way back
-- below before the earlier image starts.
--
-- The way back is for the release that has 20261229143831 as its latest change of these rows. A rollback
-- past 20261229143831 also runs that migration's way back, after this one and in the same transaction, so a
-- refusal of either changes nothing.
--
-- It refuses, and changes nothing, while the release before could lose an approval:
-- - A root is owed the approvals of two steps, and the older key has room for one. A step is owed where its
--   row stands. It is also owed where a catch-up told it and can still give it back: nobody has been found to
--   have missed that catch-up, it can still be found so (its row is queued, or its key is kept, which is 7
--   days for a key that names a creation time and has no end for one that names none), and no later admission
--   has decided on the step.
-- - A queued or pending message names another step or another document than an approval that is owed as the
--   first case says, at the same two versions. The release before compares the versions alone, so it would
--   settle the wrong approval, also where that one comes back only after the way back.
-- - A task holds an approval that it does not tell. It names another one, because a newer approval took the
--   place of the one that it named, or because the release before moved the hold to it. Or it has no run,
--   because a task launch took the start over and put a brief in the place of its text. The release before
--   deletes each row that a task holds once its turn begins, so nobody would hear that approval. This release
--   gives it back at the first write of such a task.
-- A root that is done counts too, since it can be opened again.
--
-- Waiting does not end the refusal for a root that has rows of two steps and is under another tree now
-- (issues.tree is not its key): no message tells them there. With the daemons stopped, note the step, the
-- document and the versions of its rows of readmitted_approvals, then delete these rows by hand. An admission
-- of the issue as a root for a new run decides again on each step that has a gate, and needs no row. A step
-- without a gate, and an admission that carries the issue's run out of the other tree, have only the row: tell
-- the issue's architect then what you noted.
--
-- Run it with every daemon of the database stopped.
--
-- begin;
-- do $way_back$
-- declare
--   refused text;
-- begin
--   with told as (
--     select root.key as root, gone.part[4] as step, array_to_string(gone.part[9:], ' ') as artifact, gone.part[5] as versions,
--       gone.part[1] as message
--     from (select string_to_array(event_id, ' ') as part from processed_events where source = 'kept-forgotten') gone
--     join issues root on root.key = gone.part[2]
--     cross join lateral (select case when gone.part[7] ~ '^[0-9]+$' then gone.part[7]::numeric end as told) run
--     where gone.part[3] = 'approval' and gone.part[6] = 'run'
--       and not exists (select from processed_events unread where unread.source = 'kept-unread' and unread.event_id = gone.part[1])
--       and (exists (select from outbox queued where queued.kind = 'notice'
--           and coalesce(queued.payload->>'resend_of', queued.id::text) = split_part(gone.part[1], ':', 2))
--         or exists (select from processed_events sent where sent.source = 'outbox-notice-published'
--           and (sent.event_id = gone.part[1]
--             or starts_with(sent.event_id, gone.part[1] || ':') and sent.processed_at >= now() - interval '7 days')))
--       and not exists (select from (select string_to_array(event_id, ' ') as part from processed_events
--           where source = 'kept-approval-decided') decided
--         where decided.part[1] = root.key and decided.part[2] = gone.part[4]
--           and case when decided.part[3] ~ '^[0-9]+$' then decided.part[3]::numeric > run.told end)),
--   owed as (
--     select issue as root, step, artifact, format('%s/%s', approved_version, latest_version) as versions,
--       format('the approval of %s', step) as what from readmitted_approvals
--     union select root, step, artifact, versions, format('the approval of %s that %s told', step, message) from told),
--   named as (
--     select root, message, coalesce(nullif(kept->>'step', ''), 'spec') as step, coalesce(kept->>'artifact', '') as artifact,
--       format('%s/%s', kept->>'approved', kept->>'latest') as versions
--     from (select holder.tree as root, format('the task %s', pending.delivery_id) as message, pending.kept_decisions as kept
--         from pending_task_deliveries pending join claims holder on holder.token = pending.claim_token
--       union all select issue, format('the outbox row %s', id), coalesce(payload->'kept', payload->'catch_up'->'kept') from outbox) messages),
--   lost as (
--     select root, string_agg(what, ' and ' order by step, what) as what from owed group by root having count(distinct step) > 1
--     union all select owed.root, format('%s of the document "%s", and %s names %s of the document "%s" at the same versions',
--       owed.what, owed.artifact, named.message, named.step, named.artifact)
--     from owed join named on named.root = owed.root and named.versions = owed.versions
--     where (named.step, named.artifact) <> (owed.step, owed.artifact)
--     union all select held.issue, format('the approval of %s of the document "%s", which the task %s holds and does not tell',
--       held.step, held.artifact, held.held_by_delivery)
--     from readmitted_approvals held
--     where held.held_by_delivery is not null and not exists (select from pending_task_deliveries pending
--       where pending.claim_token = held.held_by_claim and pending.delivery_id = held.held_by_delivery
--         and coalesce(nullif(pending.kept_decisions->>'step', ''), 'spec') = held.step
--         and coalesce(pending.kept_decisions->>'artifact', '') = held.artifact
--         and pending.kept_decisions->>'approved' = held.approved_version::text
--         and pending.kept_decisions->>'latest' = held.latest_version::text and pending.generation > 0))
--   select string_agg(format('%s: %s', root, what), '; ' order by root, what) into refused from lost;
--   if refused is not null then
--     raise exception 'the release before keeps one approval for a root, tells two apart by their versions alone and deletes all that a task holds once its turn begins, so it could lose one of these: %. Keep this release running. The refusal ends once the messages are delivered, the turn of each task that holds an approval has begun, and one step at most is owed to each root. A told step stays owed for 7 days after its message was sent. Where the key of that message names no creation time, it stays owed until a later admission of the root decides on the step', refused;
--   end if;
-- end $way_back$;
-- alter table readmitted_approvals drop constraint readmitted_approvals_pkey, add primary key (issue);
-- delete from schema_version where version = 20261230125723;
-- commit;
delete from readmitted_approvals where step = 'decisions';
alter table readmitted_approvals drop constraint readmitted_approvals_pkey, add primary key (issue, step);
insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version, held_by_claim, held_by_delivery)
  select root.key, named.step, named.artifact, named.approved, named.latest, pending.claim_token, pending.delivery_id
  from pending_task_deliveries pending
  join claims holder on holder.token = pending.claim_token and holder.role = 'architect' and holder.issue = holder.tree
  join issues root on root.key = holder.tree
  cross join lateral (select coalesce(nullif(pending.kept_decisions->>'step', ''), 'spec') as step,
    coalesce(pending.kept_decisions->>'artifact', '') as artifact, (pending.kept_decisions->>'approved')::integer as approved,
    (pending.kept_decisions->>'latest')::integer as latest) named
  where pending.generation > 0 and pending.confirmed_at is null and named.approved > 0 and named.step in ('criteria', 'spec')
    and not exists (select from (select string_to_array(event_id, ' ') as part from processed_events
        where source = 'kept-approval-decided') decided
      where decided.part[1] = root.key and decided.part[2] = named.step
        and case when decided.part[3] ~ '^[0-9]+$' then decided.part[3]::numeric > pending.generation end)
  on conflict (issue, step) do nothing;
insert into processed_events (source, event_id)
  select 'kept-approval-owed', concat_ws(' ', kept.issue, kept.step, case when root.tree_generation > 0 then root.tree_generation else root.generation end)
  from readmitted_approvals kept join issues root on root.key = kept.issue
  on conflict do nothing;
