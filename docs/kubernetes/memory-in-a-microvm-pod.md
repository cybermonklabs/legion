# Memory in a microVM pod

A microVM's kernel is the pod's own, and its out-of-memory killer stops one process of the container rather than the whole pod.
So the launcher of a microVM pod, an issue pod or the controller's, runs no memory guard ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod), [The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)), and writes one line that says so:

```text
launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process
```

It runs the guest watch in the guard's place (`memoryguard.Guest`, `packages/daemon/internal/memoryguard/guest.go`, started by `serveMemoryGuard`, `packages/daemon/internal/launcher/memoryguard.go`).
The guest watch ends no process itself.
It steers the pod's kernel to stop a command before an agent, names each process the kernel stopped, tells that process's role, logs the pod's memory each hour, and beside each hour line and after each kill writes a line that names each large process.
As the guard does, it runs only where the launcher is the container's first process: a launcher started any other way writes the guard's `off reason=the launcher is pid <n>, …` line and runs neither.
The launcher knows that its pod runs in a microVM from its own `--microvm` flag, which is fixed when the pod is built, and never from the daemon's answer.
`runtime.kubernetes.memory_guard` configures the gVisor guard alone, `issue_pods` the gVisor issue pods' and `controller_pod` the gVisor controller pod's:
the guest watch runs whatever that block says, `enabled: false` included, and a microVM pod's launcher applies no `memoryGuard` settings from any answer.

**In the controller's pod.**
Where `type` is `microvm`, the controller's launcher runs the guest watch by the rules of this section over the controller pod's classifier: `controllerClassifier` in the single-role form, or `podClassifier` in the roles-dir form where `session_database.writer_audience` is set ("What it spares, and what it may end" in [The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)).
In the single-role form, the processes that classifier protects are the ones that section's guard spares, and the session processes it marks are the shim and each of the shim's own children, never an orphan the shim adopted.
In that form every process of the container is the controller's, so each process the watch names is reported to the controller, and its `ended` line names `role=controller`.
In the single-role form that pod has no `role-init`: once the shim has exited, the launcher, PID 1, drains the exited generation itself, sending SIGTERM over the container's processes, waiting up to its stop grace for them to go, and sending SIGKILL to each one left (`cleanExitedGeneration`, `packages/daemon/internal/launcher/process.go`).
That drain's SIGKILL takes the place of `role-init`'s in "The kills" and "What the sign does not show" below, so the single-role watch's `SessionDrain` there is the stop grace and a second more (`controllerSessionDrain`, `packages/daemon/internal/launcher/memoryguard.go`); where `writer_audience` is set the roles-dir form uses role-init's drain, 3 s (`guestSessionDrain`), as an issue pod does.
The watch's lines are in the `controller` container's log, with no role prefix, and the daemon tells the controller of each kill as "Whom it tells" in [The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod) says.

**The score.**
The watch lists the container's processes every 100 ms, the guard's default interval, which `interval_milliseconds` does not change.
It asks the guard's classifier which processes are protected and whose role each one is (`podClassifier`, "What it protects, and why" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)).
At each scan it raises to `oom_score_adj` 1000 every process of a role that the classifier does not protect, where that process reads lower:
an external program a command runs, a language server, the eval kernel, and a process that an Oh My Pi restart left under the role's `role-init`.
From Oh My Pi `18.18.6-sami.20261128-225428` on, the tool processes Oh My Pi starts write 1000 into their own score as they start: its bash tool's external programs and the programs its builtins start, the eval kernels, its eval probe, its JS package installer and `direnv`; its `pty` shell and the shell that reads the rc file write it when their `-c` string starts (`packages/utils/src/oom-score.ts` and its callers there).
The scan finds those raised already and writes nothing for them, so its own raise reaches a language server, an MCP stdio server, a debug adapter, a Claude Code role's commands, a process an Oh My Pi restart left, what a login or rc file starts before such a shell's `-c` string runs, and a process Oh My Pi spawned directly because its launcher could not start.
It reads the process's start time again before each write, so a pid that another process took is not raised.

The processes the classifier protects keep the starting score, which is the launcher's own `oom_score_adj` at its start:
the launcher and the steps it runs itself, each `role-init` and shim, each agent, Oh My Pi's `__omp_worker_*` helpers, the Claude bridge's processes and the test database.
The watch sets one of them that reads above the starting score back to it, so an agent that raises its own score in its in-process shell does not stay raised.
Under role-init in a microVM pod, Oh My Pi is not dumpable from before its own code runs ("Who may use the socket under `writer_audience`" in [What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)), so its `oom_score_adj` is root's: no process of the role can raise it, and the watch has no write to make to it.
A Bun child of Oh My Pi that runs the same preload stays dumpable, and the watch raises it as any command.
A process of no role that the classifier does not protect, such as a shell that `kubectl exec` started, keeps the score it reads.

