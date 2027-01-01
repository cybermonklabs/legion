# Anatomy of a Sandbox pod

Each Sandbox carries `legion.dev/project`, `legion.dev/tree` and `legion.dev/issue` (`names.go`):
one Sandbox per issue, shared by every role that works it, owning its pod and the role Secrets and no volume, except the kept volume of a microVM pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
A microVM issue pod's template carries one label more, `legion.dev/sandbox: microvm`, which the Sandbox and its Secrets do not carry ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
A microVM issue pod whose workspace is a virtual one carries `legion.dev/workspace: virtual` too, runs vwsd's `vws` sidecar before `workspace-init`, and its roles work in the workspace vwsd mounts under `/vws/workspaces` ([A virtual workspace](a-virtual-workspace.md#a-virtual-workspace)); the rest of this page describes the pod of a checkout.
Each project controller pod always, and each issue pod whose record resolves to P0, also carries `legion.dev/gateway-class: high` beside the fencing counter annotation `legion.dev/gateway-class-seq` on the pod template alone — never on the Sandbox, its Secrets or any volume claim template ([The gateway-class mark](#the-gateway-class-mark)).
The pod template (`manifest.go`) has one init container, `workspace-init`, and one container,
`roles`, which runs every role of the issue: each of `claim.Roles` (architect, planner,
implementer, tester, reviewer, merger) and each other agent the issue's plan in force names or an unretired claim of the issue holds, whether or not that plan still steps it, whose role (one the plan defines among them) names a GitHub App on the issue:

1. `workspace-init` mounts the provisioning Secret read-only, its in-memory `TMPDIR`, the issue
   volume at `/legion`, and the config home.
   It runs `legion workspace-init provision --issue <KEY> --repo <owner>/<repo>
   --default-branch <branch> --root /legion --credential-helper '!legion git-credential'`.
   It waits for a repository cache that is both ready and `defaultBranchOnly`; where one serves the
   repository, it fills the new clone's `.git` from the cache's bucket, where the cache keeps its
   packs in one, or else from the cache's `/tar` ("The bucket" in
   [The repository cache](the-repository-cache.md#the-repository-cache)), checks each pack and its index against the
   checksums git wrote into them and that every object the refs reach is there, then fetches the
   GitHub delta with the one-shot credential.
   Where no cache serves the repository, it builds the clone from that fetch alone.
   The fetch keeps any Git URL routing the operator supplied in the init container's environment.
   In either case it creates the clone at `/legion/repos/github.com/<owner>/<repo>` and the
   colocated jj workspace on the issue volume.

   Where a cache serves the repository, the log first names where the clone's history came from,
   then gives the bytes and times of each source:

   - From the bucket, `workspace-init: source=bucket`, then one line for each pack and index it
     downloaded and verified, `workspace-init: bucket object=<name> size=<bytes> sha256=<hex>`
     — the object's name in the bucket, its exact size, and the SHA-256 the provision computed of
     the bytes it wrote, which matched the one the cache sent
     — and then `workspace-init: <n> bytes from the repository cache <url> (bucket) in <d>, its
     history verified in <d>; <m> bytes from GitHub for the delta (<k> refs)`.

   - From `/tar`, `workspace-init: source=/tar reason=<why>`, `<why>` being `/packs is not served`
     for a cache with no bucket or of a release before it, and otherwise the bucket's failure
     ("The bucket" in [The repository cache](the-repository-cache.md#the-repository-cache)), then, as before the bucket, `workspace-init: <n> bytes from the
     repository cache <url> in <d>, its history verified in <d>; <m> bytes from GitHub for the
     delta (<k> refs)`.
     Before `/tar` fills the clone's `.git`, the provision removes everything the bucket's attempt
     wrote there.
     A `/tar` that then fails fails the provision after the `source=/tar` line, and no summary line
     is written.

   The tester's production check reads these lines: the `source=` line of each new issue pod, and
   one pod's `bucket object=` lines, each of whose name and size it compares with the bucket's own
   listing of the repository's prefix.
   No line names a signed address, its query, a token, or a ref's contents.
   Once the fill may start — at once, or once the cache is ready — the bucket attempt has 15
   minutes (`workspace.BucketFetchTimeout`), `/tar`'s verification 30 (`workspace.FetchTimeout`),
   and the delta from GitHub 30 of its own, so neither leaves the delta short; the fill's waits,
   transfers and checks end within 205 minutes (`workspace.FetchBudget`).

   The clone holds the current GitHub default branch, the issue branch `legion/<KEY>` and its task
   branches `legion/<KEY>.*` when GitHub has them, and no tag.
   Its `remote.origin.fetch` names the current default branch exactly, then the issue's
   `legion/<KEY>*` branches with ten negative refspecs excluding `legion/<KEY>0*` through
   `legion/<KEY>9*`, and in most clones `legion/<KEY>-kept-*` ([Kept branches](#kept-branches)).
   `remote.origin.tagOpt` is `--no-tags`, every provisioning fetch passes `--no-tags`, and the jj
   repository configuration sets `remotes.origin.fetch-tags = '~*'`.
   Setup suppresses Git's automatic maintenance for the commands it starts.
   Provisioning also fetches the issue's recorded default branch by name while GitHub has it, but
   does not keep it in the clone's refspecs.
   A plain `git fetch` or `jj git fetch` therefore retains the narrow set, except after GitHub
   renames or deletes the default branch while the pod lives: git exits 128 with `couldn't find
   remote ref`, and the next provision writes GitHub's new default branch.

   A role that needs another branch or tag fetches it by name:
   `jj git fetch --branch <name>`, `jj git fetch --tag <name>`, or
   `git fetch origin <ref>:refs/remotes/origin/<ref>`.
   Until then, a revision expression that names the other remote branch or tag can have no match.

   - The leak guard counts a commit as published only where an advertised tip or the update's remote commit reaches it in the clone ([The deployment's private-name rules](the-deployments-private-name-rules.md#the-deployments-private-name-rules)).
     For a fork, commits reached by a branch tip of its public parent also count, as do commits reached by a parent tag tip the clone has.
     The guard reads the parent with no credential and fetches the commits of missing branch tips, not missing tag tips.
     A push built on a destination branch the clone lacks can scan more commits, unless those commits count as published through the parent.

   The init container takes no lock and waits on no other issue pod.
   A kubelet retry finds a clone already in place and fetches its GitHub delta, after removing the
   stale locks a killed provision left.

2. The `roles` container's PID 1 is one `legion launcher` in multi-role mode:
   `/opt/legion/bin/legion launcher --connect tcp://<advertise_host, or bind with none
   set>:<worker_stream_port> --sandbox <name> --roles-dir /var/run/legion/roles --role architect
   --role planner --role implementer --role tester --role reviewer --role merger --stop-grace <d>`, with one `--role <slot>` more after `--role merger` for each other agent above, sorted by name, so the pod an update round builds holds the slot of every claim that may start in it; then the launching claim's own slot where the pod lacks it, and the pod's uid from `POD_UID` (the downward API).
   A microVM issue pod's command adds `--microvm`, and, where the deployment sets `runtime.kubernetes.sandbox.microvm.metadata`, `--metadata-workload-pool <pool> --metadata-identity-provider <provider>` after it, all before `--stop-grace` ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
   It holds one authenticated worker-stream connection per role, each with that role's own launcher token, read from `/var/run/legion/roles/<role>/launcher/LAUNCHER_TOKEN`, and starts and stops each role's `legion worker-shim` (Oh My Pi) child on the daemon's command, never a worker process of its own.
   Its log has one line for each connection the daemon accepted, `launcher: connected to the
   daemon at <address> as launcher <id> (sandbox <name>, role <role>, pod <uid>)`, so a connected launcher reads apart from one still dialing.
   Between connections a role pauses a second after its first failure, at its start or since the daemon last accepted its connection (the end of that connection is such a failure), and the pause doubles at each later failure up to 30 seconds.
   The log has the first of those failures and each one whose reason differs from the one before it, `launcher: daemon connection: <why>; reconnecting`, and otherwise at most one line a minute, `launcher: daemon connection: <why>; still failing, <n> failures since <time>; reconnecting`, so a daemon that stays away costs each role a line a minute.
   The launcher's own lines for a role, and each role child's stdout and stderr lines, are prefixed `<role>: `, so the container's one log interleaves every role's lines and `kubectl logs <pod> -c roles | grep '^<role>: '` reads one role's.
   A prefix only ever starts a line: the launcher's lines and each generation of a role write through writers of their own, each holding back a partial line until its newline arrives, and a generation's last line without a newline is written out as a line of its own once the generation ends.
   A line longer than 64 KiB (`maxLogLine` in `internal/launcher/launcher.go`) is cut there:
   its first 64 KiB is written as a line of its own and the rest follows on a new line behind the prefix again.
   A line the launcher writes for no role (a panic, a failed reap) has no prefix, and when the container ends the daemon's detail for a role quotes that role's last 20 lines, its prefix dropped, then the container's last 20 unprefixed lines under `the container's own last
   lines, no role's:` (`roleLog` in `internal/runtime/sandbox/observe.go`), all read from the log's last 2,000 lines and at most 1 MiB.
   As the container's PID 1 the launcher does three things:

   - It reaps every orphan its PID namespace adopts (what a `kubectl exec` leaves behind, and in a microVM pod a role's process that outlived its role-init, once the launcher's sweep has killed it), never a role's own generation, whose exit its role reads.
     Nor does it reap a process it runs for a step of its own (the test database's start script, the jj and git of a workspace restore, the leak-check install's run of the check, and each cache trimmer sweep's deleter), which its `pidGuard` holds until that step's own wait has read the exit: a step whose exit the reaper took first would fail with `waitid: no child processes`, or under gVisor at times `wait: no child processes` or `waitid: no such process`, which for the leak-check install refuses the role's launch.

   - It runs a gVisor pod's memory guard, which near the limit ends one process that is neither Legion's own nor an agent's own, by the order of ends of [The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod), and a role's agent only where it would otherwise give a rise up and that agent grew by the floor or more.
     In a microVM issue pod it runs the guest watch instead, which steers the pod's own kernel to stop a command ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).

   - It sweeps the clone's stale git locks, and packs the loose refs under the clone's `refs/jj/` (items 3 and 4): a pass keeps a lock that a process of the container holds open and may remove one that none holds, and only PID 1 sees every role's processes.
     A launcher started any other way, by hand inside a role among them, sees that role's processes alone, or in a microVM pod is refused each other role's open files by its user namespace, and would remove a lock another role's git or jj holds, so it writes one `launcher: git lock sweep: off reason=the launcher is pid <n>, …` line and sweeps nothing (`serveGitLockSweep`).

   A generation whose role-init fails in any setup step before its shim runs (namespaces, workspace, a reviewer's review commits, shim start) exits 71 (`launcher.RoleInitSetupFailedExit`, used for nothing else), reported as exit `-2` (`shimwire.LauncherExitSetupFailed`), which no shim exits with.
   That exit names no step: the daemon's detail says the role was not prepared before its agent started, and quotes the role's last lines, role-init's reason and step in them; a role-init that ends any other way without reporting its shim's status (a panic's 2) is reported with that exit as it is.
   Where the setup failed once the role's namespace was built, readying the workspace or starting the shim, role-init first ends every process of the role, as after a shim's exit, and writes the line that counts them before its reason, so its reason stays the last line (`endFailedSetup`, `internal/launcher/roleinit_linux.go`).

   - In a microVM pod, a generation counts as ended only when its role-init or the launcher has looked for the role's processes and found none:

     - Role-init exits 0 when it has seen that, and 1 (`launcher.RoleLeftExit`) when it could not look or could not end what it found.

     - After any exit the launcher looks for itself, by the user namespaces of the role and of each command it ran for the role, until two looks in a row find nothing (`endSpaces`).
       Where that look fails too, and the role-init of the role or of one of those commands did not exit 0, the launcher reports the generation's exit and keeps the generation as its running child.
       It then answers a stop with an error that says it cannot yet tell, and starts no other generation of the role.
       It looks again every second until it has seen that nothing is left (`endScopeUntilSeen`, `internal/launcher/launcher.go`).

     - Where the launcher cannot open a new role-init's user namespace, it stops that role-init with SIGSTOP, refuses the start and tries to open the namespace again.
       Until it can, it keeps the generation in the same way.
       It does not reap that role-init, whose `/proc` entry names the namespace even when it is dead.

     - The daemon takes the launcher's error as a stop that is not confirmed.
       A launch that needs the stop fails, counts against `launch_failure_limit`, and is tried again.
       At the limit the claim fails with the launcher's words as its reason.

     - A release of the claim does not wait for the proof once the launcher has reported the generation's exit (`Release`, `internal/runtime/sandbox/sandbox.go`).
       An operator's stop, the agent's own exit, a tree's close and the close of an issue as done each release the claim.
       The launcher still starts no other generation of the role, and the end of the pod ends what is left.

3. As well as the roles, the launcher, as the container's PID 1 alone (item 2), sweeps the issue clone's stale git lock files (`<file>.lock`) for the life of the pod (`internal/launcher/gitlocks.go`).
   The clone it sweeps is derived from the workspace's own path, through the layout provisioning laid that workspace out in (`workspace.WorkspaceOf`), and is never read from the workspace's `.jj/repo` or the repository's `store/git_target`, which every role of the pod can write:
   the container's restart policy is `Always` and its disk outlives it, so a launcher that read those files after a restart would read what the last container's roles left there, and would send its first pass, which removes at any age, wherever they point.
   A workspace that layout does not account for is a line naming that workspace and, where the layout can say it, the directory `Location` would have put it in — no clone was derived, so the line names none.
   A layout directory below the state directory that is a symlink — the workspace, the clone, or a directory above either up to the state directory — is a line naming that directory (`refuseSymlinkedLayout`).
   A derived clone with no git directory is a line naming the missing `.git` and the read's error.
   Where no entry's `gitdir` names the workspace, a `.git` that cannot be read or names no entry is a line naming its error, and one naming another workspace's entry, a line naming that entry.
   Each of the five is no sweep at all.
   A workspace whose `.git` names an entry whose `gitdir` cannot be read (a fifo, a symlink, a socket, a device, a directory, larger than 4096 bytes, missing, or the error) is swept, the clone's `.git` alone, with a line naming the entry and the cause.
   What the derivation settles is the text of a path, which no role can write; the directories that text names are on the issue's disk, which the `roles` container mounts read-write and where every role writes as the pod's uid.
   So every pass holds that path to the layout again before it walks it, through the check the init container's sweep runs too (`workspace.GitLocksOf`, `refuseSymlinkedLayout` in `internal/workspace/config.go`):
   a role that renames the clone away and leaves a symlink to a directory of its own where it stood is refused in one line, that pass removes nothing, and the launcher goes on serving its roles.
   While the pod runs, a line for a workspace no entry's `gitdir` names is written once, not once a minute, and its `.git` chooses only the line, never what is removed;
   an unreadable `gitdir` of another entry is skipped without a line.
   What is left open runs from that check through the whole walk to each lock's first read (`read`): `WalkDir` goes down by path, so a directory inside `.git` swapped for a link during the walk is followed, and the recheck, the second read below, only ties the removal to what that first read found.
   That gap is a known limit of the sweep: closing it takes `openat` and `unlinkat` down every component of every path the sweep touches.
   The first pass runs when the launcher starts, before it serves any role start and so before the pod's one bundle restore, and no age bound applies to it.
   A pass then runs every minute, whether or not a role process is running.
   A clock pass removes a lock only when no process of the container holds it open and it was last written more than 15 minutes ago.
   It reads the lock again two seconds later, and removes it only when that read finds the same file with no holder.
   It writes one line for each lock it removes and one for each it keeps, with the path, the size, when the file was last written, and for a kept lock the condition that kept it.
   A role whose git or jj fails on a lock reads a note that says the same and tells the role to run the command again in about 16 minutes (`StaleGitLockNote`, `internal/workspace/jjgit.go`).
   The note's last sentence tells the role to tell the issue's architect if the lock is still there.

4. In the same pass of the sweep (item 3), the launcher packs the loose refs under `refs/jj/` of the clone into `packed-refs` (`internal/launcher/gitpack.go`).
   jj writes one loose ref under `refs/jj/keep` for each commit it writes.
   On the issue's 9p volume each read of all refs reads one small file for each loose ref, and `git push` and `git send-pack` each read all refs: on 2026-11-15, 4,625 loose keep refs made a push take 14.5 to 20 s (dispatch://INFRA-3873).

   - When it packs.
     The pack runs after the pass has decided the locks, under the sweep's own lock, and only when the pass could list the clone's locks.
     The first pass packs when one or more refs under `refs/jj/` are loose.
     A clock pass packs when 64 or more are loose, or when one or more are loose and either the pack before did not end with exit 0 or the layout check refused a first pass before it could pack.
     A lock file is not a loose ref, and a pass with nothing to pack starts no git.

   - The command.
     It is `git --git-dir=<clone>/.git --no-pager -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.sharedRepository=false -c core.packedRefsTimeout=1000 -c core.filesRefLockTimeout=100 pack-refs --include 'refs/jj/*'`, with `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1` and `GIT_NO_LAZY_FETCH=1`, run in the clone (`workspace.PackRefsCommand`).
     So no hook runs, git reads no global or system configuration, and the layout check of the sweep holds the clone again right before each start.
     With `GIT_NO_LAZY_FETCH=1` git fetches no object the clone lacks, because the clone's own configuration is every role's to write, and a lazy fetch through a promisor remote it names would run a program it names.
     With `--no-pager` git starts no pager, whatever the clone's configuration names (`pager.pack-refs`, or `core.pager` where `pager.pack-refs` is true), even where a caller gives git a terminal for its standard output.
     With `core.sharedRepository=false` git changes no mode of a file it creates by its path, where a link a role swapped in would carry the change outside the clone; the two lock timeouts are git's own defaults, so a role's setting of either to -1 makes git wait no longer for a lock than 1 s and 100 ms.
     The pack moves no ref outside `refs/jj/`, and each ref stays at its commit.

   - Where git runs.
     The launcher starts `legion launcher pack-refs` (`launcher.PackRefs`) in a user, mount, PID and IPC namespace of its own, covered through the one function the launcher's workspace read uses (`containEveryRoleCover`): the cover a role's own namespace is built over (`RoleCover`), as the cache trimmer's deleter's is, and the volume's reviews directory, which every role's namespace covers.
     There each role's private, state and agent-secrets directories, the pod's shared config home, the container's own temporary directories and the reviews directory, where an earlier build kept the reviewer's own clone, are empty, and the rest of `/legion`, where the clone is, is as the container mounted it.
     So what git reads or writes through a path a role planted in the clone is a file that role could reach itself, whatever git reads and whatever release of git the image carries: git prints part of what it reads in its errors, and the pack's line carries them into the container's log, which every role reads.
     That process is the namespace's init, and git is its child in a process group of its own and in the role's own unprivileged user namespace nested in the init's (`enterRoleUserNamespace`), where the covers are locked: git can neither unmount nor remount one.
     The init passes the stop's SIGTERM on to git once and reports git's own end to the launcher, which reads how git ended from that report (`packEnd`).
     A git that was the init itself would not die by the SIGTERM it re-raises from its handler, and the cleanup after the stop reads ownership from that death.
     The launcher starts the init through its `pidGuard`, so the orphan reaper leaves its exit to the pack's own wait, and the memory guard does not choose it.
     In a microVM pod the init is cloned as a microVM role-init is, with `--microvm`: its own user, mount and IPC namespaces and no PID namespace of its own, keeping the container's `/proc`; the launcher holds its user namespace from its start, ends an init whose namespace it cannot open with what that init started (`endUnheldRoleInit`), and once the init has ended kills every process left in that namespace or one nested under it (`endNamespace`), git among them, before it reads how git ended and which files the pack left ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).

   - What stops the pack before it starts.
     The pack does not start while a path that git resolves for a write or a removal leads outside the clone's git directory: a symlink at `.git`, `.git/refs`, `.git/refs/jj` or any entry under `.git/refs/jj`; a `packed-refs` that is there and is not a regular file; a `commondir` of any kind; or a configuration that names a ref storage other than `files`.
     Through a symlinked directory under `refs`, git's prune deletes each ref-like file it packed there, outside the clone; through a symlinked `packed-refs`, git writes the new file where the link points; with a `commondir`, git reads and prunes the refs of the directory it names; and with the reftable store, git rewrites the tables under `reftable/`, which can be a link.
     It also does not start while `HEAD`, `config` or `objects/info/alternates` is there and is not a regular file: every git command opens `HEAD` and `alternates`, and the launcher must read `config` for the ref-storage rule, through an open that follows no link and cannot block, which refuses any line that names `refstorage` other than git's own `refstorage = files`.
     Nor does it start while `objects` or `objects/info` is a symlink or no directory, since the launcher reads `alternates` through them, one directory at a time with no link followed and no wait.
     The launcher runs these refusals before the pack or its count of the loose refs reads anything under the git directory, so a symlinked `.git/refs` is refused before the count would read its target; the sweep's walk for stale locks, which runs earlier in each pass, descends into no link it finds standing there, though a directory swapped for a link during the walk is followed (a known limit of the sweep).
     The pass writes its line, and the next pass reads the clone again.
     git's other waits, on a FIFO a role put where git opens a file (a loose object, a pack index, `shallow` under a later git), end at the pack's bound, and the launcher stops the pack as below: which files git opens depends on its release, so no list of refusals can end them.

   - The dot-file.
     Before each pack, the launcher writes `.git/refs/jj/keep/.keep` again where it is missing (`workspace.KeepPackDirectories`), with no link followed and through an open that cannot block.
     After it packs every keep ref, git's prune removes `refs/jj/keep`, which is then empty, though not `refs/jj`.
     jj makes that directory again before it writes a keep ref there, but the prune can remove it between jj's making of it and jj's creation of its lock file in it.
     On 2026-12-01, with one pack each 0.05 s beside 239 jj and git commands, 3 of 8 runs without the dot-file had a `jj new` fail with `Another IO error occurred while obtaining the lock`, and 4 runs with it had no failure.
     With the dot-file the directory never empties; git and jj read no ref whose name begins with a dot, and the launcher counts none.

   - Its bound and its lines.
     The first pass's pack runs under that pass's bound of 30 s, and does not start when the pass has used all of the bound.
     Every other pack runs under a bound of its own, 30 s.
     At the bound, or at the container's stop, the launcher sends SIGTERM to the pack's process group, whose init passes it on to git, and SIGKILL 1 s later if the pack has not ended, which ends git with the namespace; in a microVM pod that SIGKILL ends the init alone, and the launcher's sweep of the init's user namespace ends git.
     The launcher writes a line for each pack that packed refs, with the loose counts before and after and the time it took.
     It writes one line, once in a row, for a pack that ended with exit 0 and left the count as it was, for example over a broken ref.
     It writes a line for each pack that did not start, exited with an error (with the end of what git printed) or was stopped, and the line says why.
     In a microVM pod it also writes a line for a pack whose init's user namespace it could not open, which it ends at its start, and one for a pack after which it could not end every process left in that namespace.

   - What a stopped pack left.
     git holds `packed-refs.lock` with no open file descriptor (`packed_refs_lock` in git 2.47.3's `refs/packed-backend.c`), so the read of `/proc` cannot tell the pack's lock from a role's.
     git's signal handler runs on SIGHUP, SIGINT, SIGQUIT, SIGPIPE and SIGTERM only (`remove_tempfiles_on_signal`, set through `sigchain_push_common` in git 2.47.3's `tempfile.c`), and it removes each lock file git holds, `packed-refs.lock` and `packed-refs.new` among them, before git dies by that signal.
     A role's git that waits for the pack's lock can take `packed-refs.lock` between such a death of the pack and the launcher's read.
     So the launcher reads which files the pack left from how the pack ended, from `packed-refs` and from the age of each file.
     After a death by one of those five signals, a `packed-refs.lock` or `packed-refs.new` that is there at a clock pass is a role's, and it stays for the 15-minute rule; the first pass, where no role runs, removes them.
     After a death by any other signal, which runs no handler of git's (the SIGKILL after the 1 s grace, the kernel's out-of-memory kill, or a crash such as SIGABRT, SIGSEGV or SIGBUS), the launcher takes `packed-refs.lock` and `packed-refs.new` as the pack's when the file was written no earlier than 2 s before the pack started, and `packed-refs` is as the launcher read it right before the start, or newer than the file.
     After a death by any signal, it takes as the pack's each `.lock` file under `refs/jj/` written no earlier than 2 s before the start.
     The walk that chooses these files runs behind the layout check of `internal/workspace` (`workspace.PackLeftoversOf`), and refuses a `.git/refs` or `.git/refs/jj` that is a symlink.
     It removes these files in the same pass, with the read of `/proc` and with no 15-minute guard: at the first pass at once, and at a clock pass after the second read 2 s later.
     After a pack that the container's stop ended, it uses the clock pass's rule, since roles can still run: it removes the files after the second read 2 s later, in at most 5 s.
     Every other `packed-refs.lock` stays for the 15-minute rule, and the next pass packs again.

   - A left `packed-refs.new`.
     The sweep treats a `packed-refs.new` at the top of the clone's git directory as a lock (`workspace.GitLocksOf`).
     git writes the new `packed-refs` to that file, and a git that a signal it runs no handler for (SIGKILL, or a crash) ends during that write leaves it there; after that, each later pack, each delete of a packed ref and each `git fetch --prune` that deletes one fails with `File exists`.
     The first pass removes such a file that no process holds at any age, and a clock pass removes it after 15 minutes.
     The daemon's other removals of stale git locks remove it at any age, as they remove their `.lock` files, with no read of `/proc`: `workspace-init`'s (`workspace.RemoveStaleGitLocks`) and the repository cache's (`workspace.RemoveStaleCacheLocks`).

5. The launcher, as the container's PID 1 alone, runs the pod's watchman, jj's file monitor for the issue's workspace, for the life of the container ([Watchman in the pod](watchman-in-the-pod.md#watchman-in-the-pod), `internal/launcher/watchman.go`).
   It starts it right after the lock sweep's first pass, before any role, and no role's start waits for it.
   watchman runs in `legion launcher watchman`, the init of a user, mount, PID and IPC namespace of its own (in a microVM pod a user, mount and IPC namespace) covered as the pack's is, since any client of its socket can have it run a command, and every role reaches the socket.
   That init has watchman watch the workspace and waits for the crawl to end, then makes the socket every role is told, `WATCHMAN_SOCK=/var/run/legion/watchman/sock`, and then makes one snapshot of the working copy through watchman; a role's jj that comes before the socket finds none and walks the tree, as it does with no watchman.

The pod's disk is declared in the pod template itself, as a generic ephemeral volume (`issuePod.disk`, `podkind.go`):
`ReadWriteOnce`, of `runtime.kubernetes.issue_volume` (50Gi by default) and `storage_class`.
Kubernetes creates its claim when the pod starts, names it `<pod>-issue` after the pod and the volume, makes the pod its owner, and deletes it when the pod goes;
the claim carries no label, since the Sandbox CRD prunes whatever an ephemeral template's `metadata` sets, so an operator finds it by that name and owner and by no selector ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
An issue's Sandbox owns no `volumeClaimTemplates` entry at all (`issuePod.disk`), and no Oh My Pi role's session is on the disk: every Oh My Pi session is a row in the session database ([Selecting the store](selecting-the-store.md#selecting-the-store)), which is what such a role carries from one pod of its issue to the next, while a Claude Code role's transcript and phase record are files on the disk that its launcher also keeps as rows.
A non-virtual microVM issue pod under `keep_volume` or of an issue admitted under `codex_issues` is the exception: its Sandbox owns the one `issue` claim template, and the pod mounts the claim `issue-<sandbox name>` that Agent Sandbox makes from it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
On such a volume a provision is not always the issue's first: `workspace-init` keeps the clone and the workspace that an earlier pod left, and removes the stale git locks and the `packed-refs.new` that a process killed in an earlier pod left there.
`workspace-init` and the `roles` container mount the disk at `/legion`.
The clone is under `/legion/repos/github.com/<owner>/<repo>`, and every container mounts the issue
volume at `/legion`.
Each role's Secret, `<sandbox>-<role>-boot`, holds that role's launcher token and its gh bundle:
for every directory of the bundle, `github-hosts-<dir>`, gh's `hosts.yml` carrying a GitHub App installation token under user `x-access-token`, and `github-config-<dir>`, a `config.yml` of `version: "1"`, then `github-renames`, the configured renames the bundle's root holds as `renames.txt`, `prepush-repositories`, the deployment's trusted list the root holds as `prepush-repositories.txt`, and `github-default`, the directory the issue's repository routes to.
A directory names a GitHub owner, and the bundle holds no repository directory.
The bundle holds one directory per owner the role's App is installed on, plus configured rename aliases and the issue's recorded owner.
An owner whose mint GitHub definitively refuses is left out, unless it is the issue's default owner, whose refusal holds the launch: the claim stays launching, charged no launch failure, with GitHub's refusal as its `lastStartFailure`, and the launch is tried again each minute until that owner mints.
A mint of the launch that meets GitHub's own trouble (no answer, an outage or a rate limit), or a `token_command` that fails without saying why, waits the same way, after the launch backoff or the wait GitHub's rate limit asked for, whichever is longer.
Each mint of the launch is read so: the provisioning token, each role's bundle, the read of the shared public leak check, and the read of the repository's role file when the launch is built, the mints of a workspace provisioning or a review's fetch made as the pane user among them.
A launch that carries no start's work, such as the controller's or a role's relaunch after its process died, fails at its first try at or after an hour from its first hold or wait that is still held or waiting; the wait GitHub's rate limit asked for can put that try past the hour.
A directory is named for its owner's login, lowercased, and takes every login GitHub serves an account under: up to 39 letters, digits, hyphens and underscores, beginning with a letter or digit, so a managed user's login, which ends in `_<shortcode>` (`mona-cat_octo`), names one too.
So the login of every owner a repository can be configured or recorded under is a directory's name, the issue's own owner among them.
A login GitHub lists that is no such name is left out the same way: no lease is asked for it, it is said once on the daemon's stderr naming it, and only where it is the owner a controller's bundle is asked for does it fail the bundle instead.
Every directory's token is the role's own App's, the App it acts as on the issue.
It is the implement App's for the implementer, the merger and each role of the issue's plan of type `implementation`.
It is the review App's for every other role.
Each token is a lease of its owner's installation, minted at the role's permissions and cut to what that installation grants.
It reaches every repository the installation holds.
A directory the bundle leaves out receives no new token, so any token it held expires within the hour.
In an issue pod each role sees the directories of its own bundle, as the projection below says.
`GH_CONFIG_DIR` names the directory the issue's repository routes to: its recorded owner's, or, for a repository a configured rename moved, the directory of the owner it moved to.
Which repository the issue names decides that default and nothing else.
The one directory minted on another owner's installation is the one a configured rename adds: it holds the lease of the owner whose installation serves the moved repository.
Each mint asks for what the App's installation on that owner is granted of the set it names, so a permission the account has not approved — such as one added to the App after the account installed it, until the account approves it — is left out of the request and said once in a warn record of the daemon's log, naming the App, the owner, the permission and the access asked and granted, rather than costing the role the whole bundle.

An issue pod that starts with its role credentials projected mounts the read-only `role-secrets` volume at `/var/run/legion/roles/.credentials` in the `roles` container.
It holds each slot's launcher token and GitHub files under that slot's name, and the launcher copies them into the slot's directory on the `role-runtime` memory volume before it starts the role launchers.
Each slot's private and state directories also live on `role-runtime`.
Enrolled issue pods mount one memory volume for broker keys, `role-broker-keys`, at `/var/run/legion/roles/.broker-keys`.
Its capacity is 1 MiB per slot, pooled across the pod rather than reserved per slot.
A role can reach only its own directory, and the directory stays until the pod is replaced.
Credential refresh sends only the current GitHub files over each slot's authenticated worker stream in a pod with this projection.
The launcher replaces those files in the directory for the slot that owns that stream.
The role's read-only mount keeps the same directory while its files change.
One disk `emptyDir`, `role-homes`, is at `/var/run/legion/roles/.homes`, for each role's config home and stage, and for each role's home layer in a microVM pod; outside a microVM each role's home layer, `/tmp` and `/var/tmp` are on the issue volume instead ("Each role in namespaces of its own" below).
A microVM issue pod whose deployment sets `runtime.kubernetes.sandbox.microvm.metadata` also mounts the projected token volume `workload-identity-token`, read-only, at `/var/run/legion/roles/workload-identity`, where no role's namespace shows it ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).
An issue pod whose `session_database` names a `writer_audience` also mounts the projected token volume `session-writer-token`, read-only, at `/var/run/legion/roles/session-writer`, where no role's namespace shows it ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
The pod's shared mounts appear once: the issue volume at `/legion`, the config home, the providers Secret's configured keys when there are any (with its `NATS_NKEY_SEED` key when the daemon has a NATS nkey seed), the broker's token when the pod enrolls, its exchange token at `/var/run/legion/agent-secrets-exchange` where `agent_secrets.exchange_audience` is set, and the operator's volumes and mounts.
Every one of them that belongs at or under `/home/legion` (the config home at `.config`, an operator's mount there) is mounted under `/var/run/legion/home` at the same relative path instead, so `/home/legion` itself carries no mount in the `roles` container;
each role's namespace binds it back at its own path, except the config home.
That one is `workspace-init`'s, and no role sees or writes it:
each role gets a config home of its own at `~/.config`, a copy of the shared one made the first time a generation of the role starts in the pod and kept on `role-homes` for the pod's life (`/var/run/legion/roles/.homes/<role>/config` in the container's view;
`ownConfigHome` in `internal/launcher/roleinit_linux.go`;
the copy holds a `.legion-config-home-complete` file once whole, and one without it is made again), with any mount under the shared config home bound back on top.
A git `core.fsmonitor` or a jj alias one role writes in its own `~/.config` so never runs in a sibling's git or jj;
a jj setting it plants in the issue clone's `.jj/repo/config.toml`, or a git setting in the clone's `.git/config` other than the two the git pins below hold, does.
A pod projects the directories shared by its role Apps at creation.
A later installation can put a new directory in a role's Secret, but the existing pod cannot project it.
The drift check compares the pod against the directories shared by the role Apps.
A missing owner opens no update round; the issue's next pod projects the new directory ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
An owner whose every lease GitHub refuses is in no bundle, so no pod could project it, and the next pod would lack it too.
The daemon keeps one record per project of what its mints found refused, so the drift check never asks a pod for such a directory, and the next mint that answers for such an owner clears the record.
Both role Apps are public GitHub Apps, so any GitHub account can install them, and a daemon that mints with its own App key counts every installation: it keeps no list of owners.
An install gives the roles of that App its token for the account, and the controller gets the review App's read-only token.
The account joins the owners later launches are told in their addressing.
An issue pod that lacks the account's projected directory keeps running until replaced; the controller's pod picks up its new directory at its next launch.
An uninstall opens no round and replaces no pod:
the next bundle built from a read of the installations holds no directory for the account, and a running pod keeps the directory, whose token the refresh writes no more.
The daemon reads them again at most five minutes after its last read, whether it mints with its own App key or through `token_command`, so that bundle comes within about six minutes of the uninstall.
The one exception is the account that holds the role's own issue repository:
that directory cannot be left out, and its token is that owner's cached lease, which stays in use until its expiry is no more than `refreshWindow` (20 minutes, `internal/appauth`) away.
Until then every bundle built for that role succeeds and the refresh keeps writing the role's Secret, that directory holding a token GitHub would no longer mint.
The first build that mints that owner for real fails, naming the owner;
from then every bundle built for that role fails, the refresh writes none of the role's Secret, and the pod keeps its last tokens until they expire.
The controller's default owner is refused once `ControllerCredential` reads the installations without it: within about six minutes, when the kept list ends.
A daemon that takes its tokens from the secrets broker through `token_command` is bounded by the broker, which releases a token only for the accounts the profile its command names lists, each an account of the secret's `github-owners` tag, so an install by any other account gives nothing there.
The issue's provisioning Secret, `<sandbox>-boot`, holds the provisioning token and the repository cache's bearer token, both kept current by the gh refresher's minute, projected into `workspace-init` alone.

**Each role in namespaces of its own.**
The launcher starts each role generation through the hidden `legion launcher role-init`, in its own Linux user, mount, PID and IPC namespaces.
In a microVM pod the launcher passes its `--microvm` on to role-init, and the namespaces are a user, mount and IPC namespace: the guest kernel refuses role-init a new `/proc` while the container's has masked paths (`EPERM`), so role-init runs in the container's PID namespace and the role keeps the container's `/proc` (`roleNamespaceAttr`, `roleinit_linux.go`).
Run by hand, role-init refuses before it mounts anything: in a gVisor pod unless it is the init of a PID namespace of its own, and with `--microvm` unless its user namespace maps the one uid the launcher's clone maps, `0 <uid> 1` (`requireLaunched`).
Inside them `/var/run/legion/roles` is covered by an empty memory filesystem, and the role's own gh, private, state and agent-secrets directories are bound back at the fixed paths `/var/run/legion/gh`, `/var/run/legion/private`, `/var/run/legion/state` and `/var/run/legion/agent-secrets`;
its launcher token is bound nowhere, so no role's process reads it, and no role sees a sibling's directories.
The one file from under the covered directory a role reads is the pod's test server log, which role-init binds read-only at `/var/run/legion/testpg.log` where the pod serves a test database ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod) says why the file and not its directory).
`/home/legion` is an overlay whose lower is the image's and whose upper and work directories are the role's on the issue volume, under its pod's own directory there, `/legion/.role-homes/<pod UID>/<role>/upper` and `/legion/.role-homes/<pod UID>/<role>/work/<generation>` (a work directory of each generation's own), which role-init makes before it mounts the overlay and refuses where one of them, or a directory above it under `/legion`, is a link or no directory (`makeUnlinked`, `prepareRoleNamespace`, `roleinit_linux.go`), with every mount the container holds under `/var/run/legion/home` bound back on top at its own path under `/home/legion`, and `/var/run/legion/home` itself then covered.
`/legion/.role-homes` is then covered by an empty memory filesystem, as `/legion/.role-tmp` is, so no role sees a sibling's home layer or one an earlier pod left; the launcher's deleter, workspace read, pack and watchman cover it too (`containCovered`).
The pod's UID keys the layers because a kept volume and the controller's volume outlive their pod: a layer of the last pod's, mounted over a newer image's home, would shadow every file the newer image ships where the last pod's roles wrote, so each pod's roles start on layers of their own, and the launcher, beside the roles as they start, removes every other pod's directory there through its contained deleter and logs each removal; the removal ends when the launcher's context does, and the launcher waits for it before it exits (`serveHomeLayersClear`, `clearOtherPodsHomeLayers`, `homelayers.go`).
On a volume too full to make `/legion/.role-homes`, the deleter and a microVM role leave it absent and uncovered, since an absent directory holds nothing to hide; a role outside a microVM needs room there for its layer, as it does for its `/tmp`, and its role-init exits 71 (`containCovered`, `prepareRoleNamespace`).
So what a role writes under its home, outside its config home, counts against the issue volume, where a full disk gives `ENOSPC`, and not against the pod's ephemeral-storage limit; a pod of a worker image from before this move keeps its layers on `role-homes`.
The mount carries `userxattr`, so gVisor writes a renamed directory's opaque mark in the `user.overlay.` attribute namespace, which the role's own upper layer keeps and the role may write (`homeOverlayOptions`, `roleinit_linux.go`);
without it the mark goes to `trusted.overlay.opaque`, which a task in the role's nested user namespace may not write, and gVisor panics when that write is refused, which ends the pod's whole sandbox.
The lower layer has no mount under it because Linux refuses an overlay over one with mounts locked under it from a more privileged namespace, which every container mount is inside a role's user namespace;
gVisor allows it today, and the layout does not lean on that.
In a microVM pod the `role-homes` volume is a virtiofs share, on which the overlay's upper and work directories fail `EACCES`, so role-init mounts a memory filesystem of the role's own, `size=256m`, on the role's directory of that volume, behind the cover over the roles directory, and puts both directories on it, under the same `userxattr` overlay (`homeLayerOptions`, `privateHome`).
What such a role writes under its home, outside its own config home, then lasts one generation and counts against the pod's memory, and a write past the 256 MiB fails `ENOSPC`.
`/tmp` and `/var/tmp` are binds of the role's own directories on the issue volume, `/legion/.role-tmp/<role>/tmp` and `/legion/.role-tmp/<role>/var-tmp`, which role-init makes before it binds them and refuses where one of them, or `/legion/.role-tmp` itself, is a link or no directory (`makeUnlinked`, `roleinit_linux.go`);
`/legion/.role-tmp` is then covered by an empty memory filesystem, as the roles directory is, so no role sees a sibling's temporary files; the launcher's deleter, workspace read, pack and watchman cover it too, and each makes it first where no role has yet, since watchman starts before any role and keeps its namespace for the pod's life (`containCovered`, `roleinit_linux.go`).
So what a role writes in `/tmp` or `/var/tmp` counts against the issue volume, where a full disk gives `ENOSPC`, and not against the pod's ephemeral-storage limit, whose breach evicts the pod with every role in it.
On a kept volume and on the controller's volume, which outlive their pod, a role's temporary directories outlive it too, as `$TMPDIR` does.
`/run/lock`, `/var/lock` and `/dev/shm` are private small memory filesystems;
`/dev/pts` is a new devpts instance holding only the terminals the role opens (`newinstance`, `ptmxmode=0666`, with `/dev/ptmx` bound to it where the image's is a node), and `/dev/mqueue` is mounted from the role's own IPC namespace, so it shows only that namespace's message queues (`privateTerminals` and `privateQueues`, `roleinit_linux.go`); `/proc` is the role's own in a gVisor pod, and the container's in a microVM pod (below).
role-init follows no link on the way to a mount point in the role's own layers:
a link an earlier generation of the role left there (a `~/.cache` linked elsewhere, say) is removed and the directory or empty file the mount needs is made in its place, logged as `role-init: <path> was
a link, which role-init does not follow on the way to a mount point: replaced it with the mount
point's place`, and anything else in the way that is neither a link nor a directory fails the generation.
role-init then starts the shim's argv unchanged as its child, cloned into a nested user namespace that maps uid and gid 1000 with no capabilities, and in a gVisor pod stays the PID namespace's init, so when a generation ends every process it started ends with it and a role's `kill -9 -1` reaches none of its siblings'.
A microVM pod's role-init makes itself the child subreaper of the role's processes before it starts the shim (`PR_SET_CHILD_SUBREAPER`), so every orphan of the role comes to it, one that called `setsid` or `setpgid` included, and no process of the role leaves its subtree.
Its stop sends SIGTERM once to each of its descendants, each process before its children, through a pidfd opened on it; after a shim that exited on its own it waits up to 2 s for them to go; and then it sends SIGKILL to each one left until it has no descendant, and sends no `kill(-1)`, which there would reach every process of the pod (`signalDescendants` and `killDescendants`, `process_linux.go`).
The launcher holds role-init's user namespace from its start, and at the end of a stop's grace, and again once role-init has exited, it sends SIGKILL to every process of that user namespace and of those nested under it, which no process of the role can leave (`endSpaces`); its wait for role-init's output gives up 2 s after role-init has exited, so a process that outlived role-init and holds its pipes holds up no next generation (`newRoleProcess`, `manager.wait`).
A start whose role-init's user namespace the launcher cannot open, so no look could find the role's processes, does not run: the launcher stops role-init with SIGSTOP (`holdLocked`), ends it as a stop does, and refuses the start with the open's error.
It keeps that generation as its running child until it has opened the namespace and seen that nothing is left (`manager.start`, `endScopeUntilSeen`).
What keeps a microVM role from another role's processes, and from the launcher's, is its user namespace: Linux opens a process's `/proc/<pid>/root`, `cwd`, `fd`, `environ` and `mem`, and lets a process attach to it with `ptrace`, only from inside its user namespace or with `CAP_SYS_PTRACE` there (`cap_ptrace_access_check` in Linux's `security/commoncap.c`), and the launcher, which owns every role's namespaces, still reads them all.
What it does not keep is the cost of a role with no PID namespace of its own: every role and the launcher run as one uid outside their namespaces, so a role can signal every process of the pod, its `pkill`, `killall` or `kill -9 -1` reaches every other role and the launcher, and a SIGTERM to the launcher stops the whole pod.
A role there also reads the `cmdline`, `stat`, `status`, `mountinfo` and `mounts` of every other role's processes and of the launcher's, the last two with no ptrace check at all (`mounts_open_common` in Linux's `fs/proc_namespace.c`), so a credential a role puts on a command line is readable by every other role of the pod, and so is every other role's mount layout and the launcher's.
The guest kernel has no Yama, so pi-legion's preload makes each role's Oh My Pi not dumpable before Oh My Pi's own code runs, which refuses the role's other processes ptrace access to it, and the session database's peer check under `writer_audience` admits Oh My Pi's connection only while it is not dumpable, in Yama's place (`requireNotDumpable`, "Who may use the socket under `writer_audience`" in [What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
The shim runs in role-init's own process group, so every orphan the role leaves in the shim's group (a `cmd &` whose shell exits) is reaped by role-init inside that group (`runRoleShim`, `roleinit_linux.go`).
With the shim in a group of its own, the cluster's gVisor ended roles: it keeps, per process group, a count of the members whose parent is in another group of the session, takes one from it when such a member is reaped, and adds none when a member is reparented (`ancestors` in gVisor's `pkg/sentry/kernel/sessions.go`, and `task_exit.go` beside it).
Each orphan role-init reaped from outside the shim's group lowered that count, until the group read as orphaned while the shim still ran, and a stopped member then brought SIGHUP and SIGCONT to the whole group, the shim and Oh My Pi among them.
In role-init's group the one member with a parent outside it is role-init, whose parent is the launcher, so the group never reads as orphaned while the role runs.
A role process can signal that group itself, and role-init is in it: with `kill 0`, or with the group's number, which in a gVisor pod is 1 in the role's PID namespace, so `kill -- -<pgid>` there is `kill(-1)` and reaches every process of the role but role-init, and which in a microVM pod is role-init's own pid in the container's, so `kill -- -<pgid>` there reaches that group alone.
role-init takes a SIGTERM or a SIGINT to the group as the launcher's stop: SIGTERM to the whole role, and no drain after the shim exits.
Each other signal the Go runtime ends a process on when it is sent (SIGHUP, SIGQUIT, SIGABRT, SIGILL, SIGTRAP, SIGSYS, SIGSTKFLT, and a sent SIGBUS, SIGFPE or SIGSEGV) role-init catches and drops (`roleInitDropped`), so it ends only the processes that take it, the shim among them, and role-init reports the shim's status and drains the role as for any shim that exits on its own.
Oh My Pi sends no signal to its own group in its normal run, since its embedded shell refuses `kill 0`.
The isolation rests on ownership and private mounts, not on a read-only root, which a nested user namespace could undo (`docs/solutions/legion/namespace-isolation-under-gvisor-holds-on-locked-mounts-and-ownership-not-a-read-only-root-INFRA-208.md`).
An operator mount (`runtime.kubernetes.pod.volume_mounts`) at or above `/tmp`, `/var/tmp`, `/run/lock`, `/var/lock` or `/dev/shm`, or at or above the image's other spellings of them (`/var/run/lock`, `/run/shm`, `/var/run/shm`), is refused:
`runtime.kubernetes.pod.volume_mounts[i].mount_path <p> is at or above <dir>, which every role's namespace in an issue pod covers with its own: mount under it instead`.
A mount under `/tmp` and the like is allowed, and role-init carries it back.
role-init carries only the mounts a path under the directory reaches (`mountsUnder`, `roleinit_linux.go`): a mount the container's mount table lists but another mount hides, at its mount point or above it, is not carried, since its path in the container reaches what that other mount holds there, or nothing, and the role starts without it.
Of a mount inside another carried mount, role-init binds back only the outer one, whose recursive bind brings the inner one with it, so role-init follows no path inside a volume every role may write (`carryOver`).
A mount at, under or above `/dev/mqueue`, `/dev/ptmx`, `/dev/pts` or `/proc` is refused (`roleReplacedPaths` in `internal/runtime/sandbox/manifest.go`), since role-init mounts a filesystem of the role's own there (a new devpts instance at `/dev/pts`, its `ptmx` bound over `/dev/ptmx`, the role's own IPC namespace's mqueue at `/dev/mqueue`, the role's own `/proc` in a gVisor pod) and carries nothing back onto it:
`runtime.kubernetes.pod.volume_mounts[i].mount_path <p>
overlaps /dev/pts, which every role's namespace in an issue pod replaces with a filesystem of its
own and carries no mount back onto: a mount may be neither at, under, nor above /dev/pts`.
A mount at, under or above `/var/run/legion/roles`, `/var/run/legion/home` or `/var/run/legion/role-probe` (the image probe's volume, [The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)), or at `/var/run/legion/testpg.log`, where role-init binds the pod's test server log ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod)), is refused as any other path Legion mounts is:
`runtime.kubernetes.pod.volume_mounts[i].mount_path <p> overlaps /var/run/legion/roles, which
Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's`.
Every one of these rules, and the check of the paths Legion mounts and the image owns, compares a mount through the worker image's links to directories (`/var/run` to `/run`, `/var/lock` to `/run/lock`, `/run/shm` to `/dev/shm`, and the merged `/bin`, `/sbin`, `/lib` and `/lib64`), since the kubelet mounts a path spelled through one where the link points:
`/run/legion/roles` is refused as `/var/run/legion/roles` is, with the refusal naming the spelling it reached, and `/run/operator` is allowed as `/var/run/operator` is.
A mount under `/home/legion` is allowed, and reaches the role at its own path.

What a role writes without being told where is not on the node's disk:
the issue's temporary directory, its cache and data homes and bun's install cache are one set on the issue's volume, every role of the pod told the same four, and the two Go caches are one pair on that volume shared by the issue's roles (below).
The one directory of that scratch named for an agent is its state home, `XDG_STATE_HOME=/legion/scratch/state/<agent>` (`roleStateHome`, `manifest.go`), which every role of the issue can still write (below), and its shim makes Oh My Pi's profile directory under it, `omp/profiles/legion`, before Oh My Pi starts (`podsafety.EnsureStateHome`;
Oh My Pi reads the variable only where that directory already exists, falling back to the profile's config root otherwise).
The roles share the pod's network namespace, the workspace path and the Oh My Pi profile path, and Oh My Pi's browser broker lock is an abstract unix socket named from the lock path under its state root
— with one state root that name would be the same for every role, the first role's lock would block every other role's broker, and their `browser.open` would fail (`Shared browser daemon unavailable`).
`workspace-init`, which runs alone, keeps the plain `/home/legion/.local/state`, the image's own
cache and data homes, and its `TMPDIR` on the pod's `tmp` memory volume.

**One container, one fate.**
Each role is judged by its own launcher connection's state: one role's process exiting is that role's `gone` alone.
The `roles` container ending — its PID 1 exiting, `OOMKilled`, an eviction
— ends every role of the issue: each is `gone`, its detail naming the container's reason and exit code and quoting that role's own last 20 prefixed lines, then the container's last 20 unprefixed lines, which are no role's (`roleLog`, `observe.go`), and the supervisor relaunches each as it relaunches any `gone` role.
When that reason is `OOMKilled`, each role whose turn the end cut off gets its task again behind a note that its pod ran out of memory and where to run heavy work (`Observation.OutOfMemory`, then `outOfMemoryTask` in `internal/supervise/delivery.go`, kept on the delivery across a daemon restart);
a role that was in no turn gets nothing, and neither an init container's end nor the controller's pod gives the note.

A death the daemon charges for memory, or for the pod's own disk, is told in plain words with its number, before the runtime's own detail (`Observation.Cause`, read where the end is, then `plainCause` in `internal/supervise/plain_cause.go`):

- a `roles` container that ended `OOMKilled` is told as `the pod's roles container, which runs every role of this issue, was killed because it used more than its <limit> memory limit`, with the container's memory limit as the pod's spec holds it;

- an eviction for node memory pressure whose message names a container of the pod over its request ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), whether or not it carries a `DisruptionTarget` condition, is told as `the kubelet evicted the pod for node memory pressure because its <container> container was using <use>, more than its <request> memory request`, with the use and the request the kubelet's message gives, since that pod passed its request and not its limit;

- an eviction for node disk pressure whose message names a container of the pod over its ephemeral-storage request (the same section), whether or not it carries a `DisruptionTarget` condition, is told as `the kubelet evicted the pod for node disk pressure because its <container> container was using <use> of its own disk, outside $TMPDIR, more than its <request> ephemeral storage request`, with the use and the request the kubelet's message gives, for the same reason;

- an eviction for the pod's own disk is told as `the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its <limit> limit`, with the limit the kubelet's message gives, or the limit the pod's spec holds it to where the message holds one of the kubelet's limit sentences and its limit does not parse; any other `Evicted` end, such as a node's refusal at admission or a node-pressure eviction whose message names no container of this pod over its request, is told with no plain sentence.

Each size is in GiB or MiB, to two decimals with the zeros that end them dropped, so `9437188Ki` reads `9 GiB` and `16082620Ki` reads `15.34 GiB`.
The role's next task carries the sentence where it says why its process ended, as `Your process ended because <sentence>. The runtime's detail: "<detail>".`, and for either disk eviction a note stands between the sentence and the detail.
After an eviction over the pod's ephemeral-storage request the note is `Keep large files under $TMPDIR, on the issue's volume.` (`diskTask`), since what the kubelet's message counts there is the container's own layer and its logs alone.
After an eviction for the pod's disk limit the note first says what that limit counts and then where large files go (`diskLimitTask`): `That limit counts the container's logs, what is written in the container's own layer and each role's ~/.config, and a role's home layer, /tmp and /var/tmp only in a pod whose worker image predates their move to the issue's volume. Keep large files under $TMPDIR, on the issue's volume.`
The daemon cannot read from an ended pod where its image kept a role's home layer and `/tmp`, so the note names both layouts.
Where the pod that ended kept its test database in the `testpg` `emptyDir`, which that limit counts, the note also names the test database, between those two sentences: `It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.`
The daemon reads that from the ended pod's own spec (`testDatabaseCounted`, `end_reading.go`) and not from the setting, so a pod made before `runtime.kubernetes.test_postgres_disk` was set is told what its own limit counted, and a pod whose test database is on a disk of its own ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod), "A disk of its own"), or that runs none, is told of no database.
For a `roles` container killed for memory that sentence is the task's one statement that the pod ran out of memory: the note behind it keeps its guidance, that the work can be another role's and the pointer to the worker guide, and drops its own `Your pod ran out of memory.` and the sentence after it (`outOfMemoryNote`), which it still carries whole where the daemon names no limit.
The claim's `lastDeathCause` opens with the same sentence, as `<sentence>. The runtime's detail: <detail>`.
So when those deaths fail the claim, the `worker-died` its architect gets carries it as `failure.death` (a phase worker's failure holds nothing, so no hold notice goes beside it), and for the tree's own architect so does the `worker-died` the controller gets.
A death of any other cause carries the runtime's detail alone, as before.

Every container carries a reservation, a cpu and memory limit with a request no greater than it, and an ephemeral-storage limit over a smaller request:
the `roles` container and the init container carry the issue pod's one reservation (`runtime.kubernetes.resources.issue`, or the daemon's default).
At the default every request equals its limit and the pod is `Guaranteed`; a `cpu_request` or `memory_request` below its limit makes the pod `Burstable`.
The pod is bounded on the node's disk, and Legion sets no affinity on it (GKE Autopilot adds its own, below;
[Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).

The variables below are the ones a role's agent process carries, not the ones its container's pod spec lists:
the `roles` container's own spec carries a single variable, `POD_UID` from the downward API (`packages/daemon/internal/runtime/sandbox/testdata/golden/worker.json` gives the `roles` container an `env` of `POD_UID` alone).
`launchEnvironment` (`manifest.go`) splits the rendered environment in two
— the kubelet-resolved entries go on the container, and the plain `NAME=value` pairs travel in the daemon's start command for that role to `legion launcher`, which hands them to that role's `legion worker-shim` and so to its agent (`launcherCommand`, `launcher.go`).
So a `printenv` run by `kubectl exec` into the container finds none of them but `PATH`, which the worker image's own `ENV` sets (`packages/daemon/docker/worker.Dockerfile`) to the value the row below documents, so every process of the container carries it however it was started;
one the role's own agent runs prints each of them the runtime sets, and exits 1 for the four it never sets and for `LEGION_PRIVATE_NAME_RULES_FILE` in a deployment that names no private-name rule file.
They are an issue pod's role's; `<generation>` is the role's own generation counter, which differs between the roles of one pod and rises on each relaunch of that role in it, and every path under `/var/run/legion` is the role's own directory, bound there in its namespaces.
`ENVOY_TOKEN_FILE` is stated where the daemon has an Envoy bearer, which configuration load requires of a `runtime: kubernetes` daemon unless `runtime.kubernetes.agent_secrets.exchange_audience` is set (`checkKubernetesKeys`, `packages/daemon/internal/config/kubernetes.go`; [The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file)), and `DISPATCH_TOKEN_FILE` is stated only for a launch that carries the transition token into a pod built before `dispatch_token_broker`, since the daemon's boot refuses a configured `dispatch_url` without that setting (`readBoot`, `packages/daemon/internal/daemon/bootreads.go`).
Under that setting a role in a pod that carries the exchange identity is told `DISPATCH_TOKEN_BROKER=1` and no `DISPATCH_TOKEN_FILE` ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).

| variable | value | renderer |
| :--- | :--- | :--- |
| `PATH` | `/opt/legion/bin` first, then the image's own | `podPath`, `manifest.go` |
| `GH_CONFIG_DIR` | `/var/run/legion/gh/<owner>`, the issue's repository's owner's directory in the role's gh bundle | `ghAgentEnv`, `podkind.go` |
| `LEGION_GRANT_FILE` | the runtime sets it in no container: the `legion` tool mints the grants for its own daemon calls in-process | — |
| `LEGION_STATE_DIR` | `/var/run/legion/state` | `StateDir`, `names.go`; `manifest.go` |
| `LEGION_CREDENTIAL_HELPER` | the runtime sets it in no container | — |
| `DISPATCH_TOKEN_FILE` | `/var/run/legion/private/g<generation>/DISPATCH_TOKEN` | `manifest.go`, over `generationDir`, `names.go` |
| `LEGION_ROOT_WORKSPACE` | the runtime sets it in no container | — |
| `LEGION_WORKSPACE` | `/legion/workspaces/<owner>/<repo>/<key-lower>` for every issue role | `agentEnv`, `podkind.go` |
| `LEGION_REVIEW_HEAD` | for the reviewer and each plan role of type `review`, the recorded head of the pull request for the role's task, or of the issue's pull request if the agent runs no step; unset if the daemon records no head | `agentEnv`, `podkind.go` |
| `LEGION_REVIEW_BASE` | for each role told `LEGION_REVIEW_HEAD`, the base tip from the same pull request record | `agentEnv`, `podkind.go` |
| `LEGION_REVIEW_GIT` | the compiled Git used to prepare the recorded commits and supplied to the optional `legion review-read` helper; set only for a role told `LEGION_REVIEW_HEAD` | `prepareReviewObjects`, `roleinit_linux.go` |
| `LEGION_BOOT_TOKEN_FILE` | `/var/run/legion/private/g<generation>/LEGION_BOOT_TOKEN` | `launcherCommand`, `launcher.go` |
| `LEGION_TERMINATION_GRACE_SECONDS` | the runtime sets it in no container; the pod's grace reaches the shim as its `--stop-grace` argument | `launcherCommand`, `launcher.go` |
| `ENVOY_TOKEN_FILE` (when the daemon has an Envoy bearer) | `/var/run/legion/private/g<generation>/ENVOY_TOKEN` | `manifest.go` |
| `LEGION_PRIVATE_NAME_RULES_FILE` | `/var/run/legion/private/g<generation>/LEGION_PRIVATE_NAME_RULES` where the deployment names a private-name rule file, and in no container where it names none ([The deployment's private-name rules](the-deployments-private-name-rules.md#the-deployments-private-name-rules)) | `manifest.go`, over `launchSecrets`, `internal/daemon/launchsecrets.go` |

`<owner>`, `<repo>`, `<key-lower>` and `<generation>` are the pod's own:
the owner and repository of the issue's repository, the issue key in lower case, and the role's generation counter.
The daemon-launched controller's container differs:
of these sixteen names its agent carries no `LEGION_WORKSPACE`, because it is told no tree, issue or checkout.
Its `GH_CONFIG_DIR` is the first directory of its read-only bundle, sorted, including any configured rename alias (`appauth.ControllerCredential` and `bundleDefault`, `credential.go`);
[Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller) has the rest of it.

The token behind `DISPATCH_TOKEN_FILE` is the daemon's own, not the role's.
The daemon reads it once at boot from `dispatch_token_file` (`readBoot`, `packages/daemon/internal/daemon/bootreads.go`) and puts it in every launch's secrets as `DISPATCH_TOKEN` (`secrets[dispatchTokenKey]`, `packages/daemon/internal/runtime/sandbox/manifest.go`, the key from `names.go`), and the role's launcher writes it into the generation's `g<generation>` directory beside the generation's other launch credentials.
The daemon-launched controller takes the same path, because `prepare` adds that secret to every launch it builds, whichever kind of pod the role names.
So every role of every issue of the project, and that controller, present the same bytes.
Under `dispatch_token_broker: true` this holds only for a launch into a live pod built before the setting, whose `DISPATCH_TOKEN_FILE` holds the shared token `dispatch_token_transition_file` names.
Every other launch carries no Dispatch token, and its role trades its pod's exchange identity for a token of its own session ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).

When `dispatch_token_file` holds one of the deployment's shared agent tokens (`DISPATCH_AGENT_TOKEN`), Dispatch matches the bytes against them (`MatchesSharedAgentToken`, `packages/envoy/internal/dispatch/auth/agent_token.go`) and reads no person, no service and no project from them.
Whatever the bearer, the acting session is the one the request body names (`BearerSessionActor`, `packages/envoy/internal/dispatch/api/core/server.go`), which for the daemon's own writes is `legion-daemon:<PROJECT>`, PROJECT being the project of the issue that the write is on (`DaemonSession`, `packages/daemon/internal/dispatch/client.go`), so a shared agent token names nobody.
Dispatch takes any other bearer as a service token or a personal token (`OptionalActor`, `server.go`), and every role's session then carries that token's service or owner as well.
`dispatch whoami` in a role tells the two apart:
for a shared agent token it answers `Session <id> runs under the shared token: no owner, …` (`packages/envoy-client/src/dispatch-commands/session.ts`).
A personal token in `dispatch_token_file` names no session that a broker token proved last for another person: Dispatch answers `403 ACTOR_SESSION_MISMATCH` (`refuseSessionOfAnotherPerson`, `server.go`), so the roles' sessions must be proved last for the token's owner or for no person.

Under `dispatch_token_broker: true` the daemon's token proves the session of the daemon's own project, `legion-daemon:<PROJECT>`, and Dispatch refuses a write whose actor names another session (`403 ACTOR_SESSION_MISMATCH`).
So every write of the daemon's names that session, on an issue of another project too (`daemonDispatchClient`, `packages/daemon/internal/daemon/daemon_credentials.go`).

The Kubernetes service-account tokens this runtime projects for a role are the broker's, under `runtime.kubernetes.agent_secrets` (`agentSecretsVolumes`, `manifest.go`): `agent-secrets-token` for its `audience`, and `agent-secrets-exchange` for its `exchange_audience` where that key is set (`exchangeTokenProjection`).
Each reaches the secrets broker and nothing else.
A microVM pod whose deployment sets `runtime.kubernetes.sandbox.microvm.metadata`, an issue pod or the controller's, carries another projected token, `workload-identity-token`, for the Workload Identity pool's audience.
The pod's launcher exchanges it at Google's Security Token Service for the token its metadata endpoint hands out ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).
In an issue pod no role's namespace shows it, nor in the controller's pod where its launcher runs the roles-dir form under a `writer_audience`.
In the controller's single-role form the controller's agent can read it, which gives the agent no identity that the endpoint does not already serve it.
A pod whose `session_database` names a `writer_audience` carries another projected token, `session-writer-token`, for that audience.
No role's namespace shows it, and the launcher's session proxy exchanges it at Google's Security Token Service to impersonate the session database's service account ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
Dispatch can verify a projected token minted for its own audience (`DISPATCH_OIDC_AUDIENCE` in `packages/envoy/cmd/dispatch/settings_auth.go`, checked by `serviceTokenActor` in `packages/envoy/internal/dispatch/api/core/server.go`), and the runtime projects none.
The operator's own pod volumes are outside this statement: the operator controls them.
An operator-launched controller can differ:
`legion controller start` points `DISPATCH_TOKEN_FILE` at the controller file's own `dispatch_token_file` (`controllerEnvironment`, `packages/daemon/internal/app/admincmd/controller.go`), so it presents the token that file holds, which need not be the daemon's; under `dispatch_token_broker: true` in its place, the session is handed no bearer at all and trades this machine's identity at the broker for a DPoP-bound token of its own, and the start drops an inherited `DISPATCH_TOKEN` and `DISPATCH_TOKEN_FILE`, which it would otherwise present instead.
Under either setting the start also sets `PERSON_SIGNIN_TRADE=off` in the controller's environment (`runtime.PersonTradeVariable`).
The TypeScript client (`packages/cipher-client`, which pi-envoy, pi-legion, claude-envoy and the `dispatch` command use) then trades this machine's identity for the controller's own Dispatch credential under `dispatch_token_broker`, and for its Envoy credential where no bearer names one, even where the operator ran `agent-secrets login` on the machine, so no credential the controller trades at the broker acts in its operator's name.
A bearer the controller is given is presented as it is at main: the token `dispatch_token_file` names, and an Envoy bearer from the operator's environment (`ENVOY_TOKEN`, `ENVOY_TOKEN_FILE`) or from the `envoy.json` under the HOME the controller keeps (`envoy.token`), each of which resolves before the broker route.
That client alone reads the setting, and its name lies outside `AGENT_SECRETS_*` because `agent-secrets NAME -- <cmd>` strips that prefix's variables from its child but for a few (`sessionIdentityVars`, `packages/envoy/cmd/cipher/main.go`), so a `dispatch` command the controller runs under `agent-secrets NAME --` keeps it.
The setting does not change the controller's own `agent-secrets` secret reads: they are signed exactly as they would be without it.
What the broker can already issue is [The Dispatch identity the broker can issue](the-dispatch-identity-the-broker-can-issue.md#the-dispatch-identity-the-broker-can-issue).
`dispatch://INFRA-267` is where Legion's pods and its daemon get tokens of their own, and Dispatch already accepts one, as that section says.

Every role is told `LEGION_GH_OWNERS_DIR=/var/run/legion/gh`, the bundle's root (its own, bound there in its namespaces), `GH_CONFIG_DIR` at the issue's repository's owner's directory under it (the table above), and `LEGION_GH_PATH=/usr/local/bin/gh`, the image's real gh.
The root holds at most one directory per owner account the role's App is installed on, since an owner other than the one the issue's repository routes to whose lease GitHub definitively refuses (its installation suspended, granted none of the role's permissions, or the permissions refused) gets none, while a refusal of that owner's lease fails the whole bundle (`mintBundle` and `leaveOutReason`, `internal/appauth/credential.go`), and two files of its own: `renames.txt`, the configured renames the project's pairs resolve to, which both wrappers route a moved repository by and read from there and from nowhere else (`ghconfig.PairsFile`; the role Secret's `github-renames` key, projected like the gh files), and `prepush-repositories.txt`, the deployment's trusted list (below).

`prepush-repositories.txt` is `prepush_repositories` of the daemon's `legion.yaml`: the repositories a push from the pod runs the push step for, one URL a line (`ghconfig.PrepushRepositoriesFile`; the role Secret's `prepush-repositories` key, projected like the gh files).
With no key the list is empty, as `prepush_repositories: []` is, so no repository is trusted and no push runs the push step.
The loader refuses an entry that is no repository URL, at the daemon's boot and in `legion config check`, naming the key and the entry's index and never the entry: a github.com URL `leakguard.RepoFromURL` reads an owner and a name from, or another host's `<scheme>://<host>/<path>` of any scheme but `file` or `<host>:<path>`, with no space or control character.
It refuses the same way an entry that holds a credential, which would otherwise reach every role's Secret and gh bundle: a password after its user (`<user>:<password>@`), and any user of an `http` or `https` URL, which a token can stand in for; the user of an ssh URL or of git's `<user>@<host>:<path>`, GitHub's `git@`, stays.
A github.com URL a push names is trusted when the list holds the same owner and name, compared without case, in any spelling `leakguard.RepoFromURL` reads, and any other URL only when the list holds that exact URL (`prepushTrusted` and `prepushSameRepository`, `cmd/legion/prepush_list.go`).
Each launch writes the list into every role's Secret, even when the list is empty.
The credential refresh updates the Secret and delivers the list the same way as the other GitHub files.
Role-init binds the slot's GitHub directory read-only at `/var/run/legion/gh`.
A role cannot write, replace, or remove the list through that bind.
Files copied by the launcher can be owned by the user that the role maps.
In gVisor, the read-only bind does not by itself refuse that owner's `chmod`; it still refuses changes to the file's contents.
`legion` reads the list at that fixed path alone, `/var/run/legion/gh/prepush-repositories.txt`, which only a build moves, at link time (`-ldflags "-X main.prepushRepositoriesFile=<path>"`), and no environment variable, configuration home, git setting or remote name names it (`ghconfig.ReadPrepushRepositories`); a missing or empty file trusts no repository.
A pod made before the key existed projects no list, so it trusts no repository until its next pod, and that is no drift: the gh projection's reading reads no such item (`ghProjectionOf`), so the release that brings the list replaces no pod.
The pod's projection of the key is not optional: a Secret volume takes `optional` for the whole volume alone, never for one item, and a whole optional volume would hide a missing `hosts.yml` as well.
So a daemon downgraded past the release that brought the list, which rewrites a role's Secret whole and without the key, leaves the kubelet failing every refresh of the gh volume of each pod that projects it, `hosts.yml` included, and those pods' tokens go stale: a downgrade past that release must replace the pods it made.
`github-renames` has the same shape for a downgrade past the release that brought the renames.
A launch with no owner directory, the controller's of a project with no GitHub owner, has an empty gh directory and so no list.

The `gh` first on a role's PATH is `/opt/legion/bin/gh`, which runs `legion gh`:
it reads the real gh's own help to route every repository the command targets to one credential directory (see docs/deployment.md, "What a pane's gh, git and jj are"): the owner's, or the directory of the owner a configured rename moved a repository to, each repository routed on its own, and the issue owner's when no repository is named.
It runs the real gh through a private Unix-socket relay with that directory's token, linked into the temporary `GH_CONFIG_DIR`, and sets `LEGION_GH_ROUTED_DIR` for Legion's own child readers.
The relay revalidates eligible REST reads from the shared issue-volume cache and refuses no call for the number of calls its session has made ([No limit on a session's GitHub REST calls](../deployment.md#no-limit-on-a-sessions-github-rest-calls)).
A command it cannot read for certain, one whose repositories route to two directories (two owners' repositories, or a repository a pair moved beside another of the owner it moved from), one naming an owner the bundle holds no directory for, and one naming a repository a pair moved to an owner the bundle holds no directory for is refused with exit 2 and sends nothing.
A read `legion gh` reads for certain that names only owners the bundle holds no directory for, names no repository a configured rename moves, and has no `github.com` remote of the working directory read for it runs with `GH_CONFIG_DIR`'s token instead (docs/deployment.md, "What a pane's gh, git and jj are", says which calls are such reads).
In a checkout whose one gh-resolved line is `remote.origin.gh-resolved base`, on an `origin` whose one fetch URL gh keeps as a `github.com` URL that is not ssh, a command of the groups gh resolves through that marker (`repo set-default` only with `--view` or `--unset`) counts origin's repository alone (docs/deployment.md, "What a pane's gh, git and jj are").
`git` reads the same files through `!legion git-credential` (`workspace.GitHubCredentialHelper`) with `credential.useHttpPath` on, so the helper answers from the `hosts.yml` of the owner of the repository in the path git asks about — of the owner that repository moved to where a pair names it — and from nothing else, but for a repository of an owner the bundle holds no directory for.
The helper reads such a repository from GitHub once (`GET /repos/<owner>/<name>` through `/usr/bin/curl`, within 10 s), with the token of the directory `GH_CONFIG_DIR` names where that is a directory of the bundle, and answers a fork with the token it would answer for the fork's `parent`, or else for its `source`, where the bundle holds that owner's directory, and every other repository of such an owner with nothing.
That is how a role pushes a commit to the branch of an outside contributor's pull request from a fork in a personal account: the helper answers the token of the repository the fork was made from, which is usually the base of its pull requests, and GitHub decides which branch of the fork that token may update.
The issue clone names it as its `credential.helper`: `workspace-init provision` is passed it as `--credential-helper '!legion git-credential'`.
The launcher keeps the container's numbered Git configuration (`GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>` and `GIT_CONFIG_VALUE_<n>`) and appends the nine settings Legion supplies to every role.
These select the GitHub helper with the repository path, pin `core.fsmonitor` and `core.hooksPath`, and bound pack memory.
The operator can supply an `include.path` pair for Git routing without changing the repository's stored origin.
The same includes reach the task-branch fetch when a role's shim creates its working copy.
When curl reports that git could not connect to a host, or could not resolve its name, and such an include sends a URL to that host, Legion runs that `git fetch`, `git clone` or `git ls-remote`, or `jj git fetch` or `jj git clone`, once more at once and within the command's own time limit, without the `include.path` pairs whose files rewrite a URL to that host (`git config --show-origin` names them), so it reads the original URL, GitHub, with the same credential helpers (`execRunner.Run`, and `workspace.RunPastUnreachedRoutes` for `legion working-copy`).
Other includes stay, and the pod's network egress rules still decide whether that run connects; this covers the issue clone too, whose init container names no includes of its own.
The fetch's retries then wait only on a failure of that direct attempt.
For pushes, the worker's Git wrapper omits the container's includes so the pre-push checks see the original destination.
This preserves both a repository's own push rewrites and an explicit `remote.<name>.pushurl`.
`legion gh` still ignores that include: it uses the GitHub remote to select an owner and starts its own Git with restricted configuration.
Ordinary Git and jj commands use Git's maintenance defaults unless Git configuration overrides them.
The published names remain reserved from operator configuration and launch specs even though the reviewer no longer receives them.
These include `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_NOSYSTEM`, and `GIT_CONFIG_KEY_<n>` / `GIT_CONFIG_VALUE_<n>` for indices 9 through 12 (`runtimeOwned`, `manifest.go`).

The pack settings bound the pack data one git maps, 32 MiB at a time and 256 MiB at most; the last two bound the `pack-objects` a push runs, which the first two do not.
git's defaults map 1 GiB windows up to 32 TiB, and gVisor counts every window a process has touched whole as the pod's memory: with the defaults, a `git log`, `git status`, push or fetch on one pack of 5.94 GB or 12.3 GB reached 5.2 GiB to 8.8 GB, and pods were killed at their 8 GiB limit.
Provisioning and the reviewer's fill of its recorded commits keep the container's pairs, but do not depend on them for pack limits: they carry the four limits as `-c` arguments because they do not read the worker image's Git system configuration.
Every Kubernetes issue clone and every host clone of the tmux runtime takes them in its `.git/config`, where they only bound git's pack windows.
A role's own `-c` still overrides one of them for its command, and the entries win over a deployment image's own `/etc/gitconfig`.
A role that runs when the release lands keeps its five pairs until its next generation: the entries travel in the role's start command, and a role the daemon adopts again is not relaunched for a change of them.
The issue's roles share the clone and each can write its `.git/config` and hooks, so `core.fsmonitor` and `core.hooksPath` keep a role's `git status` or `git commit` from running an fsmonitor program or a hook another role planted, with the credentials of the role that runs git.
Of the settings that run a program, the entries pin those two and no others, and they do not make the roles of one issue a boundary against each other.
Every role can write the whole issue volume, and the roles share the pod's network namespace, so code one role plants runs in a sibling, with the sibling's credentials, through any of these:

- files in the shared checkout, such as a test the tester runs or a build script the implementer runs;

- the clone's other git settings that run a program or route a request:
  a filter driver (`filter.<name>.clean` with `.git/info/attributes`), `diff.external`, a `textconv`, `core.pager`, `gpg.program`, an `ext::` transport, and `http.proxy`, which sends the sibling's GitHub token through a proxy the planting role runs, with no program of its own run in the sibling at all;

- the clone's `.jj/repo/config.toml`, which a sibling's jj moves into its own config home and obeys (`ui.pager`, an alias);

- the workspace's `.omp/` directory, whose extensions a sibling's Oh My Pi loads when it starts;

- an agent's installed plugins: an installing launch loads the plugin pair from `/legion/scratch/state/<agent>/legion-plugins/g<generation>` on the issue volume, which every role of the issue can write;

- the caches every role shares on the issue volume, which `go run`, `uvx` and `bunx` run code from:
  `GOMODCACHE` and `GOCACHE` (`/legion/go`), uv's cache and Pythons (`/legion/uv`), bun's install cache, and `XDG_CACHE_HOME` and `XDG_DATA_HOME` (`/legion/scratch`);

- the one temporary directory every role's agent is told, `TMPDIR=/legion/scratch/tmp` (below):
  a script, an archive or a patch a role writes there to run or read a moment later is a file every sibling can replace first, and a tool that names a file in it by a fixed name reads whatever is there;

- the session transcripts: under `postgres` they are rows, and the database's URL is in the providers mount the container holds for the pod rather than for a role, so every role of the issue reaches them there.
  Under `cloudsql-iam` each generation's connection is private to its role (the socket is in that role's private directory), but every role signs in as the pod's one IAM login, whose rights reach every session row, so any role that opens a connection of its own reads and writes a sibling's transcript as well ([Session store](session-store.md#session-store)).
  With `impersonate_service_account`, that login is the service account's.
  The pod's identity can impersonate that account, so every role can sign in as it, and can use every other role that the account holds ([Selecting the store](selecting-the-store.md#selecting-the-store)).
  With `writer_audience`, the proxy impersonates the account with the session writer token, and no role reads that token: it is under `/var/run/legion/roles`, which role-init covers in each role's namespaces.
  The socket admits only the launcher and the generation's Oh My Pi process, so no other process of a role opens a connection of its own ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
  Two routes stay open, and each reaches the database through Oh My Pi, the admitted process.
  The first is code inside Oh My Pi: code that a tool call writes into `.omp/tools` or into an installed plugin, which Oh My Pi loads at its next start (the `.omp/` directory and the installed plugins above).
  The second is Oh My Pi's RPC stdin: a child of Oh My Pi can open `/proc/<omp pid>/fd/0`, the pipe the shim writes Oh My Pi's RPC frames to (`spawnOnce`, `internal/shim/shim.go`), and write RPC commands there, which Oh My Pi then acts on.
  Also, `writer_audience` alone does not stop a tool call from getting the pod's own credentials from the metadata server, or from the pod-local metadata endpoint in a microVM pod.
  Those credentials impersonate the account until the deployment removes the account's grant to the pod's own principal ([Selecting the store](selecting-the-store.md#selecting-the-store)).

The issue's roles trust one another's writes to the volume as they did when each ran in a container of its own.
The namespaces keep a role's tokens and private files out of a sibling's own reads, and no further.
One credential is the pod's and not a role's: the exchange token of `runtime.kubernetes.agent_secrets.exchange_audience` ([Operator configuration](operator-configuration.md#operator-configuration)), which every role of the pod reads at the same path, and every role's session is registered for that one pod.
Each role's session is registered bound to that role's own key: the thumbprint of the key the role's shim names at its hello, which the daemon sends with every write of the registration.
The broker refuses a trade for a session proved with any other key, so a sibling role that holds the pod's exchange token and its own key is refused another role's session.
Set `exchange_audience` only as [Operator configuration](operator-configuration.md#operator-configuration) says under that key: once your daemon, its worker image and its broker run a release that holds plan E's t-e-53, t-e-39 and t-e-41, as this release does, and once the broker's `BROKER_POD_REGISTRARS` lists the daemon as a registrar of its pods.
The worker image's Oh My Pi must also take `--session-id`, as the Oh My Pi that this release's `.omp-pin` names does.
The daemon already holds each session id to the claim of its project that first recorded it (t-e-54) and registers no session another of its claims holds.
That closes a direct mint only: the roles of one issue are no boundary against code a sibling plants in another role's process, which then runs with that role's key as it runs with that role's tokens ([Trust model](trust-model-the-provisioning-token.md#trust-model-the-provisioning-token) lists what a plant reaches).
Through the helper, every git a role runs uses the role's own token for an owner its gh bundle holds.
That token reaches the repositories the owner's installation holds;
git in the issue clone asks the same helper it asked before, and every other host is left to the configuration files.
The `legion` in the helper resolves on the PATH of whichever process runs git.
`GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` are set to the empty string, which gh ignores, so no value the image or an operator's rc file leaves in the environment outranks the files.
No container is told `LEGION_GIT_PATH` or `LEGION_JJ_PATH` (for the credential helper and the grant file, see the table above), and nothing is installed under the issue's volume for a pod to run:
a pod's `git` and `jj` are the image's, resolved on its PATH.
The daemon renders the gh keys when it writes each slot's Secret at the pod's start and logs `sandbox runtime: github credential written` with the sandbox, role, App, `expiresAt` and directories.
A launch into a kept pod logs `sandbox runtime: a launch wrote its slot's github credential` when it changes the slot's `hosts.yml` or the repository renames.
Each minute the refresher renders each live slot's bundle for the pod's repository, or for the controller's recorded `github-default` owner.
It uses a valid launch record unless the stored claim is newer.
Otherwise it uses the claim's stored role, or the slot's own name if no stored claim holds it.
It skips a slot whose role has no GitHub App and a slot with a start in flight.
It updates the directories whose `hosts.yml` changed and logs `sandbox runtime: github credential refreshed`.
In a pod with the shared projection, the launcher writes only the refreshed GitHub files.
A warm pod has no credential projection:
when the Secrets change after adoption, the daemon sends the full adoption again and the launcher rewrites the launcher tokens as well as the GitHub files.
Pods with the earlier per-slot Secret mounts receive updated GitHub files from the kubelet.
The `appauth` lease re-mints 20 minutes before its token expires, so a new token lands at least 15 minutes before the old one lapses, and GitHub keeps the old token valid until its own expiry.
`gh config set`, `gh alias set` and `gh auth login` cannot write the read-only directory, and `gh auth status` reports the account as `x-access-token`.
A `task` subagent inherits its agent's environment, so its `gh` acts as the same App.

Every role is told where to put what it writes without being told where, and every one of those values names a path on the issue's volume.
Four of them are the issue's, one directory each that every role of it is told the same, under the issue's scratch `/legion/scratch` (`scratchRoot`, `manifest.go`):
`TMPDIR=/legion/scratch/tmp`, `XDG_CACHE_HOME=/legion/scratch/cache`, `XDG_DATA_HOME=/legion/scratch/data` and `BUN_INSTALL_CACHE_DIR=/legion/scratch/bun/install/cache` (`roleEnvironment`, `manifest.go`).
A directory per role is what those four replace:
the issue's roles already share the pod, the pod's disk whole, the one workspace they all work in, uv's Pythons and cache and the two Go caches, and each can read and write what the others write, so a cache per role bought an isolation the pod does not have and cost a copy of every cache per role.
`XDG_STATE_HOME=/legion/scratch/state/<agent>` is the one directory of the scratch named for an agent (the state home above), and a sibling can write it too.
The two Go caches are the issue's as they already were, one pair every role of the issue is told:
`GOCACHE=/legion/go/build` and `GOMODCACHE=/legion/go/mod` (`goBuildCache` and `goModCache`, `manifest.go`), beside the workspaces rather than under the scratch, on the same volume beside uv's cache.
Both are empty on a new disk, which every fresh pod gets unless its volume is kept ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), and the module cache fills from the image rather than from `proxy.golang.org`:
`/opt/go/go.env` names the image's own copy of this repository's modules first in `GOPROXY` ([Worker image](worker-image.md#worker-image)).
Both hold content addressed by its hash, and the roles of one issue may fill them at once:
of the build cache `go help cache` says "The cache is safe for concurrent invocations of the go command", and what reaches the module cache is a module zip or `go.mod` the go command has verified against a known hash (`go help module-auth`) into a directory it then makes read-only, which only `go build -modcacherw` leaves writable.
A pair is 751 MiB of build cache and 375 MiB of module cache for this repository, so roles with a pair each would hold a redundant copy for each role but one, five for Legion's six roles, about 5.5 GiB of a 50 GiB volume spent on nothing.
It was proven live in an issue pod: two `go build ./...` at once against one empty shared pair both exited 0 in 227 s, filling 751 MiB of build cache and 375 MiB of module cache
— two concurrent builds of one module leave one build's worth of content in the shared pair, which is why sharing is both safe and cheap
— and the cache that race left rebuilt and tested clean.
What those figures measure is one build:
a cold `cd packages/daemon && go build ./...` into an empty pair
— `packages/daemon` alone, one of the two modules `go.work` names, with nothing of `packages/envoy` built and no test run.
A second, separate run of it measured 752 MiB and 375 MiB in 114 s, exit 0.
A role that runs tests leaves more: after `go test -count=1 ./...` over that same one module the pair holds 1.3 GiB of build cache and 931 MiB of module cache, measured in this issue's own container, and that after-tests pair is the one the sizing above does its arithmetic with, because roles run tests.
Bun's install cache is one of the four the issue's roles share, and sharing it is what bun's own behaviour asks for:
bun hardlinks out of its install cache into whatever it installs for, and the issue's roles share one checkout (`workspace.Location`, `packages/daemon/internal/workspace/provision.go`, names the repository and the issue, never a role), so a file edited in place inside `node_modules` is already in the packages every role runs from, whatever we do about caches;
what a cache per role confined was afterwards
— only that role's later installs would put the changed copy back (LEGION-198, where bun's hardlinking was first met).
The state home is the one that stays the agent's, whatever role its step is on, and for a mechanism rather than caution:
Oh My Pi names its browser broker's lock from the state root, the name is an abstract unix socket, and an abstract socket name is one name across every process that shares a network namespace, which every role of a pod does, so one state home would block every agent's browser broker but the first (above).

Sharing the cache home gives the issue's roles one Playwright browser registry, since playwright-core resolves it to `$XDG_CACHE_HOME/ms-playwright`, and `Registry.install()` takes an exclusive lock on that directory with about ten minutes of back-off, so a second role installing at the same time waits rather than races.
Two things follow and are worth knowing before meeting them:
an install still waiting when the back-off is spent fails with a lock error, and `playwright install --force`, which removes a current installation before writing the new one, can remove a browser tree another role of the issue is running from.

The `chromium` launcher uses `/legion/scratch/cache/ms-playwright/legion-chrome-for-testing/<version>-<sha256>` for its verified Chrome for Testing install.
The volume trimmer's `ms-playwright` exception keeps it (`playwrightRegistryDir`, `packages/daemon/internal/launcher/volumepaths.go`).
Playwright 1.64.1's `isBrowserDirectory` recognizes only its browser-name prefixes, none of which match `legion-chrome-for-testing`, so its normal registry cleanup does not delete this child.
The launcher uses this fixed pod path even when a command overrides `XDG_CACHE_HOME`, so roles reuse the same install.
Outside a pod with writable `/legion/scratch`, it uses `${XDG_CACHE_HOME:-$HOME/.cache}/ms-playwright/legion-chrome-for-testing`.
Concurrent first calls take a `flock` on the cache directory, then recheck for the install.
The installer stages the archive under that directory, checks the pinned SHA-256, unpacks without `WidevineCdm`, removes the archive, and renames the complete tree into place.
Each installer first removes every `.install.*` staging directory there: every installer holds the lock while any of its processes lives, so such a directory is a killed installer's, and the trimmer, which protects this cache, would never remove it.
An installer killed after its rename leaves at most an empty staging directory, since the launcher then runs that install without calling the installer again.
The launcher unlinks the installer's log as soon as it opens it, so a launcher killed mid-install leaves no file in the cache; a failed installation prints that log on stderr.
The installer's download has a 15-second connection timeout and a 300-second request timeout, with one retry; waiting for the lock is bounded at 600 seconds.
The installer runs under `setsid`: if a browser client kills a first launch after its own timeout, the verified installation can finish for the next launch.
The launcher reports download, checksum or extraction failures on stderr and starts no browser on a failed installation.

Sharing `BUN_INSTALL_CACHE_DIR` gives them one bun install cache, which no lock of bun's own guards:
filling a cold entry of it from several roles at once races.
Six concurrent `bun add --backend=copyfile --exact chalk@5.3.0 lodash@4.17.21` into six separate directories against one empty cache left one exit 0 and five exit 1 with `ENOENT: failed copying files from cache to destination`, measured twice in this issue's own container on bun 1.3.14, where the same six against the cache they had just filled all exited 0
— the race is the cold fill of an entry, not the install out of it, and `--backend=copyfile` governs only how files leave the cache.
The install Legion renders for an installing launch takes `/usr/bin/flock` on the cache directory, after a `mkdir -p` of it so the lock's inode exists before anything fills the cache, and retries the install once (`installBlock`, `packages/daemon/internal/runtime/sandbox/plugins.go`), so a plugin-version bump, which makes the pair cold for every role of a kept pod at once, does not fail their launches.
That wait is bounded (`installLockWait`), since `flock` otherwise waits forever and one stalled install would be charged to every role of the pod:
the bound is a third of the registration deadline that configuration gives
— `worker_boot_timeout_seconds` times `worker_boot_registration_deadline_intervals`, so 120 seconds at the defaults
— floored at one second, since a wait that rounded down to zero would render `-w 0`, which is `-n`: no wait at all, and the cold-fill race back.
A proportion rather than a fixed number because it has to hold at whatever the operator sets:
the script runs the install twice, so two waits take two thirds of the deadline and the remaining third is left for the install and the agent's start, where a constant sized for the defaults would be two waits of 240 seconds against the 180 second deadline of a halved boot timeout and could never fire before the deadline retired the role.
That remainder holds at every configuration but the smallest, where the floor takes over:
under a three-second deadline two floored waits of a second consume it, deliberately, since being serialised and then retired is no worse than racing
— an unserialised cold fill fails the launch anyway.
Above that floor the bound is also long enough for the last of Legion's six roles to queue behind five serialised installs of the pair, 24 seconds each at the defaults
— the half of the bound a smaller divisor would break, which `TestTheInstallLockWaitIsABoundInProportionToTheRegistrationDeadline` holds against the installs rather than against the derivation.
A wait that times out exits 1, so it takes the retry and then the script's named failure
— that one bump's launch fails the way it did before the lock existed, rather than hanging.
`flock` is advisory and per-inode, which holds exactly where this needs it
— every role of one pod shares a kernel and that inode on the issue's volume — and nowhere wider, so two pods would not be covered.
Two agents of one issue running `bun install` at once against a cold shared cache can fail the same way, nothing Legion renders wraps those, and the failure is a failed install with a clear error rather than a corrupted one
— bun stops, it does not half-write the workspace — so a second run succeeds against the cache the first filled.
That is why an agent's own install is a documented consequence and the install Legion renders was a blocker: nothing is there to retry that one.

`XDG_CONFIG_HOME` is the one XDG home not on the volume:
every role is told `/home/legion/.config`, where its namespace binds its own config home, the copy on `role-homes` of the pod's shared in-memory one that holds the jj configuration `workspace-init` writes (above), and `workspace-init` keeps every value it had.
The other paths are all under the issue volume's own whole-volume mount at `/legion`:
the scratch adds no volume and no mount, and no directory of it is a `sub_path` mount of its own.
The roles of an issue share one scratch, the state homes under its `state` directory the only part of it named for an agent, and the role's shim makes six directories
— the four the issue's roles share, plus the shared Go pair
— before Oh My Pi starts (`podsafety.EnsureScratch`), since a role told a temporary directory nothing created cannot run;
`podsafety.EnsureStateHome` makes Oh My Pi's profile directory under the state home.
A program that the launcher starts itself has no shim, so there the role makes the same six directories, and the links to the image's `gh` extensions, by a command (`podsafety.VolumeCommand`), before any other command of the role runs.
A review role's role-init, the reviewer's or that of each role of type `review` that the issue's plan defines, makes none of them: its fill of the launch commits makes its own Git directory under the role's own `/tmp`, never under `TMPDIR`, so a review role that is the first role a new issue pod starts needs no scratch before its shim starts (`roleWorkspace`, `internal/launcher/roleinit_linux.go`).
The volume's directories carry the set-group-ID bit, which the kubelet sets with the pod's `fsGroup`, and Linux gives that bit to every directory made under one:
so `podsafety.EnsureScratch` clears it on `TMPDIR`, one it makes and one it finds on a retained volume, and a directory a role's tool makes `0700` in its temporary directory is exactly `0700`.
It changes nothing else: not `TMPDIR`'s access bits, owner or group, not its parent, and not the other directories of the scratch.
What puts them off the container's own filesystem is the ephemeral-storage bound:
on GKE Autopilot an issue pod is admitted with at most 10Gi for all of its roles together (Warden caps a pod's main containers' summed ephemeral-storage requests at 10Gi and clamps each container's limit to its request;
[Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)), while ordinary work measurably needs more:
this repository's Go build cache 751 MiB and its Go module cache 375 MiB (the measurement above), a Playwright Chromium about 400 MB, a Postgres with a data directory about 300 MB, and a cold bun install cache 1.4 GB.
A pod past its ephemeral-storage limit is evicted whole by the kubelet, and every role of an issue runs in its one container, so one role's overrun takes every role of that issue down with it
— which is what those caches did on GKE Autopilot.
The disk is the pod's alone and dies with it, so what a pod downloads and builds serves that pod's roles and no later one, except on a kept volume, where it serves each later pod of the issue ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The role's `$HOME` is an overlay of the image's own content (`~/.omp`, its profile's plugins, natives and agent directory), which every pod must keep reading, with the role's writes on a layer of its own: outside a microVM pod that layer is on this disk, under `/legion/.role-homes/<pod UID>/<role>`, so a recipe that writes somewhere else under the home directory counts against the issue volume and not against the pod's ephemeral-storage limit, and a later pod on a kept volume starts on a layer of its own; in a microVM pod those writes are on a 256 MiB memory filesystem that counts against the pod's memory.
Bazel's server is a JVM, which reads no `TMPDIR`, and Bazel's client unsets `JAVA_TOOL_OPTIONS` before it starts the server, so the image's system rc, `/etc/bazel.bazelrc` (`packages/daemon/docker/bazel.bazelrc`), which every Bazel command reads unless told `--nosystem_rc`, sets `startup --host_jvm_args=-Djava.io.tmpdir=/legion/scratch/tmp`: the server's temporary files go to the issue's `TMPDIR` and not to the role's `/tmp`.

A role the runtime launches on Claude Code is told `XDG_RUNTIME_DIR=/var/run/legion/state/claude-run`, the base its plugin binds the live view's mod socket in, and the start wrapper makes that directory `0700` before the agent starts.
The directory is the role's own state directory under the fixed root, which `role-init` binds per role from the pod's memory volume, so it is off the issue volume: that volume's 9p reports two links for every socket, and Claude Code binds a mod socket and holds to one link, so a socket there leaves the role without its live view and `btw` (`packages/claude-envoy/ARCHITECTURE.md`).
The name is the runtime's own, so an operator's `runtime.kubernetes.pod.env` cannot move the socket back onto the issue volume.

Every role is told `UV_PYTHON_INSTALL_DIR=/legion/uv/python/<issue>` (the issue key as a DNS label), `UV_CACHE_DIR=/legion/uv/cache` and `UV_LINK_MODE=copy`.
uv keeps the Pythons it installs and its cache on the pod's own disk beside the workspace, so a project's `.venv`, which links to its interpreter there, runs as it is for every role of the pod that made it;
a later pod of the issue installs its own, unless the volume is kept.
The disk is that pod's alone, so no other issue's pod ever installs into either directory, at the cost of one download per issue.
uv copies each package from the cache into a `.venv`:
with the cache and the `.venv` on one filesystem it would otherwise hardlink them, and an edit made in place inside the `.venv` would change the cache and every later install from it.
So each `.venv` is a full copy of its packages on the pod's disk, beside the cache, and a deployment sizes `issue_volume` for the clone, the workspace, the issue's Python and one copy of its packages, and for the workspace's CodeGraph index (`.codegraph/`, 185 MB for this repository).
`uv cache clean` and `uv cache prune` remove cache entries under a lock that stops at the pod;
the disk is the pod's own, or a kept volume that one pod mounts at a time, and no other pod uses uv on it, so either may run whenever the issue's roles are idle.

Each role's shim is started with `--warm-codegraph`:
once its Oh My Pi has written its first frame
— its extensions loaded, its RPC loop serving
— the shim builds the workspace's CodeGraph index in the background (`codegraph init`, or `codegraph index` to repair one an earlier build left partial or one another CLI version built, as `codegraph status --json` decides from `index.state` and from `index.builtWithVersion` against the CLI's own `version`).
Nothing waits on it: not the launch, not the role's registration, not a prompt.

A role that the launcher runs itself has no shim.
The start of each such role but the project controller carries `LEGION_WARM_CODEGRAPH=1`:
once the agent's conversation is open, the launcher runs the same warm-up as a command of the role beside the agent (`legion worker-shim host warm-codegraph-pod-run <workspace>`).
The agent's environment has `LEGION_AGENT_RUN`, a name of this run of the agent with that process of the launcher in it (`<process of the launcher>/<role>/<generation>`), which goes into the record of each build that ends with the agent: that one, and those of the working copies of its tasks.
What follows about the shim's warm-up holds for that command too, but for how a stop ends it, which "A stop of a role that the launcher runs" below says.

The role shims of an issue, one for each of its roles, share one workspace, so the warm-up holds a lease at `.codegraph/legion-warm.lock` for its run
— an exclusive create whose holder refreshes its mtime every 10 s, taken over once it is 60 s stale, the takeover itself under a second exclusive create beside it so two shims that both read one stale lease never both build
— and a shim that finds the lease held leaves the build to its holder.
A warm-up first looks at a held lease each second until the holder refreshes it, which shows that the holder lives, or until the lease is free or stale:
so the warm-up after a killed build waits for at most 60 s and then builds, and does not leave the workspace to a holder that is gone.
When a build finishes, the shim's warm-up logs one line in the `roles` container's log, prefixed `<role>: `, `codegraph warm-up for <workspace> built the index: codegraph init took
<duration>, done <duration> after launch` — the build's own duration and the time since the role's launch (`codegraph index` in place of `init` for a repair).
A stop mid-build — role-init's one SIGTERM to every process of the role, then its `kill(-1)` as a gVisor role's PID 1, or its SIGKILL to each process left in a microVM pod —
ends Oh My Pi and the `codegraph` build together, the build in its own process group included, and the shim, which also ends the warm-up, exits only once the warm-up has released its lease:
it waits for that release at least 3 s and at most what the pod's `terminationGracePeriodSeconds` (`worker_stop_timeout_seconds`, which the launcher passes the shim as `--stop-grace`) leaves once the agent's 5 s grace and the 1 s stdout drain are spent (4 s with the default 10 s).
The whole stop fits inside the grace from 9 s up, so the daemon refuses a smaller `worker_stop_timeout_seconds` under `runtime: kubernetes` at configuration load (`legion config check` says so, quoting the key and the floor).
A relaunch runs the warm-up again, and `status` on the index that stop left on the pod's disk answers complete, so nothing runs, or reports it partial, which `codegraph index` repairs.
The release of an issue's role is the one stop that gives less: the daemon gives it at most 3 s, so that what the role started stops writing soon, and the pod and the issue's other roles run on.
When that stop ends the shim before the warm-up releases its lease, the next warm-up takes the lease over once it is 60 s stale.
A lease that is a symbolic link to nothing, or a directory with a file in it, is never taken over: no warm-up of that workspace builds the index until someone removes the lease.
Only a process that can write to the workspace can make such a lease.
A stop of a role that the launcher runs gives the build no grace: the launcher sends SIGKILL to the warm-up and its build with everything else of that agent.
Once no process of that agent is left, and before it answers the stop, the launcher removes what the build of the workspace left: the record that says `running`, the lease and the build's own locks.
A lock is the build's own when it names the process that the record names and was written after the build began.
The lease of such a warm-up names the run of the agent, so the launcher removes it also after a stop that came before the record, during `codegraph status`.
So the next warm-up begins at once and builds the index again: with `codegraph init` where the stop came before CodeGraph had made the index, and with `codegraph index` otherwise.
The stop is no failed build, also when the pod itself is stopped in order.
The launcher leaves the record and the locks where the record names no build of that run of the agent, and it leaves a lease that names another run or none.
A build that dies with its container or its pod leaves the lease, the record and the locks behind, and so does the build of a task's working copy at a stop.
The next warm-up waits for the lease as above and removes the locks that nobody holds, also when it then builds nothing.
CodeGraph has three locks in `.codegraph/`, each with the process ID of its holder: `codegraph.lock` and, for `codegraph index`, `rebuild.pid` and `writer.pid`.
Another process soon has the ID of a dead build, since each role of a gVisor pod and each warm-up beside an agent has process IDs of its own that start at 1; CodeGraph then takes that build for a live one and refuses the next one with exit 1.
So each warm-up in a pod that has the lease first removes every lock that nobody holds, as below.
A lock that a running CodeGraph holds stays where the warm-up sees that process, whatever the age of the lease, and the warm-up builds nothing while the process that `codegraph.lock` names holds it.
A warm-up beside an agent does not see a CodeGraph that the agent or another role runs itself in a gVisor pod, and can remove its lock.
When its own build ends in any way, the warm-up removes that build's locks, since `codegraph index` leaves `rebuild.pid` and `writer.pid` at a non-zero exit (CodeGraph 1.6.4).
A relaunch in a new pod finds no index and builds one, as the issue's first pod did, except on [a kept volume](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod), where it finds the index that the earlier pod left.
An index that another CLI version built on a kept volume is rebuilt once, by the first warm-up that finds a version in its `index.builtWithVersion` other than the CLI's own `version`, and by no later one; an index with no version there, which a build that indexed no file leaves, counts as current.

Each build runs in a process group of its own, with CodeGraph's parse pool at one worker (`CODEGRAPH_PARSE_WORKERS=1`), and the warm-up reads that group every 250 ms as the launcher's memory guard reads a process:
above 3,328 MiB it sends the group SIGKILL and logs `codegraph <subcommand> for <workspace> ended at its memory cap: its process group read <size> MiB, over the cap of 3328 MiB`.
The cap was measured in a Job of an issue pod's shape (2 CPUs, 8Gi, gVisor, the worker image's CodeGraph 1.6.4): `codegraph init` of cybermonklabs/legion, 12,651 indexed files, peaked at 2,792 MiB and of a second repository of 5,412 indexed files at 2,264 MiB, each at one parse worker.
The cap is the larger plus a quarter, rounded up to a multiple of 256 MiB, unless that is above the guard's 85% mark less the median of the guard's hourly `reading_high` in INFRA's issue pods over the last day; then it is the largest multiple of 256 MiB under that bound.
With the median at 3,616 MiB over the 24 hours to 2026-11-27T08:17Z, the bound is 3,347 MiB, so the cap is 3,328 MiB.
At that 85% mark, a pod whose six roles hold their median stays under the mark with a build at the cap.
At an issue pod's default of 75%, the same median gives a bound of 2,528 MiB, below the cap and the larger peak.
A warm-up near its peak beside six roles at their median can therefore take the pod over the mark.
The cap stays at 3,328 MiB, since the cap rule at 75% would give 2,304 MiB and end every build of cybermonklabs/legion.
At a ranked decision at or above the mark, the largest warm-up set holding the floor precedes ranked commands.
At or above the urgent share, eligible processes end beside the batch.
A warm-up set adds no reason to act during the wait after a kill.
The give-up can end a grown agent while another warm-up set stands ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)).
The warm-up records a build the guard ended as `killed`, ended by a signal, and that record holds every later warm-up of the workspace under the same CodeGraph and cap, so the workspace has no warm-up index until one of the two changes or the workspace is made again.

Each build, and every other process of the pod, runs with `CODEGRAPH_NO_WAL_DEFER=1`, which the worker image sets and the warm-up's minimal environment carries: CodeGraph then keeps SQLite's own checkpoint interval during `sync` and an `index` over an existing index.
Without it, a `sync` of 500 changed files of cybermonklabs/legion grew `.codegraph/codegraph.db-wal` to 1,190 MiB on CodeGraph 1.6.4 and past 1 GiB in 9 s on 1.5.0; with it, to 165 MiB, in 254 s against 137 s.

Beside the lease, the warm-up keeps the record of its last build at `.codegraph/legion-warm.build`, one JSON line: the subcommand, its start, how it ended, the CodeGraph version (read from `/opt/codegraph/package.json`) and the cap it ran under, the process ID of the build, and, for a role that the launcher runs, the name of the agent's run.
It is written, and synced, before the build starts and once more with the process ID when the build runs, and removed when the build exits 0, when a stop ended the build (by the warm-up at a stop of its shim, and by the launcher at a stop of an agent that it runs), when the build never started, and when a warm-up finds the index current.
A stop's SIGTERM can reach the build before the warm-up's own stop, so the warm-up waits up to 2 s for that stop before it reads a signal or a non-zero exit as the build's own end.
A build that died otherwise — at the cap, on a signal no stop of the role sent (the kernel's out-of-memory kill, the memory guard) or at the 30-minute timeout — holds every later warm-up of that workspace on that disk, each of which runs `status` alone and logs `codegraph warm-up for <workspace> skipped: its last build, codegraph <subcommand> started <instant>, ended "<outcome>", …`.
A build that exited non-zero holds only after a second such exit in a row: the record counts them, and the first allows one more build at the next warm-up, since an exit can be one that does not repeat, such as the `database is locked` below.
An exit while a lock of another CodeGraph that still holds it is there counts as none, since CodeGraph then refused to build.
A lock holds while the process that it names runs and started before the lock was written; a process that started later only has the number again.
The start comes from `/proc`, so a process that seems to have started up to 1 s after the write still counts as the holder.
A step of the wall clock deceives this check: after a step forward of more than 1 s plus the time from the start of a CodeGraph to its lock, that lock seems to be older than its holder, and a warm-up removes it while the CodeGraph runs.
A lock that names no process holds while it is younger than 5 s.
An exit beside a lock that nobody holds counts: otherwise a build that cannot succeed would run at every start.
A build whose record still says `running` died with its container or its pod, and counts as such an exit: one more build runs, and a second death in a row holds.
It counts as none where the record names another run under the launcher that runs now: that launcher ended the build of a task's working copy at a stop of the agent.
The record cannot tell such a stop from the death of a build of another role that still runs, so that build is made once more and does not count.
One of the very run that asks counts: its agent lives, so no stop ended the build, as when the memory guard ends the build of a task's working copy.
A warm-up that finds the index current removes the record, whoever built it.
A new workspace (`.jj/legion-created` after the recorded build's start), or another CodeGraph version or cap in the image, allows one new attempt; an agent's own `codegraph index` is never held by the record.
The cap, the parse-worker count and the record are the issue pod's: the daemon's warm-up of a tmux host's workspace keeps its build in the daemon's process group, lets CodeGraph pick its parse pool and keeps no record, since a host's workspace never gets a new disk.

The roles' CodeGraph queries (`impact`, `callers`, `affected`, `explore`) answer once `codegraph status --json` reports `index.state: "complete"`;
before that, or when an answer is empty, a role reads the source itself, as its prompt says.
Before each `codegraph` call, a role checks the lease of the working copy that it queries, with `find <directory>/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`, and while that prints the path it reads the source and makes no `codegraph` call: a `status` during a whole-repository `init` or `index` made that build fail with `database is locked` (measured on CodeGraph 1.6.4).
A role runs no `init`, `index`, `sync` or `unlock` itself: only the warm-up builds the index, under its lease, so the lease check sees every build.
CodeGraph's own lock is no help between roles of a gVisor pod: it knows its holder by a process ID, and there each role, and each warm-up that the launcher runs beside an agent, has process IDs of its own.
The warm-up has the same limit: it can remove the lock of a CodeGraph that runs in another role, and it can take a process of its own role for the holder of such a lock and build nothing at that start.
The lease keeps the warm-ups of all roles apart while its holder touches it, so this concerns only a CodeGraph that a role runs by itself against the rule above, and the build of a warm-up that itself stood still for more than 60 s.
The `codegraph` tool says the same to every session, a task subagent's included: the worker image's patch of `@bopstack/pi-codegraph` replaces each line of the tool, and of the CLI's advice that the tool passes on, that tells a session to build, sync or repair the index, keeps each fact of that advice, and keeps every action, and `packages/daemon/docker/omp-plugins/codegraph-text.test.ts`, which `//packages/daemon:codegraph_text_test` runs against the plugin and CLI installed from the image's lockfiles, holds each such line of the pinned CLI.
The init container never calls `codegraph`.

Every pod runs:

- with `runtimeClassName: gvisor`, except an issue pod whose sandbox is a microVM and the project controller's pod where `runtime.kubernetes.sandbox.type` is `microvm`, each of which runs under the RuntimeClass `runtime.kubernetes.sandbox.microvm.runtime_class` names, `microvm` by default ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms));

- with `serviceAccountName` set to the operator's `pod.service_account` (the namespace's default when it names none), or for the daemon-launched controller's pod to `pod.controller_service_account` where the operator names one, and `automountServiceAccountToken: false`;

- under Pod Security "restricted": non-root user 1000 on the pod, and on each container no privilege escalation, ALL capabilities dropped and the RuntimeDefault seccomp profile;

- on the cluster's general nodes, with the operator's `scheduling.node_selector` and `scheduling.tolerations` alone (and, for a microVM pod, an issue pod or the controller's, the `cloud.google.com/compute-class` selector and toleration of its ComputeClass), and nothing else of its placement that Legion itself sets:
  no affinity (GKE Autopilot adds its own to an annotated pod, below);

- `Guaranteed` at the default reservations:
  every container's cpu and memory request equal to its limit (the two quantities the kubelet's QoS class reads);
  `Burstable` when its `resources` key (`issue` or `controller`) sets a lower `cpu_request` or `memory_request`;
  and its ephemeral storage a request under a larger limit ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "The node-disk bound");

- annotated against autoscaler eviction:

  - `karpenter.sh/do-not-disrupt: "true"`, Karpenter's own, which GKE's cluster-autoscaler ignores;

  - the project controller's pod additionally carries `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, the upstream Cluster Autoscaler's own annotation, whatever its reservation, and an issue pod carries it only while its cpu request equals its cpu limit and its memory request equals its memory limit, which is the `Guaranteed` reservation (`podKind.asksExtendedRunTime`, `podkind.go`);
    GKE Autopilot honours it as a request for up to seven days of extended-duration protection from its own scale-down and node-upgrade eviction
    — not indefinitely, and not from node pressure or an OOM, a higher-priority Pod, Compute Engine maintenance or node repair, or an operator-initiated drain.
    An issue pod given a lower `cpu_request` or `memory_request` is `Burstable` and carries the annotation not at all:
    it asks GKE Autopilot for no extended run time, so Autopilot gives it no node of its own, and the pod shares a node and bursts ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "Guaranteed or Burstable").
    What such a pod gives up is the seven-day protection, since the cluster may end it to repack a node, and the work its roles did not push goes with that pod's disk unless the disk is a kept volume;
    what it keeps is its roles, because the daemon continues every role of a pod the cluster ended in that role's own session, with no death charged and no launch failure, however often the cluster ends it, except for the pod's own ends, an `Evicted` end with no `DisruptionTarget` condition and a node-pressure eviction whose kubelet message names a container of the pod using more memory, or more ephemeral storage, than it requested, which are not read as ends from outside the pod and are counted as a stop of each role's process ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), "What ended the pod", which also says what becomes of disk use in the pod's `emptyDir` volumes);

  - on GKE Autopilot this second annotation also adds a required node affinity (`cloud.google.com/extended-duration-pods`) and gives the pod a node of its own whenever possible, which usually costs each pod it creates (an issue's first launch, or a relaunch that replaces the pod) a fresh node and a cold image pull ([Image size and pull time](image-size-and-pull-time.md#image-size-and-pull-time));

  - a pod carrying it is refused outright under the `cloud.google.com/gke-spot` node selector or toleration (GKE offers no extended duration to a Spot Pod requested any other way, such as the `autopilot-spot` compute class);
    the boot probe ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)) carries only Karpenter's, so it does not catch a `gke-spot` scheduling config before every issue and controller launch is refused;

  - a repository cache's pod ([The repository cache](the-repository-cache.md#the-repository-cache)) carries Karpenter's and `cluster-autoscaler.kubernetes.io/safe-to-evict: "true"` in place of `"false"`, with its bucket on or off, so the cluster autoscaler can move it and remove its node:
    a Sandbox is no controller the cluster autoscaler knows, so without that annotation the autoscaler keeps every node a cache pod runs on (`no.scale.down.node.pod.not.backed.by.controller`);
    a move makes the pod again on the same volume, in the same zone, and a `/tar` stream the move cuts fails its fetch, and the daemon makes that issue pod again;

  - the image probe pod ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)) carries only the first:
    a dedicated node per boot would cost more than the eviction window buys a probe that is already short-lived and retried on failure.

The project controller's Sandbox under `controller: daemon`, `legion-<project>-controller`, is the same pod with a one-role list:
it carries `legion.dev/project` and `legion.dev/role=controller` and no tree or issue label, runs no init container and one launcher container, `controller`, carrying the controller's reservation, and owns a volume of its own the same way, `issue-legion-<project>-controller` ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
Where `runtime.kubernetes.sandbox.type` is `microvm` it runs in a microVM, placed and labelled as a microVM issue pod is ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms)).
Its launcher's command then adds `--microvm`, and, where the deployment sets `runtime.kubernetes.sandbox.microvm.metadata`, `--metadata-workload-pool <pool> --metadata-identity-provider <provider>` after it, all before `--stop-grace`, and its container mounts the projected token volume `workload-identity-token`, read-only, at `/var/run/legion/workload-identity` ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).

The image probe runs as a Sandbox of its own, `legion-probe-<project>-<digest12>`, with `shutdownPolicy: Delete`, its one container carrying the probe's own fixed reservation
— 500m and 1Gi, over a 5Gi disk bound and a 1Gi disk request (`probeReservation`, `internal/daemon/kubernetes.go`), none of an issue pod's, since `legion probe-image` starts one Oh My Pi at a time and runs no lane, and a probe sized as an issue pod could keep the daemon from booting on a full pool ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes), [Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)).

## Kept branches

A controller pushes copies of a pod's unpushed commits as `legion/<KEY>-kept-*` branches.
When a provision starts with no `refs/remotes/origin/legion/<KEY>-kept-*` ref in the clone, and neither GitHub's default branch nor a recorded default branch that GitHub still has is named `legion/<KEY>-kept-*`, its fetch and the clone's `remote.origin.fetch` include one more negative refspec, excluding `legion/<KEY>-kept-*`, after the ten that exclude `legion/<KEY>0*` through `legion/<KEY>9*`.
A clone that holds a `refs/remotes/origin/legion/<KEY>-kept-*` ref when a provision starts uses the list without the kept exclusion, as before it was added, in the provision's fetch and in its `remote.origin.fetch`: its kept refs follow GitHub, and `--prune` deletes one that GitHub deleted.
So does a clone whose default branch or recorded default branch is named `legion/<KEY>-kept-*`, since git would not fetch a default branch that the exclusion matches.
The next provision that starts with no kept ref in the clone and no such default writes the kept exclusion.
A new clone therefore fetches no kept branch unless a default branch is named like one; the git cache can fill such a recorded default into the clone before its first provision chooses a list.
A kept ref that a role writes into a clone with the kept exclusion, by a fetch by name, `jj git fetch --branch` or a push to a kept name, stays until the next provision: `git fetch --prune` and `jj git fetch` with that list neither move nor delete it, so until then the pod's work reads count the commits under it as pushed, even after GitHub deletes the branch.

## The gateway-class mark

Legion marks pods that qualify for the model gateway's high priority class with the pod-template label `legion.dev/gateway-class: high`, fenced by the decimal counter annotation `legion.dev/gateway-class-seq` (`labelGatewayClass`, `gatewayClassSeqAnnotation`, `internal/runtime/sandbox/names.go`).

**Which pods carry the label.**

- Each project's controller pod (`controller: daemon`) always carries `legion.dev/gateway-class: high`, under gVisor and in a microVM alike.

- Each issue pod carries `legion.dev/gateway-class: high` while this daemon's record of its issue resolves to P0, own or inherited (`record.Issue.StartsNow`, `internal/record/priority.go`): Dispatch's resolved priority where Dispatch sent one, else the issue's own priority.
  A present `resolved_priority: null` is no priority and is not high.
  When the issue no longer resolves to P0, the daemon removes the label so the pod carries no label of that key.
  An issue with no record of this daemon's project — such as an operator's spawn or a key another project records — carries no label of that key.

- No other pod of the daemon, such as a repository cache pod or the image probe pod, carries `legion.dev/gateway-class`.
  If one is labelled out of band, the daemon's boot removes the label and counter annotation in place.

**Pod template alone, updated in place.**
Both `legion.dev/gateway-class` and `legion.dev/gateway-class-seq` sit on `spec.podTemplate.metadata` alone (`podTemplate`, `manifest.go`), never on the Sandbox's own labels or annotations, its Secrets or any volume claim template.
Agent Sandbox copies pod-template labels and annotations onto the running pod in place and removes them when they leave the template, so every mark update happens in place without replacing any pod, Sandbox or volume and without restarting any container.
No reading of drift reads either key ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).

**When the mark changes.**
The daemon keeps the mark in step in three places:

- At each pod start, before the Sandbox is set `Running`, so the pod is created with the mark the record holds at the launch's last read of the record before that write.

- Within 30 seconds of each change of an issue record's resolved priority — including inherited-only priority changes — on its own outbox lane (`gateway_class`, `LaneGatewayClass`), which waits behind no lifecycle work or project pause and starts before the boot's listing, so a change the listing itself commits is written while the rest of the listing runs.

- Within 2 minutes of each daemon start (`/readyz` 200), when the boot lists the project's Sandboxes through the API server and queues a write for every difference, including pods an earlier release started, out-of-band template edits and marked Sandboxes with no record.

**The fencing counter (`legion.dev/gateway-class-seq`).**
Every issue pod template and controller pod template the daemon writes carries `legion.dev/gateway-class-seq` as a decimal integer:
`1` or more for a recorded issue (`issues.gateway_class_seq`, monotonic per record), `0` for an issue Sandbox that maps to no record of this project, and the running daemon's boot id (`RecordBoot` / `RecordWorkflowBoot`) for the controller's pod so each boot writes a higher counter than any earlier boot.
A template with no such annotation (a pod an earlier release made) reads as `-1`, below every counter a daemon write carries.
Every patch tests the Sandbox's UID and the counter it read (or `resourceVersion` when the template carries no counter), so a write from an older read never overwrites a newer mark.
The record's counter rises on each class change (`PutStanding`) and whenever a writer sees a template whose counter is above the record's or whose label disagrees with the record at the same counter (`RaiseGatewayClass`), such as an out-of-band edit or a template counter kept across a rollback and roll forward.
For a Sandbox with no record that carries the label, the writer removes the label and the counter annotation together, testing UID, counter where present and `resourceVersion`.
The annotation is internal to the daemon's fencing and appears in no daemon API answer or contract.

**Pods are never patched directly.**
The daemon's Role grants `get`, `list` and `watch` on pods and no `patch` ([RBAC the Go daemon needs](rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs)), so the daemon patches only Sandbox pod templates and relies on Agent Sandbox to copy template labels onto pods.
At each start, the boot also lists the project's pods and logs one warning line (`sandbox runtime: a pod's gateway-class label differs from its Sandbox template's; the daemon writes no pod, and Agent Sandbox copies the template's label onto it`) for any pod whose own `legion.dev/gateway-class` label differs from its Sandbox template's, naming the pod, its Sandbox and both labels, without writing to the pod.

**Removing the marks at a rollback.**
An earlier daemon does not keep the gateway-class mark.
To remove `legion.dev/gateway-class` and `legion.dev/gateway-class-seq` in place from every Sandbox pod template of a project with no pod replacement, run one merge patch per Sandbox setting both keys to `null`:

```sh
kubectl -n <namespace> get sandboxes -l 'legion.dev/project=<project>' -o name |
while read -r name; do
  kubectl -n <namespace> patch "$name" --type merge -p '{"spec":{"podTemplate":{"metadata":{"labels":{"legion.dev/gateway-class":null},"annotations":{"legion.dev/gateway-class-seq":null}}}}}'
done
```

A roll forward puts the marks back at its boot without needing any manual step.
Where templates kept their counters across a rollback and roll forward (so every record starts at `1` again, below those kept counters), the boot queues a write for each such Sandbox whose run raises the record's counter past the template's so the mark follows the record again.
To roll back the store migration as well, run the way back in the last paragraph of the header of `packages/daemon/internal/store/migrations/20261204093820_gateway_class.up.sql`, with every daemon of the database stopped.

## Provision step times

`workspace-init` logs the time of each step of the provision as it ends:
`workspace-init: step <name> took <seconds>s`, in seconds with one decimal, and once the last has ended `workspace-init: steps took <seconds>s`, just before its last line, `workspace-init: <dir> on <bookmark> from <default branch>`.
One clock in the process times every step (`workspace.Steps`), and each instant of the run belongs to one step, so the steps add up to the total but for each line's rounding to a tenth.
A provision that fails logs `workspace-init: step <name> failed after <seconds>s` for the step it failed in, then its error, which stays the log's last line, the one the daemon's quote of the failed container ends with.
A refusal of the provision's input, before it touches the volume, logs nothing on stdout.
While a provision runs, the step it is in is the one after the last step its log names.

A new clone runs these steps, in this order:

- `inputs`, the checks of the provision's flags, variables, token and tools;

- `stale-locks`, the removal of the stale git locks and the `packed-refs.new` a killed process left;

- `workspace-delete`, only where a stopped removal or `workspace-reset` (below) left the issue's workspace directory renamed aside to `<dir>.removing`: its delete, without following a link, before the rest of the provision;

- `clone-stage`, the clone's staging directory beside it, the removal of a stale one, and its `git init`;

- where a cache is named, `cache-wait`, the wait for a ready cache; `bucket-attempt`, the bucket's `/packs`, downloads and refs, which ends at once where the cache serves no `/packs`; where the bucket did not fill the clone, `cache-transfer`, the removal of what the bucket's attempt wrote and the stream from `/tar`; then `pack-check`, the packs' checksums (or `git index-pack` for a pack the tar sent without its index), and `history-check`, `git fsck --connectivity-only`, or no command at all where the clone holds exactly the history the `/tar` answer named as checked by the cache ([The repository cache](the-repository-cache.md#the-repository-cache), "The checked history").
  A bucket attempt whose own check fails logs its `pack-check`, and its `history-check` where its packs passed, before `cache-transfer`;

- where the cache is a git cache, which only a virtual workspace's checkout instead reads ([A virtual workspace](a-virtual-workspace.md#the-cache)), `git-cache-fetch` in place of the steps above: one `git fetch` of the default branch from the git cache, under the provisioning token as HTTP Basic auth;

- `github-delta`, GitHub's `HEAD`, the origin's configuration and the fetch, with its retries;

- `ref-pruning`, the local default branches, the removal of every ref but the default branches' and the issue's, and `origin/HEAD`;

- `jj-init` (`jj git init --colocate`), `jj-clone-working-copy` (the clone's sparse clear and the abandon of its working-copy commit) and `jj-track` (the default branches' tracking and the clone's rename into place);

- `jj-configuration`, the clone's jj settings;

- `workspace-registration`, the issue workspace's `jj workspace add` and its checkout marker (below);

- `configuration`, the git worktree's lock and the clone's git configuration;

- `checkout`, the wait for a checkout's place and `jj sparse reset`;

- `jj-fsmonitor`, the clone's jj setting that makes the pod's watchman jj's file monitor (`fsmonitor.backend = "watchman"`), the provision's last jj command ([Watchman in the pod](watchman-in-the-pod.md#watchman-in-the-pod)).

On a clone that is already there, the provision runs `workspace-delete` after `stale-locks` where a directory is left aside, as on a new clone, and `update-stale` (`jj workspace update-stale`) where the issue's workspace is there, and then `jj-configuration`, `github-delta`, `ref-pruning`, `jj-import` (`jj git import`) and `jj-track`; then, for a workspace that was there, `checkout-check`, whether its checkout finished, and `workspace-reset` where it did not and the workspace still carries the checkout marker (below); then `workspace-registration`, which restores the workspace's git worktree where the workspace is there and adds it where not; then `configuration`; then, after a `workspace-reset`, `workspace-delete`, the delete of the old workspace's directory; where the workspace is new or holds no sparse pattern, `checkout`; and last `jj-fsmonitor`.

Where `update-stale` fails, the provision logs `workspace-init: update-stale failed; …` with jj's error, runs `jj-configuration` to `jj-track`, and then runs `update-stale` once more.
It fails only where a step between or the second `update-stale` fails, and its error then names both failures; where the shared clone is not there, the first failure ends it.
Where jj's error names an object the clone lacks, that `github-delta` fetches the whole history of its branches again (`git fetch --refetch`), within the delta's own 30 minutes (`workspace.FetchTimeout`): a plain fetch asks for nothing behind a branch tip the clone holds, so it leaves the gap.

Within `workspace-registration`, right after `jj workspace add` registers a fresh workspace and before any later step of the provision, `Provision` writes `.jj/legion-checkout` without following a link, and the marker stays until a `jj sparse reset` succeeds, after which `Provision` removes it.
A stop between the checkout's end and that removal leaves the marker on a whole workspace, which `checkout-check` removes at the next pod start, before any role starts; a tmux launch likewise provisions a whole workspace that still carries the marker before its pane starts.
On a retry after a provision failed or stopped anywhere between that add and the checkout's end, the workspace holds no sparse pattern and `.jj/legion-checkout` is still there.
No role has started in such a workspace, since the roles start only once `workspace-init` succeeds.
`workspace-reset` takes it away under the store lock: it deletes the issue's bookmark `legion/<KEY>` if it points at the unfinished working-copy commit, renames the workspace directory aside to `<dir>.removing`, forgets the workspace in the shared clone and removes its Git worktree entry.
`workspace-registration` adds the workspace again, with a new creation record and marker.
It starts at an existing unconflicted local bookmark.
With no local bookmark, it tracks the issue's origin bookmark only if that bookmark is present, untracked and unconflicted.
It refuses a conflicted origin bookmark, or a tracked origin branch whose local bookmark was deleted.
If neither a local issue bookmark nor an origin branch exists, the working copy starts on the default branch without creating a local issue bookmark.
With the store lock let go, `workspace-delete` deletes `<dir>.removing` without following a link, so the space the old workspace held is free before `checkout` checks out the whole tree, and on the tmux runtime the provisions of the repository's other issues do not wait for that delete.
A provision stopped after `workspace-reset`'s rename and before `workspace-delete` ended leaves `<dir>.removing`, which the next provision's `workspace-delete` after `stale-locks` deletes.
Where that stop came before the new workspace's registration, no workspace is left at `<dir>`, so the next provision runs no `checkout-check` or `workspace-reset`, and its `workspace-registration` adds the workspace again, forgetting the old registration first where `workspace-reset` stopped before its forget.
Where a workspace holds no sparse pattern and no marker (an agent cleared its patterns, or an earlier release registered the workspace, as on a microVM pod's kept volume), `workspace-reset` does not run and `checkout` writes no marker, so the workspace's untracked files stay.
