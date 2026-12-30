-- 0032_controller_claim.up.sql — the project controller's claim, which the daemon holds when it
-- launches the controller itself (`controller: daemon`): on the role `controller`, with no issue and
-- no tree. The role check is one list, so it names every role; the shape check holds the controller
-- role and the empty issue and tree together, so neither a controller claim on an issue nor a
-- workflow claim on none is ever stored.
--
-- Rolling back the image after `controller: daemon` ran. A daemon built before LEGION-592 cannot
-- run against a database a `controller: daemon` daemon used: it lists the controller's claim as
-- an issue keyed "", which every agent's plugin refuses. Nothing deletes a claim row, and that
-- release lists every claim of its project whatever its state or role, so with the row present
-- every agent's read_record fails, and the operator's controller cannot claim either, since its
-- boot check reads the project from GET /healthz before it registers and that release answers
-- the route without a `project` (packages/pi-legion/src/controller-session.ts). So the fallback
-- from `controller: daemon` is `controller: operator` on this release, never the previous image.
-- A revert that cannot be avoided goes in this order, with every check it names:
--
-- 1. Remove `controller`, `runtime.kubernetes.resources.controller` and
--    `runtime.kubernetes.pod.controller_service_account` from legion.yaml: the earlier release
--    refuses each as an unknown key, and without them this release runs `controller: operator`.
--    Restart this release with that file and let it boot once. Do not skip this boot: only this
--    release ends the stopped controller's registration, and it releases the controller's
--    Sandbox and volume itself, which the earlier release's orphan sweep would otherwise take at
--    its first boot, once step 3 has deleted the claim's row. The boot is done when the
--    operator's token-keyed read, GET /legion/v1/operator/claims?token=legion-<project>-controller
--    with the operator token as its bearer, shows that claim `queued`. If the boot is refused,
--    stop here and follow the refusal, which names the claim.
-- 2. Stop that daemon and wait for its pod to go before touching the row
--    (kubectl -n <daemon namespace> scale deployment <daemon Deployment> --replicas=0, then
--    kubectl -n <daemon namespace> wait --for=delete pod -l <daemon pod labels> --timeout=5m):
--    the earlier release must not run beside it for the same project, and a running daemon may
--    reload and write the claim.
-- 3. Read the row, then delete it, by token and never by role, since several projects' daemons
--    can share the database. <project> is legion.yaml's `project` lowercased with every character
--    outside a-z0-9 dropped, so `project: LEGION` gives legion-legion-controller.
--      select token, state from claims where token = 'legion-<project>-controller'
--    must return exactly one row, in state `queued`, or `retired` once the way back of
--    20261225235304_claims_over has run. Then
--      delete from claims where token = 'legion-<project>-controller'
--    must answer DELETE 1, and its pending delivery, if any, goes with it (on delete cascade).
--    If either check shows anything else, do not start the earlier release.
-- 4. Start the earlier release.
--
-- It carries no way back. The procedure above is an operator's, for a deployment that ran
-- `controller: daemon`, and not an automatic rollback statement.
alter table claims drop constraint claims_role_check;
alter table claims add constraint claims_role_check check (role in (
  'architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'controller'));
alter table claims add constraint claims_controller_shape check (
  (role = 'controller') = (issue = '' and tree = ''));