The kernel's out-of-memory killer stops the process with the highest badness.
A process's badness is its resident pages plus `oom_score_adj × limit / 1000`, where `limit` is the pod's memory limit in pages.
So a raise from the starting score to 1000 adds `(1000 − starting score) / 1000` of the limit to a command's badness.
The kernel therefore stops a raised command first, unless a protected process is larger than that command by more than that share of the limit.
The kubelet sets a container's starting score by its pod's QoS class, so the share differs by class:

- A `Guaranteed` container starts at `-997`.
  The raise then adds 199.7% of the limit, which is more than any process can hold.
  So a raised command outranks a protected process of any size, Oh My Pi included.

- A `Burstable` container starts at `1000 − 1000 × memory request / node memory`, which read 992 for a 1Gi request.
  The raise then adds `memory request / node memory` of the limit, 0.8% at 992.
  The kernel then stops a protected process before a command where that process is larger than the command by more than that share.
  Such a process can be an agent.

The tester measured both starting scores, `-997` and 992, on runc nodes, where a container runs on the node's own kernel, and not in a microVM (the result at `aae5e969`, dispatch://INFRA-3729).
A microVM pod's own starting score is the `score=` of its watch's `start` line ("The lines", below).

An issue pod is `Guaranteed` while each `cpu` and `memory` request of `runtime.kubernetes.resources.issue` equals its limit.
That holds unless the file sets `cpu_request` or `memory_request` below its limit.
A request that the file leaves out takes the file's limit where the file sets one.
Else it takes the default's request, which equals the default's limit ([Configuration](configuration.md#configuration)).
Keep each request equal to its limit where issue pods run in microVMs, so that the score protects Oh My Pi.
The controller's pod is `Guaranteed` by the same rule over `runtime.kubernetes.resources.controller`, so keep those requests equal to their limits where the controller runs in a microVM.

The watch never sets a score below the starting score: it raises an unprotected process of a role to 1000 and sets a protected process that reads above the starting score back to it.
The `roles` container drops every capability, and without `CAP_SYS_RESOURCE` no process can set a score below a process's starting value, so no agent can be set below the starting score.
An agent set lower would also shield its commands, since a process starts at its parent's score, except a tool process Oh My Pi raises as it starts (above).
A process can raise the score of another process of the same user with no capability, and it can set a raised process back to the starting score with none either.
A write that fails, as a write to a process that is not dumpable does, is logged once (`score failed`, below), counted in the hour's `unraised`, and not tried again while that process lives.

**What the score does not do.**

- It does not cover the first moments of an external program that does not raise its own score.
  Such a program starts at its parent's score, which is the starting score when the agent's shell ran it, and keeps that score until the next scan raises it, 100 ms at most.
  In that time the kernel ranks it with the agents by its size alone.
  A tool process Oh My Pi starts has no such moments: it raises its own score as it starts (above).

- It does not separate the memory of Oh My Pi's shell from Oh My Pi's own.
  Oh My Pi's bash tool runs its shell inside the Oh My Pi process, so a builtin of that shell, such as `cat`, `grep`, `sed`, `head` or `tail`, uses the agent's own memory at the agent's score.
  Only an external program that the shell starts is a process of its own, which Oh My Pi raises as it starts, or the watch raises at its next scan.

**The kills.**
The kernel counts each process it stops in the cgroup's `oom_kill`: the `oom_kill` line of `memory.events` on cgroup v2, and of `memory.oom_control` on cgroup v1.
Nothing else tells the launcher which process it stopped, since a stopped command's exit goes to its parent, the shell that ran it, and not to the launcher.
So at each scan the watch keeps every process it read, by its pid and its start time, with its role, whether it runs its role's session, and its resident size (the `rss` field of its `stat`), and it reads the counter after the scan.
The watch reads a process's role and size again at each scan until a pass sees SIGKILL pending in it (below), and then keeps what the last scan whose snapshot came before that pass read: a scan keeps what it read, its snapshot, only after its own pass.

The watch names a process as stopped only on the sign that the kernel's stop leaves on it: the process is still in `/proc`, running or a zombie, and its `status` has SIGKILL pending for its whole thread group, the `0x100` bit of its `ShdPnd` mask.
The kernel raises the counter and then sends SIGKILL to the process it stops (`__oom_kill_process` in the kernel's `mm/oom_kill.c`), and that SIGKILL stays pending until the process's parent reaps it.
A process's `SigPnd` mask, the signals pending for one of its threads, is no sign.
The kernel adds SIGKILL to that mask in each thread of a process that any fatal signal is ending (`complete_signal` in the kernel's `kernel/signal.c`), such as the SIGTERM that `role-init`'s drain sends to every process of a role whose agent has ended.
So while kills are pending, at each scan the watch makes a pass over the processes it holds, a process that has just become a zombie among them, which the scan itself leaves out, and reads the `status` of each one that has not shown SIGKILL pending yet.
It then reads that process's start time again, so that a pid back with another start time, which is another process, is not taken for it.
A process that shows SIGKILL pending is not read again, and each pass weighs it until one names it or sets it aside; after that it is never weighed for a later kill while the watch holds it, so a process the kernel stopped is named once.
Every pass follows one rule: it names a process only on the sign that process shows, so a delay can leave a kill unnamed, and it names a wrong process only within the rule's one limit ("What the sign does not show", below).
Of the processes that a pass weighs, it first sets aside those of a role whose session has ended (below).
The pass counts the rest with each process that a scan first read with SIGKILL already pending during the same wait (`size`, below), which no pass names.
Where they are no more than the kills left to name, each of the rest is named for one kill, with the role and the size that the last scan whose snapshot came before that pass read of it.
Where they are more, the watch reads the counter again.
Where the counter rose, the kernel has stopped another process since the last read: the pass names none of the rest and sets none of them aside, and it leaves them, with what the watch read of them, to the next pass, which weighs them against the larger count.
That is the one case where a pass leaves a process to the next, and it comes after the pass has set aside the processes of a role whose session ended, which the next pass would set aside too: a role's session that has ended stays ended for the rest of the wait.
Where the counter did not rise, the sign does not say which one the kernel stopped, and the watch sets the rest all aside and names none of them.
Each of those processes goes on counting until the wait ends, or until the first scan after it has left `/proc`, as a process first read with SIGKILL pending during the wait does.
So while they count, and while the counter does not rise again in the wait, a process that another sender SIGKILLs later in the wait meets the same count rather than a name.
No later wait names or counts them, a zombie that stays in `/proc` among them.

A role's session ends with a SIGKILL of its own `role-init`'s.
Once the role's shim has exited, `role-init` sends SIGTERM to every process of the role, its descendants, waits up to 2 s (`roleNamespaceDrain`) for them to go, and then, until it has no descendant, sends SIGKILL to each one left, through a pidfd opened on each, and to the process group of each child that has died, except its own group (`endRoleProcesses` in `packages/daemon/internal/launcher/roleinit_linux.go`, `killDescendants` in `packages/daemon/internal/launcher/process_linux.go`), which shows in `ShdPnd` as the kernel's does.
On a stop, `role-init` sends those SIGKILLs as soon as it has reaped the shim.
So the watch keeps, for each role, the time that it last saw one of the role's session processes leave `/proc`: the role's `role-init`, its shim, or a direct child of its shim.
Such a process has left where its `stat` is gone or its pid is back with another start time, and a zombie has not left.
Every such SIGKILL comes after a session process of its role has left, so each pass looks for those processes once, after its last `status` read.
Such a SIGKILL that one of the pass's `status` reads saw came after the departure, so that look finds the departure, and that same pass sets the role's processes aside (below).
Each such SIGKILL reaches the processes of its own role alone, so the pass weighs every other role's processes as ever.
A scan lets go of a session process that it no longer holds only once that process has left, and it keeps a zombie.
A role whose session process left at most 3 s before the first rise of the wait, or at any time since, has no process named for the rest of the wait.
Its processes that a pass sees show SIGKILL pending are set aside, and no pass counts them against the kills left to name, so that the set-aside does not block another role's real victim.
The kills stay pending, to end on the `killed unnamed` line, unless a pass names another process in the victim's place within the rule's one limit ("What the sign does not show", below).
A process of that role that the watch counts already is not set aside: it goes on counting, and can leave another role's kill unnamed, within the same limit.
The 3 s are `roleNamespaceDrain` and a second more, which the launcher passes the watch (`SessionDrain`): `role-init` sends its SIGKILLs within one 10 ms poll and one pass over the container's `/proc` of the drain's end, and the rest of the second covers a `role-init` that the memory pressure behind the rise runs late.
A session process that shows the sign before it leaves, as an agent that the kernel stopped does while it is a zombie its shim has not reaped, is named as any process is.
Where a session process of its role, that process itself among them, has left by the time the pass that would name it looks for those processes, it is set aside instead, and its kill ends on the `killed unnamed` line, unless a pass names another process in its place within the rule's one limit, as above.

The classifier counts every direct child of the shim as a session process, by its place in the tree: the agent, and the shim's other direct children, the secrets renewer and the CodeGraph warm-up, alike.
Where one of those ends by itself, the watch names no process of its role for the rest of that wait either.
That costs kills left unnamed, and a wrong name only within the rule's one limit ("What the sign does not show", below).

The kernel shows that sign only until the process's parent reaps it.
For a 1.5 GiB process whose parent reaps it at once, the sign showed for 51 to 85 ms, and the 100 ms scan alone named such a process 3 times of 5.
So on cgroup v2 the watch also wakes on the file-modified event of `memory.events`, which the kernel raises whenever one of the file's counters changes.
At that event the watch reads the counter at once, and where the counter did not rise and no kill is pending, as when the cgroup only reached its limit, it reads nothing more.
While kills are pending, it then makes a pass at once over the processes that the last scan left it, the scan's own pass with the same rule, and again after pauses of 1, 2, 4, 8 and 16 ms, about 30 ms in all, until no kill is left to name, because the kernel raises the counter just before it sends SIGKILL.
It does that once for each rise of the counter: at the event whose read rose, or at the first event after a scan that read the rise, since the rise's own event can come just after that scan's read.
Any other event while kills are pending costs the read of the counter alone, so a stream of `max` and `high` events from a pod under pressure does not read statuses for the whole wait, and the scans go on reading.
The wake does not scan `/proc` or set any score.
The 100 ms scan stays as the fallback.
It is the only path on cgroup v1, whose `memory.oom_control` raises no such event, and where the watch of the event cannot start or ends (`wake off`, "The lines", below).

The watch never names a process because it left `/proc`, or because it had the highest `oom_score` before the rise.
A command that exits by itself in the same moment leaves `/proc` too, and in a burst of kills the kernel's next victim is often the process that grew after the first kill.
So a command that exits by itself is never named, and its role is never told.

Where the counter rises again during a wait, the new kills join the ones that wait.
The wait ends 2 s after the counter's last rise, the time the kernel's `oom_reaper` gives a stopped process to exit, or as soon as a process is named for each of its kills.
When the wait ends, the kills that the watch named no process for have one `killed unnamed` line ("The lines", below), which names no process and tells no role.

**What the sign does not show.**

- The rule that every pass follows has one limit, and this item and the two after it are the one statement of it.
  The rest of this page and the comments of `packages/daemon/internal/memoryguard/guest.go` and `packages/daemon/internal/launcher/memoryguard.go` refer to these three items and do not repeat their cases.
  A pass weighs against the kills left to name only the processes that it holds and that show SIGKILL pending: the ones it may name, and the ones it counts but never names.
  Where the kernel's victim is not among them at a pass, a held process that something other than the kernel, or than `role-init`'s drain, has sent SIGKILL can be named in the victim's place.
  That process can be of any role, or of no role.
  Where no such process is held, the victim's kill can be left unnamed.
  A kill can also be left unnamed, with no wrong name, where a pass counts a process that no kill of the wait reached (the next item).
  The known cases of this limit are these, and any other order of events in which the victim is not among them at a pass is a case of the same limit:

  - It has left `/proc`.
    Its parent reaped it before a pass read its `status`.
    Or the watch counted it, and it has left since: a counted process counts until the first scan after it has left `/proc`.

  - It started after the last scan, and no scan has read it yet.
    A wake reads no new process, and a scan's pass runs before that scan's snapshot, so the passes of the wakes before that scan, and that scan's own pass, do not hold it.
    Where kills are still pending at that scan, it counts from the next pass on.

  - It is a process of a role whose session process left at most 3 s before the first rise of the wait, or at any time since.
    That session process is the role's `role-init`, its shim, or a direct child of its shim, one that ended by itself among them.
    The pass sets the victim aside and counts it against no kill, so that the set-aside does not block another role's real victim.

  - It was first read with SIGKILL pending while no kill was pending.
    It counts in no wait.
    But the kernel can raise the counter just after a scan reads it, and the rise of its own kill is then read at the next read of the counter, at the wake or the next scan.

  - The kernel has not sent its SIGKILL yet when a pass reads its `status`.
    The kernel raises the counter just before it sends SIGKILL, so a wake's first pass can read the victim before the signal, and so can the pass of a scan that read the counter between the rise and the signal.
    The victim then shows nothing.
    Where that pass names another process for the last kill left to name, no kill is pending after it, and no pass reads the victim again.

  A process that the watch set aside in one wait, or first read with SIGKILL pending during it, counts in no later wait, a zombie whose parent has not reaped it among them.
  So in a later wait it never takes the place of that wait's victim in the count.
  The third item names what can send such a SIGKILL in a microVM pod, where the memory guard is off.

- The same limit leaves a kill unnamed, and names no process wrongly, where a pass counts a process that no kill of the wait reached.
  Its known case is a process of a role whose session has ended, as in the third case of the item above, that the watch counts already.
  A scan that first reads a process with SIGKILL already pending while a kill is pending counts it, whatever its role (`size`, below), and a pass counts each counted process before it looks at any role's session.
  So a process that started after the last scan, and that its role's `role-init` then sent its SIGKILL, counts and is not set aside.
  With it in the count, the processes that a pass weighs can be more than the kills left to name: the pass reads the counter again, and where the counter did not rise, it names none of them, so another role's victim among them is left unnamed.

- In a microVM pod the memory guard is off, and these can send the SIGKILL of the first item:
  a role's own `kill -9`;
  a timeout tool that sends SIGKILL;
  `procgroup`'s stop, which sends SIGKILL to a command's process group a second (`StopGrace`) after its SIGTERM (`Configure`, `packages/daemon/internal/procgroup/procgroup.go`);
  the shim's stop, which sends SIGKILL to its agent its grace after its SIGTERM (`terminate`, `packages/daemon/internal/shim/shim.go`);
  the launcher's sweep, which sends SIGKILL to every process of a role's user namespace and of those nested under it, `role-init` included, at the end of the stop grace and once `role-init` has exited (`endSpaces`, `packages/daemon/internal/launcher/process_linux.go`);
  the Claude bridge's stop, which sends SIGKILL to Claude Code its grace after its SIGTERM (`end`, `packages/daemon/internal/claudebridge/bridge.go`);
  and any `exec.CommandContext` of Legion's, whose default `Cancel` sends SIGKILL when its context ends (`Process.Kill`), and whose `WaitDelay` sends SIGKILL to a process that a `Cancel` of its own asked to stop with SIGTERM and that has not exited by then.
  `procgroup` stops the group when the context of a `legion gh` help, configuration or remote read ends (`ReadHelp` and `gitLines` in `packages/daemon/internal/ghroute/`, and `ghRepoGitConfigRefusal` in `packages/daemon/cmd/legion/gh_gitconfig.go`).
  The default `Cancel` sends SIGKILL to the shim's agent-secrets `keygen` at its timeout, and to that `keygen` and the secrets renewer at the end of the shim's loop, which every exit of the shim brings (`identity` and `startRenewer`, `packages/daemon/internal/shim/agentsecrets.go`);
  and to the launcher's test-database script at an `ensure`'s bound (`runTestPG` and `CheckTestPostgres`, `packages/daemon/internal/launcher/testpg.go`).
  A reset's bound has a `Cancel` of its own, which sends SIGKILL to the script's whole process group, its `flock`, `reset-locked`, `initdb` and `pg_ctl` among them, and not to the postmaster, which `pg_ctl` starts in a session of its own (`killGroupAtBound`, which `runTestPG` applies to the run `resetRun` makes).
  `WaitDelay` sends it to the CodeGraph warm-up's `codegraph` (`runCodegraph`, `packages/daemon/internal/workspace/codegraph.go`) once the shim has stopped the warm-up, which it does while its agent still runs: that process is a direct child of the shim, so a session process, and it is named with the `kernel-protected` cause with no departure to set it aside.
  The CodeGraph warm-up's memory cap sends it to the build's whole process group at its first read above the cap (`watchCodegraphMemory`, `packages/daemon/internal/workspace/codegraph.go`), which does not depend on the guard and so runs in a microVM pod too: the build's leader is a direct child of the shim, so its kill is named with the `kernel-protected` cause, as `WaitDelay`'s is.

- A victim whose parent reaps it before the watch reads its `status`, at the wake or at the next scan, shows no sign, and its kill has the `killed unnamed` line, unless a pass names another process in its place (the first item above).
  On a real kernel (runc, Linux 6.12.110, with a test counter raised in place just before a real SIGKILL), the watch named a 1 GiB process that its parent reaps at once 10 times of 10, and a `sleep` reaped at once 5 times of 5, in a run on 2026-11-16 at `9ac8e5a8`, the head the review approved (pull request #4106).
  With the wake off it named the 1 GiB process 8 times of 10, and the `sleep` 0 times of 5.
  A real out-of-memory kill in a microVM has not been measured; dispatch://INFRA-3735's canary is the first pod where it can be read.

The kernel can also stop a process that the classifier protects ("The score", above), and the watch names it as it names a command.
Each process it names has the guard's own `ended` line, so a reader finds a process stopped for memory by the same line in either sandbox:

```text
launcher: memory guard: ended pid=<pid> role=<role> size=<bytes> reading=<bytes> counter=<bytes> shmem=<bytes> limit=<bytes> rule=kernel sizes=kernel less_parent=0 new_read=- warm_up=- first=- executable="<name>"
```

The guest watch fills it from what it read:

- `pid`, `role` and `executable` are the stopped process's, as the guard's lines give them, and `role=none` names a process of no role.

- `rule` and `sizes` are both `kernel`, `less_parent` is 0 and `new_read` is `-`.
  The kernel chose the process by sizes of its own, not by the guard's order or reads at the mark.
  `warm_up=- first=-` means no guard decision chose the kill.

- `size` is the process's resident size at the last scan whose snapshot came before the pass, at a scan or at a wake, that saw SIGKILL pending in it, so its size before the kernel freed its memory.
  The kernel raises the counter before it sends SIGKILL and frees the memory only after it, and a scan reads the processes before the counter and their `status` after both, so a process that the watch already held and that a scan read while its memory was freed shows SIGKILL pending at that same scan.
  A pass reads only the processes that the watch already holds, so a process that started after one scan and that the kernel stopped before the next is first read by that next scan, while its memory is freed.
  So the watch reads the `status` of each process that a scan reads for the first time, at every scan, whether or not kills are pending, and a process that already shows SIGKILL pending is never named, at that size or for any kill.
  That SIGKILL is the sign of a kill that the counter counted already, of one whose rise comes after that scan read the counter, since the kernel can raise the counter and send SIGKILL between the two reads, or of none, another sender's.
  Where kills are pending at that scan, each pass of that wait after that scan counts it with the processes that it weighs against the kills left to name, until the first scan after it has left `/proc`, and a zombie has not left.
  So where one kill is left to name and another process shows SIGKILL pending beside it, the pass reads the counter again, and where the counter did not rise, it names neither, and the kill ends on the `killed unnamed` line.
  No later wait counts it, and where no kill is pending at that scan, no wait counts it.
  What this first read costs is in the rule's one limit ("What the sign does not show", above).

- `reading` is the cgroup's anonymous memory, `anon` in `memory.stat` (`total_rss` on v1).

- `counter` is the cgroup's usage, `memory.current` (`memory.usage_in_bytes` on v1).

- `shmem` is `shmem` in `memory.stat` (`total_shmem` on v1).

- `limit` is the cgroup's limit, `memory.max` (`memory.limit_in_bytes` on v1).
  Where the cgroup sets no limit, it is the `MemTotal` of the guest's `/proc/meminfo`, the microVM's own memory, which then bounds the pod.

The pod's four figures are the ones the watch read when it saw the first rise of the counter in the wait, at a scan or at a wake, and a figure it could not read is 0.

**The report and the note.**
For a process of a role, the watch also gives a report to that role's part of the launcher, which sends it as the guard's report is sent ("The report and the note" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)), with these differences:

- The `launcher_memory_kill` frame carries a `cause`, which the guard's own report leaves out.
  It is `cause: kernel` for a command of the role, a process that the classifier does not protect.
  It is `cause: kernel-protected` for a process of the role that the classifier protected before the rise:
  the role's `role-init`, its shim, a direct child of the shim such as the agent, one of Oh My Pi's helpers, or `claude` or its MCP server under the Claude bridge ("What it protects, and why" in that section).

- Its `guard` is the watch's own id, random at each start, and its `sequence` is the watch's count of the kills it named, from 1.
  Every named kill counts, a process of no role's included.
  The daemon applies the report once, under the event id `memory-guard-kill:<guard>:<sequence>`.

- The launcher sends the report only on a connection whose answer carries `kernelKills: true`.
  A daemon of daemon API contract 151 or later sets it on its answer to every issue pod's launcher, whatever `memory_guard` says.
  A daemon of the release that runs the controller's pod in the project's sandbox (the `version.go` entry for `dispatch://INFRA-4567`) sets it on its answer to the controller pod's launcher too, beside that pod's guard settings, and an earlier daemon never does.
  On any other connection the launcher drops each report with this line, since an earlier daemon may close the connection on a frame it does not know, or tell the role of the kernel's stop in the guard's words:

  ```text
  <role>: launcher: memory guard: report dropped sequence=<n> pid=<pid> reason=this connection's acknowledgement carries no kernelKills, so the daemon behind it may not know the report
  ```

A process of no role has its `ended` line and no report, whether the classifier protects it or not.
The daemon chooses the note by the report's cause (`memoryGuardKill`, `packages/daemon/internal/workflow/engine_memory.go`) and queues it to the role's topic with the sizes in binary units.

For `cause: kernel` the note is `kernelKillNote`'s, and the daemon logs `workflow: the role whose process the pod's kernel stopped is told why` with the report's `cause`:

```text
The pod's kernel stopped one of your processes because the pod ran out of memory: `<name>` (pid <pid>) held <size> when the pod's memory read <counter> of its <limit> limit. The pod's other processes and your session go on. Run heavy work where your deployment instructions say, not in this pod.
```

For `cause: kernel-protected` the note is `kernelProtectedKillNote`'s, and the daemon logs `workflow: the role whose session's own process the pod's kernel stopped is told why` with the report's `cause`:

```text
The pod's kernel stopped one of your processes because the pod ran out of memory: `<name>` (pid <pid>) held <size> when the pod's memory read <counter> of its <limit> limit. It was one of the processes that run your session, not a command you ran. If it was your agent, your turn ended with it, and so did every other process of your role. The daemon then starts the same session again and sends again any task that the turn was running. It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. Run heavy work where your deployment instructions say, not in this pod.
```

That note does not say that the session goes on.
The end of a role's agent ends its shim and its `role-init`, and with them every process of the role, so the role's turn ends.
The daemon reads that as the role's process gone (`died`, `packages/daemon/internal/supervise/machine.go`).
It takes back the task that the turn was running, counts one failed launch, and starts the same session again.
At the limit of failed launches it fails the claim instead.
One of Oh My Pi's helpers can end alone, so the note says what follows only for the agent.

A note can be lost in each case in which the guard's note can, and in each of them the `ended` line stays in the container's log.
The `kernel-protected` note of an agent's end may reach nobody.
The outbox delivers a note only to a live session that holds the role's topic when the note's row runs (`roleMessage`, `packages/daemon/internal/daemon/outbox.go`).
When the daemon finds the role's process gone, its supervisor asks the Envoy listener to delete that session's registration (`died` in `packages/daemon/internal/supervise/machine.go`, and `cleanSessionStop` in `packages/daemon/internal/daemon/daemon_sessions.go`).
It then starts the same session again.
A row that runs while no live session holds the topic ends undelivered, with the log line `outbox role message finished undelivered: its role has no live holder`.
A row whose holder did not confirm the note runs again on the row's backoff (`roleMessage`'s retry); whether such a row reaches the relaunched session has not been measured.
The `ended` line in the container's log is the record of the kill in every case.

**The lines.**
The watch's own lines start `launcher: guest memory: ` in the `roles` container's log, carry no role prefix, and write `-` for a figure the watch cannot read (`packages/daemon/internal/memoryguard/lines.go`):

```text
launcher: guest memory: start cgroup=<v1|v2|-> dir=<directory|-> oom_group=<n|-> score=<n|->
launcher: guest memory: off reason=<why>
launcher: guest memory: kills unnamed reason=<why>
launcher: guest memory: wake off reason=<why>
launcher: guest memory: killed unnamed count=<k> oom_kill=<total> reading=<bytes> counter=<bytes> shmem=<bytes> limit=<bytes>
launcher: guest memory: score failed pid=<pid> start_time=<ticks> score=<n> reason=<why>
launcher: guest memory: hour start=<time> end=<time> current=<bytes> current_high=<bytes> current_high_at=<time> working_set=<bytes> working_set_high=<bytes> working_set_high_at=<time> anon=<bytes> file=<bytes> inactive_file=<bytes> shmem=<bytes> limit=<bytes> oom_kills=<n> unnamed=<n> raised=<n> unraised=<n>
launcher: guest memory: processes trigger=<hour|kill> window=<time> at=<time> reading=<bytes|-> limit=<bytes|-> named=<n> rest_count=<n> rest_bytes=<bytes> unread=<n> left_out=0 no_role=<JSON> roles=<JSON> processes=<JSON>
```

`start` comes once, when the watch starts.
`cgroup` is the version of the container's memory cgroup, which the watch finds from `/proc/self/cgroup` and `/proc/self/mountinfo`, v1's memory controller first where both versions are mounted.
`dir` is the cgroup's directory, and `score` is the starting score.
`oom_group` is v2's `memory.oom.group`: 1 means the kernel stops every process of the cgroup together, which no kill line can then name one by one.

`off` comes once, where the watch cannot read its starting score (`reason=no readable starting score in /proc/self/oom_score_adj: <error>`) or cannot list the processes (`reason=cannot list the processes in /proc: <error>`).
From then on the watch raises nothing and names nothing, writes each rise of the counter as `killed unnamed` at once, and still writes its hourly line from the cgroup.
Such a watch goes on scanning, so a step of it that panics later writes a second `off` line, `off reason=panic: …` (below).
A step of the watch that panics, its start, a scan or a wake, writes `off reason=panic: <value> at <function> (<file>:<line>)` once and ends the watch: it then raises, names and writes nothing more, its hourly line included, since what the panic left of its state is not known, and the launcher, the pod's first process, runs on, where a panic that left the watch would have ended it and with it every role's turn.

`kills unnamed` comes once, at the start, where the watch reads no kill counter, such as where it finds no memory cgroup or a kill file with no `oom_kill` line.
The watch then names no kill, and it still raises scores and writes its hourly line, which do not need the counter.

`wake off` comes once where the watch reads a kill counter but does not wake on the file-modified event of `memory.events`.
Its reason is `cgroup v1's memory.oom_control raises no file-modified event` on cgroup v1, the error where the watch of the event cannot start, or `the watch of <dir>/memory.events ended: <error>` where that watch ends, with the error that ended it: the kernel's drop of the watch (`IN_IGNORED`) once the file goes away, the error of a read that failed, or a panic of the watch's reader, `panic: <value> at <function> (<file>:<line>)`, which ends the watch rather than the launcher.
The watch then reads the counter at its 100 ms scan alone, so it names a stopped process only where that process still shows SIGKILL pending at a scan.

`killed unnamed` comes when a wait ends with kills that no process was named for, and at each rise of the counter once the watch is off.
It is the kill line with the process unknown: no process showed SIGKILL pending, or more showed it at one pass than there were kills left to name, or each one that showed it was of a role whose session had ended ("The kills", above).
It gives the count of those kills, the counter's total, and the pod's four figures as an `ended` line gives them, read at the first rise of the wait, and it tells no role.

`score failed` comes once for each process a score write failed on, with that process's start time in clock ticks since boot and the score the write would have set.

`hour` comes once an hour from the watch's start.
The watch reads the usage at every scan, and `memory.stat` and the limit every 5 seconds:

- `start` and `end` are the hour's bounds, in RFC 3339 UTC.

- `current` is the cgroup's usage at the hour's last scan, `memory.current` (`memory.usage_in_bytes` on v1).
  `current_high` is the hour's highest usage, and `current_high_at` is when the watch read it.

- `working_set` is that usage less `inactive_file` in `memory.stat` (`total_inactive_file` on v1), the figure cAdvisor gives as `container_memory_working_set_bytes`.
  `working_set_high` is the hour's highest working set, and `working_set_high_at` is when the watch read it.

- `anon`, `file`, `inactive_file` and `shmem` are the figures of the last `memory.stat` the watch read, and on v1 they are `total_rss`, `total_cache`, `total_inactive_file` and `total_shmem`.

- `limit` is the cgroup's limit, `memory.max` (`memory.limit_in_bytes` on v1), and `-` where the cgroup sets none.

- `oom_kills` is how far the kill counter rose in the hour, and `unnamed` is how many kills the watch named no process for.
  Both are `-` where the watch reads no kill counter.

- `raised` counts the hour's score writes that took, a raise or a setting back, and `unraised` counts the writes that failed.
  Both are `-` once the watch is off.

A day's highest working set, the figure dispatch://INFRA-3735's canary compares with the node's, is the highest `working_set_high` of that day's lines.
Read a pod's hourly lines with `kubectl logs <pod> -c roles | grep '^launcher: guest memory: hour '`.

`processes` is the guard's `processes` line with the watch's prefix, its fields in the same order and read by the same rule ("The lines" in [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)), with these differences:

- `trigger` is `hour` or `kill`.
  One comes right after each `hour` line, its `window` the hour that line closes.
  One comes after each process the guest kernel killed, its `window` the hour it is written in: after the kill's `ended` line where the watch named it, and after the `killed unnamed` line, one for each kill that line counts, all in the order of the kills.
  The watch writes them once its scan's own work is done, so a kill that a wake named or counted has its line at the first scan after that wake, and the wake's passes, which run while the kernel reaps its victim, read nothing for it.

- Each line is one read of every process, made as it is written: `at` is the time of that read, and `reading` and `limit` are the cgroup's usage and limit read then, before the processes, each `-` where it does not read, as the `hour` line writes them.
  So no read is left out, and `left_out` is always 0.

- A process's `size` is the `RssAnon` plus the `RssShmem` of its `/proc/<pid>/status`, its resident anonymous and shared memory, which the guest kernel counts once in one process, and not its `VmRSS`, which adds the pages of the files it maps.
  The roles' sums are sums of those sizes, not the cgroup's figure.

- `unread` counts each process whose `status` did not read, one that left `/proc` since the list among them, or lacks either of those lines, as a zombie's does and a live process's whose main thread has exited, and each pid whose `stat` did not read: a missing line is no proof that the process holds no memory, so none of them is named or summed.

- A kill's line is read after the kill, so it may no longer name the killed process; its `ended` line names it.
  A watch that reads no `/proc` writes each line with no process.

Read a pod's `processes` lines with `kubectl logs <pod> -c roles | grep '^launcher: guest memory: processes '`.
