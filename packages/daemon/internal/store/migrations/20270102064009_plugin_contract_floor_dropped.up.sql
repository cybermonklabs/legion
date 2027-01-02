-- 20270102064009_plugin_contract_floor_dropped.up.sql: a queued start no longer names the least plugin contract
-- of the process that takes it, and no notice says that an agent waits for a newer plugin.
--
-- The daemon and the agents' pods now come from one release, so this daemon compares the contract of no
-- process and replaces none for it. It has no notice kind refresh-held and no key minPluginContract, and
-- the outbox decodes strictly, so one row of either would stop every read of the queue. A refresh-held
-- notice only told an architect that an agent kept an older plugin until the end of its turn, so nothing
-- is owed in its place. A start stays queued and loses only the key.
--
-- The columns claims.plugin_contract, claims.plugin_relaunch_for, controllers.plugin_contract and
-- pending_task_deliveries.plugin_contract_floor stay, so the release before still finds them. This daemon
-- writes none of them. The release before reads a start with no key as a start with no least contract.
--
-- There is no down file. The way back is the transaction below (migrations.WayBack), run with every daemon
-- of the database stopped. It deletes this migration's version row, so a roll forward runs this file
-- again. The notices and the keys do not come back. Each statement runs again with no error.
--
-- begin;
-- delete from schema_version where version = 20270102064009;
-- commit;
delete from outbox where kind = 'notice' and payload->>'kind' = 'refresh-held';

update outbox set payload = payload - 'minPluginContract'
  where kind = 'supervise' and payload ? 'minPluginContract';
