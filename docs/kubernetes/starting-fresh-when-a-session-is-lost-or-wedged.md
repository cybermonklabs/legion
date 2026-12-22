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

That needs an Oh My Pi build with the router, which gives extensions `ctx.models.recordFailure`.
The worker build in `.omp-pin` has this router.
The prior worker build (`18.18.6-sami.20261219-064046`) also has it.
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
— and whatever task the claim owed has gone again either way.
Neither of the daemon's two sentences resets the claim's run of provider errors, since neither says the session was shortened.
A task whose prompt Oh My Pi had accepted when the compaction was asked for is sent once: the handoff aborts no turn, so that prompt's turn is the task's.
So is a prompt that reaches Oh My Pi while the handoff runs: Oh My Pi parks it until the handoff ends, and the daemon keeps a send whose prompt it wrote and whose wait ran out meanwhile as the task's prompt rather than sending it again.
A send that runs out before its prompt is written sent nothing, so the task stays owed and goes at the next send.
The command's `--wait` bounds the whole call, one minute by default, as it does for every `legion claims` command, and the daemon goes on with a compaction that outlasts it.
The daemon bounds that model call over the whole transcript at ten minutes (`runtime.CompactTimeout`).
While compaction runs, the claim is stored as `working` and shown as `running` with `inTurn` set. Task delivery waits, a second compaction is refused, and a fresh session is refused `CLAIM_IN_A_TURN` without probing the process.

A session the compaction left refused is the fresh session's, and so is a claim stored working that no process stands behind, which the compaction refuses by name:

```sh
legion claims retry --claim <token> --operator-token-file <file> --fresh-session
```

It reaches a claim whose agent is registered, ready or idle, one that is failed or queued, and one stored working that no process stands behind (`freshSessionEffect`, `packages/daemon/internal/api/recoveries.go`).
A stop leaves the claim queued with its session recorded. A fresh session ends the old session if it still runs, leaves its record behind, and starts the claim in a new session.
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
If the machine refuses the fresh session because it finds the claim working, the daemon checks again and answers from that second read. If the claim is no longer working or its process is gone on the second read, the claim moved during the request: the daemon answers `CLAIM_UNSETTLED` and does not start it. The compaction gives that code if the machine refused the claim as working but its next view is no longer working.
Both refuse a launch in flight and a claim stored working under a parked relaunch (`CLAIM_UNSETTLED`). A fresh session can retry a launch waiting for its failed-launch budget to reset. A queued claim takes a fresh session, not a compaction.
Where the read finds no process behind a claim stored working the two part: the fresh session reaches that claim, and the compaction refuses it `CLAIM_NOT_RUNNING`, naming `fresh_session` (`legion claims retry --fresh-session`) as what starts it again, because it has no agent to ask and no session to compact.
The project's own controller claim is the one exception: the fresh session refuses it in every state, and the daemon's controller keeper ends a turn of a controller stored working only once that turn has stayed open longer than `controller_turn_bound_minutes` (90 by default, `0` off), so the compaction names the operator's `legion claims stop --claim <token>` instead, which waits for no bound, after which the keeper launches the queued controller.
Each refusal says what the claim is doing when it is given, and which operation reaches each state `legion claims list` shows: it names no report, turn, hold or relaunch to come, and ends by telling the caller to ask again later and read the claim's state in that list.
The compaction refuses three more: a claim that is queued or failed, which runs no session to ask and whose refusal names what starts it again, the fresh session for a workflow role and the daemon's controller keeper for the project's own controller claim, a claim whose agent has registered and is not ready yet, which has no session to ask either and which the fresh session reaches, and a claim whose role runs on the Claude Code harness, which has no Oh My Pi session to compact at all.
The project's controller holds both as tools of its own, `compact (issue, role)` and `fresh_session (issue, role)`, which name the agent by its issue and role and send no token of its claim.
The daemon routes a `provider-errors on <KEY>` alert outside the controller, as it routes every other alert.
The daemon serves both, and the two other actions on an agent, `POST /legion/v1/agents/stop` and `agents/retry`, to the project's controller alone: every other grant, an architect's included, is refused `403 CONTROLLER_REQUIRED` before any claim is read (`agentDoor`, `packages/daemon/internal/api/agentdoor.go`).
Each of those four HTTP routes takes `issue` and `role`, which reach the claim that works that role's step of the issue, and an optional `claim`, the token of one agent's claim (API entry 20261202110122, `agent-door-claim`): two claims of one issue can hold one role, the agent of a key on a step of another role beside that role's own claim of an earlier version of the plan, and `claim` names one of the two by its token.
A route refuses a `claim` that is not the token of an agent of that issue `400 INVALID_CLAIM`, answers a token of that form that no claim the daemon supervises holds `404 NO_CLAIM`, and refuses a claim that holds another role than `role` `409 CLAIM_NOT_OF_ROLE`.
For the step's worker, compaction and fresh session check under the claim's lock that the claim still works the step.
If the step already moved, the daemon returns `409`.
The controller's tools do not send `claim` yet: each of the four sends `issue` and `role` alone (`packages/pi-legion/src/tools.ts`), so through them the controller reaches the step's worker and no other claim of the role.
An architect asks the controller with the `legion` tool's `escalate`, which the daemon queues for the controller as an `architect-escalation` notice (`packages/pi-legion/src/tools.ts`); a phase worker asks its architect.
The controller and operator call the same recovery effects. The controller authenticates with a controller grant and the operator with the operator bearer.
The controller's own claim is the exception: the fresh session refuses it in every state, because the daemon's controller keeper starts it. A compaction can shorten its transcript without ending the session.
The controller cannot name its own claim through the controller routes. To compact that claim, use the operator's `--claim` option.
A relaunch the daemon makes of a controller whose session is older than `controller_session_max_age_hours` (72 by default, `0` off) starts a fresh session instead of resuming it, and the daemon stops no live controller for its age.
