# What `cloudsql-iam` puts in a pod

No session key, anywhere.
No issue pod, no controller pod and no image-probe pod mounts one (`sessionSecretKey`, `internal/runtime/sandbox/manifest.go`, which answers for `postgres` alone), the daemon holds no connection string, and no URL of the database itself sits in a Secret, a volume, an argv, an environment value or a log: the one URL a role is given names the local socket its launcher binds, in a file on the role's own memory-backed private volume (below).
What the pod's `legion launcher` is told instead is where the database is
— `--session-instance <project:region:instance>`, `--session-database <name>` and `--session-user <login>`, in that order, the three values of `session_database` (`sessionProxyFlags` over `sessionProxyFlagNames`, `manifest.go`), once for every role it serves.
When `impersonate_service_account` is set, a fourth flag follows the three: `--session-impersonate-service-account <email>` (`sessionProxyAccountFlag`, `manifest.go`).
A launcher told the fourth without all of the three refuses the database as named in part before it connects, and names each missing flag (`validateSessionDatabase`, `internal/launcher/launcher.go`).
When `writer_audience` is set, a fifth flag follows the fourth: `--session-writer-audience <audience>` (`sessionWriterAudienceFlag`, `manifest.go`).
A launcher refuses the fifth before it connects, and says why: without the fourth, in another form than `ompsessions.ValidWriterAudience` takes, and without `--roles-dir`, where the agent runs beside the launcher and could read the token (`validateSessionDatabase`).
There is no address among them: the launcher binds each generation's socket in that generation's own directory, under the role's own private directory, which it already knows from `--roles-dir`.

With `writer_audience`, the pod also carries the session writer token (`sessionWriterVolumes`, `manifest.go`).
It is one projected ServiceAccount token volume, `session-writer-token`, of the member's audience, for 3600 seconds, with mode 0440, where the token is the file `token`.
The kubelet writes a fresh token before the old one expires, and the proxy reads the file again at each exchange.
Only the launcher's container mounts it, read-only, at `/var/run/legion/roles/session-writer` (`SessionWriterDir`, `names.go`, and `podTokenMounts`, `manifest.go`).
That container is the `roles` container of an issue pod, or the controller's container ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
No init container mounts it, and the image probe's pod carries none.
No role reads the token, because the directory is under `/var/run/legion/roles`, which role-init covers with an empty filesystem in each role's namespaces (`prepareRoleNamespace`, `internal/launcher/roleinit_linux.go`).
The launcher gives the path, `<roles-dir>/session-writer/token`, to its proxy alone, and writes it into no generation's environment and no file (`startSession`).
The volume name is Legion's in every deployment, with or without the member, so the loader refuses an operator's volume named `session-writer-token` (`CheckPod`).

Every generation of that role then gets its own connection, in this order (`manager.start`, `packages/daemon/internal/launcher/launcher.go`):

1. The launcher makes the generation's own directory, `/var/run/legion/private/g<generation>` as the role's namespace sees it, on the role's own memory-backed private volume, owner-only, and writes the connection URL into it as `OMP_SESSION_SQL_DSN`, mode `0600`, created exclusively and without following a link
   — the way it writes that generation's boot token (`writeFiles`, then `startSession`).
   The URL names the socket at the path the role's own namespaces show it, which role-init binds back under `/var/run/legion/private`;
   the launcher, outside those namespaces, binds it at the role's directory of the roles directory.

2. It binds a unix socket beside that file, `.s.PGSQL.5432`, which is libpq's own name for a Postgres server on port 5432 (`ompsessions.SocketName`), and proves the credential path with one upstream connection before its start returns (`sessionproxy.Start`, `packages/daemon/internal/sessionproxy`).
   The socket is bound before anything is dialed, so a start that loses the address to something else costs no credential work.

3. Only then, when the start carries a resume, it looks the recorded session up in the table through that socket.

4. Only then does it start the worker shim, and so Oh My Pi, whose `OMP_SESSION_SQL_DSN_FILE` names the file written in step 1 (`sessionDSNFile`, `manifest.go`).

