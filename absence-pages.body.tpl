**Outcome:** While Dispatch can't tell whether an agent stopped, its pages say so. They show no agent as stopped or unresponsive in that time, and call no claim free that the server would refuse.

**Chain:** this stands on #21931 and lands after it. Its base is that pull request's branch until then, and `main` afterwards.

**Why:** #21931 makes Dispatch answer `absence_unknown: true` while the service that reports native sessions as running is away. The pages passed over that word. They showed an agent that works as unresponsive, and its claim as one that another agent can take, although the server answers such a claim with a 503 (INFRA-9354, `pa-native-absence`).

**Change:** no stack gives that answer before `DISPATCH_NATIVE_FOLLOWERS=on`. Until then only the new read at the end of this list differs.
- **An agent that isn't live gets the grey mark of an unknown state,** and "last seen 26m ago" beside it where the page has that time. One that is live keeps its green mark.
- **The Agents page says "Envoy can't tell right now which agents are running."** above its rows. "No agents are connected." does not stand beside it.
- **The holder of a claim reads "Running state unknown",** with the time it was last seen. This also holds on an issue that the page read before the outage.
- **The words of a route no longer blame the listener** when the reason is `absence_unknown`. They say that Envoy can't tell which agents are running.
- **One rule decides all of it,** in the agent registry of the web app (`agent-registry-store.ts`), so each name, chip and list agrees.
- **One small read is new.** A page that holds the whole list of agents reads the word from `GET /api/v2/agents?limit=1`, as often as that list, since `GET /api/v1/agents` has no place for it. If that read fails, the page counts it as "not known".

![The Agents page with one live agent and one last seen 26 minutes ago, under the line "Envoy can't tell right now which agents are running."](PICTURE)

The picture shows the running page with the answers of the test server, since no stack gives this answer yet.

**Proven by:**
RUNS

**Not proven:**
- A running stack: none sets `DISPATCH_NATIVE_FOLLOWERS`, and none runs the read service yet.

**Known limit:** an issue that the page read before the outage keeps the old words for its route until the page reads the issue again. Its claim does not.

**Rollout:** no order. The pages read a missing `absence_unknown` as "known", so they work with a server of either release.

## Verification

- **The rule, with a live, an old and a missing agent:** `web/src/features/refs/agent-registry.test.tsx`.
- **The Agents page:** `web/src/features/agents/AgentsPage.test.tsx`.
- **The holder of a claim:** `web/src/components/list/holder.test.tsx`.
- **The recordings:** five browser rows were recorded again with `e2e:stub:record`, since each of them now makes the new read. They are in `inbox-drawer.stub`, `inbox-search.stub`, `inbox-threads.stub` and `keyboard.stub`.

Checks: `dispatch results --issue INFRA-9354`, at `HEADSHA`.
