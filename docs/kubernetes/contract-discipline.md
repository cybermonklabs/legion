# Contract discipline

The Go daemon's own contract number is 275 (the greatest number `packages/daemon/internal/api/version.go` gives a numbered entry) plus the count of contract entries its build carries (`internal/api/contract_<id>_<slug>.go`, each named for the UTC second its author made it).
An entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`, and a `legion` whose written order does not name exactly its own entries refuses to start, naming the difference.
`legion version --contracts` prints the numbers of the build it runs from: `contract <n>` first, then `order stamped` for a release's or a worker image's build or `order id` for any other build, whose entries are numbered in the order of their ids, then one line `<id> <number> <slug>` for each entry.
A section of this guide about a release that adds a contract entry names the entry by its id, never by a number, and the operator reads that entry's number in the build they run with `legion version --contracts`.
Each claim records the contract its process registered with as `pluginContract`.
A role's `pi-legion` declares the contract it was built against in the manifest its pack step writes (`packages/pi-legion/AGENTS.md`), and the daemon's boot pass (`refreshStalePlugins` in `packages/daemon/internal/daemon/daemon_reconciliation.go`) and its registration path (`internal/supervise/plugin.go`) agree on one rule:
a registered claim whose recorded contract differs from the daemon's own, or is unrecorded
— every claim is unrecorded the first time a daemon boots on a release that records contracts at all
— runs on this daemon's plugin before it takes another task, and it gets there by being relaunched onto it, asked nothing first.

The lane asks its worker nothing and opens no round (`refreshPlugin` in `packages/daemon/internal/supervise/plugin.go`).
A stale claim costs one paced wake, the relaunch itself, which keeps a worker's issue pod and its disk.
A worker keeps its turn and the background work its process reported, since its relaunch waits for both to end (below).
Until this release the daemon asked first — a claim whose plugin had `ready_for_update` was given an update round of its own, `plugin:<daemon contract>`, and kept running until its worker had pushed and answered — and that ask cost a second paced wake and a model turn for every live session, which took INFRA's wake queue 6 h 23 min to drain at the boot of 2026-11-10 (dispatch://INFRA-2712).
Nothing opens such a round now, and a boot takes every claim an earlier daemon left in one out of it (`endPluginRounds` in `packages/daemon/internal/daemon/daemon_reconciliation.go`), which releases the task that round was holding back.
The [pod update round](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod) still asks each role it waits for to push its work before the daemon replaces the pod.

When a deployment sets a positive wake rate, the number of relaunches in the pacing at once is bounded because the lane shares one queue with every wake that starts or continues a tree's work.
A gate grants the lane `worker_wakes_per_minute` credits (`RefreshGate` in `internal/supervise/gate.go`), one held by each relaunch from the moment the pass posts it until no launch of that relaunch is owed, so the lane holds about a minute of the pacing and a newly admitted tree's first launch waits that long rather than the whole fleet's refresh.
A relaunch keeps its credit through a retry, a hold of the project pause's gate and a wait at its issue pod's start gate.
So each `plugin-refresh` wake in the pacing holds a credit, and the lane never has more than `worker_wakes_per_minute` wakes in the pacing.
A start that waits for the session store or for the pod's update round gives its credit back, because that wait can take hours.
The retry of that start waits as a plain `launch` wake.
The pass re-reads the machines' own waiting wakes at every orphan sweep and corrects the count, and the sweep posts the next credits' worth, so a fleet of N stale sessions that nothing holds drains in about N ÷ rate minutes.
A deployment that omits `worker_wakes_per_minute` or sets it to `0` has no pacing.
The refresh gate grants every request, and the pass admits in one tick every stale claim that nothing holds.
Each of those relaunches waits under a wake kind of its own, `plugin-refresh`, which no other launch carries, so `wakesWaiting` on `GET /legion/v1/state` tells a fleet's refresh from the launches that start work;
`claimsToRefresh` on the same body is what the lane still has to do, which the wakes cannot say while the gate holds only a minute of them.

Two relaunches stand outside the gate.
The project controller's own claim is relaunched at once, whatever contract it records, mid-turn and with whatever background work it runs: its pod holds no issue workspace, so it has nothing to push, and its wake is exempt from the pacing altogether, so an operator reads a running wave through the one session that comes back ahead of it.
An initial registration that still differs from the daemon's is relaunched at once too, under the plain `launch` kind, because it is that one claim's own launch rather than a wave: its agent is refused in words and its process exits on the refusal, so no running turn could lose anything.
A re-registration of the recorded session that still differs comes from a process that can hold reported work, so it reads the hold below first.
Where the hold stands, the re-registration is accepted, with no refusal, no relaunch and no charge.
Where it does not, the re-registration is refused and relaunched as an initial one is, and the wake that relaunch parks reads the hold again before it launches.

A worker's turn is waited out:
a stale claim in a turn is left running, its relaunch held until the turn ends (`holdStaleRelaunch` records it, `turnEnded` runs it back through `refreshPlugin`, both in `packages/daemon/internal/supervise/`), because a worker the lane asks nothing is exactly the worker whose unpushed turn the relaunch would throw away.
That end asks the gate for a credit of its own, and takes the next sweep's where the gate is full.
The hold logs `supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end` once, and goes with the process it was made for if that process dies, is suspended or is retired first.
The admitted wake re-reads its claim before it launches: a claim no longer stale, in a turn since it was admitted, or held since by the rule below is relaunched not at all, keeps its turn, its work and whatever task it holds, gives its credit back, and is admitted again once nothing holds it.
Each relaunch is made once, uncharged, through the moved-address relaunch path (`interrupted` → `launch`;
the task of a turn in flight goes back to waiting and is delivered again, while a turn that was waited out has already retired its own finished task;
a claim whose suspension is held for its turn is suspended instead of relaunched, and its next resume launches on the current plugin;
a claim still launching is left to its registration, which decides it the moment it arrives).
The runtime's `Resume` only waits out the process it replaces and never stops it, so a stale-plugin replacement suspends the old process first (`stopFirst`): a start over a process still running fails, is charged a launch failure and moves the claim two generations.
Each relaunch logs one line, exactly `supervise: the process speaks another plugin contract; relaunching it onto the current plugin`, naming `claim`, `incarnation`, `pluginContract` (0 when the claim recorded none), `daemonApiVersion` (the daemon's own number, the first line of its `legion version --contracts`) and `trigger` (`boot`, `registration`, `activity`, or `sweep`:
a relaunch the tree lifecycle or the store refuses leaves the claim live and stale, so the orphan sweep
— the one periodic pass that already reads every claim — posts it again until one attempt starts).

A worker's reported background work is waited out as its turn is (`ReplacementHold` in `packages/daemon/internal/supervise/plugin.go`, which the machine and the daemon's pass both read).
An automatic refresh replaces the process of a stale worker, which is any role but the project controller, only when each of these is true:

- The claim records a process.

- The claim is in no turn.

- The last activity report of that process at the claim's current generation is dated at or after the start of the claim's last turn, and it names no background work running: no async job, no subagent and no Claude Code background task.

Each other reading holds the refresh: a report that names running work, no report, a report older than the last turn, or a read of the report that the store did not answer.
A launch over a claim that records no process lets no process go, so no report holds it: the retry of a launch that failed after it let the old process go starts as it did before.
A hold keeps the process, its child processes and its task, parks no wake, holds no credit of the refresh gate, charges nothing and writes nothing of the claim.
The claim stays stale, which is the refresh still owed: it stays in the lane's stale set and in `claimsToRefresh` until its relaunch runs, and each sweep posts it again.
Its next task is held too, since a stale claim is handed no task (below), so a hold for running work holds that task for as long as the work runs, with no bound of its own.
Past `worker_background_hours` the hold's owner is told, and the hold goes on (below).

The hold logs `supervise: the process speaks another plugin contract; its relaunch waits for the work its process reported` at Info, once for each change of hold or generation rather than at every sweep.
The line names `claim`, `hold`, `generation`, `reportedAt` (the time of the report it read, zero for none), `lastTurnStart`, `kinds` (the kinds of work the report names: `async-job`, `subagent`, `claude-background-task`), `trigger` and, for a read that failed, `error`.
`hold` is `background` for a report of running work, `unreported` for no report at this generation or one dated before the last turn's start, and `read-failed` for a read the store did not answer.
`trigger` names what found the claim: `boot`, `sweep`, `registration`, `activity` (a report of the process) or `wake` (the admitted wake's re-read, above).
The pass reads the same rule over the report the store holds, and posts a claim it holds with no credit, as it posts a claim in a turn.
Each pass that posts at least one claim logs `daemon: the stale-plugin pass posted its claims` at Info, naming `trigger`, `posted`, `credited` and `uncredited`.
A pass at every sweep with `credited` 0, while no line says the refresh gate is full, says that every claim it posted waits on a turn or on its process's report.

The process reports again when its work ends, and that report raises the refresh itself, as do the turn's end, the next sweep and the next boot.
The latest of those is the sweep, once a minute, so the relaunch starts within one sweep and the pacing's own wait after the report that names no running work.
A report sent in a turn raises the refresh at that turn's end.
After a daemon restart over a task the claim never confirmed, the turn's end first waits out the restart's doubt about which turn ran that task, one `worker_rpc_timeout_seconds`, so the refresh comes that long after the turn's end.
The report raises the refresh only of a claim the pass would post.
While the refresh is held, the old plugin can still report: its ready, its activity reports and its re-registration are served, and every other `legion` call keeps its stale refusal (below).
The project controller is never held: it keeps its immediate relaunch, also mid-turn (above).

A hold is a wait that the daemon dates and tells.
The hold of one launch (claim and generation) begins when the daemon first holds that launch's refresh, for a turn or for any `hold`, as the daemon's clock reads it, and the store keeps that time in a table of its own, `stale_refresh_holds`, never in the claim's row.
So a turn, a change of `hold`, a report that lets the refresh through followed by another hold at the same launch, and a daemon restart all leave it as it was, and a relaunch begins a new hold.
The supervisor hands each of its hold decisions to the daemon's teller (`Deps.RefreshHeld` in `packages/daemon/internal/supervise/machine.go`, `refreshHeld` in `packages/daemon/internal/daemon/refresh_hold.go`), and publishes the hold it last decided on the claim's view (`ClaimView.RefreshHold`) while that hold stands.
The supervisor calls `Deps.RefreshHeld` inside the machine's decision, under the machine's lock, so the teller reads nothing of the machine: the claim and the hold it is handed are all it has.
The minute sweep has a teller of its own beside the stale-plugin pass, never inside it (`tellHeldRefreshes`), that reads the published hold rather than the report the store holds, so a held claim the pass posts to no machine is told too: a `read-failed` hold whose report reads settled while the refresh gate is full, or an idle claim nothing else reaches.
The sweep's teller tells no claim the lane would not take: one with no session, no process or no capability, nor, until its round ends, one in a pod update round, which has its own bound and its own telling.

Past `worker_background_hours` (4 hours by default; at exactly the limit nothing is told), the daemon queues one `refresh-held` notice on the held role's issue, for the architect the notice routing names from that issue, so a held architect is told itself.
It queues it once for each launch, with the told time written to `stale_refresh_holds` in the same transaction, so a later sweep or a restart tells nobody twice.
A task that waits for the refresh, has waited past the limit itself and was named by no telling is told once more, by name; the telling marks each task it names, in the same transaction, so a restart tells it no second time.
The notice's reason names the held role and its issue, when the hold began, the limit, the hold's class, the last report of the process, the waiting task or that none waits, and the acts that end the hold for that kind of role: the work's end in the role's own session; a stop (never offered for a tree's root architect), a suspension and resumption, or a fresh session (only outside a turn), each asked of the controller; and a move of the issue to `backlog` or `icebox` where the issue's leave would not keep the role.
The telling changes no credit, no pacing, no task and no session, and the hold goes on.
Where the notice's delivery to that architect ends undelivered, or waits on an architect's claim suspended other than by the idle release in a tree that does not linger, the daemon writes the telling on the held role's issue as a Dispatch comment and queues one `refresh-held-alert`, which the alert route delivers ([Alerts](../site/src/content/docs/legion/running-legion.md#alerts)).
A tree root's architect that its own exit suspended is written for too: the delivery can start it again, where a wake reaches its issue and no pause or queued start holds it, and it then takes the notice itself as well, but that start can be refused or not come.
The project's controller gets no copy.
Where the architect's claim is suspended, the notice to it keeps waiting and reaches it when its claim resumes.
The comment and the alert hold the notice's words, why the architect did not take it, and the operator's commands that end the hold: `legion claims suspend` then `legion claims resume`, and `legion claims stop`, which they do not name for a tree's root architect.
In a deployment with no alert topic, the alert line in the daemon's log is the alert, and the comment is still written.
A role held on an issue of another project gets the alert alone, queued under the daemon's own project key.
A daemon without the workflow (no `dispatch_url`) writes each telling once as a line of its log, with the operator's commands as the acts that end the hold.
A store read or write that fails tells nothing and writes one Warn line, and the next decision or sweep tries again.

Four limits follow from what the rule reads:

- A contract relaunch still ends a project controller's own long background job, because the controller reports no activity.

- A worker whose process reports background work running waits on its old contract, with its next task, for as long as that work runs.
  A job that never ends, such as a forgotten dev server or a hung subagent, holds both until an operator suspends and resumes its claim (`legion claims suspend`, then `legion claims resume`), which brings a process on the current plugin.
  The suspension stops the old process and the job it runs.
  Past `worker_background_hours` the architect that owns the issue is told of the hold, with the task that waits and the acts that end it (above).

- A worker that has sent no activity report in its launch, such as a Claude Code role under tmux that has run no turn, waits on its old contract until it reports, or until an operator suspends and resumes its claim, which stops the old process and whatever it still runs.
  A worker whose every report the daemon refuses waits on its old contract too, until an operator suspends and resumes its claim: a stale named claim, such as `implementer-2`, whose process runs a plugin from before the plugins reported under their own registered claim, sends each report under its role's claim token, and the daemon refuses each one at authentication (`api: refused a session activity report`).
  Past `worker_background_hours` the architect that owns the issue is told of the hold, in either case, and the telling names a refusal of each report as one possible cause.

- A background job that a turn starts after the turn's last report of no running work, and that no report names before the turn's end, is not acknowledged work: the turn's end decides from that last report and can replace the job.

Under Kubernetes that relaunch keeps an issue pod
— even one built from another image — rather than replacing it, and it keeps the controller's pod unless that pod was built on another image, runs as another ServiceAccount, or holds a role Secret whose GitHub default owner the controller's bundle no longer holds (below):
the role's shim runs the start wrapper, `/bin/sh -c '<start script>' legion-start <n> <setup command…> <omp argv…>` (`startArgv`, `internal/runtime/sandbox/plugins.go`;
`<n>` is the setup command's word count, 0 with none), whose install step runs `bun add --backend=copyfile --exact @sjawhar/pi-legion@<version> @sjawhar/pi-envoy@<version>` (a tarball path or URL source is handed to `bun add` as written;
`--backend=copyfile` because the issue's bun install cache and the generation directory now share the issue's volume, where bun would otherwise hardlink the installed files out of that cache and an in-place edit of either would corrupt the other for the life of the volume) into a fresh generation directory, `$XDG_STATE_HOME/legion-plugins/g<generation>/` (`/legion/scratch/state/<agent>/legion-plugins/g<N>/`), checks with a `node -e` snippet that the installed `pi-legion`'s packed manifest declares the daemon's own contract (exiting 1 before `exec`, printing `legion plugins: @sjawhar/pi-legion@<v> declares daemon API contract <got>; this daemon requires <want>` when it does not), and then `exec "$@"`s into Oh My Pi, which starts with `--extension <gen dir>/node_modules/@sjawhar/pi-envoy --extension <gen dir>/node_modules/@sjawhar/pi-legion` in place of `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`.
A pod the same relaunch replaces
— a suspended Sandbox, a lost launcher binding, a failed init container, a moved address, a pod no round covers running as another ServiceAccount, a controller pod built on another image, a controller pod whose recorded GitHub default the controller's bundle no longer holds
— installs nothing: it comes up on the configured image, whose copies the boot gate already holds to the daemon's contract.
An issue pod merely running another image is replaced by no relaunch at all, stale-plugin or not, and by no update round either:
the image is drift that drains, so the pod keeps working on it, its Oh My Pi roles on the daemon's plugins, until its idle release, after which the issue's next pod is built on the configured image ([Idle release](idle-release.md#idle-release)); only a floor raised above the contract the pod was made under replaces it sooner, through an update round (below).
Where an update round over the pod is over and no role process runs in it, a relaunch into it makes the round's own replacement (`roundPodEndsAtLaunch`), under the round's mark, and installs nothing, as any launch into that pod does (`RoundPodEnds`, `internal/runtime/sandbox/relaunch.go`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The controller's pod, which no round covers, is replaced by any relaunch that installs nothing, for any drift, and by a relaunch that installs the pair only when it was built on another image (`podImageDrift`, `internal/runtime/sandbox/drift.go`) or runs as a ServiceAccount other than the configured one (`accountDrift`, `internal/runtime/sandbox/sandbox.go`): the account is fixed for the pod's life, so `relaunch.go` replaces a pod no round covers for that drift whatever the launch installs.
Any relaunch, installing or not, also replaces a controller pod whose role Secret records a GitHub default owner the controller's bundle no longer holds (`controllerDefaultUnserved`, `internal/runtime/sandbox/ghcredential.go`), since the launch's credential write refuses such a pod and only a pod a launch makes takes a new default ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller), "The pod").
The install puts the release's plugins under the agent and nothing more, so an issue pod kept on another image goes on running another release's `legion launcher` as its PID 1, and another release's Oh My Pi, until its idle release; a release those can no longer serve raises the floor (below), and the controller's pod, which has nothing to push, is replaced instead.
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
Such a claim keeps its pod and its plugin, served on its old contract, until the pod's idle release, which releases a pod with a claim on another contract as it releases any idle pod, and the issue's next pod carries the configured image's plugin ([Idle release](idle-release.md#idle-release)).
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
Such a pane is decided by the same lane as any other pane: a relaunch onto the current plugin once no turn runs and its last report names no background work running, which keeps the turn it is in and the work it reported.
A pane that has run no turn since its launch has sent no report, so it waits on its old contract (the third limit above).

A stale caller's registration, but for a re-registration a hold accepts (above), is refused 409 with `pi-legion speaks daemon API contract <got>; this daemon requires <want>: the daemon is relaunching
this process onto the current plugin` (or, when it registered no contract at all, `pi-legion registered no daemon API contract; this daemon requires <want>: …`).
Its other calls but the three below get the same sentence — a claim route answers `{"error": …}`, a credential or workflow route `{"code":"STALE_PLUGIN_CONTRACT","error": …}` — logged `api: refused a call from a process on another plugin contract`;
the operator's own controller instead gets `…: run legion controller start with legion and legiond from this daemon's release`, since there is no pod for the daemon to relaunch it in.
Three calls of a stale worker are served, so that its old plugin can report while its relaunch is held: its `claims/ready`, its `claims/activity`, and, while the hold stands, a re-registration of its recorded session, which is answered with a new secret.
Its activity report reaches the store through the claim's own machine, which checks the generation the request's secret authenticated and then the session, as it checks a ready: a report of a generation the claim has left or of another session is refused 403.
The claim is still handed no task while it is stale (`staleRefusesClaim` in `internal/supervise/plugin.go`), so its next task goes to the process its relaunch starts on this daemon's contract.
A claim whose launch installs no plugin (a Claude Code role in a pod) is never refused on its contract: nothing relaunches it, so it is served on its old contract until its pod's idle release, or until the update round of a floor raised above its pod, and the next pod brings the configured image.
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