A failure in any of the first three refuses the generation.
The start answers with the error, which names what failed:
clearing the private directory names it, or the entry it could not remove;
making the generation's directory or writing one of its files (a credential, the connection URL) names the generation and the file;
the proxy's start names the generation and the instance; the resume lookup names the recorded session file.
No child is started; the proxy, if it had started, is closed and the generation's directory removed, so nothing is left bound and nothing is left on disk (`endSession`).
An agent never runs against a proxy that cannot reach the database, because the proof dial happens before the proxy's start returns.
That dial is bounded at half the launcher's `--stop-grace` (5 s at the default `worker_stop_timeout_seconds` of 10), so an instance that never answers
— an unreachable private address, a handshake that stalls
— is refused, as `no answer within <bound>`, while the daemon still waits for the start's answer:
the daemon waits on a start until the launcher's connection deadline plus that same grace, so at least the whole grace remains however late the launcher connected (`proofTimeout`, `launcher.go`).
The launcher reads one command at a time, so the bound also keeps it free to read the stop the daemon sends after a start it gave up on.

The connection belongs to the generation, not to the pod.
The proxy keeps serving through the child's stop grace however the stop arrives
— the daemon's stop or the container's own SIGTERM
— so the session writes the agent makes while it shuts down are served:
the context the launcher starts the proxy with bounds only its start, and once started the proxy ends only when it is closed (`sessionproxy.Start`).
It is closed once the child, and in the pod the generation's leftover processes, have exited, and before the generation's directory goes, so the launcher exits with nothing bound, nothing is left listening over a socket that has been removed, and between generations nothing is bound and no connection file exists (`manager.wait`).
The next generation binds a socket and writes a file of its own.

How long the proxy outlives the moment the generation is told to end depends on two things: the deadline by which every process of the generation has been signalled, and the cleanup that follows, which the proxy waits for.
In a pod every process of the generation is signalled: by role-init in an issue pod, as PID 1 of the role's PID namespace in gVisor and as the child subreaper of the role's processes in a microVM (`terminateRole` and `endRoleProcesses`, `roleinit_linux.go`), and by the launcher in the controller's pod (`signalGeneration`, `process.go`).
The signals' deadline:

