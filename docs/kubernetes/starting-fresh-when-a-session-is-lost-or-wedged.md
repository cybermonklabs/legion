# Starting fresh when a session is lost or wedged

A provider's failure of a turn asks nothing of the operator.
One rule holds for every fallback, whichever model fell back to whichever: the session stays the same, the turn goes on on the next model of the deployment's own `retry.fallbackChains` that is not cooling, the model that failed cools for a fixed time, and the first turn after that cooldown ends serves on the role's own model again, in the same task and with no prompt of the daemon's between.
A run keeps the route it started on, so a run that serves a fallback ends before the request that opens its next turn once the router would choose the role's own model for it, and the session goes on with the task in a new run on that model (`#returnToRequestedModel`, `session/agent-session.ts` of the pinned build).
The host ends that fallback run as one it goes on from, so the plugin reports no refusal and no settled turn for it (`extensions/legion-model-fallback-omp.test.ts`, "a fallback run hands the task back").
That holds for any of the four providers' content filters (Anthropic's, OpenAI's, Google's and Amazon Bedrock's), OpenAI's `cyber_policy` refusal apart (below), and for every error Oh My Pi walks its chain for, a rate limit or an overload among them.
One router in Oh My Pi (LINUX-2309) chooses the route each run serves on, keeps every cooldown and makes every return; the plugin makes no switch of model and keeps no cooldown, no deadline and no return of its own (`packages/pi-legion/src/model-fallback.ts`).
A person's `/model` sent to the session while a fallback run serves takes effect the same way: the run ends before the request that opens its next turn once the router would choose the model the switch named, and the task goes on in a new run on that model, in the same task and with no new prompt (`extensions/legion-model-fallback-omp.test.ts`, "a person's /model").
On a build from before `18.18.6-sami.20261211-212232` such a switch waited for the run to end, and held the return back with it.
Oh My Pi's settings set how long each cooldown is; Oh My Pi's own handling of OpenAI's `cyber_policy` refusal starts none, and what the plugin records of a content-filter refusal that settles is `settled` in `packages/pi-legion/src/model-fallback.ts`.
In Oh My Pi's changelog's words at the pinned build: "An OpenAI `cyber_policy` refusal ends the request it answers, and that same request's fallback walk skips its remaining OpenAI candidates and the chat candidates whose family the catalog cannot tell (a web search engine and an on-device model are not skipped: they never reach OpenAI), going on to a candidate of another family if it has one, else returning the refusal", and "the refusal cools no route" (`packages/coding-agent/CHANGELOG.md`; `RefusalWalk`, `packages/ai/src/refusal-walk.ts` of the pinned build).
Nothing else ends a cooldown: no prompt of the daemon's, no message, no input.
Where the failed turn goes on depends on what the failed reply already holds.
A refusal or an error whose reply holds nothing a replay could repeat, only thinking or text not yet shown, is Oh My Pi's: its router serves the same turn again on the next route that is not cooling, so that turn goes on.
A reply that already holds shown text, a generated image, a provider's server-side tool call or a tool call of its own cannot be replayed (`#hasReplayUnsafeOutput`, `session/turn-recovery.ts` of the router's build), so Oh My Pi ends the turn there, refused, and cools nothing.
For a content filter there the plugin records that failure with Oh My Pi (`ctx.models.recordFailure`, of the route that served the turn, with the provider's error text) and does nothing else: Oh My Pi cools that route for the backoff the text reads as, five minutes for a text that names no rate limit, and a longer cooldown the route already has stands.
OpenAI's `cyber_policy` refusal is the one content filter the plugin records nothing for: it is about the content of the one request OpenAI refused, not about the route, so it adds no cooldown, and the router chooses the route of the session's next run as it does for any run (`packages/pi-legion/src/model-fallback.ts`, `recordable`).
For a refusal the plugin records, the turn that was refused stays refused, and the session's next run, the daemon's task sent again or the next message, serves on the next route of the chain that is not cooling (`extensions/legion-model-fallback-omp.test.ts`, "a refusal after streamed text").
A run on the model that refused sends the session's history to it again, the content it refused included, so the turn may be refused again; how often is not measured.
If it is, that model cools again, unless the refusal is OpenAI's `cyber_policy`, which cools nothing.

The Oh My Pi build named by `.omp-pin` provides the router API `ctx.models.recordFailure` that the extension uses.
A build with the router from before `18.18.6-sami.20261209-063202` makes the return only at the session's next run: a task whose run goes on for hours stays on the fallback for all of it.
On a build without it, such as an older release that an operator's own `omp_invocation` names for a tmux daemon or for `legion controller start`, the plugin records nothing and logs one warning for each such refusal, OpenAI's `cyber_policy` refusal apart, for which it logs nothing, and that build's own fallback is all the session has: after a refusal that lands after the text, the session's next turn goes to the model that refused.
Before its router serves the turn on the next route, Oh My Pi sends a classifier refusal (Anthropic's `refusal` stop) to the model that refused it up to two more times, at once and inside `retry.maxRetries`; an OpenAI `cyber_policy` refusal it never sends again.
A rate limit (HTTP 429) on a route whose chain holds another route the router could serve the turn on now reaches the router after one request on Anthropic Messages, OpenAI chat completions, OpenAI Responses, Azure OpenAI Responses and GitLab Duo, from `18.18.6-sami.20261214-190520` (its `retryRateLimits` stream option); an earlier build's provider sent it again first, up to 10 times on Anthropic Messages, about a minute each time the session tried that route.
A session whose chain holds no such route keeps the provider's own retries, and a 429 that Anthropic Messages answers by changing the request (dropping fast mode, or the subscription's slow lane) still sends that changed request.
A deployment sets its `retry.fallbackChains` where it keeps its settings (the operator's `overlay.yml`, or a `role_config_files` overlay of its own), and no `retry.fallbackRevertPolicy`: the router's build has no such setting, since its router makes every return.

Two commands replace what a provider keeps refusing, and the compaction is the first of them, because a new session loses what the old one held — what the worker learned of its issue, and what it had not pushed or written down yet:

```sh
legion claims compact --claim <token> --operator-token-file <file>
```

It has the claim's Oh My Pi session write a handoff document of itself and then sends the claim whatever task it owes again, however much of the provider-error ladder's wait was left:
the claim keeps its session, its workspace and everything it knows of its issue, and what goes is the length of the transcript the provider is asked to read.
The daemon asks with Oh My Pi's `handoff` request, never its `compact` request:
Anthropic refuses the summary request `compact` sends for a long Claude session (`Refusal (reasoning_extraction)`, dispatch://INFRA-5798), and accepts the handoff, which sends the live system prompt, tools and turns.
Oh My Pi commits the handoff document as the session's compaction entry, method `handoff`, on the same session.
The daemon's instructions (`compactInstructions`, `packages/daemon/internal/api/compact.go`) are the focus the document is written to, and they keep the reviewer's entry in it.
The answer says whether the session was shortened and, when it was not, why
— Oh My Pi's own words for a handoff it refused, such as `Cannot hand off while a response is in progress` or `Nothing to hand off (already compacted)`, the daemon's `Oh My Pi made no handoff document. The session did not change.` for a handoff Oh My Pi answered with success and no document, the daemon's `Oh My Pi gave a handoff result that is not an object. The daemon cannot say if the session changed.` for a success whose data is a boolean, a number, a string or an array, and the daemon's for a wait that ran out or a transport that failed
— and whatever task the claim owes goes again either way.
Neither of the daemon's two sentences resets the claim's run of provider errors, since neither says the session was shortened.
A task whose prompt Oh My Pi had accepted when the compaction was asked for is sent once: the handoff aborts no turn, so that prompt's turn is the task's.
So is a prompt that reaches Oh My Pi while the handoff runs: Oh My Pi parks it until the handoff ends, and the daemon keeps a send whose prompt it wrote and whose wait ran out meanwhile as the task's prompt rather than sending it again.
A send that runs out before its prompt is written sent nothing, so the task stays owed and goes at the next send.
The command's `--wait` bounds the whole call, one minute by default, as it does for every `legion claims` command, and the daemon goes on with a compaction that outlasts it.
The daemon bounds that model call over the whole transcript at ten minutes (`runtime.CompactTimeout`).
While it runs the claim reads `working`, the daemon's one word for a busy agent, so the ladder's re-send and any newer task wait for its end, a second compaction is refused in its own words, and a fresh session is refused `CLAIM_IN_A_TURN`, since a claim whose session is being compacted is read before its process and the compaction in flight owns what becomes of its agent.

An agent whose program the launcher of its pod runs itself (`acp_roles`, first Claude Code) is compacted by that program.
The daemon asks the launcher (`launcher_compact`), and the launcher gives the program its `/compact` command with the daemon's instructions, in a turn of its own.
The answer says that the conversation was shortened only when the program says that its compaction completed, and otherwise gives the program's reason.
The launcher does not try a failed compaction again: the caller has the reason, and can ask again.
Work of the agent that failed and waits for its new try keeps that try, also when a compaction fails or is cancelled in between.
A compaction in a turn is refused `CLAIM_IN_A_TURN`, and the refusal names that turn.
The controller can cancel it (`POST /legion/v1/claims/cancel-turn` with the `turn`), which ends the turn as a person's stop does: the launcher starts no new try, and the agent stays with its conversation.
`ORDER_OUTCOME_NOT_KNOWN` means that the launcher's answer did not come, so the agent can have followed the order.

A session the compaction left refused is the fresh session's, and so is a claim stored working that no process stands behind, which the compaction refuses by name:

```sh
legion claims retry --claim <token> --operator-token-file <file> --fresh-session
```

It reaches a claim whose agent is registered, ready or idle, one that is failed or queued, and one stored working that no process stands behind — one idle between the ladder's sends, one an operator stopped (`legion claims stop` leaves the claim it stops queued, its session kept), a failed one, a dead architect its project's controller has no other way back from, and an architect, a root's or a child's, as much as a phase worker (`freshSession`, `packages/daemon/internal/api/freshsession.go`).
It ends the claim's session where the request arrives — a live agent and the claim no process stands behind alike — forgets the session that claim recorded, and starts it again.
A phase worker comes back with the task of the phase its issue stands in now, and an architect with its catch-up: a root's architect with its whole tree's, and a child's own architect with its issue's and every issue's under it.
A claim no process stands behind comes back with the task its dead turn held, which that end takes back and its start sends again.
A forget or a start the machine refuses after this request stopped the claim is answered 200, with that refusal and the state it left the claim in named in `phaseNotRestarted` and printed under the claim's own line, because the request changed the claim: a claim the refused step left in any state, such as `launching` with its launch tried again at the probe interval, is read in `legion claims list` before anything more is asked of it.
No recovery here needs an edit of the daemon's store.

Both read the claim's process at the runtime, at the moment of the request, rather than the daemon's memory of an older report, which a daemon restart forgets, so what that read found is what answers a claim the daemon records as working.
That read records what it finds as the sweep's own report of the process would, so a read that finds the process running and clears a death charge writes the claim as the daemon holds it, in the same write that report makes.
Where it finds the process alive over a compaction a false death dropped whose end already came, the read also does what that compaction's end would have done — giving the claim back and sending the task it owes, running what was held for that end (a stale-plugin relaunch, whose ready then sends the task), or leaving the claim working for a turn that started under the compaction; otherwise it stops, forgets, takes back and starts nothing, and the refusal it answers does none of those either way.
Both refuse such a claim `CLAIM_IN_A_TURN` where the read finds the process running, since compacting or stopping a claim in a turn would cut that turn off and that turn may be the one that ends the run of refusals.
Where the claim is no longer stored working after that read, as when the read gave it back from a compaction a false death dropped, both still answer `CLAIM_IN_A_TURN`, with a sentence that says the claim is no longer stored working and names its state.
A claim whose session is being compacted takes that code too: it is answered before any process is read, because the compaction in flight owns what becomes of its agent.
A claim whose process the runtime would not answer for is refused `CLAIM_UNSETTLED`, and the refusal says the read was not answered: an unread process may be a running one, and it may be a dead one, so the claim is left exactly as the request found it, with nothing stopped, nothing forgotten and nothing started.
A claim stored working that records no process to read takes that code too, and its refusal says no process is recorded.
So does a claim that moved under the request where the daemon finds it no longer working or its process gone once more: the fresh session reads its process again when the machine refuses its stop and otherwise answers what that second read finds, and the compaction gives that code where the machine refused it as working and the claim is no longer stored working; either says the claim moved and changes nothing of it.
Both refuse a claim between states, queued or with a launch in flight, and a claim left working under a relaunch the daemon's wake pacing parked, which has a launch in flight as much as those two (`CLAIM_UNSETTLED`).
Where the read finds no process behind a claim stored working the two part: the fresh session reaches that claim, and the compaction refuses it `CLAIM_NOT_RUNNING`, naming `fresh_session` (`legion claims retry --fresh-session`) as what starts it again, because it has no agent to ask and no session to compact.
The project's own controller claim is the one exception: the fresh session refuses it in every state, so the compaction names the operator's `legion claims stop --claim <token>` instead, after which the keeper launches the queued controller.
Each refusal says what the claim is doing when it is given, and which operation reaches each state `legion claims list` shows: it names no report, turn, hold or relaunch to come, and ends by telling the caller to ask again later and read the claim's state in that list.
The compaction refuses three more: a claim that is queued or failed, which runs no session to ask and whose refusal names what starts it again, the fresh session for a workflow role and the daemon's controller keeper for the project's own controller claim, a claim whose agent has registered and is not ready yet, which has no session to ask either and which the fresh session reaches, and a claim whose role runs on the Claude Code harness behind a shim, which has no Oh My Pi session to compact at all.
The daemon routes a `provider-errors on <KEY>` alert outside the controller, as it routes every other alert.
The daemon serves compaction, fresh session, stop, retry and the cancel of a turn to the project's controller alone.
The routes refuse every other grant, including an architect's, with `403 CONTROLLER_REQUIRED` before reading the claim (`agentDoor`, `packages/daemon/internal/api/agentdoor.go`).
For each of these actions, pass the agent token from `read_state` as `claim`.
In a shell of its own session the controller gives four of its orders with commands:

```sh
legion controller cancel-turn --claim <token> --turn <turn>
legion controller compact --claim <token>
legion controller new-conversation --claim <token>
legion controller replace-pod --issue <KEY>
```

Each command logs in with the secret that the controller was started with (`POST /legion/v1/grants` with `secret` alone), which it reads from the file that `LEGION_CONTROLLER_SECRET_FILE` names, or `LEGION_BOOT_TOKEN_FILE` in the session of a controller that the daemon launched.
A later start of the controller replaces that secret, and the daemon then answers `403 INVALID_CONTROLLER_CAPABILITY`.
`cancel-turn` without `--turn` changes nothing, and the refusal names the turn that runs.
`compact` waits for its answer until the daemon stops waiting for the compaction (10 minutes); the other three wait 1 minute.
`--wait` changes it.
For a claim that an order names, the daemon reads the issue and role from that claim.
It returns `404 NO_CLAIM` for an unknown claim, a claim outside the project, or the controller's own claim.
For the step's worker, compaction and fresh session check under the claim's lock that the claim still works the step.
The compaction of an agent that the pod's launcher runs has no such check: it changes the conversation alone, and `dispatch start-task` asks the daemon which task the agent may work.
A fresh session that cancels a start in flight checks at the cancel, before taking the lock.
If the step already moved, the daemon returns `409`.
An architect asks the controller with the `legion` tool's `escalate`, which the daemon queues for the controller as an `architect-escalation` notice (`packages/pi-legion/src/tools.ts`); a phase worker asks its architect.
The controller's compaction and fresh session have the operator's effect, codes and answer, and only the authentication differs.
The keeper launches the project's queued controller and retries a failed controller claim.
The operator can compact the controller's transcript while keeping its session and process.
The controller cannot target its own claim through these actions.
So the operator's `--claim` is the one way onto that claim.
A relaunch the daemon makes of a controller whose session is older than `controller_session_max_age_hours` (72 by default, `0` off) starts a fresh session instead of resuming it, and the daemon stops no live controller for its age.
The age counts from the time in the session's ID, or from the session's first registration where the ID tells no time, as with Claude Code.
