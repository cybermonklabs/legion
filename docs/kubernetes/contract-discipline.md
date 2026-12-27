# Contract discipline

The Go daemon's own contract number is 275 (the greatest number `packages/daemon/internal/api/version.go` gives a numbered entry) plus the count of contract entries its build carries (`internal/api/contract_<id>_<slug>.go`, each named for the UTC second its author made it).
An entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`, and a `legion` whose written order does not name exactly its own entries refuses to start, naming the difference.
`legion version --contracts` prints the numbers of the build it runs from: `contract <n>` first, then `order stamped` for a release's or a worker image's build or `order id` for any other build, whose entries are numbered in the order of their ids, then one line `<id> <number> <slug>` for each entry.
A section of this guide about a release that adds a contract entry names the entry by its id, never by a number, and the operator reads that entry's number in the build they run with `legion version --contracts`.
Each claim records the contract its process registered with as `pluginContract`.
A role's `pi-legion` declares the contract it was built against in the manifest its pack step writes (`packages/pi-legion/AGENTS.md`), and the daemon's boot pass (`refreshStalePlugins` in `packages/daemon/internal/daemon/daemon_reconciliation.go`) and its registration path (`internal/supervise/plugin.go`) agree on one rule:
a registered claim whose recorded contract differs from the daemon's own, or is unrecorded
— every claim is unrecorded the first time a daemon boots on a release that records contracts at all
— runs on this daemon's plugin before it does anything else, and it gets there by being relaunched onto it, asked nothing first.

The lane asks its worker nothing and opens no round (`refreshPlugin` in `packages/daemon/internal/supervise/plugin.go`).
A stale claim costs one paced wake, the relaunch itself, which keeps a worker's issue pod and its disk.
A worker in a turn keeps that turn, since its relaunch waits for the turn's end (below).
Until this release the daemon asked first — a claim whose plugin had `ready_for_update` was given an update round of its own, `plugin:<daemon contract>`, and kept running until its worker had pushed and answered — and that ask cost a second paced wake and a model turn for every live session, which took INFRA's wake queue 6 h 23 min to drain at the boot of 2026-11-10 (dispatch://INFRA-2712).
Nothing opens such a round now, and a boot takes every claim an earlier daemon left in one out of it (`endPluginRounds` in `packages/daemon/internal/daemon/daemon_reconciliation.go`), which releases the task that round was holding back.
The [pod update round](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) still asks each role it waits for to push its work before the daemon replaces the pod.

When a deployment sets a positive wake rate, the number of relaunches in the pacing at once is bounded because the lane shares one queue with every wake that starts or continues a tree's work.
A gate grants the lane `worker_wakes_per_minute` credits (`RefreshGate` in `internal/supervise/gate.go`), one held by each relaunch from the moment the pass posts it until no launch of that relaunch is owed, so the lane holds about a minute of the pacing and a newly admitted tree's first launch waits that long rather than the whole fleet's refresh.
A relaunch keeps its credit through a retry, a hold of the project pause's gate and a wait at its issue pod's start gate.
So each `plugin-refresh` wake in the pacing holds a credit, and the lane never has more than `worker_wakes_per_minute` wakes in the pacing.
A start that waits for the session store or for the pod's update round gives its credit back, because that wait can take hours.
The retry of that start waits as a plain `launch` wake.
The pass re-reads the machines' own waiting wakes at every orphan sweep and corrects the count, and the sweep posts the next credits' worth, so a fleet of N stale sessions drains in about N ÷ rate minutes.
A deployment that omits `worker_wakes_per_minute` or sets it to `0` has no pacing.
The refresh gate grants every request, and the pass admits every stale claim in one tick.
Each of those relaunches waits under a wake kind of its own, `plugin-refresh`, which no other launch carries, so `wakesWaiting` on `GET /legion/v1/state` tells a fleet's refresh from the launches that start work;
`claimsToRefresh` on the same body is what the lane still has to do, which the wakes cannot say while the gate holds only a minute of them.

Two relaunches stand outside the gate.
The project controller's own claim is relaunched at once, mid-turn, whatever contract it records: its pod holds no issue workspace, so it has nothing to push, and its wake is exempt from the pacing altogether, so an operator reads a running wave through the one session that comes back ahead of it.
A registration that still differs from the daemon's is relaunched at once too, under the plain `launch` kind, because it is that one claim's own launch rather than a wave: its agent is refused in words and its process exits on the refusal, so no running turn could lose anything.

A worker's turn is waited out:
a stale claim in a turn is left running, its relaunch held until the turn ends (`holdStaleRelaunch` records it, `turnEnded` runs it back through `refreshPlugin`, both in `packages/daemon/internal/supervise/`), because a worker the lane asks nothing is exactly the worker whose unpushed turn the relaunch would throw away.
That end asks the gate for a credit of its own, and takes the next sweep's where the gate is full.
The hold logs `supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end` once, and goes with the process it was made for if that process dies or is stopped first.
The admitted wake re-reads its claim before it launches: a claim no longer stale, or in a turn since it was admitted, is relaunched not at all, keeps its turn and whatever task it holds, gives its credit back, and is admitted again once it is idle.
Each relaunch is made once, uncharged, through the moved-address relaunch path (`interrupted` → `launch`;
the task of a turn in flight goes back to waiting and is delivered again, while a turn that was waited out has already retired its own finished task;
a claim still launching is left to its registration, which decides it the moment it arrives).
Each relaunch logs one line, exactly `supervise: the process speaks another plugin contract; relaunching it onto the current plugin`, naming `claim`, `incarnation`, `pluginContract` (0 when the claim recorded none), `daemonApiVersion` (the daemon's own number, the first line of its `legion version --contracts`) and `trigger` (`boot`, `registration`, or `sweep`:
a relaunch the tree lifecycle or the store refuses leaves the claim live and stale, so the orphan sweep
— the one periodic pass that already reads every claim — posts it again until one attempt starts).

Under Kubernetes that relaunch keeps an issue pod
— even one built from another image — rather than replacing it, and it keeps the controller's pod unless that pod was built on another image, runs as another ServiceAccount, or holds a role Secret whose GitHub default owner the controller's bundle no longer holds (below):
the role's shim runs the start wrapper, `/bin/sh -c '<start script>' legion-start <n> <setup command…> <omp argv…>` (`startArgv`, `internal/runtime/sandbox/plugins.go`;
`<n>` is the setup command's word count, 0 with none), whose install step runs `bun add --backend=copyfile --exact @sjawhar/pi-legion@<version> @sjawhar/pi-envoy@<version>` (a tarball path or URL source is handed to `bun add` as written;
`--backend=copyfile` because the issue's bun install cache and the generation directory now share the issue's volume, where bun would otherwise hardlink the installed files out of that cache and an in-place edit of either would corrupt the other for the life of the volume) into a fresh generation directory, `$XDG_STATE_HOME/legion-plugins/g<generation>/` (`/legion/scratch/state/<agent>/legion-plugins/g<N>/`), checks with a `node -e` snippet that the installed `pi-legion`'s packed manifest declares the daemon's own contract (exiting 1 before `exec`, printing `legion plugins: @sjawhar/pi-legion@<v> declares daemon API contract <got>; this daemon requires <want>` when it does not), and then `exec "$@"`s into Oh My Pi, which starts with `--extension <gen dir>/node_modules/@sjawhar/pi-envoy --extension <gen dir>/node_modules/@sjawhar/pi-legion` in place of `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`.
A pod the same relaunch replaces
— a suspended Sandbox, a lost launcher binding, a failed init container, a moved address, a pod no round covers running as another ServiceAccount, a controller pod built on another image, a controller pod whose recorded GitHub default the controller's bundle no longer holds
— installs nothing: it comes up on the configured image, whose copies the boot gate already holds to the daemon's contract.
An issue pod merely running another image is replaced by no relaunch at all, stale-plugin or not, and by no update round either:
the image is drift that drains, so the pod keeps working on it, its Oh My Pi roles on the daemon's plugins, until the pod is next made, on the configured image ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)); a floor raised above the contract the pod was made under makes it next through an update round (below).
Where an update round over the pod is over and no role process runs in it, a relaunch into it makes the round's own replacement (`roundPodEndsAtLaunch`), under the round's mark, and installs nothing, as any launch into that pod does (`RoundPodEnds`, `internal/runtime/sandbox/relaunch.go`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The controller's pod, which no round covers, is replaced by any relaunch that installs nothing, for any drift, and by a relaunch that installs the pair only when it was built on another image (`podImageDrift`, `internal/runtime/sandbox/drift.go`) or runs as a ServiceAccount other than the configured one (`accountDrift`, `internal/runtime/sandbox/sandbox.go`): the account is fixed for the pod's life, so `relaunch.go` replaces a pod no round covers for that drift whatever the launch installs.
Any relaunch, installing or not, also replaces a controller pod whose role Secret records a GitHub default owner the controller's bundle no longer holds (`controllerDefaultUnserved`, `internal/runtime/sandbox/ghcredential.go`), since the launch's credential write refuses such a pod and only a pod a launch makes takes a new default ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller), "The pod").
The install puts the release's plugins under the agent and nothing more, so an issue pod kept on another image goes on running another release's `legion launcher` as its PID 1, and another release's Oh My Pi, until the pod is next made; a release those can no longer serve raises the floor (below), and the controller's pod, which has nothing to push, is replaced instead.
A controller pod whose other facets alone drifted is kept, and the pair is installed into it.
An install failure ends the child before Oh My Pi starts;
the launcher reports it gone, the daemon charges it as a launch failure, and the claim is retried until the budget ends it in a `worker-died`.

A role on Claude Code in a pod installs neither plugin.
That install is `@sjawhar/pi-legion` and `@sjawhar/pi-envoy` from npm, and a phase worker `worker_backends` puts on `claude` loads neither:
its plugin is the image's own `/opt/legion/claude-envoy`, which no install from npm replaces.
So a stale-plugin relaunch of such a claim carries no plugin install (`stalePluginInstall`, `packages/daemon/internal/daemon/specs.go`) and could not take the claim onto this daemon's contract at all:
the process would come up on the same image's plugin, register the same contract again, and be relaunched for it until its launch budget failed it.
Such a claim is therefore relaunched by nothing, and the rule is the runtime and the role's backend together, never the backend alone (`noPluginInstall`, `packages/daemon/internal/daemon/daemon_launch.go`):
no `StalePlugin` is posted for a Claude Code claim of a pod at any contract, round or no round (`refreshStalePlugins`), and a registration of that claim still on the old contract is accepted, uncharged, rather than relaunched (`staleRegistration`).
Such a claim keeps its pod and its plugin, served on its old contract, until the pod is next made, and the issue's next pod carries the configured image's plugin ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
Where the floor rises above the contract its pod was made under first, the update round over that pod carries it, asking it like every other role and ending at its bound whatever it answers, with nothing asked of an operator.
A plugin-contract change for a Claude Code role in a pod is answered by a new image, never by an install, and `legion config check`, which prints the line under `runtime: kubernetes` alone, says so after its plugin line, naming each role this deployment runs on Claude Code:
`Claude Code runs <roles>, whose plugin is the worker image's: a plugin-contract
change for such a role is answered by a new image, not by an install.`
A role the plan in force of an issue defines runs on Oh My Pi on that issue: it loads both plugins, and a stale-plugin relaunch of its claim installs both, as for any other Oh My Pi role.

The pair the install uses is `runtime.kubernetes.plugins: { pi_legion: <exact version | absolute
tarball path | http(s) URL>, pi_envoy: <same> }` (both keys together;
a dist-tag or version range is refused), or, when that key is absent, the pair a release build links into the binary
— a binary that links one prints it as `legion version`'s second line, `plugins @sjawhar/pi-legion <v>
@sjawhar/pi-envoy <v>` (the worker image's own `legion` links one too).
An exact version is pinned by npm's own immutable version;
a tarball path or URL source carries no integrity pin beyond the installed `pi-legion`'s declared-contract check above
— it is operator trust in what that path or URL serves.
`legion config check` prints, under `runtime: kubernetes`, after its OK line and its capability lines, either `plugins: @sjawhar/pi-legion <v> @sjawhar/pi-envoy <v> (from legion.yaml|from the binary)` or `plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none
relaunches no process on another plugin contract`.
The boot logs `daemon: stale-plugin relaunches install` (`piLegion`, `piEnvoy`, `source`) when it knows a pair, or the Warn `daemon: this daemon knows no plugin versions to relaunch a stale process onto; set
runtime.kubernetes.plugins or run a release build` when it does not.
A Kubernetes daemon that knows no pair is in a degraded mode:
it still records every claim's contract and still writes one Error per stale claim, `supervise: the process speaks another plugin contract, and this daemon
knows no plugin versions to relaunch it onto; set runtime.kubernetes.plugins`, but relaunches nothing and refuses nothing.
Under `runtime: tmux` a relaunch is always possible regardless:
the pane resumes on the host's own `pi-legion`, which the boot gate already holds to the daemon's contract, so there is no install to source a pair for.
A Claude Code pane is exempt from nothing there:
its plugin is the built `packages/claude-envoy` that `LEGION_CLAUDE_PLUGIN_DIR` names, whose MCP configuration and plugin argument every launch writes afresh, so a relaunch rereads that directory and brings the worker up on whatever it holds now, exactly as an Oh My Pi pane comes back on the plugin installed on the daemon's host.
Such a pane is decided by the same lane as any other pane: a relaunch onto the current plugin, at once where it is idle and once its turn ends where it is in one, which keeps the turn it is in.

A stale caller's registration is refused 409 with `pi-legion speaks daemon API contract <got>; this daemon requires <want>: the daemon is relaunching
this process onto the current plugin` (or, when it registered no contract at all, `pi-legion registered no daemon API contract; this daemon requires <want>: …`).
Its other calls get the same sentence — a claim route answers `{"error": …}`, a credential or workflow route `{"code":"STALE_PLUGIN_CONTRACT","error": …}` — logged `api: refused a call from a process on another plugin contract`;
the operator's own controller instead gets `…: run legion controller start with legion and legiond from this daemon's release`, since there is no pod for the daemon to relaunch it in.
A claim whose launch installs no plugin (a Claude Code role in a pod) is never refused on its contract: nothing relaunches it, so it is served on its old contract until its pod is next made, such as by the update round of a floor raised above its pod, and the next pod brings the configured image.
Every other undecodable request body is logged `api: refused an undecodable request body` naming the route and the decoder's error.
A string anywhere in a request body, a member's name or its value, that holds a NUL character (U+0000), which PostgreSQL's text and jsonb cannot hold and the daemon's store would keep as U+FFFD, makes the body undecodable too:
its route acts on nothing in it, and it is answered 400 `invalid request body: <place> holds a NUL character (U+0000) at character <n>, which the daemon API refuses rather than store it as U+FFFD` (or a stale caller's refusal, as any undecodable body is), naming the string's place in the body (`planReason`, `tasks[0].text`) and the character's place in the string, counted from 1 in code points, and never the string itself.
A relaunched process that registers still on the old contract is charged as a launch failure (the claim remembers `PluginRelaunchFor`), ending, like any other exhausted budget, in a `worker-died`.
The contract shows on every claim view — `GET /legion/v1/state`, `legion state --json`, `read_record`'s `pluginContract` field
— on `legion claims list`'s line, whose last three columns are the claim's `updateRound`, the `updateHead` its worker reported (`-` for neither) and the tool call its agent is in (`-` for none), and on the state's controller locator.
A role reads its own two numbers with the `legion` tool's `read_build`, which every claim session has, the controller's among them (`packages/pi-shared/src/legion-phase-ops.ts`).
It answers the package name and version of the plugin module the process loaded, the daemon API contract that build speaks, and the contract the daemon states on its answer to `GET /healthz`.
That contract is null in three cases: the daemon refused the health route, no answer reached this process at all, or the daemon stated no contract.
A note of its own says which, so a role asked which build it runs is answered while the daemon is down.
The two numbers can differ, and the answer shows both.
A role reporting which plugin build it runs reports what that call answers, never the version at the plugin's path on the image (`/opt/legion/pi-legion`): a relaunch installs the plugin pair fresh under the agent's state home and loads it with `--extension`, so the path on the image reads an older version on every pod made from an older image.
`read_build` reads no project state.

An unfiltered `legion claims list` shows live claims and the over claims of open or lingering trees: a claim is over once it is queued and its issue has left the workflow for good (`done`, `triage` or `icebox`).
The token- and issue-keyed operator reads also answer over claims whose trees have ended.
The `state` and `inTurn` fields of operator claim answers use only the `Legion-Plugin-Contract` request header, never a pod's recorded contract.
This applies to claim lists and the claim returned by spawn, delivery, stop, retry and close.
A missing or invalid header, or a contract below `claim-words` (entry `20261225163408`), receives each claim's stored state and no `inTurn`.
A caller at or above that entry receives the public claim word and mandatory `inTurn`, including `false`.
Entry `20261226074928` defines this operator-only default so older strict clients can read the answers.
The current `legion` states its own contract on every operator request.
A CLI that already uses the claim words but sends no contract header must be upgraded before this daemon: otherwise `claims retry --failed` receives stored `failed` and selects no claim.
Until that CLI is upgraded, retry a claim explicitly with `legion claims retry --claim <token>`.
Clients from before the claim words continue to receive their original representation.

The state word of an operator claim answer, and whether it holds `inTurn`, follow the request's `Legion-Plugin-Contract` header alone, never a pod's recorded contract.
This applies to the claim lists and to the single claim that a spawn, deliver, stop, retry or close answers.
Whether a retry's answer names the wait of a start (`phaseNotRestarted`) follows the stated contract too, and the contracts of the caller's pod only for a request that states none.
A request with no header, with one that is not a positive number, or with a contract below `claim-words` (entry `20261225163408`) is answered each claim's stored state and no `inTurn`.
A request that states a contract at or above that entry is answered the claim word and `inTurn`, which is always present, `false` included.
Entry `20261226074928` defines this default, because a `legion` from before the claim words states no contract on these requests and refuses an answer that holds a key it does not know.
The current `legion` states its own contract on every request to an operator route.
A `legion` that knows the claim words but states no contract must be upgraded before the daemon: its `legion claims retry --failed` looks for `failed to start`, is served the stored `failed`, and retries nothing.
Until it is upgraded, name each claim with `legion claims retry --claim <token>`.
The default covers no other answer.

`legion claims list` also prints one line of its own under the claims, what the daemon's last pod-update sweep decided about the project's two limits on opening rounds ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), `podUpdateRoundsLine` in `packages/daemon/cmd/legion/claims.go`):
`pod update rounds: max open 2, 1 a minute; in a round: 2 — INFRA-10, INFRA-1000; waiting on the open-round limit: 25 — <keys>; waiting on the limit a minute: none`, with `no limit` in place of a limit the file does not set, at most 20 keys of a list and then `and <n> more`, and `pod update rounds: the daemon has not swept yet` before the first sweep.
It is that sweep's own word, written whole when the sweep decided it, and it is printed whenever the command prints at all, over no claims as over many:
an operator served no line cannot tell a daemon that held no issue back from a binary too old to know the limits.
A `legion` of this release against a daemon of an earlier one, which serves no such record, prints `pod update rounds: this daemon does not report them; it is older than this binary` rather than the line of a daemon that has not swept.

