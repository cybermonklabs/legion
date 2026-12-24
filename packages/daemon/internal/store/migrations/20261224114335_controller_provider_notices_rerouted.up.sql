-- 20261224114335_controller_provider_notices_rerouted.up.sql — no queued provider-errors notice to the controller.
--
-- The release before told the project's controller of each run of provider errors as well as the
-- issue's architect: a `controller_notice` row of kind `provider-errors` that names the claim. This
-- release tells only the issue's architect (workflow_supervision.go's providerErrorRunReached queues
-- a `notice` row of the same kind), and tells no one of the errors of the tree's own architect.
-- So each controller provider notice still queued becomes the `notice` row that route queues: the
-- same payload, which the architect's notice executor reads, published afresh. A notice of the
-- tree architect's own errors, which that route never queues, is deleted.
--
-- The way back turns each rerouted row into a controller notice again. A rerouted row keeps the
-- claim it named, and a notice this release queues names none, so the claim tells them apart. The
-- deleted notices of a tree architect's errors are not restored.
--
-- begin;
-- update outbox set kind = 'controller_notice'
--   where kind = 'notice' and payload->>'kind' = 'provider-errors' and payload ? 'claim';
-- delete from schema_version where version = 20261224114335;
-- commit;
delete from outbox o
  where o.kind = 'controller_notice' and o.payload->>'kind' = 'provider-errors' and o.payload->>'role' = 'architect'
    and exists (select 1 from issues i where i.key = o.issue and i.tree = o.issue);
update outbox
  set kind = 'notice', first_publish = null
  where kind = 'controller_notice' and payload->>'kind' = 'provider-errors';
