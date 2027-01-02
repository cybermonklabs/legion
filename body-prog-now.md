**Outcome:** an agent in Oh My Pi, Claude Code or Codex can send a message while no Envoy listener answers, and a message that can't be stored at once is kept and sent later by the session itself.

**Why:** today `envoy_send` and `envoy_publish` go through the listener on the machine, so a break of that one program stops every agent there from sending (INFRA-7055). #22321 gave the library its part. This gives the programs theirs.

**Change:**

- **Who it is for:** a session on the native path whose token says `envoy_sends: own`. No token says that yet, so nothing changes at the merge. Every other session sends through the listener as before.
- **What the agent reads:** `sent` once the message is stored. If it can't be stored within ten seconds, the agent reads that the session keeps the message under its id, sends it by itself, and that the agent must not send it again. It hears of that message again only if it can't be sent, and then whether it may have arrived.
- **The recipient:** the session asks the listener for two seconds whether the recipient exists and runs. Without an answer it sends all the same and says that nobody looked. If Envoy knows no such session, the tool says so and stores nothing. If Legion takes the message on for a stopped agent, it goes through the listener as before.
- **`envoy_publish`** takes the topic of a role or of a team, and refuses every other one with the topic's name.
- **At the end of a program** it has a short time for what it still keeps: one second in Oh My Pi, two in Claude Code, and no longer than the saves in Codex. It names each message that isn't stored on the terminal and in the log.
- **Subagents:** a `task` subagent of Oh My Pi sends over its parent's connection under its own private address.

**Proven by:**

- **The tools' answers:** `src/host/own-sends.test.ts` has a case for each way in which a send can end, with the text that the agent reads.
- **The programs:** `host-records-native.test.ts` (Oh My Pi) and `claude-native-mail.test.ts` (Claude Code) run the real plugin against the library's stand-in: a message that the session stores, a subagent's messages until the right is taken away, and the messages named at the end.
- **The runs:** the 134 Bazel tests that the change reaches pass at this head (run `20270102T075541Z-50905de04dea-6040`). `bun_test_codex_working_copy` is not among them: it runs only in CI. Types, Biome and the library's own 7,582 tests pass at `f8d172a139` (run `20270102T073705Z-f8d172a139dc-3829`), the commit before this head, which adds one test to the log's answers.

**Not proven:** no run with an auth service that says `own`, since none does yet. INFRA-7055's Verification has that check, on staging.

## Contract change census

- **`GET /v1/registry/<id>` has one more caller,** `EnvoyClient.findSession`, and it changes nothing there. Dispatch reads the same route. Searched: `/v1/registry/` in this repository.
- **`SessionTransport` has two more members,** `sends` and `finishSends`. Only `openSessionTransport` makes one. The tests' stand-in has both (`test/native/stand-in-library.ts`). Searched: `SessionTransport` in `packages`.
- **The description of `envoy_publish`** says "can skip" where it said "skips" for a message whose sender holds the role: the role service decides that now and then otherwise.
- **The details of the two tools** have one new form, for a kept message: `stored: false` and `kept_by_session: true`. Searched: `kept_by_session` in this repository, and `details` beside `event_id`, `stored` and `recipient` in the two programs: each only writes them.
- **Order of the rollout:** this can go in before the auth service says `own`. A stack says it only after the old way has ended there for every agent.

Chain: on `INFRA-7055/own-sends-ts` (#22321) at `1f199b90ebc3b09967737096b71e6293dc3ddca8`. It goes to `main` after that one.

Checks: `dispatch results --issue INFRA-7055` at `50905de04deaeecf509ec280dd984b2f1612f224`.