What a new contract number never refreshes is the pod's own `legion` binary:
the launcher, the shim and `workspace-init` keep running the generation they were started with, and an issue pod keeps its image until it is next made, however long that is, so a release that changes the launcher's or the shim's own wire to the daemon is never something the contract relaunch fixes in place.

The floor is what carries such a release to the running issue pods.
It is the oldest daemon contract whose pods this daemon can still run roles in, `DaemonAPIFloor`, which `version.go` holds beside `DaemonAPIVersion`.
The first floor, `DaemonAPIFirstFloor` beside them, is the contract of the release that brought the floor.
Each issue pod the daemon makes records the making daemon's contract on its Sandbox's pod template, as the annotation `legion.dev/daemon-api-version`.
A pod with no such record, which a daemon before that release made, counts as made at the first floor, so the first floor stands for every daemon before it, and moving onto that release replaces no pod.
The drift read gives a pod recorded below the floor the floor kind, which breaks, so the orphan sweep opens an update round over it at once, paced by `pod_update_max_open_rounds` and `pod_update_rounds_per_minute`, with a reason that names the floor ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A pod recorded at the floor or above it gets no floor kind, and neither does a pod recorded above the daemon's own contract, which a pin moved back leaves.
A release raises the floor when a pod made by an older daemon can no longer run a role under it: for example a break in that pod's launcher, its shim, its `workspace-init`, its gh wrapper, the tokens it gets, or its Oh My Pi loading the daemon's plugin pair.
A release that breaks a pod with no record raises the floor above the first floor.
A release that raises no floor reaches each running issue pod when that pod is next made, on the configured image ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
An Oh My Pi Resume into a kept issue pod whose template records a contract other than this daemon's, or one that does not read as a number, installs the pair above, so the relaunched process registers on this daemon's contract even where the claim's own record names it already, as after a prompt-failure retire.
A pod that records this daemon's contract installs nothing, whatever image it runs, and a pod with no record is judged by its image.
The controller's pod is outside the floor: no round covers it, and its next launch that installs no plugin replaces it on another image ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).

