**Outcome:** While Dispatch can't tell whether an agent stopped, its pages say so. They show no agent as stopped or unresponsive in that time, and call no claim free that the server would refuse.

**Chain:** this stands on #21931 and merges after it. Its base is that pull request's branch until then, and `main` afterwards.

**Why:** #21931 makes Dispatch answer `absence_unknown: true` while the service that reports native sessions as running is away. The pages passed over that word. They showed an agent that works as unresponsive, and its claim as one that another agent can take, although the server answers such a claim with a 503 (INFRA-9354, `pa-native-absence`).

**Change:** no stack gives that answer before `DISPATCH_NATIVE_FOLLOWERS=on`. Until then only the new read at the end of this list differs.
- **An agent that isn't live gets the grey mark of an unknown state,** and "last seen 24m ago" beside it where the page has that time. One that is live keeps its green mark.
- **The Agents page says "Envoy can't tell right now which agents are running."** above its rows. It does not say "No agents are connected." in that time.
- **The holder of a claim reads "Running state unknown",** with the time it was last seen. This also holds on an issue that the page read before the outage.
- **The words of a route no longer blame the listener** when the reason is `absence_unknown`. They say that Envoy can't tell which agents are running.
- **One rule decides all of it,** in the agent registry of the web app (`agent-registry-store.ts`), so each name, chip and list agrees.
- **One small read is new.** A page that holds the whole list of agents reads the word from `GET /api/v2/agents?limit=1`, as often as that list, since `GET /api/v1/agents` has no place for it. If that read fails, the page counts it as "not known".

![The Agents page with one live agent and one last seen 24 minutes ago, under the line "Envoy can't tell right now which agents are running."](PICTURE)

The picture shows the page of this branch with the answers of the repository's test server (`bun run ui --scenario absence-unknown`), since no stack gives this answer yet.

**Proven by:**
- **The whole web app's unit tests, the types, lint and the checks, with the replay of three of the recorded rows:** 155 of 155 pass (`20270102T092652Z-caf45d3f3b00-5bc3`).
- **The Agents page, the issue page, the composer and the lists of agents in the browser:** 20 of 20 parts pass (`20270102T073100Z-4ef2423d4a99-7a2d`).
- **The recordings and the rows that replay them:** 9 of 9 pass, with lint and format (`20270102T080824Z-92f60707e9b0-c2e7`).
- **The reads that each page makes, counted in the browser:** 12 of 12 parts pass (the same run).
- **The page itself:** the picture command of the repository finds both texts at 1440 and 390 wide, and each answer keeps to the API contract (`20270102T093513Z-caf45d3f3b00-80a6`).

The first run and the picture are at this head. The browser runs are at `4ef2423d4a99` and `92f60707e9b0`, before the last join with `main`. Since `4ef2423d4a99` this change itself gained only the five recordings and one line of a test.

**Not proven:**
- A running stack: none sets `DISPATCH_NATIVE_FOLLOWERS`, and none runs the read service yet.

**Known limit:** an issue that the page read before the outage keeps the old words for its route until the page reads the issue again. Its claim does not.

**Rollout:** no order. The pages read a missing `absence_unknown` as "known", so they work with a server of either release.

## Verification

- **The rule, with a live, an old and a missing agent:** `web/src/features/refs/agent-registry.test.tsx`.
- **The Agents page:** `web/src/features/agents/AgentsPage.test.tsx`.
- **The holder of a claim:** `web/src/components/list/holder.test.tsx`.
- **The recordings:** five browser rows were recorded again with `e2e:stub:record`, since each of them now makes the new read. They are in `inbox-drawer.stub`, `inbox-search.stub`, `inbox-threads.stub` and `keyboard.stub`. For this run alone the recorder waited for 5 quiet seconds (`QUIET_MS` in `e2e/stub/recording.ts`). With its 1.5 seconds, one of the rows lacked a read that its last key starts.

Checks: `dispatch results --issue INFRA-9354`, at `caf45d3f3b00`.