An unfiltered `legion claims list` shows live claims and retired claims of open or lingering trees.
The token- and issue-keyed operator reads also answer retired claims whose trees have ended.

`legion claims list` also prints one line of its own under the claims, what the daemon's last pod-update sweep decided about the project's two limits on opening rounds ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), `podUpdateRoundsLine` in `packages/daemon/cmd/legion/claims.go`):
`pod update rounds: max open 2, 1 a minute; in a round: 2 — INFRA-10, INFRA-1000; waiting on the open-round limit: 25 — <keys>; waiting on the limit a minute: none`, with `no limit` in place of a limit the file does not set, at most 20 keys of a list and then `and <n> more`, and `pod update rounds: the daemon has not swept yet` before the first sweep.
It is that sweep's own word, written whole when the sweep decided it, and it is printed whenever the command prints at all, over no claims as over many:
an operator served no line cannot tell a daemon that held no issue back from a binary too old to know the limits.
A `legion` of this release against a daemon of an earlier one, which serves no such record, prints `pod update rounds: this daemon does not report them; it is older than this binary` rather than the line of a daemon that has not swept.

What a new contract number never refreshes is the pod's own `legion` binary:
the launcher, the shim and `workspace-init` keep running the generation they were started with, and an issue pod keeps its image until its idle release, however long that is, so a release that changes the launcher's or the shim's own wire to the daemon is never something the contract relaunch fixes in place.

