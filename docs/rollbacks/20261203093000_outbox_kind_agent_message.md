20261203093000_outbox_kind_agent_message, of dispatch://INFRA-204, inserts `agent_message` into `outbox_kinds` and touches none of the six columns, so the phase-entry block holds over it; a rollback to a release before it first runs the way back of each migration above it that the store recorded, newest first, such as that of `20261203110224_claim_session_agent`, and then the way back of its own section, [Rolling back the release that adds the agent-message outbox kind](#rolling-back-the-release-that-adds-the-agent-message-outbox-kind), before the way back of `20261203030347_outbox_kinds` and every migration below it.

## Rolling back the release that adds the agent-message outbox kind

On a database that recorded `20261203093000_outbox_kind_agent_message`, stop every daemon that uses the database and run the way back below before pinning the earlier image, with `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and the header of `20261203093000_outbox_kind_agent_message.up.sql` carries this same block as its last paragraph.
It deletes each queued `agent_message` row first, deletes the `agent_message` row from `outbox_kinds` where the table stands, and deletes this migration's version row so the roll-forward inserts the kind again.
Each statement runs again with no error.

```sql
begin;
delete from outbox where kind = 'agent_message';
do $$ begin
  if to_regclass('outbox_kinds') is not null then
    delete from outbox_kinds where kind = 'agent_message';
  end if;
end $$;
delete from schema_version where version = 20261203093000;
commit;
```

Run this way back after the way back of each migration above it, and before the way back of `20261203030347_outbox_kinds` ([Rolling back the release that keeps the outbox's kinds in a table](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table)) and every migration below it, since the ways back of a rollback run newest first.
A rollback past `20261201022639_project_controller_publish` that restores or reruns an older `outbox_kind_check` also runs the transaction under **Rolling back or recovering controller publication** in [`docs/kubernetes.md`](../kubernetes.md) after the newer ways back.
On roll-forward, `20261203093000_outbox_kind_agent_message` inserts `agent_message` into `outbox_kinds` again, after `20261203030347_outbox_kinds` recreates the table where its way back ran too.
