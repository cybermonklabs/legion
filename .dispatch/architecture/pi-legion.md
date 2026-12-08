---
title: Oh My Pi Legion plugin
parent: legion
depends_on: [envoy-client, contracts, pi-shared]
paths: [packages/pi-legion]
---
`@sjawhar/pi-legion` is the Oh My Pi plugin that a Legion pane loads beside the Envoy plugin.
It holds the Legion lifecycle tool, and the daemon handshake and credential grants for root architects, phase workers and the controller.
It also holds the rebuilt task agents, per-role Legion skills and two pinned community skill packages.
It needs the Envoy plugin's interface from `pi-shared` at the version it speaks, and refuses to run a Legion session without it. The skill-scenario rig's (`scripts/skill-scenarios/rig.sh`) Dispatch database is the pgvector-on-PostgreSQL-18 image Envoy's `internal/testpg` pins, by the same digest.

Its Dispatch client, its listener publisher and the production-Dispatch reader of `scripts/skill-scenarios/` present the `credential` that `ActiveDispatchConfig` and `EnabledEnvoySettings` carry rather than a bearer string, so they work under a deployment whose Dispatch token is the secrets broker's DPoP-bound access token.

The controller-p0 scenario's credential judge reads each string field of every Dispatch write in both OpenAPI documents, except the fields `scripts/skill-scenarios/controller-dispatch-fields.ts` leaves out with a reason, such as the issue keys of the read-only delivery-rank request.

Dispatch requests it makes, the handoff record's read among them, name it in their `User-Agent` as `pi-legion/<version>`, from its own `package.json` (`PI_LEGION_USER_AGENT`, `extensions/legion.ts`). It still calls `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`.

Role resources always use the rebuilt catalog, whatever the launch variable says.
The manifest names its skill directory under `legion.skills`, not `omp.skills`, so Oh My Pi gives no session a skill of the plugin by itself.
The `resources_discover` hook gives each session its row of `role-skills.json` as one directory of links (`src/role-skills.ts`, `sessionSkills`).
A selected skill that pi-shared's model-invocation policy names (`modelInvoked`) is a private directory there instead: its `SKILL.md` drops the release's `disable-model-invocation` line, so Oh My Pi lists it to the role, and its other entries link to the release's.
Skills from the repository, deployment and Envoy plugin remain visible beside that row.
The controller the daemon launches works no checkout, so its registration carries its default repository's skills, and the hook also returns their `.omp/skills` and `.claude/skills`, which `src/repository-skills.ts` writes into a private directory.
The plugin pins and bundles `superpowers` and `compound-engineering` (`dependencies`, `bundledDependencies`), and runs no extension or start text of either.
A role the deployment defines gets the implementer's Legion skills alone.
All sessions discover one canonical task-agent set in `agents/`, with no second extension root or same-name overlay.
Both controller launch forms set `controllerProcess` on the shared bridge, enabling pi-envoy's inbound filter.
The controller always reads back daemon notices with its grant (`src/controller-notice-reader.ts`, `readControllerNotice`).
After compaction and restart, its first model request carries its job and open records (`src/controller-open-records.ts`).
It reads them from Dispatch again each time: the issues labelled `person-request`, their asks, and the records closed since the last read.
Each controller tool call ends at its stall limit's call bound (`callBoundMs`).
The `legion` tool gives an architect `escalate`, which queues a request for its project's controller (`POST /legion/v1/escalations`).
A root architect's stall watch tells the daemon when it stops short of freeing a stuck tool call (`POST /legion/v1/stall/stopped`).