The contract floor is the `one-call-completion` entry (id 20261218082828):
a pod an earlier release made runs a plugin that sends no handoff report and names a record its worker wrote, whose every phase completion this daemon refuses.
It stands above the `stable-delivery-id` entry (id 20261215201949) that held it before, whose reason still holds:
a pod a release before that one made runs a worker shim that forgets a delivery only at a refusal and keeps no result, so it would answer a provider error's retry, or a send after a turn that ran none, from its record under the task's one delivery id.
Below both stands the `state-read-credential` entry (id 20261130025255) ([Rolling out the release that requires a credential of each state read](rolling-out-the-release-that-requires-a-credential-of-each-state-read.md#rolling-out-the-release-that-requires-a-credential-of-each-state-read)).
The reviewer and each role of type `review` that the issue's plan defines start in the ordinary writable issue workspace that `LEGION_WORKSPACE` names.
Fresh and resumed review roles use the ordinary workspace launch and backend session-resume paths.
A review role can use normal Git, jj, shell and file tools, edit tracked and untracked files, build, test and debug.
The recorded head and base are those of the pull request of the review role's own step's task, a task branch's included.
A claim whose agent runs a step of another role is given no head.
While no pull request is recorded, a role of type `review` that the issue's plan defines is given no head at its own step before its task's implementer step, when its agent runs no step, and for an issue with no plan rows or no record.
Its own step after that implementer step is refused a launch with no pull request, as a built-in reviewer is in every state.
When the agent runs no step, including after its review step in accepting, merging or retro, it is given the issue pull request's head and base.

Role initialization fills missing pull request commits in the existing object store and refuses an unverifiable launch head or base.
It does so for every role told `LEGION_REVIEW_HEAD`, which the runtime tells review roles alone; it reads that variable, not its `--role` flag, which names the agent's pod slot and may differ when an agent is numbered or runs another role's step.
It fetches each commit by its full ID with the role's own GitHub credential helper, never by a branch, so the last head of a pull request whose branch was deleted when it merged still reaches the store.
After verification, role-init writes the workspace path and both full commit IDs to the pod's `roles` log:
`role-init: recorded review commits verified in <dir>: head <head>, base <base>` (`prepareReviewObjects`, `internal/launcher/roleinit_linux.go`).
A refused preparation writes no success line.
The line proves verification, not the role's registration, which a check reads separately.
A pod's log disappears with the pod, so a check must save the line while the pod runs.
The launch supplies the recorded head as `LEGION_REVIEW_HEAD` and base tip as `LEGION_REVIEW_BASE`.
The review role identifies those commits and the exact range in its evidence.
Ordinary Git can read the recorded change, for example with `git diff "$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD"`.
For each build, test or debug run, the review role records the command, output, source commit and tracked or untracked local edits.
It distinguishes those edited runs from reads of the recorded commits and preserves other roles' work.

The optional `legion review-read file`, `legion review-read diff` and `legion review-read ls` commands verify recorded objects without loading workspace Git configuration.
Their input bounds and verification checks apply only to the helper, not to other tools or directories.
A helper failure does not prevent ordinary inspection, testing or a verdict supported by those tools.

Before sending a review task or a conflict notice to the reviewer after the recorded head moves, the daemon starts another generation of the review role in the same session (`supervise.ReviewHeadMoved`).
The daemon also checks for a changed recorded head when the review role's own turn ends.
The next generation uses the daemon's record, which can lag GitHub after a push.
The claim's row keeps the head each launch was given (`claims.review_launch_head` and `claims.review_launch_generation`), so a daemon that restarts goes on sending a live review role its tasks in the process it found while the head has not moved; only a process an earlier release launched, whose row records no head, is started again at its next task.
The task or message goes to that generation once it is ready.
A relaunch whose launch still gives the review role another head is not raised a second time for that head: the task waits, with one error line, until the record holds another head.
For the close of a left pod and a replacement, `sandbox.Runtime.WorkspaceWork` first asks the role's own shim to read its workspace.
A built-in reviewer whose recorded plugin contract equals this daemon's uses that answer directly.
Each role of type `review` that the issue's plan defines uses its own shim's answer directly, regardless of its recorded contract.
A legacy or unrecorded-contract built-in reviewer can retain `LEGION_WORKSPACE` pointing at its retired private clone.
If that reviewer's shim reports no work, the launcher also reads the ordinary issue workspace in the same recorded pod, with the same merged heads.
A work-bearing shim answer or a failed attempt to read returns directly.
If the shim is too old to support the request, the daemon tries [another reader in the same pod](a-pod-no-reader-can-read.md).

The launcher also reads the issue workspace when no role process runs there.
When an older shim or launcher answers clean without affirming that its read counts side heads, the daemon asks the same pod's launcher for its all-head read.
An all-head reply must affirm that scope.
If no launcher can make it, the read fails rather than proving the disk clean; a partial read is not a no-reader decline and cannot be confirmed away.
The all-head fallback also counts commits a fetch left visible, so it can keep a pod for those commits.
The launcher read covers the other roles' private paths and the retired review-clone root.
In a gVisor pod the read uses its own user, mount, PID and IPC namespaces.
In a microVM pod it keeps the container's `/proc`, as the role does, and the launcher clears the read's user namespace when it ends ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).

Reviewers have no separate contract-floor launch or delivery wait.
Until the general paced update round replaces a below-floor pod, reviewers launch, resume and receive tasks and held messages as other roles do, subject to the ordinary launch and delivery rules.
All round openings follow the project's opening limits and pause holds.

A role of type `review` that the issue's plan defines needs more than the floor: a pod whose role-init prepares the recorded review commits for every role told `LEGION_REVIEW_HEAD`, the targeted capability of contract entry `20261206090929_joined-step-reports` (`sandbox.Contracts.ReviewRolesGap`).
An older pod's role-init prepares them for the built-in reviewer alone.
The Sandbox runtime refuses such a role's launch into an older pod until the pod's update round replaces it (`reviewRoleAwaitsCommits`, `internal/runtime/sandbox/relaunch.go`), and such a role whose process already runs there is handed no task and no held message there (`reviewRolePods.waits`, `internal/daemon/reviewer_pod.go`).
The runtime's drift judges no role: the daemon's pod-update sweep gives the missing capability as a reason for each claim on the pod, running there or waiting on it, whose role is a review role by the claim's role and the plan in force, and for each such waiting start (`reviewCommitsDrift`, `waitReasons`, `internal/daemon/podupdate.go`), and the normal update round opens over it.
A task or message held for such a role whose process runs in the pod dates that wait from that claim's hold, which ends when a delivery gets through, when the held delivery ends undelivered, or when the claim fails or retires (`reviewRolePods`); so a decline read before the hold holds the round back no longer, and a decline, a limit or a pause that holds the round back names the wait in its notice, saying that the role runs in the pod and the daemon holds its tasks and messages there ("before it could prepare the recorded review commits of" the role).
The daemon logs the wait once for the pod:
`supervise: the issue pod is replaced before a review role the issue's plan defines starts, because its role-init prepares no recorded review commits for that role`.
This does not raise the project's general API floor, and it delays no reviewer, tester, implementer, architect or controller start.

A review at a SHA-256 repository's 64-digit head needs a pod made at or above contract entry `20261224203006_sha256-review-heads`, whose role-init prepares such a head (`sandbox.Contracts.SHA256ReviewHeadsGap`); an older pod's role-init refuses any head but 40 digits, for every review role, the built-in reviewer included.
The Sandbox runtime refuses a review launch at a 64-digit head into an older pod until the pod's update round replaces it (`reviewRoleAwaitsCommits`), and the daemon's pod-update sweep gives that missing capability as a reason for each claim whose launch waits on the pod at a 64-digit head (`sha256ReviewHeadsDrift`, `internal/daemon/podupdate.go`), so the normal update round opens over it and the launch starts in the replacement.
A review at a 40-digit head still starts in an older pod.

Pin the daemon and matching worker image together.
A retained pod on another image whose maker is below the task-branch-adoption threshold resumes no Oh My Pi session (`resumeDirectoryUnknown`); the claim starts a fresh session instead ([Resume](session-store.md#resume)).
An already-running reviewer from an older build can still use its separate review clone.
Keep that clone while an older reviewer uses it.

A release that changes what a producer writes **into an envelope** is rolled in one order, which the contract number above does not cover:
that number holds a process to the daemon's API, while an envelope is written by one process and read by another, and the two are pinned separately.
**Roll the listener Deployment, then the plugin pair, then the Dispatch Deployment**, and expect the loss the middle step leaves.
Each of the other orders was traced on INFRA-1225, which replaced the string `none` with the literal `false`:

- **Plugins before the listener breaks sends.**
  The new skills tell an agent to write the new value, and the listener of the previous image decodes the field as a `*string`, so it answers `400` and the message is never sent.

- **Dispatch before the listener loses frames.**
  An old listener's durable consumer cannot decode what a new Dispatch outbox published, so it drops the message rather than relaying it.

- **Plugins last costs a replay window, and nothing else.**
  A `@sjawhar/pi-envoy` from before the change declares the field as the three words it knew, and its replay reads a stored frame against that strict schema, so a frame carrying the new value fails the parse and is logged and settled as "not an Envoy envelope".
  A session on such a pair keeps every live delivery, because its card renderer reads the field leniently and drops a value it does not know, and loses from its 72-hour replay window **every message the new value marks** — on INFRA-1225 the Dispatch deliveries that carry it, an answered ask, an approved artifact and a plain comment mention, and every agent message sent as wanting no reply, including one an un-rolled sender sent itself, since a rolled listener writes each of those to the bus in the new spelling too.

That last loss is the one this order accepts, so the window between the listener and the plugin pair is the window to keep short.

A release that changes how the listener names a message it stores is rolled in its own order.
The release whose listener names a Legion daemon outbox message by its key and a hash of its content (`bus.MsgIDKey`) rolls **every Legion daemon first, then the listener**:

- **The listener before the daemon can wake a role twice.**
  A daemon of the release before composes a catch-up, an owner-step, a merge-queue removal, a merge-forward message or a conflict notice again at each attempt.
  Where the state its text is built from changed between the tries, its retry after a lost answer, a `503` or a crash between the publish and the row's end carries other bytes, and the new listener gives it another hash, another message id on the role forward and the kept copy, and another entry in its record of what the holder took: the holder can be sent the message twice.
  The listener of the release before names that retry by its key alone, so the stream drops it.

- **The daemon before the listener costs nothing.**
  The new daemon sends an outbox row's same bytes at every attempt (`outbox.first_publish`), and the listener of the release before names them by the key, as it named the earlier daemon's retries.

Before a listener pin moves to that listener, generate the project manifest described in the [daemon release gate instructions](../../packages/envoy/scripts/README.md#daemon-release-gatesh) from the selected deployment.
Run the daemon release gate with the commit that carries the new daemon, and move the pin only when it prints `GATE OPEN`.
