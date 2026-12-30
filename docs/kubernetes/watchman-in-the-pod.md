# Watchman in the pod

Every jj command first snapshots the working copy, and with no file monitor that snapshot reads the metadata of every file of the tree.
On an issue volume that takes seconds for a tree of a hundred thousand files and tens of seconds for a tree of a few hundred thousand, on every command, even when nothing changed.
Each issue pod therefore runs watchman as jj's file monitor for the issue's workspace: jj asks watchman which files changed since the clock its last snapshot kept, and reads only those.
A virtual-mode pod runs none: its workspace is a vwsd mount, whose `vws` working copy runs no file monitor ([A virtual workspace](a-virtual-workspace.md#file-monitor)).

- **The image** carries watchman at `/usr/local/bin/watchman`, the release `worker.Dockerfile`'s `ARG WATCHMAN_TOOL` pins, and an empty directory `/var/run/legion/watchman`, owned by the runtime user, for the socket every role is told, watchman's listener, its statefile and its log ([Worker image](worker-image.md#worker-image)).

- **`workspace-init`** turns watchman on for the issue's clone as its last step, `jj-fsmonitor` ([Provision step times](anatomy-of-a-sandbox-pod.md#provision-step-times)): `fsmonitor.backend = "watchman"` in the repository's jj configuration, which jj keeps in the pod's shared config home and every role's own config home is copied from.
  It is the provision's last jj command because the provision has no watchman to ask, and every snapshot of its own, the checkout's among them, runs before the setting exists.
  A failure to set it fails no start: the step says so in one line, `workspace-init: jj-fsmonitor did not make watchman jj's file monitor (<error>); …`, and jj walks the tree as it did before watchman.
  The setting holds for every workspace of the clone, so the working copy of a task is watched too, from the first jj command a role runs there: that command waits for watchman to crawl the working copy and then walks it once, and the next one reads only what changed.

- **The roles container's launcher** starts watchman when it starts, before any role and after the git lock sweep's first pass, and keeps it for the pod's life (`serveWatchman`, `packages/daemon/internal/launcher/watchman.go`).
  It is not `workspace-init`: that container's processes end when it ends, and a new watchman's clock is no clock to a working copy whose tree state names the old one.
  Nor is it a role's process: a role's generation runs as the init of its own PID namespace, and a server it started would die with that generation.
  No role's start waits for it.
  A role's jj that comes before watchman's crawl has ended finds no socket and walks the tree at once, as it does with no watchman (below).
  It walks beside the crawl and the launcher's first snapshot, which read the same tree: on a 115,813-file tree in a gVisor pod of 2.5 CPUs such a command took about 16 s, where it takes about 11 s with no watchman, for the 27 s or so the two take.

- **What it does before it serves.**
  The launcher runs `legion launcher watchman`, which starts `watchman --foreground --no-save-state` listening on `/var/run/legion/watchman/listener`, with its statefile, which it never writes but must name in a directory the runtime user can write, beside it, and its pidfile in the init's own home.
  It then has watchman watch the workspace (`watch-project`, which in this release returns once watchman's first crawl of the tree has ended; `watch` in a [Lattice workspace](a-lattice-workspace.md) pod, whose workspace has no `.git`) and waits for the crawl to end in any case (a query, which watchman answers only then).
  Only then does it make `/var/run/legion/watchman/sock`, the socket every role is told, a symbolic link to the listener.
  A role's jj that came earlier would otherwise wait on watchman's crawl and then walk the whole tree anyway, its tree state holding no clock of this watchman yet: about twice a walk instead of one.
  It then makes one snapshot of the working copy through watchman, which leaves watchman's clock in the working copy's tree state, so a role's first jj command reads only what changed.
  Without it the first jj command through a new watchman walks the whole tree once, since jj reads a clock of no watchman, or of an earlier one, as a fresh instance.
  A role's jj that comes during that snapshot waits on the working copy's lock and then reads the snapshot's clock.
  Each step writes one line to the `roles` container's log:
  `launcher: watchman: watching <workspace>; watch-project, which waits for watchman's first crawl, took <d>`, `launcher: watchman: the crawl of <workspace> has ended; the wait for it after watch-project took <d>`, `launcher: watchman: serving at /var/run/legion/watchman/sock` and `launcher: watchman: the first snapshot through watchman took <d>; jj in the workspace now reads only what watchman says changed`.
  On a 115,813-file tree in a gVisor pod, watch-project took about 15 s, the wait after it a few tens of milliseconds, and the first snapshot about 11 s.
  `kubectl -n legion logs <pod> -c roles | grep 'launcher: watchman:'` reads them.
  A watch or a crawl that fails says so and stops watchman, and the socket is never made, so a role's jj walks the tree; a first snapshot that fails says so and leaves watchman running.
  A step that a stop of the container ends says `stopped with the container` instead.
  jj moves its clock forward only after a snapshot that leaves no file of the working copy untracked (a new file over `snapshot.max-new-file-size`, say): until then it keeps the clock it had, and a clock of an earlier watchman makes every jj command walk the whole tree.
  The launcher compares the clock jj kept with watchman's own, and where it is not this watchman's the snapshot's line says `kept no clock of this watchman` instead.

- **Every role is told the socket**, `WATCHMAN_SOCK=/var/run/legion/watchman/sock`, over whatever the container or the start command carried, so its jj asks the pod's watchman and starts none of its own.
  The launcher sets it in every start where it serves watchman, whether or not the socket is there yet, and takes it out where it serves none.
  A jj told a socket that is not there, or that nothing serves, as in a pod whose watchman is down, walks the tree as it does with no watchman, sees every change and exits 0.

- **Where watchman runs.**
  Any client of watchman's socket can register a trigger, a command watchman runs as itself whenever a file the trigger names changes, and every role reaches the socket.
  So watchman runs where a role could run that command itself, never as the launcher, which holds every role's launcher token:
  `legion launcher watchman` is the init of a user, mount, PID and IPC namespace of its own, or in a microVM pod a user, mount and IPC namespace, covered as the launcher's workspace read and the init of the git lock sweep's pack are (`containEveryRoleCover`), and watchman runs in the role's own unprivileged user namespace nested in it.
  Every directory a role's namespace covers, the roles directory with every launcher token among them, is an empty filesystem there, and the rest of `/legion` is as the container mounted it.
  watchman saves no state between starts (`--no-save-state`), so a trigger lasts only as long as the watchman it was registered with.
  The roles of an issue are no boundary against each other, since each writes the shared clone and its configuration, and watchman's directory is not one either: every role can read its log and reach its socket.

- **watchman's own configuration** adds `.jj` to the version-control directories it ignores (`ignore_vcs`).
  watchman puts the cookie files of its syncs in the first of those directories the watched directory holds, and an issue workspace's `.git` is a file, not a directory, so without it the cookies would go at the workspace's root, where a jj that walks the tree during a sync would take one for a new file of the working copy.
  The file (`WATCHMAN_CONFIG_FILE`) is in the init's own home, which goes with the init: no role's own command reaches it, though a trigger's command, which runs as watchman does, can.

- **watchman's log** is `/var/run/legion/watchman/log`: its start, its crawl, its timings and its end, which it writes at its error level, as well as its errors.
  watchman's own client, run by hand in the `roles` container, needs the socket and a statefile, pidfile and log it can write, since it computes all three even when it starts no server: `watchman --no-spawn --unix-listener-path=/var/run/legion/watchman/sock --statefile=/tmp/wm-state --pidfile=/tmp/wm-pid --logfile=/tmp/wm-log watch-list`.
  Watchman's pid as the container sees it is that of the `/usr/local/bin/watchman` process under `legion launcher watchman`; its pidfile is kept in the init's own home, out of the container's view, since in a gVisor pod it names watchman's pid in the init's own PID namespace, a number that in the container names another process, a thread of the launcher among them.

- **A watchman that ends** is started again after 30 s, a delay that doubles at each end that follows a run shorter than 15 minutes, up to 15 minutes, so a watchman this sandbox cannot run is not started over and over, each start crawling the whole tree.
  The init's line `launcher: watchman: watchman ended (<how>)` says how watchman ended, and the launcher's `launcher: watchman: its init ended (<how>) after <d>; it starts again in <d>` follows it.
  The init removes the socket every role is told as watchman ends, so until the next watchman serves, a role's jj walks the tree; an edit made meanwhile is in the next watchman's first snapshot, which reads the whole tree.
  The container's end ends watchman: the launcher passes its SIGTERM on, and in a gVisor pod the end of the init's PID namespace ends what watchman started; in a microVM pod the launcher holds the init's user namespace and kills every process left there once the init has ended.
  In a gVisor pod the init is the first process of its PID namespace, so a process a trigger's command leaves running passes to it, and the init does not reap it: it stays a zombie until watchman next ends.

- **What walks the tree once more.**
  A jj snapshot made without watchman leaves no clock in the tree state, and the next jj command through watchman then reads the whole tree once.
  The launcher's own workspace read, which decides whether the pod still holds unpushed work ([Releasing a pod nothing uses](releasing-a-pod-nothing-uses.md#releasing-a-pod-nothing-uses)), is such a snapshot on purpose: it runs jj with no configuration a role wrote, and it does not lean on watchman to find work it would otherwise lose.
  So does a role's jj run with `--config fsmonitor.backend=none`.

- **inotify.**
  watchman watches each directory of the tree with inotify.
  gVisor sets no per-user count of watches.
  A microVM pod's guest kernel does (`fs.inotify.max_user_watches`), and a tree with more directories than that fails watchman's crawl: the line says so, watchman stops, jj walks the tree as it does without it, and the launcher starts watchman again on the delay above, each start crawling the tree until its limit.

- **The memory guard** never ends watchman: the launcher holds its init as a server, which the guard spares with each direct child that runs watchman or jj, watchman among them, and not with what those start, so a command a trigger runs, and a process it leaves running that passes to the init, stay endable ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)).
  watchman's memory grows with the trees it watches: about 97 MiB for the 115,813-file tree, more for each task working copy watched beside it.

- **A watchman that hangs.**
  The launcher starts watchman again only when it ends; a watchman that stays up but does not answer is not detected, and a role's jj that asks it waits.
  The `legion` tool stops a jj command of its own that has not ended after 120 seconds, and its error names the command.
  A watchman that still answers its socket ends with `watchman … shutdown-server` (with the paths above); one that does not ends with a `kill` of its pid as the container sees it (above).
  Either way the launcher starts it again; a role can also run one jj command without it, `jj --config fsmonitor.backend=none <command>`.

- **Rolling back** is a re-pin of the worker image before this release: the launcher, `workspace-init` and watchman are all the image's, and the daemon sends nothing new.
  A pod of the earlier image sets no file monitor and tells no role a socket.
