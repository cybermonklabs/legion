# The answer loop

With `answers` enabled in `legion.yaml`, the daemon can answer a question for a stopped Oh My Pi agent under either runtime.
For each answer it starts the deployment's pinned Oh My Pi in RPC mode and resumes the agent's own session.
Oh My Pi reads the conversation and saves the turn in its own format.
The daemon posts the reply where the question was asked, in the agent's name.
It does not answer for a Claude Code or Codex phase worker.

The code is in `packages/daemon/internal/answer` (`Engine.Answer` and `process`), `internal/omprpc` (the RPC client) and `internal/answerloop` (`Loop.Receive` and `generate`).
The engine disables Oh My Pi's built-in tools and checks the resulting tool list before it sends the question.
It supplies its own `reply` tool and the available tools described below (`hostTools` and `checkTools`).
Before you roll back below the release that answers for a stopped agent, follow [Rolling back below the release that answers for a stopped agent](../rollbacks/sections/rolling-back-below-the-release-that-answers-for-a-stopped-agent.md#rolling-back-below-the-release-that-answers-for-a-stopped-agent).

## The answer loop's configuration

This example selects one route named `anthropic` in the agents' `models.yml`.
Replace the endpoint, model ID and prices with the values for your deployment.
The `conversation_store` in this example is for Kubernetes with `session_store: postgres`.
The `runner_socket` names the runner's Unix socket.

```yaml
answers:
  runner_socket: /run/legion-answers/runner.sock
  routes_file: ./models.yml
  providers:
    anthropic:
      base_url: https://gateway.example/anthropic
      api_key_file: ./anthropic-key
  prices:
    anthropic/example-model:
      input: 5
      output: 25
      cache_write: 6.25
      cache_read: 0.5
  conversation_store:
    dsn_file: ./sessions-dsn
  bounds:
    answer_seconds: 180
    model_calls: 8
    output_tokens: 4000
    gh_seconds: 30
    gh_output_chars: 60000
    gh_calls: 20
    concurrent: 4
    daily_usd: 50
  web_search:
    model: anthropic/example-model
    price_per_search: 0.01
```

- `routes_file` names the agents' Oh My Pi model routes.
  It is required with `providers`.
  Relative paths resolve against the directory of `legion.yaml`.
  The loader checks that each configured provider exists in that file (`resolveAnswers`).
  The engine writes its own `models.yml` and `config.yml` (`Engine.writeConfiguration`).

- `providers` lists the routes the engine may use, by name from `routes_file`, not by API type.
  Each route needs an HTTP or HTTPS `base_url` and exactly one of `api_key_file` and `api_key_command`.
  The engine uses those endpoints and keys in place of the ones in the agents' file (`Engine.routes`).
  Oh My Pi reads a model key when it first needs it and again after a `401`.
  A key command runs in the answering process's environment, not in the daemon's full environment (`keyCommand`).
  If you use the runner, make the command and the files it needs available there.

- `prices` uses the full `<provider>/<model>` ID.
  Give all four prices in USD per million tokens.
  Values must be non-negative.
  The engine sends no prompt on a session whose model has no price (`checkModel`).
  It ends the answer at a call that falls back to a model with no price (`no_price`), so price each model of the agents' fallback chains that an answer may reach.

- `conversation_store` gives the daemon its own connection to the Kubernetes session store.
  Omit this block under tmux.
  See [The conversation stores](#the-conversation-stores) for the connection for each runtime.

- `runner_socket` takes an absolute path and is required for answers in a Kubernetes daemon pod.
  See [The answer runner](#the-answer-runner) for the Kubernetes sidecar contract.

- `bounds` defaults to the values in the example (`defaultAnswerBounds`).
  The limits are seconds per answer, model calls per answer, and output tokens per model call.
  `gh_seconds` and `gh_output_chars` limit each `gh` or `dispatch` call's time and the output the model sees.
  The output limit also applies to web search results.
  `gh_calls` limits `gh` and `dispatch` separately.
  `concurrent` limits the number of conversations the project answers at once.
  `daily_usd` limits when new answers can start.

- `web_search` is optional.
  If set, it requires an `anthropic/<model>` ID and a non-negative `price_per_search` in USD.
  The tool is available only if `providers` names `anthropic`.
  When that provider is configured, `prices` must price the search model as well.

The loop stays off if `answers` is absent, if the block has no providers, or if the Kubernetes store has no connection setting.
On Kubernetes with `dispatch_token_broker: true`, the daemon trades for a short-lived delegation token of the stopped session it registered.
Dispatch records the stopped session as the actor and the daemon as the delegate that made the request.
A refused trade posts no reply; the daemon logs the session and the refusal without trying another credential.
An Envoy reply uses that delegated identity unless the deployment specifies `envoy_token_file`.
When the daemon uses broker credentials for Envoy, upgrade the listener before enabling answers.
It must accept project-scoped registry writes from the daemon so it can route questions to that daemon.

The tmux runtime does not register sessions with verified pod accounts, so the broker cannot delegate their identity.
With the broker and an `answers` block set under tmux, boot and `legion config check` warn and leave the loop off.
Local memory probes can still run without configuring Dispatch.
In a Kubernetes pod, the loop also stays off if `runner_socket` is absent.
For a block that leaves the loop off, the loader reports why.
`legion config check` prints the same warning.
The loader still refuses malformed settings.

The configured loop needs the real `gh` executable (`answersGH`).
Set `LEGION_GH_PATH` to its absolute path or put it on `PATH`.
If `LEGION_GH_PATH` is unset and the first `gh` on `PATH` is a script, boot refuses it.
In the worker image, the real `gh` is `/usr/local/bin/gh`.
The daemon also needs the shared leak check (`answersLeakCheck`).
For Kubernetes it uses the deployment's `leak_check` setting and the host's `LEGION_LEAK_CHECK_TAG`.
For tmux it checks `PUBLIC_LEAK_CHECK`, `public-leak-check.sh` on `PATH`, then the pointer file under the configuration home.

## The conversation stores

Oh My Pi resumes the session by ID (`Engine.process`).
For a database session it receives a DSN file through `OMP_SESSION_SQL_DSN_FILE`.
For a file session it receives the session file's directory through `--session-dir`.

| Runtime and `session_store` | Connection used for answers |
| --- | --- |
| Kubernetes, `postgres` | PostgreSQL URL in the file that `answers.conversation_store.dsn_file` names |
| Kubernetes, `cloudsql-iam` | Daemon's Cloud SQL proxy, with `answers.conversation_store.user` as its IAM database login |
| Controlled tmux proof, `postgres` | PostgreSQL URL in the file `runtime.tmux.session_dsn_file` names |
| Controlled tmux proof, `files` | Directory of the stopped agent's recorded session file |

Under `postgres`, the daemon reads the DSN file at boot for backfill, and the answer loop reads it again at each session lookup.
Under `cloudsql-iam`, the daemon writes a private `conv-*/session-dsn` beside its own proxy socket for Oh My Pi.
The loop's session lookup and the backfill connect to that proxy using its client URL.
The proxy directory is under `<state_dir>` without a runner.
With a runner, it is under the directory that contains the runner socket, so both containers can reach the proxy (`answerConversationStore`).
The Kubernetes loader refuses `user` for `postgres` and `dsn_file` for `cloudsql-iam`.
For tmux with `postgres`, the pane launcher sets `OMP_SESSION_STORAGE=sql` and `OMP_SESSION_SQL_DSN_FILE` (`runtime/tmux`'s `panePairs`).

## The answer runner

For Kubernetes, run `answer-runner` as a native sidecar in the **daemon pod**, not in an issue pod.
Use an `initContainers` entry with `restartPolicy: Always`.
Use the same image, pinned to the same digest, and the same user as the daemon container.
The command is `legion answer-runner --socket /run/legion-answers/runner.sock`.
Set `answers.runner_socket: /run/legion-answers/runner.sock` in `legion.yaml`.
The runner restricts the socket to its user (mode `0600`, `answerrunner.listen`).

- Mount a disk-backed `emptyDir` named `answer-runner` at `/run/legion-answers` in both containers.
  Set `sizeLimit: 2Gi`.
  Do not set `medium: Memory`, because tmpfs pages count against a container's memory limit.

- Set the runner's memory request and limit to `4Gi` each.
  Keep the daemon's separate `8Gi` memory limit in this layout.
  These are deployment settings, not limits that the `legion` command sets.

- Mount the sessions DSN file and each provider's `api_key_file` in the runner at the same paths as in the daemon.
  For `cloudsql-iam`, the shared volume already contains the proxy socket and its DSN file.
  Keep the agents' `models.yml` in the daemon container only.
  The daemon reads the routes there and writes the engine's files on the shared volume.
  Also mount, from one volume in the runner and in the daemon's container, each overlay file that a role's `PI_CONFIG_FILES` names, at the paths where the issue pods mount it: the `PI_CONFIG_FILES` of `pod.env`, `role_config_files`, and the `config_files` of the memory block and of each experiment arm.
  The daemon checks in its own container that it can read each file of the asking agent's list, then reads that agent's configured `retry.fallbackChains` and complete raw merged `modelRoles` through the runner, in one `omp config list --json` run under the whole list ([What it answers, and what it refuses](#what-it-answers-and-what-it-refuses)).
  The read keeps its own home, `engine/chains-home` on the shared volume, apart from the engine's home, whose settings would reach the read (`answerChainsHome`).
  Each read runs in an `answer-*` directory of its own under `engine/work`, which holds its `TMPDIR`.
  The daemon removes that directory when the read ends, and a runner that starts the read also removes it once the command and its process group end.

The engine places its configuration, home, key directory and work directories under `/run/legion-answers/engine` (`answerEngineDir`).
The engine creates the working directory for each answer.
The runner uses that directory without creating one.
The runner creates a private `tmp` directory there and sets `TMPDIR` to its path.
After the command and its process group end, the runner removes the answer's working directory and its temporary files.
It removes only direct `answer-*` directories under `engine/work` on the shared volume.
A relay transfers input and output through the socket. On cancellation it asks the runner to stop that answer.
Before starting the worker, the daemon requires the runner's confirmation that it reaped the same Oh My Pi child, identified by its process ID and kernel start time. The local relay's exit does not count.

The runner checks its own cgroup memory every 500 ms and excludes inactive file cache from the amount it uses.
At 90% of its own memory limit, the runner stops the answer process group with the most resident memory.
The relay reports the signal as the command's exit status.
Other answers continue, and the runner waits 2 seconds before it can stop another answer.

The watch turns off and logs the reason if it cannot read the cgroup counters or if `memory.max` reads `max`.
Use `--memory-watch=false` only for the memory-watch negative control in `scripts/e2e/answer-runner-kind.sh`, selected with `ANSWER_RUNNER_KIND_CONTROL=2`.
The kernel still enforces the runner's memory limit.

At boot the daemon waits up to 60 seconds for the runner to answer.
If it does not answer, the daemon logs `answers: off` with the reason and does not start the loop.
If the runner does not confirm the child's exit within 30 seconds, the daemon sends the original question to the controller and leaves the claim stopped. It does not post in the stopped agent's name.
The daemon records the hold in PostgreSQL, so a daemon or runner restart cannot clear it. The held claim cannot start another answer.
Only the controller's explicit resume of a suspended claim or explicit retry of a failed or retired claim clears the runner-exit hold.
If the operator suspended the claim, the controller's resume clears only the runner-exit hold and still refuses to launch. Only a later operator resume can lift the operator's suspension.
Other claims whose runner exits are not in doubt can answer once the runner is ready again.
Before downgrading to a daemon that does not check these holds, drain active answers and confirm that no held claim's answering process is still running. An older daemon will not enforce the hold.

A daemon in a Kubernetes pod needs `runner_socket` to offer the answer loop.
Without it, the daemon starts no Oh My Pi for answers and reports `answers: off` with the reason.
The daemon detects a pod by `KUBERNETES_SERVICE_HOST`, not by the agents' `runtime` setting.

The host memory probe can run without Dispatch or an answer runner.
It runs `systemd-run --user --scope` with `MemoryMax=2G` and `MemorySwapMax=0` (`probeAnswerMemory`).
It chooses the scope only if it reads `2147483648` from `memory.max`.
Otherwise it reports `answers: each answer's Oh My Pi shares the daemon's memory` and the reason.

## Check the release and tools

At boot the daemon reads the answering Oh My Pi release (`answer.ReadHostOMP`).
With a runner, it checks Oh My Pi in that container.
For the Kubernetes runtime it compares that release with the worker image's release (`compareAnswerRelease`).
Under tmux it checks the host invocation that the panes use (`answer.ReadHostOMP`).
If the release check fails or the releases differ under Kubernetes, boot logs `answers: off` with the reason.
On success `answers: Oh My Pi` reports `release`, `invocation` and `dir`, plus `agents` under Kubernetes.

Run `legion config check` before boot.
Without a runner, a daemon on a host reports the release and invocation or why it cannot read them.
It also reports the confirmed memory scope or why answers share the daemon's memory.
With a runner it reports `answers: boot checks Oh My Pi in the answer runner at <socket>`.
Config check leaves socket readiness and the worker-image comparison to boot.

The boot log includes every answer line that config check prints.
Structured records keep the same text in `line` when `msg` holds a short name such as `answers: off` or `answers: tools`.
The tools line reports the configured tools and the reason for each omitted tool, even when the answer loop cannot start.

## How a question reaches it

The daemon records its agents' conversations and mirrors them into the Envoy listener's registry (`agenthistory`).
When the daemon can contact the registry, it reports whether the project answers at boot and then every minute (`Mirror.Run`).
The listener uses the last reported value.
If the registry names a stopped session and its project answers, the listener publishes the message on `notifications.legion.<project>.agents.<session>`.
For a role with no live holder, the listener uses the role's newest registered session, even after its issue leaves the workflow.
An edge listener does not hand off messages.

The daemon reads these messages with `legion-go-<project>-answers`, a durable consumer that filters `notifications.legion.<project>.agents.>` (`intake.OpenHandoffs`).
In these names, `<project>` is the project token: use lower case and remove characters other than letters and digits.
For example, the project `WIDGETS` uses `legion-go-widgets-answers`.
The loop drops a hand-off for a conversation it does not know.
It identifies questions by their delivery identity and role, so repeated hand-offs do not create new questions (`QuestionID`).

## What it answers, and what it refuses

`answerloop.Classify` checks a hand-off before a model runs.
Eligible messages include Dispatch messages, mentions, replies on an ask the agent opened, and other agents' Envoy messages.
A person's comment reply without a mention can also qualify.
The loop selects the agent whose comment that reply follows, or the agent that wrote the thread's root if the preceding author is not an agent.
The loop does not answer ordinary issue events, its own notices or posts marked as its own answers.

The engine uses the session's model and thinking level (`Engine.process`).
It checks the model against the configured routes and prices.
It accepts the reply through the `reply` tool (`parseReply`).
`answered` is a reply to post.
`not_answered` and `needs_work` say why the stopped agent cannot answer or do the work.
For messages that can ask nothing, the engine can accept `none`.

A model call that the provider refuses moves the answer to the next model of the asking agent's fallback chain, as the agent's own run moves.
At each question the daemon reads that agent's configured `retry.fallbackChains` and complete raw merged `modelRoles` in one `omp config list --json` run, started the way the answer is (in the runner, or in the memory scope), under the agent's whole `PI_CONFIG_FILES` (`answerWithChains` and `answerchains.Read`).
Where the agent's pod is not live, the list contains the operator's overlays, the role's `role_config_files`, then the `config_files` of its memory group and of each experiment arm its unit was drawn into.
While the agent's pod is live, the list is the one that a launch keeping that pod gives the role (`LaunchOverlays`, and "What a role started in a kept pod is told" in [Operator configuration](operator-configuration.md#operator-configuration)); where the pod's settings overlays record holds the role, paths configured since the pod was made are not in it.
Each read runs in an `answer-*` directory of its own under the engine's `work/`, which holds its `TMPDIR`.
The daemon removes that directory when the read ends, and a runner that starts the read also removes it once the command and its process group end.
The request keeps both objects in Oh My Pi's key order, including every role and raw value, so where two chain keys match the refused model equally, the first key's chain applies (`answer.ParseFallbackChains`).
The daemon neither normalizes role values nor expands chains.
The engine writes the complete raw role record to the answer's settings, except for `judge`, which remains the engine's own.
The answering Oh My Pi's `Settings.getModelRoles()` normalizes those values, including arrays and nulls, and its `getRetryFallbackChains()` gives the `default` chain to each assigned role without its own chain.
A chain keyed by a model role, such as `vision`, therefore applies through the agent's assignment.
The answer still starts on the session's model.
Each fallback call counts against `bounds.model_calls` and is priced at its own model's price.
Where the daemon's process cannot read a file of the agent's list, or Oh My Pi refuses the list, the request carries no chain, and the daemon logs the role with the file or the list.
Where the daemon cannot tell which list a launch gives the agent's role, the request carries no chain either, and the daemon logs the role with the reason.
Boot logs each role whose overlay files the daemon's process cannot read.
With no chain that applies, a refused call ends the answer with the fault `provider_error`.

When the same conversation is running or starting, the loop does not write an answer into it.
It forwards the question and any recorded tool results to the running role (`Loop.forward`).
Before each agent start, `answerGate.CheckLaunch` blocks new answer writes for that claim.
If an answer is in progress, it calls `Engine.End` and waits for the writer to leave the gate before it permits the start.
`Engine.End` stops and reaps Oh My Pi before it returns.
The interrupted question can then be forwarded to the agent or processed on a later pass.

When the loop's own Envoy answer reaches a stopped asker, the loop does not answer it again (`keepForAsker`).
It asks the listener to deliver it to that session without a second hand-off.
If the asker was released, the loop uses the wake and delivery path instead.

An answer for a released agent does not by itself wake the agent.
For a message that needs the agent instead, the loop writes an `agent_message` outbox row.
That row wakes the role and delivers the message once the new process holds the role.
For example, a fault that ordinarily goes to the controller instead wakes a released agent (`Loop.woken`).
While a project is paused, wake rows wait for resume and the answer tools refuse writes.
If a provider fails during the pause, the question waits for resume (`keepForResume`).

For a fault, the loop usually posts the reason and sends the question to the controller (`decideFault` and `settle`).
If Oh My Pi offers an unexpected tool, the daemon sends no prompt and passes the question on without posting a reply.
For questions to an agent that resumes during the answer, the daemon can forward the question instead.
After a daemon restart, the engine first checks the session for a reply already given for the same question (`restartRead`).
The loop can settle a recorded reply without making a new model call.

## Cost and logs

`Engine.Answer` logs `answers: answered` with the question, issue, role, session, model, reply kind, fault and call count.
The line includes input, output, cache write, cache read and reasoning token counts.
It also includes `webSearches`, `webSearchUSD` and the total `costUSD`.
`generate` records the cost against the project for the UTC day.
At `bounds.daily_usd` the loop refuses to start new answers, but ones already running can finish and add to the total.

Use the question ID to match `answers: question` state transitions to the answer and tool logs.
The `answers: gh`, `answers: dispatch` and `answers: web_search` lines record tool calls.
For `gh` and `dispatch`, inspect `write` with the exit status.
A call that ran a write command did not necessarily succeed.

## The `gh` tool

The daemon runs `gh` on its own host in an empty directory, with a separate environment and a temporary bundle for the stopped agent's role App (`ghtool.Open`).
The call must name its repository because there is no checkout.
`ghtool` routes permitted commands through `ghroute` and runs the shared leak guard before it starts `gh`.
It rejects commands outside its allow list and options that read host files.
Reads use the App's read-only credentials for its installations.
Writes use a separate token that GitHub limits to the issue's repository, after configured repository renames.
The daemon refuses writes when the App uses `token_command`, which cannot attest the token's repository scope.
`legion config check` and the boot log identify the affected App.

The tool adds the agent's Legion footer to comments.
For a stopped reviewer's `gh pr review --approve`, the daemon checks the pull request head and submits the approval through its recorded review path.
It records the claim, session and exact head. A footer alone cannot let a raw App approval decide a review round.
The daemon refuses a review of a different head.
The stopped-answer tool refuses review comments, requests for changes, and direct writes to GitHub's review API.
It removes the answer's temporary credential directories when the tool closes.

## The `dispatch` tool

The daemon offers `dispatch` if it finds the command and Bun and can reach Dispatch under the configured credential.
Set `LEGION_DISPATCH_PATH` and `LEGION_BUN_PATH` for absolute overrides.
Otherwise it uses `PATH`, with `/opt/legion/pi-envoy/bin/dispatch` as an additional fallback for `dispatch`.

Under the broker, the tool uses the stopped session's delegation token, not the daemon's own Dispatch token.
The tool permits reads and four write commands: `comment`, `message`, `send-to-agent` and `resolve-comment`.
A write the broker's delegated identity cannot make, such as `send-to-agent`, fails without retrying under a different identity.
It rejects options that read files on the host and writes that would duplicate the daemon's reply at the original destination.
The tool marks the posts it makes so the loop does not answer them.

## The `web_search` tool

`web_search` runs one Anthropic Messages request with the provider's search tool (`websearch.Answer.Run`).
It uses the configured search model and returns text and source URLs.
It accepts up to three calls per answer, including calls from an earlier run of that question.
The cost includes tokens at the search model's prices and the fee per successful search.
It counts toward `bounds.daily_usd`.

## Questions for the controller

The daemon sends an `agent-question` notice when it passes a question to the controller (`controllerPassOn`).
`legion state` also lists up to 100 questions passed on in the last seven days, newest first.
Use `legion state --json` to read `questionsForController`, including the reason and any recorded `gh` writes.
The state lists no answer text or tool outputs (`questionsForController`).
The daemon API entry is `20261221064404` (`questions-for-controller`).
Use `legion version --contracts` to see that entry's number in the installed release.
