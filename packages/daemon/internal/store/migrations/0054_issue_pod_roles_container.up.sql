-- 0054_issue_pod_roles_container.up.sql — an issue pod runs every workflow role in one container,
-- `roles`, so a process locator of an issue pod's role names that container (runtime.Locator's
-- Validate refuses any other). A daemon of the layout before it stored each role's locator naming a
-- container of the role's own, the claim's role; this rewrites those to `roles`, in both tables that
-- keep a locator, so the rows load. The controller's pod still runs its one container `controller`,
-- and its locators are left as they are; a tmux locator carries no sandbox member. The pod such a
-- locator names keeps running the previous layout until its next launch, which the runtime makes
-- replace it (sandbox.movedLayout).
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack), run with this release's daemon stopped, before each issue Sandbox is
-- returned to the earlier layout's template. It gives every issue pod's locator back its role's
-- container, so the earlier release loads it, and deletes this migration's version row, so a later
-- upgrade back to this release applies this file again and rewrites every claim the earlier
-- release launched in the meantime.
--
-- begin;
-- update claims set locator = jsonb_set(locator, '{sandbox,container}', to_jsonb(role))
-- where locator->>'runtime' = 'sandbox'
--   and locator->'sandbox'->>'container' = 'roles'
--   and role <> 'controller';
-- update claim_capabilities cc set locator = jsonb_set(cc.locator, '{sandbox,container}', to_jsonb(c.role))
-- from claims c
-- where c.token = cc.claim_token
--   and cc.locator->>'runtime' = 'sandbox'
--   and cc.locator->'sandbox'->>'container' = 'roles'
--   and c.role <> 'controller';
-- delete from schema_version where version = 54;
-- commit;
update claims
set locator = jsonb_set(locator, '{sandbox,container}', '"roles"')
where locator->>'runtime' = 'sandbox'
  and locator->'sandbox' ? 'container'
  and locator->'sandbox'->>'container' <> 'controller';

update claim_capabilities
set locator = jsonb_set(locator, '{sandbox,container}', '"roles"')
where locator->>'runtime' = 'sandbox'
  and locator->'sandbox' ? 'container'
  and locator->'sandbox'->>'container' <> 'controller';
