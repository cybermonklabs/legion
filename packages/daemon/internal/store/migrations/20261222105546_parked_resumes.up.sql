-- The earlier daemon does not read this table. Keep it and its migration on rollback.
--
-- An earlier daemon cannot enforce a parked resume's fence. Before starting it,
-- stop the project daemon and replace <PROJECT> with its project key. Convert queued
-- resume writes and restart asks into issue messages that explain the manual action.
-- Use the message kind because releases before daemon asks can also read it.
-- An ask already published in Dispatch stays visible. Its answer cannot restart work
-- while the earlier daemon runs.
--
-- update outbox set kind = 'dispatch_message', payload = jsonb_build_object(
--   'body', format('Legion cannot resume %s from a restart ask after the rollback. Set its status to todo if you still want to resume it.', issue))
-- where split_part(issue, '-', 1) = '<PROJECT>'
--   and ((kind = 'dispatch_status' and payload->>'kind' = 'parked-resume')
--     or (kind = 'person_ask' and payload->>'episode' like 'parked-resume:%'));
-- update outbox set payload = payload - 'review' - 'artifact'
-- where split_part(issue, '-', 1) = '<PROJECT>'
--   and ((kind = 'notice' and payload->>'kind' = 'carried-gate-opened')
--     or (kind = 'controller_notice' and payload->>'kind' = 'parked-decision'
--       and payload->>'decision' = 'carried-gate-opened'));
create table parked_resumes (
    issue text primary key references issues(key) on delete cascade,
    generation bigint not null,
    park_seq bigint not null check (park_seq > 0),
    parked_at timestamptz,
    gate_artifact text not null,
    gate_version integer not null check (gate_version >= 0)
);
