# The memory guard in the controller's pod

The daemon-launched controller runs in a pod of its own, whose one container, `controller`, has one memory limit ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
Under gVisor a container that passes its limit is stopped whole, `OOMKilled`, and the controller's turn ends with it.
In a gVisor pod the launcher of that container runs the same memory guard as an issue pod's launcher ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)), and the guard acts before that point.
When the pod's anonymous memory reaches a share of the limit, the guard ends with `SIGKILL`, of the processes that are neither Legion's own nor the agent's own, the process that grew the most over its last few reads, else the largest one it has read at most once in its last two readings near the limit, else the one that grew the most since the guard's first kill while the reading stays near the limit, else the largest, a fork that still runs its parent's program counted by what it holds over its parent, and, from halfway between that share and the limit, every process that grew over its last few reads and, where one it may end is not new to its stay near the limit, every one that grew since the guard's first kill in that stay, every one that started during that stay and is no fork with memory of its own, and every one new to that stay with memory of its own, each a kill of its own, and the daemon tells the controller why.
The rest of the pod goes on: the guard never ends the launcher, the shim or Oh My Pi, so the controller's turn does not end for the kill, and the command that was ended fails in the turn that ran it.
The launcher runs the guard with the controller pod's rules (`serveMemoryGuard` and `controllerClassifier`, `packages/daemon/internal/launcher/memoryguard.go`).
"What it reads", "What it ends" and "After a kill: the rise rule" of [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) hold here as written, among them the order of ends with the processes new to the stay in the band that hold memory of their own, growth since the stay's first kill and a fork ranked by its size less its parent's in it, the kill at one reading at or above the urgent share of every process that grew over the window or is of the three sets of the stay (those sets on the condition "What it ends" states for them), the band, and the first kill chosen at the mark, with the `smaps` and a fork's program read again and the processes started since the band's last reading looked for where none grew or at the urgent share, and the `rule`, `sizes`, `less_parent` and `new_read` of each `ended` line.
The two rules of "What it ends where it would give a rise up" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) are an issue pod's alone: in either of the launcher's forms the controller pod's guard ends no agent and, once it has given a rise up, ends nothing more for that rise until the reading has gone below the mark.
The controller's pod has its own list of what the guard spares (below), its own act share, 85 by default where an issue pod's is 75, and its own longest wait after a kill, 1 second by default ("The settings", below).
Where `runtime.kubernetes.sandbox.type` is `microvm` the controller's pod runs in a microVM, whose own kernel stops one process of the container rather than the whole container, and its launcher runs the guest watch in this guard's place ("In the controller's pod" in [Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).

**What gVisor measured.**
Measured on 2026-11-18 in gVisor pods of 4 GiB and of 8 GiB, each with its memory request equal to its limit and a CPU limit of 1500m (and seven runs at 1 CPU, the controller pod's default), by `TestControllerPodMemoryGuardLiveSandbox` (`packages/daemon/internal/launcher/memoryguard_live_test.go` at `1c9d541d`), whose binary was the container's PID 1 and ran the launcher's single-role form at the controller pod's defaults, with the test binary in the shim's place, run as `worker-shim`, and a copy of it in Oh My Pi's place, run as Oh My Pi is run (49 Jobs at `1c9d541d`, and INFRA-3531's tester's own latepool probe 7 times, dispatch://INFRA-3531/artifact/t17o-2026-11-18-tar-gz).
That test is now the controller pod's live program, `controllerLiveProgram`, and "Measuring it again" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) gives the command that builds it and the one a pod runs, `env LEGION_MEMORY_GUARD_LIVE=controller LEGION_CONTROLLER_LIVE_SCENARIO=<scenario> /live/launcher.test`.
A Python process that grew by 64 MiB every quarter of a second was ended alone at 85.17% of the 4 GiB limit and 85.05% of the 8 GiB limit, within 2 ms of the first reading at the mark, and the reading fell within 52 ms and 76 ms of the kill.
Beside a parent holding a block of 3/8 of the limit and three forks that only slept, each reporting that block as its own, the same grower was the one process ended, although it was smaller than the block.
Six such growers at once, about 1.5 GiB a second together, were ended one by one, and the pod lived, alone, beside an agent the guard spares holding 60% of the limit (7 of 7 runs at 4 GiB, 7 of 7 at 1 CPU, 3 of 3 at 8 GiB), beside sleeping forks of a shared block (7 of 7 and 3 of 3), and starting late beside sleeping forks that held the pod in the band (7 of 7 and 3 of 3, and the tester's probe 7 of 7), where the first kill ended a grower in every run, no kill ended a parent or a sleeping fork while a grower lived, and the highest reading of a 4 GiB run stayed 135 MiB or more below the point where the pod ends.
In every run the first kill came 0.2 ms to 109 ms after the first reading at or above the mark, past one interval in three `latepool` runs at 4 GiB, each of which searched for processes started after the band's last reading (101, 102 and 108 ms), and once a killed process had exited, the next kill came at the next reading while a grower still grew; the longest time from a kill to the killed process's exit was 138 ms.
A file of 1.5 times the act share of the limit, mapped and read for 60 seconds, raised the memory counter to 158% and 156% of the limit, and the guard ended nothing.
With the reading held in the band for a minute and nothing growing, the guard's reads cost 1.5 ms and 1.4 ms of CPU a reading.
With no guard, the last `AnonPages` reading before the sandbox was stopped `OOMKilled` was 97.02% of the 4 GiB limit and 98.61% of the 8 GiB limit, so the default act share plus one interval of the fastest single rise measured (43 MiB) stays 449 MiB and 1,072 MiB below the point where the pod ends.
Across the ten waves of 2026-11-17 and 2026-11-18 at `b895ae8a` to `1c9d541d`, that last reading moved by 34.8 MiB at 4 GiB (96.75% to 97.60%) and 15.5 MiB at 8 GiB (98.42% to 98.61%).

**Where it runs.**
Only the launcher's single-role form runs this guard, and only as the first process of its container, PID 1: the `legion launcher --role controller` of the controller's pod, under `runtime: kubernetes` and `controller: daemon`, in gVisor.
Only that process sees every process of the container.
A launcher started any other way writes one `off` line and runs no guard.
Where `session_database.writer_audience` is set, the controller's launcher runs the roles-dir form instead, and the guard it runs there knows the controller's processes as an issue pod's guard knows a role's, over the controller's `role-init`, but keeps this pod's act share and rules, since the launcher tells the pod by its one role, `controller` ("The pod under `writer_audience`" in [Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
The controller's pod runs in the project's sandbox ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
In gVisor its launcher runs this guard, and its kill reports go on a connection whose acknowledgement carried guard settings, as a gVisor issue pod's do.
In a microVM, where the launcher is given `--microvm`, it runs the guest watch in the guard's place, and its reports go on a connection whose acknowledgement carried `kernelKills` (`runsGuest`, `packages/daemon/internal/launcher/launcher.go`).
The launcher knows which from its own `--microvm` flag, fixed when the pod is built, and never from the daemon's answer, so a gVisor controller pod that a daemon re-adopts after a change of `type` keeps its guard until a launch replaces the pod.
No guard runs where the controller runs outside a pod, since no launcher runs there:
under `runtime: tmux` the daemon-launched controller is a pane in a window of its own, and under `controller: operator` it is the Oh My Pi that a person's `legion controller start` runs ([Operator-launched controller](operator-launched-controller.md#operator-launched-controller)).

**What it spares, and what it may end.**
The guard never ends a process whose end would end the controller's turn: ending Oh My Pi ends the turn, and ending a command it ran does not.
The launcher knows each spared process by its place in the process tree first, and by its executable and its arguments second, so a program that copies the name or the arguments of a spared one elsewhere in the tree is not spared (`controllerClassifier`).
The controller's pod has no `role-init`: the launcher starts the shim in the container's own namespaces.
The guard spares:

- the launcher itself, PID 1;

- each process the launcher runs for a step of its own, which its `pidGuard` holds, with every process under it;

- the shim, the generation the launcher started, while that process is the launcher's own executable run as `worker-shim`:
  once the launcher has reaped the shim, the kernel may give its pid to another process;

- the shim's own children: Oh My Pi, whether its start wrapper has run `exec` yet or not, the agent-secrets renewer and its keygen.
  The shim reaps the orphans its tree leaves (`--reap-orphans`, [Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)), so an orphan of a command Oh My Pi ran becomes a direct child of the shim as well.
  The launcher tells the shim's own children apart (`shimOwnChildren`): Oh My Pi is the oldest direct child that does not run the shim's `--agent-secrets-bin`, since every orphan descends from Oh My Pi's commands and is younger than it, and the renewer and keygen run that executable as `renew` and `keygen`.
  Any other direct child of the shim is an adopted orphan, which the guard may end as it may end one that PID 1 adopted.
  An orphan that runs that executable as `renew` or `keygen` is spared: that is the rule's cost;

- Oh My Pi's helpers, each reached from Oh My Pi through a chain of helpers, by the rule of an issue pod:
  a process that runs Oh My Pi's own executable with a first argument that starts `__omp_worker_`, except `__omp_worker_js_eval_process`, the kernel of the JavaScript eval tool.

Every other process may be ended: a command the controller ran and what that command started, the JavaScript eval kernel wherever it runs and what it starts, a Python kernel, what a helper runs that is no helper, a helper's name under a command, a `worker-shim` that is not the launcher's generation, an orphan that PID 1 or the shim adopted, and a shell that `kubectl exec` started with what it runs.

**Whom it tells.**
Every process of the container is the controller's, spared or not.
So the guard reports every kill to the controller, and the `ended` line of each kill names `role=controller`:
a kill of a command the controller ran, of an orphan under PID 1, and of a process that a `kubectl exec` started.
For each kill the launcher sends one `launcher_memory_kill` frame on the controller's connection, by the rules of "The report and the note" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod): only on a connection whose answer carried settings, up to 32 reports that wait, and the same drops with a line.
The daemon applies each report once, under the event id `memory-guard-kill:<guard>:<sequence>`, as the fact `intake.ControllerMemoryGuardKill`.
It credits the kill to the claim and the pod that the connection authenticated as, and never to anything the report says.
For a claim that is not the project's controller, the workflow tells nobody and writes a line in the daemon's log.
For the controller's claim it writes one controller notice of kind `memory-guard-kill` for each kill, under the project key as a `tick` is (`controllerMemoryGuardKill`, `packages/daemon/internal/workflow/engine_memory.go`).
The outbox publishes the notice to the controller's role topic, `notifications.role.legion-<project>-controller`, as `memory-guard-kill on <PROJECT>`, once the registered controller session holds that role live, as it publishes every controller notice.
Each kill is a notice of its own, also while the notice of an earlier kill is still unsent.
The notice names the process as the lines do, by its executable's base name or its `comm`, with its pid, its size, the pod's reading and the limit in binary units, and it prints no argument:

```text
The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: `<name>` (pid <pid>) held <size> of anonymous memory while the pod's anonymous memory read <reading> of its <limit> limit. Your session and the pod's other processes go on. Do not run the same program again unchanged: bound its output (a page, a limit, a stream), or send heavy work where your deployment's instructions say.
```

In a microVM controller pod the guest watch's report carries the kernel's cause, the launcher sends it only on a connection whose answer carried `kernelKills`, and the daemon chooses the note by that cause, as it does for a role (`controllerMemoryGuardKill`).
For `cause: kernel`, a command of the controller's, the daemon logs `workflow: the controller whose program the pod's kernel stopped is told why`, and the note is:

```text
The pod's kernel stopped one of your processes because the pod ran out of memory: `<name>` (pid <pid>) held <size> when the pod's memory read <counter> of its <limit> limit. Your session and the pod's other processes go on. Do not run the same program again unchanged: bound its output (a page, a limit, a stream), or send heavy work where your deployment's instructions say.
```

For `cause: kernel-protected`, one of the processes that run the controller's session, the daemon logs `workflow: the controller is told why the pod's kernel stopped one of the processes that run its session`, and the note is:

```text
The pod's kernel stopped one of your processes because the pod ran out of memory: `<name>` (pid <pid>) held <size> when the pod's memory read <counter> of its <limit> limit. It was one of the processes that run your session, not a command you ran. If it was your agent, your turn ended with it, and so did every command it was running. The daemon then starts the same session again, as it does after any exit of your session's process. Bound the output of what you run (a page, a limit, a stream), and send heavy work where your deployment's instructions say.
```

A report with no cause, the guard's, gets the guard's note above.

An `eval` cell that answers `Kernel died during execution; completion is uncertain` beside such a notice is that kill: the process stopped was the cell's kernel.
The report-loss cases in "The report and the note" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) also apply to controller notices:

- The launcher drops the report.

- The connection ends before the daemon reads the frame.

- The daemon refuses the report because it fails frame checks or has no receiver for that pod kind.

- The report remains queued at daemon shutdown or its 24-hour arrival deadline.

A claim that is not the controller's also produces no notice.
In each case the `ended` line stays in the `controller` container's log.

**The settings.**

```yaml
runtime:
  kubernetes:
    memory_guard:
      controller_pod:
        enabled: true
        act_percent: 85
        floor_percent: 10
        wait_seconds: 1
        interval_milliseconds: 100
```

Those are the defaults, and the guard is on in a gVisor controller pod wherever the file says nothing.
The block configures the guard of a gVisor controller pod alone, and does not turn off the guest watch of a microVM controller pod ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).
The block has the five members of `issue_pods`, with the same ranges and the same defaults but the act share, 85 here where an issue pod's is 75, and the wait, and the loader refuses a value outside its range by its whole key (`runtime.kubernetes.memory_guard.controller_pod.act_percent must be between 50 and 90`).
The wait after a kill is 1 second here, where an issue pod's is 5.
It is the most the guard waits: it decides at each reading once every process it killed at the reading of the kill has exited, one process below the urgent share and at or above it every process that grew or is of the three sets of the stay on the condition "What it ends" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) states for them, so the wait holds it back only while one of them has not exited, and the wait bounds how long it reads on with no fall and no growth since the kill before it gives the rise up.
In the 4 GiB run of the tester's shared-page probe ("What it ends" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)), the pod ended 3.4 seconds after a kill that freed nothing, and a wait of 1 second has the guard decide on the next process before such an end, also where a killed process has not exited.
Each block is settled from its own members and its own defaults: a value under `issue_pods` never moves the controller's pod, and a value under `controller_pod` never moves an issue pod.
The daemon hands the controller pod's launcher this block alone, on its answer to each hello (`memoryGuard` in `launcher_hello_ack`, `launcherHelloAck` in `packages/daemon/internal/runtime/sandbox/launcher_auth.go`).
The same answer carries `kernelKills: true`, which a gVisor controller pod's launcher ignores; a microVM controller pod's launcher applies none of this block's settings and reads `kernelKills` alone.
So a change applies at the launcher's next connection, which every daemon restart gives it, and replaces no pod.
Before the first answer the guard runs at these defaults, its wait of 1 second included, so the pod is guarded while the daemon is away.
In the roles-dir form under `writer_audience` it starts instead at an act share of 85 and an issue pod's wait of 5 seconds (`memoryguard.ControllerRolesDirStart`), the start that form had before an issue pod's default moved to 75, until its first answer hands it this block.
Under `enabled: false` the daemon's answer carries no settings, the same answer a daemon built before this guard gives: the guard turns off with one line, and a later answer that carries settings turns it on again.
The launcher's own check of the ranges, the `settings` line, and the readings and hourly lines of a guard that is off are as "The settings" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) says.

**The lines.**
The guard writes the lines of "The lines" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod), its `processes` lines among them, and a line that names a role names `controller` (`role=controller`, `largest_role=controller`, and a `processes` line's `roles` holds `controller` alone); its `stopped for this rise` line names the processes it could not read in `unread_processes`, as there, and no `ended` line of it names `rule=agent` or `rule=since-stop`.
In this container the launcher's lines about the reports carry no `<role>: ` prefix.

**How a running controller pod takes it.**
The guard is part of the launcher, which is the image's `legion`, so the controller's pod takes the guard only when it runs on an image of the release that adds it.
The launcher of an earlier image runs no guard in its single-role form, and it ignores the settings the daemon hands it.
The release that adds the guard also moves the daemon API contract, so a daemon's first boot on that release relaunches the controller onto its plugins at once, where the daemon knows a plugin pair to install ([Contract discipline](contract-discipline.md#contract-discipline)).
That relaunch replaces a controller pod built on another image, and the fresh pod comes up on the configured image, with the release's launcher and its guard ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
So the controller's pod takes the guard at the deploy, with no operator step.
A suspend and resume of the controller's claim (`legion claims suspend`, then `legion claims resume`) is for a controller pod that a daemon of an earlier release keeps: such a daemon keeps the pod at the relaunch that installs its plugins.

**What it does not do.**

- It does not keep its lines apart from the output of the shim and Oh My Pi.
  The launcher writes its lines to the container's stderr with no prefix, through the same writer as that output, so a line that the shim or Oh My Pi has not finished can be joined to a guard line.
  Read them with `kubectl -n <namespace> logs legion-<project>-controller -c controller | grep 'launcher: memory guard: '`, a pattern that does not anchor the start of the line.

- It does not tell the controller's own work from another process of the pod.
  A process that a `kubectl exec` started, and an orphan under PID 1, are the controller's to the guard, so the controller is told of their kill as of its own command's.

- It does not lift any limit of the issue pod's guard ("What it does not do" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)).
  Among them, it never ends memory that Oh My Pi holds in its own process, it never ends a process it cannot read, and it does not stop a fill faster than its margin.
  The controller's pod has no role namespaces, so a process that is not dumpable reads as the second kind of "It does not end a process it cannot read" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod) wherever it runs in that pod.
  When Oh My Pi itself fills the limit, the container still ends `OOMKilled`, and the daemon relaunches the controller and resumes its session, unless the session has finished a turn and that death is its second end in a row before another finished turn, or the session is older than `controller_session_max_age_hours`, when the relaunch starts a fresh session ("The claim" in [Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
