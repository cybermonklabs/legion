-- 20270101022739_deploys_current_and_receipts.down.sql
--
-- Removes the current flag and the receipt columns of 20270101022739_deploys_current_and_receipts
-- from deploys. Every receipt key goes with them: a row that a receipt stored stays in deploys as
-- an unkeyed observation. Run it with no process of that release serving.
--
-- It runs only before the switch (envoy-dispatch deploy-pointer switch), and refuses once
-- release_pass_receipts holds a row of the pass deploy-pointer-switch. Before the switch no pair
-- holds a receipt and every server reads current by the greatest (deployed_at, id), so the drop
-- changes no answer. After it, deploys.current is the deployment's current build and the receipt
-- columns are its keyed readback, and an image that selects current by the greatest (deployed_at,
-- id) is not a supported rollback target: roll forward to a build that reads current from deploys
-- and serves the keyed readback instead.
--
-- The lock comes before the read: the switch reads deploys before it writes its row, so a switch
-- that commits while this file waits for the lock is seen and refused, not dropped, and one that
-- starts later waits for this file to end.
do $$
declare
	switched timestamptz;
begin
	perform set_config('lock_timeout', '5s', true);
	lock table deploys in access exclusive mode;
	select min(completed_at) into switched from release_pass_receipts where pass = 'deploy-pointer-switch';
	if switched is not null then
		raise exception 'release_pass_receipts records the deploy pointer switch at %, so this deployment reads its current builds from deploys.current and serves keyed receipt readback from the receipt columns of deploys, and a build that selects current by the greatest (deployed_at, id) is not a supported rollback target. Nothing was dropped. Roll forward to a build that reads current from deploys instead.', switched;
	end if;
	drop index deploys_receipt_key;
	drop index deploys_current_pair;
	alter table deploys
		drop constraint deploys_receipt_whole,
		drop column receipt_stored_at,
		drop column order_outcome,
		drop column archive_digest,
		drop column record_key,
		drop column receipt_run_attempt,
		drop column receipt_run_id,
		drop column receipt_repository_id,
		drop column current;
	delete from schema_migrations where version = 20270101022739;
end
$$;