- **A stop** — the daemon's stop, with its grace, or the container's SIGTERM, with `--stop-grace` (`worker_stop_timeout_seconds`, which is also the pod's `terminationGracePeriodSeconds`): at most that one grace.
  The stop's SIGTERM and, at the grace, its SIGKILL reach every process of the role, the child and whatever it left behind alike, so the leftovers' cleanup is signalled inside the same grace.
  In a microVM pod the SIGTERM goes to each descendant of role-init, and the SIGKILL at the grace is the launcher's sweep of every process of role-init's user namespace and of those nested under it, then its SIGKILL of role-init (`endGeneration`, `process.go`).

- **A child that exits on its own** and leaves processes behind:
  the role's own role-init is what signals them: SIGTERM to every process of the role, then `roleNamespaceDrain`, two seconds, for them to go before the SIGKILL that ends them, `kill(-1)` as a gVisor role's PID 1 and a SIGKILL to each descendant in a microVM, and role-init reaps until no process of the role is left (`endRoleProcesses`, `internal/launcher/roleinit_linux.go`), so at most two seconds after the child's exit.
  The role's output then says how that wait ended, with its span by role-init's own clock: `role-init: the role's namespace emptied <span> after its SIGTERM` when the processes left, or `role-init: the role's processes still ran <span> after its SIGTERM, the drain's bound of 2s: killing them` when the bound came first, which is where a git or a jj the role left can leave its lock in the issue's clone.

- **A setup that fails** once the role's namespace is built, while role-init readies the role's workspace (a reviewer's own clone among it) or starts the shim:
  role-init gives every process of the role the same teardown before it reports the failure, SIGTERM, up to `roleNamespaceDrain` and the SIGKILL, with the same line on how the wait ended (`endFailedSetup` and `endRoleProcesses`, `internal/launcher/roleinit_linux.go`).
  It then writes `role-init: its setup failed; it ended every process of the role that still ran, <n> in all, before reporting the failure`, and its reason after that line, so the reason stays the role's last line.
  A failure while role-init sets up the role's mounts, before the workspace, has started no process, and gets no teardown.

The proxy closes only once the cleanup has completed, which can come after that deadline (`manager.wait`, `launcher.go`).
In a gVisor pod it completes as role-init exits, since the role's PID namespace ends with its init.
In a microVM pod no namespace ends with role-init, and a process of the role may still run when role-init exits, whatever ended it: the launcher then waits up to `roleNamespaceDrain`, two seconds, for the generation's output, which such a process can still hold (`newRoleProcess`, `roleinit.go`), sweeps every process of role-init's user namespace and of those nested under it until none is left, and only then closes the proxy.

When the proxy is closed, it lets connections still open finish for up to one second (`sessionDrain`, `launcher.go`;
`Config.Drain`, `sessionproxy.go`), then closes both ends of those left.
In a pod that drain costs nothing, since every process that could hold a connection is gone by then;
it bounds the case where the launcher is not PID 1, where signals reach only the child's process group and a holder outside it could otherwise keep the stop, the next generation and the launcher's exit waiting.

That URL carries a login and no password, because the credential is the pod's own cloud identity or, with `impersonate_service_account`, the service account that identity impersonates:
the Cloud SQL Go connector puts it in the instance's ephemeral-certificate exchange (automatic IAM database authentication, `cloudsqlconn.WithIAMAuthN`), never in the Postgres startup packet, and mints one as it dials, per connection, from a certificate cache it keeps refreshed (`newConnectorDialer` and `serve`, `internal/sessionproxy`).
That is why the proxy reads no Postgres protocol at all:
it accepts a connection, dials the instance over its private IP, and copies bytes both ways
— which is what Google's own `cloud-sql-proxy` does over the same connector.
Google runs that connector as a container beside the application;
a Legion pod admits no further container, since `runtime.kubernetes.pod` takes only env, volumes, mounts and a service account, so the same library runs inside the pod's own first process, the launcher itself.

With `impersonate_service_account`, the connector also takes two token sources, and each of them impersonates that service account with the pod's own credentials (`cloudsqlconn.WithIAMAuthNTokenSources`, `connectorOptions`, `internal/sessionproxy`).
The source for the Cloud SQL Admin API has the `sqlservice.admin` and `cloud-platform` scopes.
The source for the database login has the `sqlservice.login` scope alone.
Each source refreshes its one-hour token for as long as the proxy serves.
The proxy's start line then names the account: `sessionproxy: serving <instance> on <socket> as <account>`.

With `writer_audience`, both sources impersonate the account with a federated token, never with the pod's own credentials (`connectorOptions`).
One federated source exchanges the writer token at Google's Security Token Service, `https://sts.googleapis.com/v1/token` (`STSTokenURL`, `internal/sessionproxy/sessionproxy.go`), where the pod-local metadata endpoint exchanges too.
The exchange names the member's value as its audience, a JWT as its subject token type and the `cloud-platform` scope.
The proxy gives both sources one IAM Service Account Credentials client, which puts the federated token on each `generateAccessToken` call.
The federated token is exchanged again five minutes before it expires (`writerTokenEarlyRefresh`), and each exchange and each `generateAccessToken` call has a bound of 30 seconds (`writerCallTimeout`).
So the proxy reads no credential of the pod: it looks up no Application Default Credentials and asks no metadata server.
Its start line says which credential signs in: `sessionproxy: serving <instance> on <socket> as <account> with the launcher's writer token`.

The two readers of that socket spell it differently, so `ompsessions.Endpoint` composes both (`internal/ompsessions/store.go`):

| reader | spelling | why |
| :--- | :--- | :--- |
| the agent's Oh My Pi, through `OMP_SESSION_SQL_DSN_FILE` | `AgentURL`: `postgres://<login>@localhost/<database>?path=<the socket>&sslmode=disable` | Oh My Pi hands the text to Bun's SQL client, which takes a unix socket as the URL's `path` parameter and ignores the host |
| the launcher's own resume lookup | `ClientURL`: `postgres:///<database>?host=<the socket's directory>&sslmode=disable&user=<login>` | pgx takes libpq's `host` as the socket's *directory* and appends `.s.PGSQL.5432` itself |

An IAM login holds an `@`, so both spellings are built with `net/url`, which percent-encodes it, and the socket path, wherever it lands.
Neither carries a password.
The file is the agent's to read through its pointer and nothing else's to export:
it is in the generation's private directory, not in the providers mount the worker shim exports from.

**Who may use the socket under `writer_audience`.**
With the member, the proxy reads the process at the other end of each connection it accepts, as the kernel recorded it at connect (`SO_PEERCRED`, `readPeer`, `peer_linux.go`).
It reads it before it dials anything for the connection (`admitted`, `sessionproxy.go`).
The generation's check admits two processes (`sessionPeer`, `internal/launcher/sessionpeer.go`):

- The launcher's own process, because the resume lookups (`resumable`, and `sessionByID` for a start that names its session by its id alone) and a Claude Code keeper (`claudeKeeper`) connect from it.

- The generation's Oh My Pi process.
  For a start without a launch report, the check finds it in the process table (`memoryguard.Scan`), never from the process that connects.
  It reads the generation's role-init, then the role's shim, then the oldest direct child of the shim whose `/proc/<pid>/exe` is the agent's executable.
  The shim is the oldest direct child of the role-init that runs the launcher's own executable as `worker-shim` (`roleShim`, `internal/launcher/memoryguard.go`), the rule the memory guard uses too.
  The first connection that finds the Oh My Pi process pins its pid and its start time.
  Every later connection must come from that pid, with that start time, so a process that takes the pid after Oh My Pi ends is refused.
  In a microVM pod the check also refuses the pinned Oh My Pi process at each connection while it is still dumpable (below).
  For a start with a launch report, where `/opt/omp/bin/omp` links to the installed outer wrapper that a manifest pins with the second wrapper, the reaper and the session helper, the check takes Oh My Pi from that report instead (`admitReported`, `sessionpeer.go`).
  The shim's direct child there is the launch slot, and Oh My Pi is the child the slot forks; the slot prepares that child, and from the prepare on the launcher holds it by its PID descriptor (`launchState`, `internal/launcher/launchstate_linux.go`).
  While the report has not decided, a connection from the shim's subtree (for an isolated controller, also from the user namespace the launcher holds for the generation) waits until the report decides, the generation ends, or its wait ends: 2 s after its admission began (`reportWindow`), or 2 s after the slot's arm where that comes first.
  A report that committed, one that fell back and one still pending when the wait ended admit that prepared child alone, checked again at each connection by its PID descriptor: it and the slot must still be live, its parent must still be the slot, and its `/proc/<pid>/exe` must be the agent's executable, and in a microVM pod it must not be dumpable.
  A refused report admits no process, and nor does a slot that prepared no child.
  A report is refused when the prepared child sends a report the launcher rejects, or commits when it is no longer live or no longer the slot's child.
  It falls back when the slot does not arm within 30 minutes of the generation's start (`armWindow`), when 2 s pass after the arm before the child commits, or when the report's stream or the generation ends first.

A Claude Code generation has no agent that connects, so its check admits the launcher alone.
The proxy closes every other connection before any dial, writes nothing back, and logs one line, which the container's log shows behind the role's prefix:
`sessionproxy: refused a connection to <instance> from pid <pid> (<command>): <reason>`.
`<command>` is the process's `/proc/<pid>/comm`, quoted because the process chooses it, or `?` when it cannot be read.
A connection whose peer cannot be read is closed in the same way, with the line `sessionproxy: refused a connection to <instance> from a process whose pid could not be read: <error>`.
A process table that cannot be read, a missing role-init, shim or agent, a peer that is not the pinned process, and in a microVM pod an agent that is still dumpable each refuse the connection, and `<reason>` says which.
In a generation with a launch report, so do a refused report, a slot that prepared no child, a prepared child that is gone, is no longer the slot's child or runs another program, a peer that is not that child, a peer outside the shim's subtree while the report is pending, and a generation that ends while the connection waits.
A refused connection costs no dial and no credential work, and its line holds no token.

Each writer connection also ends with its generation (`sessionproxy.Generation`), and the launcher's own connections alone do not.
Once the launcher retires the generation, no writer dial starts, a dial in flight is cancelled, and a dialed connection that is not forwarding yet is closed before its first byte; a connection already forwarding drains.
The proxy logs one line for each connection it so refuses or closes:
`sessionproxy: refused a connection to <instance> from pid <pid>: its generation ended before its dial`,
`sessionproxy: closed a connection to <instance> from pid <pid>: its generation ended during its dial, which returned: <error>`,
`sessionproxy: closed a connection to <instance> from pid <pid> and the connection its dial returned: its generation ended during that dial`, or
`sessionproxy: closed a connection to <instance> from pid <pid> and its dialed connection: its generation ended before forwarding began`.

No other process of the role passes the check of a start without a launch report:

- A command that Oh My Pi runs is a descendant of Oh My Pi, so it is never a direct child of the shim.
  A shim under role-init never makes itself a subreaper, so an orphan goes to role-init: the init of the role's PID namespace in a gVisor pod, and the child subreaper of the role's processes in a microVM pod.

- An orphan that runs `legion worker-shim` is younger than the real shim, and the check takes the oldest.

- The shim's other direct children (the secrets renewer and the CodeGraph warm-up) run other executables.
  Oh My Pi's own helpers are its children, not the shim's.

In a generation with a launch report the check names the prepared child by its PID descriptor and searches the process table for no other, so no other process passes: not a direct child of the shim that runs the agent's executable, not another child of the slot, and not a process that takes the child's pid after it ends.

The start command names the agent's executable as `agentExecutable` (`shimwire.LauncherStart.AgentExecutable`).
The daemon fills it for every Oh My Pi launch with the first word of the agent's own argv, `/opt/omp/bin/omp` in the image, and leaves it out of a Claude Code launch (`launcherCommand`, `internal/runtime/sandbox/launcher.go`).
The argv after `--` cannot say it, because a deployment's `setup` wraps the agent in `/bin/sh -c <script> legion-start`.
While that wrapper runs, the shim's child runs `/bin/sh`, so nothing is pinned until the wrapper's `exec`.
Under the member, the launcher refuses an Oh My Pi start whose `agentExecutable` is empty or not an absolute path (`newSessionPeer`).
The launcher resolves the path's links before it checks the process.
For the marked Oh My Pi installation wrapper, it takes the sibling `omp.real` that the wrapper runs where that file is a compiled executable, or, for a launcher that is not root on Linux, where the launcher may execute that file but not read it.
Where the launcher reads that sibling and it is not compiled, it checks the `omp.real` beside the entry, as in an image whose `omp.real` beside the wrapper is a second wrapper script, and that file must be readable.
It refuses the start if it cannot read the entry, if the marked wrapper's sibling is missing, if it cannot read that sibling and may not take it as execute-only (as root, or where an ACL or a security module refuses the read), if it cannot read the `omp.real` beside the entry where it checks that file, if a file it checks is unsafe, if a file it checks is replaced while it checks it in each of three checks in a row (after a replacement, as in an upgrade, it checks again), or if neither file is a compiled executable.

The check admits Oh My Pi and none of its descendants.
That holds only while no descendant can act as Oh My Pi: take its admitted connection (`pidfd_getfd`), read or write its memory (`/proc/<pid>/mem`, `process_vm_writev`), or trace it.
Each of these needs ptrace attach access to Oh My Pi, and the pod's sandbox decides how the role's processes are kept from it.

In a gVisor pod the launcher refuses a generation under the member unless `/proc/sys/kernel/yama/ptrace_scope` reads an integer of 1 or more (`requireTraceScope`, `sessionpeer.go`), since at a scope of 1 or more Yama refuses that access to a descendant.
A scope of 0, a file that cannot be read and text that is not an integer each refuse the start, and the start's error names the file and what it read:
`generation <n>: the session writer token needs /proc/sys/kernel/yama/ptrace_scope to read 1 or more, and it reads "0": a process of the role could then trace the agent and use its connection to the session database`.
A gVisor issue pod read 1 when this was measured, on 2026-11-19.

A microVM pod's guest kernel has no Yama: `/proc/sys/kernel/yama/ptrace_scope` was absent in each of three microVM pods read on 2026-11-29, and the guest kernel's command line names no `lsm=` or `security=`.
So there the launcher reads no Yama (`startSession`, `launcher.go`), and Oh My Pi is made not dumpable instead.
A process that is not dumpable refuses ptrace access to every process without `CAP_SYS_PTRACE` in its user namespace (`__ptrace_may_access`, Linux's `kernel/ptrace.c`).
Oh My Pi's commands run as uid 1000 in the role's nested user namespace, where they hold no capability, so they are refused that access, while the launcher, which owns the role's namespaces, still reads every file the check reads of Oh My Pi.
Neither the shim nor a plugin can make Oh My Pi so: an `exec` makes a process dumpable again, and Oh My Pi opens its session connection before it loads any plugin.
So a microVM pod's launcher sets `LEGION_AGENT_PRELOAD` to `/opt/legion/pi-legion/preload/not-dumpable.ts`, pi-legion's preload module in the worker image, in the environment of every generation it starts under role-init, whether or not the database names a writer audience, and takes the variable out of every other generation's environment (`agentPreloadEnv`, `sessionpeer.go`).
`legion worker-shim` starts the agent's process alone with `--preload=<that path>` appended to its `BUN_OPTIONS`, after any options the pod already sets there, and with `LEGION_NOT_DUMPABLE_PARENT` set to the shim's own pid; the shim's other children start without either (`PreloadedAgentEnv` in `internal/shimwire/agentpreload.go`, from `spawnOnce` in `internal/shim/shim.go`).
Bun runs the module inside Oh My Pi's process before Oh My Pi's own code (`packages/pi-legion/preload/not-dumpable.ts`).
The module makes its process not dumpable (`prctl(PR_SET_DUMPABLE, 0)`) only where that process's parent is the pid `LEGION_NOT_DUMPABLE_PARENT` names, which among the processes that carry the option only Oh My Pi's is.
In a generation with a launch report Oh My Pi's parent is the launch slot and not the shim, so there the module also makes its process not dumpable where `LEGION_LAUNCHED_AGENT` names that process as `<pid>:<start tick>`, the marker the slot's child carries once its commit is sent (`matchesLaunchedAgent`, `packages/pi-legion/preload/launched-agent.ts`).
It then reads the flag back, and where the process is still dumpable it throws, naming what it read, so Oh My Pi fails to start rather than start and be refused at its first connection.
Every process that runs the module removes the module's own `--preload` word from `BUN_OPTIONS`, keeping the other words, and removes `LEGION_NOT_DUMPABLE_PARENT`, `LEGION_LAUNCHED_AGENT`, `LEGION_LAUNCH_REPORT_FD` and `LEGION_LAUNCH_DATA_FD`, from `process.env` and from the process's C environment alike, since Oh My Pi's shell starts each command from the C environment: no command Oh My Pi runs finds any of them.
At each connection from Oh My Pi the check reads the owners of `/proc/<pid>/status` and of `/proc/<pid>`, and admits the connection only where the two differ (`requireNotDumpable`, `sessionpeer.go`).
The kernel gives the per-process files of a process that is not dumpable to root and leaves its `/proc/<pid>` directory to the process's owner (`task_dump_owner`, Linux's `fs/proc/base.c`), and the check reads both at every connection because an `exec` would make Oh My Pi dumpable again under the same pid and start time.
Its refusal is the `<reason>` of the proxy's line, and it names both paths and both owners:
`the agent of generation <n>, pid <pid>, is still dumpable: /proc/<pid>/status is owned by uid <uid> and /proc/<pid> by uid <uid>, where a process that is not dumpable has its status owned by root: a process of the role could then act as the agent and use its connection to the session database`.

Two of Oh My Pi's spawns pass the child no environment of their own (`exec/exec.ts` and its language server client's fallback, in the pinned build), and Bun hands such a child the environment Oh My Pi started with, which still names the option and the variable.
A Bun child started so runs the module too: its parent is Oh My Pi and not the shim, so it stays dumpable, and it only removes the option and the variable from its own environment.
It is left dumpable on purpose: the guest watch raises it to `oom_score_adj` 1000 as it raises any command of the role ("The score" in [Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)), a write to a process that is not dumpable fails, and a child left at Oh My Pi's score would be ranked with Oh My Pi by its size alone, so the guest kernel could stop Oh My Pi in its place.
A child that is not Bun ignores `BUN_OPTIONS`, though it carries both names in its environment, and a Bun process it starts runs the module as such a child does.

What the operator supplies is the three required values of `session_database`, the pods' cloud identity and the login's rights in the database.
The pods' cloud identity is the identity of the ServiceAccount that `runtime.kubernetes.pod.service_account` names.
The daemon-launched controller's pod runs as `runtime.kubernetes.pod.controller_service_account` where the file names one, so its cloud identity is that account's rather than the other pods'.
Where `writer_audience` is unset and the pod's own identity is a valid Cloud SQL IAM login, `impersonate_service_account` can be omitted.
The connector then signs in as that identity.
The GKE federated principal that [Selecting the store](selecting-the-store.md#selecting-the-store) describes cannot be that login.
With `impersonate_service_account`, the connector signs in as the service account, and the operator also supplies that fourth value and the four things [Selecting the store](selecting-the-store.md#selecting-the-store) lists.
With `writer_audience`, the operator also supplies that fifth value and the four things that [Selecting the store](selecting-the-store.md#selecting-the-store) lists for it.
The login needs the same [session database privileges](selecting-the-store.md#session-database-privileges) as `postgres`.
`legion sessions import` is unchanged and keeps `--dsn-file`: it is the operator's own command, run with no launcher and no proxy, so the operator supplies a connection URL the machine it runs on can reach.
A tree volume is a PersistentVolumeClaim, so the copy itself runs where that claim can be mounted: in a pod of the worker image, under gVisor, with the volume mounted read-only at `/legion`, as the recipe under [Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on) says.