The floor is what carries such a release to the running issue pods.
It is the oldest daemon contract whose pods this daemon can still run roles in, `DaemonAPIFloor`, which `version.go` holds beside `DaemonAPIVersion`.
The first floor, `DaemonAPIFirstFloor` beside them, is the contract of the release that brought the floor.
Each issue pod the daemon makes records the making daemon's contract on its Sandbox's pod template, as the annotation `legion.dev/daemon-api-version`.
A pod with no such record, which a daemon before that release made, counts as made at the first floor, so the first floor stands for every daemon before it, and moving onto that release replaces no pod.
The drift read gives a pod recorded below the floor the floor kind, which breaks, so the orphan sweep opens an update round over it at once, paced by `pod_update_max_open_rounds` and `pod_update_rounds_per_minute`, with a reason that names the floor ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A pod recorded at the floor or above it gets no floor kind, and neither does a pod recorded above the daemon's own contract, which a pin moved back leaves.
A release raises the floor when a pod made by an older daemon can no longer run a role under it: for example a break in that pod's launcher, its shim, its `workspace-init`, its gh wrapper, the tokens it gets, or its Oh My Pi loading the daemon's plugin pair.
A release that breaks a pod with no record raises the floor above the first floor.
A release that raises no floor reaches each running issue pod at its idle release, when the issue's next pod is made on the configured image ([Idle release](idle-release.md#idle-release)).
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
For idle release and replacement, `sandbox.Runtime.WorkspaceWork` first asks the role's own shim to read its workspace.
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

Before a listener pin moves to that listener, run `packages/envoy/scripts/daemon-release-gate.sh --deployment <owner/repo> <commit>` with the commit that carries that daemon, and move the pin only when it prints `GATE OPEN`: it reads each project's pinned daemon image in the deployment's stack and opens only when every one holds that commit.
