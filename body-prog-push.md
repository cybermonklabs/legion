**Outcome:** an agent in Oh My Pi, Claude Code or Codex can send a message while no Envoy listener answers, and a message that can't be stored at once is kept and sent later by the session itself.

**Why:** today `envoy_send` and `envoy_publish` go through the listener on the machine, so a break of that one program stops every agent there from sending (INFRA-7055). #22321 gave the library its part. This gives the programs theirs.

**Change:**

- **Who it is for:** a session on the native path whose token says `envoy_sends: own`. No token says that yet, so nothing changes at the merge. Every other session sends through the listener as before.
- **What the agent reads:** `sent` once the message is stored. If it can't be stored within ten seconds, the agent reads that the session keeps the message under its id, sends it by itself, and that the agent must not send it again. It hears of that message again only if it can't be sent, and then whether it may have arrived.
- **The recipient:** the session asks the listener for two seconds whether the recipient exists and runs, and whether it hands messages for it on. Without an answer, or from an older listener, it sends all the same and says that nobody looked. If Envoy knows no such session, the tool says so and stores nothing. If the listener hands the message on, as for a stopped agent of Legion, it goes through the listener as before.
- **A call with an `idempotency_key`** goes through the listener as before, so a repeat of it under the same key is found whichever way its first call took.
- **When the listener cannot read its stores,** the view answers as its send route does. Where it cannot read the session or the log, both answer 503. Where it cannot read Legion's agents alone, the send route answers 404 and the view `unknown`, so the tool says that nothing was sent. Only a caller that a private project's rule holds gets 503 from both there.
- **`envoy_publish`** takes the topic of a role or of a team, and refuses every other one with the topic's name.
- **At the end of a program** it has a short time for what it still keeps: one second in Oh My Pi, two in Claude Code, and no longer than the saves in Codex. It names each message that isn't stored on the terminal and in the log.
- **Subagents:** a `task` subagent of Oh My Pi sends over its parent's connection under its own private address. Where its send goes through the listener, as one with an `idempotency_key` does, the listener takes it only with the parent's own token: a caller without one reads the same 403 for a parent that is hidden as for one that does not exist.
- **An answer to such a subagent** from a session that still sends through the listener is stored while the parent runs. The listener cannot see whether the subagent still exists. For a stopped parent the sender reads 409, and for an unknown or hidden one 404.

**Proven by:**

- **The tools' answers:** `src/host/own-sends.test.ts` has a case for each way in which a send can end, with the text that the agent reads.
- **The programs:** `host-records-native.test.ts` (Oh My Pi) and `claude-native-mail.test.ts` (Claude Code) run the real plugin against the library's stand-in: a message that the session stores, a subagent's messages until the right is taken away, and the messages named at the end.
- **The listener's answer:** `native_recipient_test.go` asks for a recipient that runs, is silent, has stopped, is handed on, is unknown or may not be seen, and sends from a subagent, to one, and as an invented one. `hidden_target_test.go` compares the view's answer with the send's, also while the listener's stores cannot be read.
- **The runs:** TARGETS at this head, among them the types and the library's order searches (run `RUN`). `bun_test_codex_working_copy` runs only in CI.

**Not proven:** no run with an auth service that says `own`, since none does yet. INFRA-7055's Verification has that check, on staging.

## Contract change census

- **`GET /v1/registry/<id>` has a new view,** `?view=recipient`. Its one caller is `EnvoyClient.findRecipient`, for the three programs. Without the view the route answers as before, so Dispatch and every other reader see no change. A listener from before this change answers 400 to the view, and the tools then say that nobody looked. Searched: `/v1/registry/` and `view=recipient` in this repository.
- **`SessionTransport` has two more members,** `sends` and `finishSends`. Only `openSessionTransport` makes one. The tests' stand-in has both (`test/native/stand-in-library.ts`). Searched: `SessionTransport` in `packages`.
- **The description of `envoy_publish`** says "can skip" where it said "skips" for a message whose sender holds the role: the role service decides that now and then otherwise.
- **The details of the two tools** have one new form, for a kept message: `stored: false` and `kept_by_session: true`. Searched: `kept_by_session` in this repository, and `details` beside `event_id`, `stored` and `recipient` in the two programs: each only writes them.
- **Order of the rollout:** this can go in before the auth service says `own`. A stack says it only after the old way has ended there for every agent.

Checks: `dispatch results --issue INFRA-7055` at `8b2c840953cc8b67bc1cccc95d4a97560bf7bf3a`.
