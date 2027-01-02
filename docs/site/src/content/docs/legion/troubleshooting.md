---
title: Troubleshooting
description: The failures Legion reports, what each means, and the command that shows it.
sidebar:
  order: 5
---

Legion refuses loudly rather than carrying on in a state it cannot vouch for: a refusal names what
is wrong and, usually, what to do. This page collects the ones an operator or a user meets, grouped
by where they show up. The commands assume `legion.yaml` and the operator token are in the current
directory; `<KEY>` is an issue key such as `WIDGETS-12`.

## A task waits while another task runs

Open the task's Dispatch record to see its prerequisites, assigned agent, attempt and latest report.
An ordinary dependent of a task that merges separately waits for that delivery. Checks and joins can use its ready revision before it merges.
If two tasks reuse an agent, the second waits for that agent to finish its work.

When combined work fails, the report names which attested tasks failed.
Each named unmerged task returns once after the other checks already started on those attempts report.
A failure of delivered work sends nothing back: it stays in the report and opens a defect for a new task. The original delivery stands.
A pull request review that requests changes only to merged work sends nothing back either: Legion tells the reviewer that no work was sent back and to complete its step.

## A worker has declared a wait

State and issue records list each wait's id, task, attempt, claim, text and wake time.
`legion state --json` includes those facts under the issue's `waits`.
An ordinary reminder does not interrupt a standing wait, and the worker's plugin asks the daemon for no task while the wait stands.
The same session retains its wait across a daemon restart, pod release and pod update.
New work, actual session news, the wake time, a fresh session or the run's end ends it.

A declaration replaces the previous declaration on that run.
An old news report or timer cannot cancel the replacement.
The plugin retains failed news reports for its next turn or relaunch.
While a news report is pending, ordinary reminders are active again.
No words of a reply make a wait: a worker that waits without declaring one is reminded at the ordinary interval.
A turn that ends with background work of the worker's own still running gets that reminder too, and the work's result wakes the session sooner.

## The daemon will not start

**Run the configuration check first.** It makes every refusal the boot would make from the file,
the environment and the files the configuration names, and starts nothing:

```sh
legion config check --config legion.yaml
```

| It says | What to do |
| --- | --- |
| `runtime.kubernetes.image must be pinned by digest (@sha256:…)` | Pin the image by digest, never a tag ([The worker image](/legion/legion/running-legion/#the-worker-image)). |
| `bind 127.0.0.1 is not an address a pod can reach, …` (or the same for `daemon_url`, `envoy_url`, `dispatch_url`, a `nats_urls` or `native_nats_urls` entry, or `advertise_host`) | Every address handed to a pod must be one a pod reaches: the daemon host's own address, never loopback or `0.0.0.0` — except `bind`, which may be `0.0.0.0` once `advertise_host` names the stable address pods dial instead. |
| `bind 127.0.0.1 is loopback, where no pod reaches the worker stream, whatever advertise_host names; …` | With `advertise_host` set, `bind` is where the daemon listens: `0.0.0.0`, or the daemon host's own address. |
| `advertise_host must be an IP address or a DNS name, …` or `advertise_host is not used when runtime is tmux: …` | `advertise_host` is the host alone (no scheme, port, path or brackets), and only `runtime: kubernetes` reads it. |
| `<key> must be an IP address or an ASCII DNS name; it holds a character that is not ASCII` (for `advertise_host`, `bind` or an NFS volume's `server`; and for `daemon_url host`, `envoy_url host`, `dispatch_url host`, `nats_urls host`, `native_nats_urls host` or `runtime.kubernetes.agent_secrets.url host`) | The value has a character outside ASCII; it is not printed, since a value written here whole can be a credential pasted in its place, a URL's host can be a password's tail (a password holding an unencoded `@` leaves its tail where the host goes), and a token written beside such a character would print with it. Write the name in ASCII letters, digits, hyphens and dots (an internationalized name in its `xn--` form), and percent-encode a password's `@` (`%40`). |
| `<key> is required when runtime is kubernetes: …` | Add the key; the message says why a pod needs it. |
| `worker_stop_timeout_seconds must be at least 16 when runtime is kubernetes: …` (or `when runtime is actors: …`) | Raise it to 16 or more. A role's stop gives its agent 12 s to exit, drains its output for 1 s and waits at least 3 s for the CodeGraph warm-up to release its lease on the issue volume; a smaller grace would let the pod, or the actor's launcher, kill the shim with the lease held, and the role's relaunch would skip its own build for a minute. |
| `projects must configure <PROJECT>, the daemon's own project` (or `projects must configure the project the key project names, the daemon's own`) | `project` must also be a key of `projects`. If the project key contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case, this message names it `project` instead. Other messages use `projects[<n>]`, its position in `projects` counted from 0, where this table writes `projects.<KEY>`. |
| `postgres_dsn is required (or set LEGION_POSTGRES_DSN)` | Give the daemon its database. |
| `<LEGION_LEAK_CHECK_REPOSITORY or leak_check.repository> is set and the manifest sha256 is not: …` or `<LEGION_LEAK_CHECK_MANIFEST_SHA256 or leak_check.manifest_sha256> is set and the repository is not: …` | The deployment's shared leak check is two values, set together or not at all: the repository it is published from and the check's manifest digest, one sha256 over every file it runs from ([Worker image](https://github.com/sjawhar/legion/blob/main/docs/kubernetes/worker-image.md#worker-image)). Set the half the message names, in the daemon's environment or in `legion.yaml`; or unset the half that is set, and the daemon runs no shared leak check. |
| `connect to Postgres at …: default_query_exec_mode=<mode> is refused: the store's text rule needs the type of each parameter, which pgx learns from the server only in cache_statement, cache_describe and describe_exec` | `postgres_dsn` sets `default_query_exec_mode` to `exec` or `simple_protocol`, in which pgx sends each value with no parameter type, so the store cannot apply its text rule to what it writes. Remove `default_query_exec_mode` from the DSN, or set another mode: `cache_statement` (pgx's default), `cache_describe` or `describe_exec`. |
| `unknown key <key>` (or `unknown key at line <n> under <mapping>, whose name has no key's shape (…)`) | A typo, or a setting Legion no longer has; the message says which when it knows. `Unknown key "projects.<KEY>.repo": the daemon takes each issue's repository from Dispatch …` is one: set the issue's repository, or the project's default repository, in Dispatch and delete the key ([Upgrade](/legion/legion/running-legion/#upgrade)). A name outside the keys' grammar (lower-case letters, digits and `_`, from a letter, 40 at most, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits), such as a token or a URL pasted where a key goes, is named by its line alone: open the file at that line. A typo holding a `-` or an upper-case letter is named by its line too. |
| `omp_invocation is not used when runtime is kubernetes: …` | Remove it: every pod runs the worker image's Oh My Pi. |
| `worker_backends.architect is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: …` | Claude Code runs the phase workers; leave the architect on `omp`. |
| `worker_backends runs a role on claude, and boot is missing …` | Under tmux, give the daemon's environment what the message names: `LEGION_CLAUDE_PATH` and `LEGION_BUN_PATH` (or `claude` and `bun` on `PATH`), and `LEGION_CLAUDE_PLUGIN_DIR`, the absolute path of a built `packages/claude-envoy`. A Kubernetes daemon needs none of them: the worker image carries the plugin and Claude Code's pin, and each Claude role's pod installs the pinned Claude Code at launch, so `worker_backends` is accepted there with nothing else set. A launch whose install fails or does not verify fails, printing a `legion claude-code: …` line, so such a pod must reach the npm registry. |
| `role_config_files.<role> entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …` (or `… is not among the items volume <name> projects …`) | Under Kubernetes a role's overlay must be a file the operator's mounts carry: mount the ConfigMap holding it, or add the item. If the overlay path contains characters outside `a-z`, `0-9`, `.`, `_`, `-` and `/` or a token-shaped run, the message uses `entry <n>` and omits the mount path and the suggested item path. For a projected item path that fails the same check, it uses `item <n>`. A token-shaped run is 8 or more hex digits, or 10 or more letters or digits that contain a digit or span at least 16 bytes, ignoring case. The message names a volume whose name has neither a key's shape nor a role's by its place (`runtime.kubernetes.pod.volumes[<n>]`). |
| `role_config_files.<role> names <file>, which the <role>'s Oh My Pi could not read: …` | Under tmux the file must exist on the host and be readable by the user every pane runs as: the daemon's own, or the `runtime.tmux.pane_user` where the file names one, which the boot asks through that user's own helper. |
| `role_config_files.<role> …` (another refusal) | The message names the entry: a role that is not Legion's, an empty list, a relative path, a path named twice or already every role's, the controller without `controller: daemon`, or a role on `claude`. |
| `tmux runtime: provider key <NAME> is a variable every pane already carries` (or `tmux runtime: provider key <NAME> would not reach OMP: every pane carries <NAME>_FILE`) | A `provider_keys` entry names a variable every pane already holds: one the tmux runtime sets on a pane itself, or one the pane inherits from the daemon's own environment; or one whose `<NAME>_FILE` pointer a pane holds. A pane's shim refuses to start over a key its environment already names, an empty value included, and skips without a word a key whose pointer it names, so that key would never reach Oh My Pi. Name the key by a variable of the provider's own, or stop setting that name in the daemon's environment. A credential-shaped name (`…_TOKEN`, `…_KEY`, …) in the daemon's environment reaches no pane and is refused here for no key. |
| `tmux runtime: pane variable <NAME> is one the runtime sets on every pane itself` (or `tmux runtime: pane variable <NAME> is part of the git identity each launch sets for its role`, or `tmux runtime: pane variable <NAME> would keep provider key <NAME> from OMP: …`) | A `runtime.tmux.pane_env` entry names a variable the runtime writes on every pane itself, one of the six the launch sets so the role commits as its own App, or a provider key or that key's `<NAME>_FILE` pointer, which a pane's shim would then refuse to start over or skip. Take the entry out; the value a pane needs is the runtime's own. `PATH`, the four `XDG_*` directories, `OTEL_RESOURCE_ATTRIBUTES` (which the runtime adds each launch's issue, role, repository and experiment arms to) and `PUBLIC_LEAK_CHECK` are the operator's to set here. |
| `the daemon's own PATH leads with <entry>, not the daemon's launcher directory <dir>: …` (or `the daemon's own PATH does not hold the daemon's launcher directory <dir>, which must be its first entry: …`, and the same two of the pane environment's own: `runtime.tmux.pane_env's PATH leads with <entry>, not the daemon's launcher directory <dir>: …` or `runtime.tmux.pane_env's PATH does not hold the daemon's launcher directory <dir>, which must be its first entry: …`) | Lead the daemon's own `PATH`, and the `PATH` of `runtime.tmux.pane_env` where the file sets one, with the state directory's `bin/`: a pane's `gh`, `git` and `jj` are the wrappers the daemon writes there, and one of the three found before them answers in their place. The message names the entry that leads instead and every directory before `bin/` that holds a `gh`, a `git` or a `jj`. First, and not merely present, because a launch prefix that runs `mise x` keeps only the first entry of a pane's `PATH` ahead of the directories mise prepends, and `PI_SHELL_PREFIX` covers the agent's bash tool alone. Set `PATH` in the daemon's own unit or shell and run the check under that same environment. The directory itself need not exist yet: a deployment's first boot passes this check and then writes the wrappers. |
| `LEGION_TMUX_PATH is not an absolute executable path: "<path>"` (or `tmux is on no entry of the daemon's PATH past its launcher directory <dir> (<PATH>); install tmux, or set LEGION_TMUX_PATH to an absolute executable path`) | The daemon runs the tmux `LEGION_TMUX_PATH` names in its own environment, and otherwise the first `tmux` on its `PATH` past the launcher directory, which holds the wrappers and no tmux. Point the variable at a real tmux binary by absolute path (`mise which tmux` prints an install path), or install tmux where the daemon's `PATH` finds it. Boot resolves it where it resolves the daemon's git, jj and gh, and `legion config check` makes the same read, so a relative path, a missing file and a file with no execute bit are all named by the check rather than at the first pane. |
| `runtime.tmux.pane_user: this host has no user "<name>": make the account and its own group first` (or `runtime.tmux.pane_user: the user "<name>" is root: …`, `runtime.tmux.pane_user: the user "<name>" is the daemon's own user: …`, `runtime.tmux.pane_user is <name>, and this host has no sudo on the daemon's PATH past its launcher directory: …`, or `runtime.tmux.pane_user is <name>, and this daemon is not a member of that user's group <group> (gid <gid>): …`) | Make the pane user with a group of its own, put the daemon's user in that group, and restart the daemon, which keeps the groups it was started with however long it runs. The user may be neither root, which reads every file on the host, nor the daemon's own, which reads every key of the deployment. Every pane and every act on a pane's state runs through `sudo -n -u <the pane user>`, so the host needs a sudo on the daemon's `PATH` past the launcher directory, or `LEGION_SUDO_PATH` naming one. |
| `runtime.tmux.pane_user is <name>, and this daemon could not run …` (or `runtime.tmux.pane_user is <name>, and the self-test of … answered no line, want one: …`, `runtime.tmux.pane_user is <name>, and the self-test of … answered more than one line, want one: …`, `runtime.tmux.pane_user is <name>, and … ran as root (uid 0): …`, `runtime.tmux.pane_user is <name>, and … ran as this daemon's own user (uid <n>): …`, `runtime.tmux.pane_user is <name> (uid <n>), and … ran as uid <n>: …`, `runtime.tmux.pane_user is <name>, and sudo dropped <names> from the environment a pane of this deployment runs under: …`, or `runtime.tmux.pane_user is <name>, and this host's /proc hides that user's processes from the daemon (<how>): …`) | Before it starts anything, boot reads its own `/proc` mount and then runs one `legion worker-shim host self-test` as the pane user, and these are what it found. Write the sudo rule — the daemon's own user, as the pane user alone, `NOPASSWD:SETENV:` on that binary's `worker-shim` and nothing else — in a file of `/etc/sudoers.d` that `visudo -c` accepts. A name sudo dropped was taken out by its `env_delete` or `env_check` list, whose built-in forms drop names such as `PYTHONPATH` and `TERMINFO` that no rule of the operator's names, or by the dynamic linker: let it through with `Defaults:<daemon user> env_delete -= "<NAME>"` where an `env_delete` list dropped it, or take it out of the daemon's own environment, which works whatever dropped it. A `/proc` mounted with `hidepid` hides the pane user's processes from the daemon, which would read a pane whose entry it cannot see as gone and relaunch its claim over a running agent, and fail every check of one whose read it is refused: mount `/proc` with `hidepid=0`, or, under any `hidepid` but `ptraceable`, with a `gid=` naming a group the daemon's user is in, since a mount with no `gid=` lets group 0 alone see every process. The message quotes sudo's own first line of standard error where sudo refused the call. |
| `runtime.tmux.pane_user is <name>, and that user can read <setting> (<path>), which is a key of this daemon's own: every pane would read it. …` (or `<setting> names <path>, which the pane user <name> could not read (<why>): …`) | Boot asks the pane user which of the daemon's own keys it can read, and refuses the boot naming each one it reads: the `legion.yaml` that holds `postgres_dsn` or an inline `private_key`, each of the daemon's own NATS seed and service token files (`nats_daemon_nkey_seed_file` or `NATS_DAEMON_NKEY_SEED_FILE`, `nats_daemon_service_token_file` or `NATS_DAEMON_SERVICE_TOKEN_FILE`; the pane seed is every pane's and no key of the daemon's), `operator_token_file`, the machine identity token file the daemon trades at the secrets broker (`AGENT_SECRETS_MACHINE_TOKEN_FILE` in its environment: a pane that read it could trade as the daemon), the file of the PostgreSQL service the connection names (the DSN's `servicefile`, `PGSERVICEFILE`, else the daemon user's `~/.pg_service.conf`), the database password file (`passfile`, the service's `passfile`, `PGPASSFILE`, else the daemon user's `~/.pgpass`), the client key (`sslkey`, the service's `sslkey`, `PGSSLKEY`, else `~/.postgresql/postgresql.key`) and `/proc/<the daemon's pid>/environ`. Make the file unreadable to that user, as the message says, and start the daemon again. The same call reads the other way for the overlays a pane loads: an entry of `pi_config_files`, `role_config_files` or an experiment arm that the pane user cannot read refuses the boot too, since a pane's Oh My Pi will not start on an overlay it cannot read. No key is asked about by a path the daemon has not already read as a regular file, so a secret pasted where a path goes is never sent to the pane user's helper, which reads the paths from the request the daemon writes on its input. |
| `runtime.tmux.pane_user is <name> (uid <n>), and the <what> <path> belongs to uid <n>: …` | Under a pane user every shared clone and every issue workspace is made by that user's own helper and belongs to it, and one an earlier daemon made belongs to the daemon's user, which that helper may not write. Stop the daemon and run the one `chown -R` the message names, as root, then start it again: it names what lies below `<state_dir>/repos/github.com` and `<state_dir>/workspaces` and never one of those two, which the daemon makes and gives its mode and its group at every boot, and a `repos/github.com` of the pane user's is an entry the next boot renames aside, stranding every clone under it. The daemon re-owns nothing itself: a walk of every clone at each boot is a walk of the whole volume, and one stopped partway leaves a tree half of each user's. |
| `runtime.kubernetes.pod.env sets <NAME>, which …` | An entry of the operator's pod env names a variable Legion's runtime, the worker image, every launch or the pod baseline sets, or one that moves where Oh My Pi keeps the session a resume reads (`PI_CODING_AGENT_DIR`, `PI_CONFIG_DIR`, `OMP_CONFIG_ROOT`, `OMP_SESSION_STORAGE`, `OMP_SESSION_SQL_DSN_FILE`, `OMP_SESSION_SQL_DSN`). The message says who sets it. Take the entry out: a pod's disk dies with the pod, so every session a resume reads is a row in the database `runtime.kubernetes.session_store` names, and a variable set twice reaches the agent's container twice. |
| `projects.<KEY>.memory.mode must be off, on, or random (got "…")` | The mode is one of three words: `off` (the default, and what a project with no `memory` block gets), `on`, or `random`. |
| `projects.<KEY>.memory is <mode> and names no config_files: …` | A mode other than `off` draws new trees into the memory group, and those trees read their overlays from that key: name at least one, or set `mode: off`. |
| `projects.<KEY>.memory names config_files, and worker_backends.<role> is claude, which reads no PI_CONFIG_FILES: …` | A block that names overlays hands them to every memory-group tree's roles whatever the mode is, and Claude Code reads no `PI_CONFIG_FILES`: put every issue role on Oh My Pi, or take the overlays out of the block. |
| `projects.<KEY>.memory.config_files entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …` (or `… is not among the items volume <name> projects …`) | As for a role's overlay: under Kubernetes a memory overlay must be a file the operator's mounts carry, so mount the ConfigMap holding it, or add the item. It is refused at `mode: off` too, since a tree already drawn into the memory group still names it. |
| `projects.<KEY>.memory.config_files names <file>, which a memory-group role's Oh My Pi could not read: …` | Under tmux the file must exist on the host and be readable by the daemon's user, as every pane is. |
| `projects.<KEY>.memory.config_files …` or `projects.<KEY>.memory.instructions …` (another refusal) | The message names the entry: an empty list, a relative or unclean path, a path holding `:`, which separates the overlays `PI_CONFIG_FILES` names, or a path named twice. |
| `memory instructions file <path> could not be read: …` or `memory instructions file <path> is empty` (or, for a path the message does not print, `memory instructions names a file that could not be read: …` or `memory instructions names a file that is empty`) | Boot reads that file from the daemon's own disk and puts its text in every memory-group role's prompt, so give it a readable file with text in it, or take `instructions` out, which appends nothing. Boot reads it whatever the mode is, since a tree already drawn into the memory group is given it. The message omits a path with characters outside `a-z`, `0-9`, `.`, `_`, `-` and `/` or with a run of 8 or more hex digits or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes. The run checks ignore case. |
| `projects.<KEY>.memory and projects.<KEY>.experiments.memory are one experiment written twice: the memory block is the experiment named memory, so write the block or the key, not both` | The `memory` block **is** the experiment named `memory`, so the file declares it twice. Keep one spelling: the block, or `experiments.memory`. The block is accepted and refused in no other new way. |
| `projects.<KEY>.experiments.memory names the variants …: its variants must be exactly memory and none, since a draw of it is served to every pod as the issue state's memoryGroup, whose wire enum is those two words, and a third makes the whole body fail to parse` | Name that experiment's two arms `memory` and `none`, or declare your own experiment under another name, which may name whatever arms it likes. |
| `projects.<KEY>.experiments.memory is unit issue: its unit must be tree, since a draw of it is served to every pod as the issue state's memoryGroup, memoryDrawMode and memoryDrawnAt, which are the draw of the issue's tree, one answer for every issue of it` | The experiment named `memory` is drawn once for a whole tree, as the `memory` block always has been: take `unit` out, or set `unit: tree`. To draw something for each issue on its own, declare it under another name. |
| `projects.<KEY>.experiments.memory names plan: the memory experiment never sets how an issue is done, since a draw of it is the tree's memory group, so take plan out of its variants and set it on an experiment of its own` | A draw of the experiment named `memory` is the tree's memory group and never says how an issue is done: take `plan` out of its arms, and declare an experiment of your own name, `unit: issue`, whose arms name `plan`. |
| `projects.<KEY>.experiments must be a mapping of an experiment's name to its block` (or `projects.<KEY>.experiments.<NAME> must be a mapping`, `projects.<KEY>.experiments.<NAME>.variants must be a sequence of variant blocks`, or `projects.<KEY>.experiments.<NAME>.variants[<n>] names no name: a draw records the variant it drew by name`) | The shape: `experiments` is a mapping of a name to a block, a block is a mapping, its `variants` is a sequence of mappings, and each arm names a `name`. |
| `projects.<KEY>.experiments key "…" must match ^[a-z0-9-]{1,32}$: an experiment's name is recorded with every draw it makes` (or `projects.<KEY>.experiments.<NAME>.variants[<n>] name "…" must match ^[a-z0-9-]{1,32}$: a draw records the variant it drew by name`, `projects.<KEY>.experiments.<NAME>.variants names <name> twice`, `projects.<KEY>.experiments[<n>] names the experiment projects.<KEY>.experiments[<m>] names: …`, or `projects.<KEY>.experiments.<NAME>.variants[<n>] names the variant projects.<KEY>.experiments.<NAME>.variants[<m>] names: …`) | An experiment's name and an arm's name are 1 to 32 characters of `a-z`, `0-9` and `-`, and each is named once, because every draw records both. A valid name can still contain a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case. Refusals use its position from 0, `experiments[<n>]` or `variants[<n>]`, in place of `<NAME>` or `<ARM>` in this table. |
| `projects.<KEY>.experiments.<NAME>.mode must be off, on, random, or hash (got "…")` | Set `mode` to `off` (the default), `on`, `random`, or `hash`. |
| `projects.<KEY>.experiments.<NAME>: mode hash requires unit: issue` | Set `unit: issue` so each issue key has its own hash assignment. |
| `projects.<KEY>.experiments.<NAME>.unit must be tree or issue (got "…")` | The unit is `tree`, the default, which draws once for a whole tree and gives every issue of it the same arm, or `issue`, which draws for each issue on its own. |
| `… at line <n> has no key's shape (…): it must be …` | The key takes one of the few words the message lists after `it must be`: a `mode` or a `unit`, an arm's `plan`, a backend of `worker_backends`, a hook's `on`, `production_check` or `runtime.tmux.take_over`. The word at that line is none of them, and it has no key's shape (lower-case letters, digits and `_`, from a letter, 40 at most, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits). Such a word can be a token pasted where the word goes, so the message names the key and its line, never the word: open the file at that line and write one of the words the message lists. A word of a key's shape is named as written instead, in the key's own refusal, such as `… must be off, on, or random (got "…")`. |
| `projects.<KEY>.experiments.<NAME>.roles names "…", which is not a Legion issue role (…)` (or `projects.<KEY>.experiments.<NAME>.roles names no role: …`, `projects.<KEY>.experiments.<NAME>.roles names <role> twice`, `projects.<KEY>.experiments.<NAME>.roles entry <n> is outside the role grammar: …`, or `projects.<KEY>.experiments.<NAME>.roles must be a sequence of Legion issue roles, …`) | `roles` lists the issue roles whose launches load the experiment's arms, each once: `architect`, `planner`, `implementer`, `tester`, `reviewer` or `merger`. The controller runs in no experiment. For every issue role, each role an issue's plan defines included, leave the key out. |
| `… entry <n> is outside the role grammar: …` | A list of roles' names, an experiment's `roles`, a project's `default_steps` (each entry a role, or a role and a key, as `acceptance:owner`) or a hook's `roles`, holds an entry at that place, counted from 1, that is no word of the role grammar: `a-z`, `0-9` and `-`, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits. Such an entry can be a token pasted where a role goes, so the message names the list and the entry's place, never the entry: open the file at that entry and write a role the list takes. |
| `projects.<KEY>.experiments.<NAME>.variants is required: an experiment draws among the variants its block lists` (or `projects.<KEY>.experiments.<NAME>.variants lists no variant: …`, or `projects.<KEY>.experiments.<NAME> is <mode> and lists one variant: …`) | List the arms the experiment compares. A mode other than `off` needs at least two of them: a draw among one arm measures nothing, so list the arm it is compared against, or set `mode: off`. |
| `projects.<KEY>.experiments.<NAME> is on and names no on_variant: …` (or `projects.<KEY>.experiments.<NAME>.on_variant names "…", which is no variant of the experiment (…)`, or `projects.<KEY>.experiments.<NAME>.on_variant at line <n> names no variant of the experiment (…)`) | `mode: on` gives every new unit one arm, so name that arm in `on_variant`, and name one this experiment lists. An `on_variant` of no key's shape is named by its line alone. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM>.weight must be a whole number above zero (got <n>): …` (or, for a weight the message does not print, `projects.<KEY>.experiments.<NAME>.variants.<ARM>.weight must be a whole number above zero: …`) | A weight is the arm's share of a random draw against its siblings'. An arm of no weight is never drawn, so take it out of the list instead. The message omits `(got <n>)` if the formatted weight contains 8 or more decimal digits in a row. This suffices because decimal digits also count as hex digits in the token rule. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM> names config_files, and worker_backends.<role> is claude, which reads no PI_CONFIG_FILES: …` | An arm that names overlays hands them to every role its experiment reaches (`roles`, every issue role where it names none) of a unit drawn into it, whatever the mode is, and Claude Code reads no `PI_CONFIG_FILES`: put each role the experiment reaches on Oh My Pi, leave the role out of the experiment's `roles`, or take the overlays out of the arm. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files entry <file> is under no runtime.kubernetes.pod.volume_mounts mount_path: …` (or `… is not among the items volume <name> projects …`) | As for a role's overlay: under Kubernetes an arm's overlay must be a file the operator's mounts carry, so mount the ConfigMap holding it, or add the item. It is refused at `mode: off` too, since a unit already drawn into the arm still names it. Mounting it replaces no running issue pod: a role in a pod that lacks the file runs without it until the issue's next pod. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files …` or `projects.<KEY>.experiments.<NAME>.variants.<ARM>.instructions …` (another refusal) | The message names the entry: an empty list, a relative or unclean path, a path holding `:`, which separates the overlays `PI_CONFIG_FILES` names, a path named twice, or, under tmux, an overlay no role drawn into the arm could read. |
| `instructions file <path> of experiment <experiment> variant <variant> could not be read: …` or `instructions file <path> of experiment <experiment> variant <variant> is empty` (or, for a path the message does not print, `instructions of experiment <experiment> variant <variant> names a file that could not be read: …` or `instructions of experiment <experiment> variant <variant> names a file that is empty`) | Boot reads every declared arm's `instructions` from the daemon's own disk and puts its text in the prompt of every role of a unit drawn into that arm, so give it a readable file with text in it, or take the key out, which appends nothing. Boot reads it whatever the experiment's mode is, since a unit already drawn into the arm is given it. The path is printed as a memory block's is, and an experiment's or an arm's name that holds a token's run as `[a name that holds a token's run]`. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM>.plan must be owner, default or owner-alone (got "…")` | An arm's `plan` says how the issues drawn into it are done: `owner`, `default` or `owner-alone`. An issue of `owner` takes the plan its owner gives with `register_plan`. An issue of `default` normally runs the project's `default_steps`. An issue of `owner-alone` is done by its owner alone, as both its implementer and its acceptance. One opened from a pull request gets only its owner's acceptance, which merges that pull request. Once Legion has selected the arm's plan for a `default` or `owner-alone` issue, its owner can change only the text of its work task: `implementer`, or `default` in a plan moved into Dispatch from an earlier daemon's record. `register_plan` answers a version of that plan that changes more with `409 PLAN_REFUSED`; where Dispatch refuses it, the answer gives Dispatch's reason. |
| `projects.<KEY>.experiments.<NAME>.variants.<ARM> names no plan: each variant of an experiment that sets plan names how its issues are done` | An experiment that names `plan` in one arm names it in every arm, so that each issue it draws is in a group: write `plan` in each arm, or in none. |
| `projects.<KEY>.experiments.<NAME> sets plan and is unit <unit>: an experiment that sets how an issue is done draws for each issue, so write unit: issue` | Each issue keeps the group of its own draw for its whole life, so an experiment that sets `plan` draws for each issue: write `unit: issue`. |
| `projects.<KEY>.experiments.<NAME> and projects.<KEY>.experiments.<NAME> both set plan: one experiment sets how an issue is done` | Each issue would hold two words on how it is done, which may disagree, and one experiment would be measured under the other's arms: keep `plan` in one experiment of the project. |
| `projects.<KEY>.commit_issue_trailer_repos[<n>] must be "owner/name" (got "…")` or `projects.<KEY>.commit_issue_trailer_repos names <owner>/<name> twice` (or, for an entry the refusal does not print, `projects.<KEY>.commit_issue_trailer_repos[<n>] must be "owner/name": …` or `projects.<KEY>.commit_issue_trailer_repos[<n>] names the repository projects.<KEY>.commit_issue_trailer_repos[<m>] names: …`) | Each entry is one repository, written `owner/name`, and one repository is named once: names are compared as GitHub compares them, without case, so a second spelling of one name is the file saying the same thing twice. If an entry contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case, the message gives its position alone. Open the file at that entry. |
| `projects.<KEY>.commit_issue_trailer_repos[<n>] (<owner>/<name>) and projects.<KEY>.commit_issue_trailer_repos[<m>] (<owner>/<name>) name one repository: repository_renames makes … one repository, so the list names it twice; name it once` (an entry the refusal does not print is named by its place alone, with no `(<owner>/<name>)` after it) | A configured rename makes the two entries select the same repository. Keep the one the project uses now and delete the other. |
| `state lock <path> is held by <PROJECT> (pid <n>)` or `<PROJECT> is already running (pid <n>)` | A daemon already owns the state directory or project. Use `legion status <PROJECT>` or `legion legions` to inspect it. |
| `control path <path> is not a socket` | The path intended for the daemon's control socket holds another kind of file. Inspect it before moving or removing it. |
| `control socket path <path> exceeds <n> bytes` | Shorten `state_dir` so the control socket fits the operating system's Unix socket path limit. |
| `write daemon identity at <path>: …`, `sync daemon identity at <path>: …` or `replace daemon identity at <path>: …` | Check the state directory's permissions and available space. Start cannot publish its process identity until the write succeeds. |
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
| `project <PROJECT> is held by another live daemon on this database: <boot>, pid <pid>, host <host>, server session <server pid> since <time>` or `the hold keys of projects <PROJECT> and <OTHER> collide on this database: <boot>, pid <pid>, host <host>, server session <server pid> since <time>` (from `legion start` itself, once its store opened and its tries of the project's hold spanned at least 90 seconds) | Another daemon holds this project on this database, where `<boot>` is the `daemon_boot row <id> (started <time>)` that the holder's session names, `daemon_boot row <id>` alone where its row cannot be read, or `a holder whose session names no boot`, which a daemon that recorded its boot also shows where naming it on its hold failed: if this daemon is to drive the project, stop that one first, with the pid the refusal names, on the pod or host whose name starts with the refusal's host, since the server can cut the host short; a pod and its replacement can share that start and that pid, and the `daemon_boot` row and the server session the refusal names tell the holder apart; where no running daemon is the holder, its server session outlived it: stop and ask the Legion owner; the second text means the holder's session names another project whose key equals this one's on this database, so give one of the two projects a database of its own. |
=======
| `project <PROJECT> is held by another live daemon on this database: <boot>, pid <pid>, host <host>, server session <server pid> since <time>` or `the hold keys of projects <PROJECT> and <OTHER> collide on this database: <boot>, pid <pid>, host <host>, server session <server pid> since <time>` (from `legion start` itself, once its store opened and its tries of the project's hold spanned at least 90 seconds) | Another daemon holds this project on this database, where `<boot>` is the `daemon_boot row <id> (started <time>)` that the holder's session names, `daemon_boot row <id>` alone where its row cannot be read, or `a holder whose session names no boot`, which a daemon that recorded its boot also shows where naming it on its hold failed: if this daemon is to drive the project, stop that one first, with the pid the refusal names, on the pod or host whose name starts with the refusal's host, since the server can cut the host short; a pod and its replacement can share that start and that pid, and the `daemon_boot` row and the server session the refusal names tell the holder apart; where no running daemon is the holder, its server session outlived it, and [Clearing a hold a vanished daemon left](https://github.com/sjawhar/legion/blob/main/docs/kubernetes/one-daemon-of-a-project-on-a-database.md#clearing-a-hold-a-vanished-daemon-left) reads the holder and ends that session; the second text means the holder's session names another project whose key equals this one's on this database, so give one of the two projects a database of its own ([One daemon of a project on a database](https://github.com/sjawhar/legion/blob/main/docs/kubernetes/one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)). |
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
| `capability <name> is open: <detail>; to record a decision, add to legion.yaml: capabilities.decided.<name>: "<reason>"` (after the `Config OK` line, exit 0) | A report, not a refusal: the deployment leaves a worker capability open. The check names the rows the file alone decides — `resource-limits` while a role lacks CPU and memory in both requests and limits, `secrets` while no broker is configured — and the daemon logs the same line at boot for every open row, `model-fallback` included when the probe read `retry.modelFallback` false under your overlay or could not read it at all (the probe's OK line marks that `model-fallback=unread`, the probe pod's log says why), `pool-capacity` when the image probe pod was Unschedulable before it scheduled (the detail counts the attempts that waited and quotes the scheduler's reason), and `repository-cache-room` when a repository cache's last health read carries a failure for lack of space, logged also at the first controller tick after the row opens (the detail names each such cache with its claim, its room and the step that failed, and says that room comes from growing the cache's claim in place and raising `runtime.kubernetes.repository_cache.volume`). Close the gap, or add the `capabilities.decided.<name>: "<reason>"` line it prints to record your decision. `legion state --json` lists every row under `capabilities`, each deployment row carrying `source` (`configuration` or `boot`, and `caches` on `repository-cache-room`). In the daemon's log alone (the check prints no such row), a line without the `; to record a decision` tail — `capability <name> is open: pod <sandbox>/<container> (<role>, <issue>): <fact>`, or `pane <window>:<pane>` under tmux — is a live row (`subagents`, `web-search`, `mcp`, `repository-extensions`, `dispatch-envoy-tools`, `github`) that a running session's own check at its start failed: the daemon logs the fact alone, with the claim, role, issue and locator as the line's attributes, as the session reports ready, then this pod-naming form at boot and at the first controller tick after the set of open rows changed, and `legion state` shows the row `open` with that detail, naming each failing session. The fact is what the session measured inside its Oh My Pi (`web_search is not a registered tool`, `not connected: <server> (<error>)`, `agents the prompts dispatch that the task tool does not resolve: <names>`, `not discovered: <paths>`, `Envoy tools missing: <names>`, `dispatch read failed: <stderr>`, `gh viewer login failed: <stderr>`, or `did not finish within 8 s`, which the `github` row follows with the step `legion gh` was in: `did not finish within 8 s; at <step>, <ms> ms after legion gh started`, or `did not finish within 8 s; legion gh wrote no step`). No `capabilities.decided` line applies: fix what the fact names in the session's environment, and the row heals when that process is relaunched with the gap closed or reports anew at its next boot — a session that booted during a Dispatch, GitHub or search-provider outage reads open until then. The session's own report is under `issues.<KEY>.architect.capabilities` or `issues.<KEY>.workers.<role>.claim.capabilities` in `legion state --json`. |

**At boot, after the check passes**, the daemon checks its GitHub Apps, the cluster and the image.
The key proof under the App's JWT mints no token for an owner; every other step of the boot that
reads GitHub or writes a cache's credential mints the token that step needs. One such step fills a
record that lacks its repository columns, one read per such record bounded at 15 seconds, a read
that fails leaving the record for the daemon to fill later. The one-time rename pass of
`repository_renames` reads GitHub for a pair only while a stored row still names the pair's
`from`: then it reads both role Apps' installations on each of the pair's names that the daemon
holds no answer for (at boot, both) and, where the daemon holds no spelling of the `to`, GitHub's
spelling of it, each read bounded at 15 seconds; once no row names a pair's `from`, the pass reads
nothing of GitHub for that pair. A project with no
repository, or with no default repository, boots all the same, and when no live record names a
repository it logs one line at info, `workflow: no live record of the project names a repository,
so the daemon serves no repository until an issue names one`, which is no fault. Once the API
serves, the daemon prepares each repository its records name, beside the boot: it reads both role
Apps' installations on it, its name and default branch, and Dispatch's webhook App on it.

- **A GitHub App's key is refused.** `prove the <role> App's key by reading its installations: …`:
  GitHub refused the App-level read of that App's installations, so the App's key or its id is
  wrong, or GitHub refuses the App. Correct the App's `app_id` or its key under `github_apps` in
  `legion.yaml`, and start the daemon again. An App installed on no account is no refusal: the
  daemon boots and logs it once.
- **A repository a role App cannot work.** A repository that a record names, and that a role App
  is not installed on or that GitHub does not have, never stops the daemon and changes no record.
  `legion state` prints a `repository <owner>/<name>: <why>` line for it, `legion state --json |
  jq .repositories.live` shows its `apps` and `readError`, and the log says it once (`GitHub's
  answer for a repository leaves it unworkable for now`). The daemon reads the repository again on
  its own, 30 s doubling to 10 min, and the line goes once GitHub answers that both Apps are
  installed. An issue on such a repository that the daemon does not record yet is not admitted,
  and the daemon says why on the issue: install the App, and move the issue to `todo` again.
  A reason that reads `the <role> App's installation on <owner>/<repo> could not be read: …` is
  GitHub not answering, not a missing App: the daemon reads it again on the same backoff. An issue
  handed to Legion on such a repository has nothing said on it, and the daemon recovers it from
  Dispatch's listing once GitHub answers, with nothing to move. A `child-release-stalled` notice
  that names such a repository says which parent to release first: the recovery records no child
  under a parent that is not `todo`.
- **A launch on an issue that names no repository.** `<KEY> names no repository: set the
  repository of <KEY>, or the default repository of project <PROJECT>, in Dispatch`. A claim an
  operator starts on an issue the workflow does not record works the repository Dispatch resolves
  for that issue (its own, else its nearest ancestor's in its own project, else the project's
  default), and this issue resolves to none. Set the issue's repository, or the project's default
  repository, in Dispatch, and start the claim again. The daemon refuses that launch alone and
  stays up. The same launch is refused, naming the cause, when Dispatch does not answer, when a
  role App is not installed on the repository, or when GitHub does not answer its read.
- **A stamped repository.** The daemon compares `projects.<KEY>.commit_issue_trailer_repos` with
  nothing at boot: the loader checks each name's shape and two names of one repository (the table
  above), and a pane stamps a commit when the repository it works is on the list. A misspelled name
  matches no repository, so no commit is stamped for it and no line says so: compare the list with
  the repositories `legion state` lists.
- **Records with no repository.** A log line `workflow backfill: a record is left as it is, without
  its repository columns, and the backfill tries it again` with the cause `Dispatch resolves no
  repository for it: set its repository in Dispatch`: a record written before the record carried
  its repository resolves to none. The boot goes on, the daemon tries the record again, 30 s
  doubling to 10 min and at each boot, and each launch of its issue is refused until it is filled.
  Set the project's default repository in Dispatch, or the issue's own.
- **A record whose work is elsewhere.** The same log line with the cause `Dispatch resolves it to
  <owner/name>, but its pull request #<n> is on <owner/name>` (or `its workspace <dir> is in
  <owner/name>`) `: set the issue's repository in Dispatch to …`: the issue worked in that
  repository, but its own repository or an ancestor's in its own project, set in Dispatch since,
  resolves it elsewhere. Set the issue's repository in Dispatch to the one the cause names, with
  the command it names; the daemon fills the record at its next try.
- **Agent Sandbox is missing.** The refusal names `the Sandbox CRD sandboxes.agents.x-k8s.io` or
  `the Agent Sandbox controller Deployment agent-sandbox-system/agent-sandbox-controller`, and
  whether the API answered 404 or 403. A 403 means the daemon's identity lacks the get the
  [RBAC list](/legion/legion/running-legion/#the-cluster) names.

  ```sh
  kubectl get crd sandboxes.agents.x-k8s.io
  kubectl -n agent-sandbox-system get deployment agent-sandbox-controller
  ```

- **The image probe refuses.** The daemon runs the worker image's plugin load probe and capability
  check in a probe Sandbox, `legion-probe-<project>-<digest prefix>`, and quotes the probe's log.
  The causes it names:
  - the image's plugin speaks another daemon contract than this binary: run the `legion` binary
    from the same commit as the image ([Upgrade](/legion/legion/running-legion/#upgrade));
  - the registry does not have the image (`… failed its probe: the registry does not have image
    <image>: …`, quoting the kubelet's `rpc error: code = NotFound … not found`): the configured
    digest was never pushed, or was pushed to another repository. Point the daemon at a digest the
    registry holds (`docker manifest inspect <image>` answers for one it has); if it does, and your
    nodes pull through a mirror, the mirror lacks it. The probe refuses this once the kubelet has
    met that answer on two pulls, within about half a minute; a pull refused for credentials, a
    network failure or a rate limit is retried instead;
  - an agent's model does not resolve (`task agent <name> … role <role> is not configured`), or its
    key does not work: name the role in your overlay's `modelRoles`, re-run `apply.sh`, and check
    the credential your `models.yml` reads;
  - the probe pod cannot mount the providers Secret (`… cannot mount the providers Secret
    legion-<project>-providers …`): create the Secret with every key `provider_keys` names;
  - the probe pod cannot mount a volume of your `runtime.kubernetes.pod` block that a `volume_mounts`
    entry mounts (`… cannot mount volume "<name>", which runtime.kubernetes.pod.volumes gives it from
    ConfigMap "<name>" …`, or `Secret "<name>"`, quoting the kubelet's `configmap "<name>" not found`,
    `secret "<name>" not found` or the key it could not find): create the object in the daemon's
    namespace, or fix the name or key in the block. The daemon refuses on the kubelet's first
    `FailedMount` (a volume no container mounts is never attempted, so never refused), minutes into
    the boot, and `legion probe-boot` shows the same refusal before a restart; a container waiting
    `CreateContainerConfigError` for an object its environment reads (`… cannot configure its
    container probe (waiting: CreateContainerConfigError) …`) has the same remedy;
  - the probe pod cannot mount a share of your `runtime.kubernetes.pod` block (`… cannot mount volume
    "<name>", which runtime.kubernetes.pod.volumes gives it from PersistentVolumeClaim "<claim>" …`
    or `… from NFS export <server>:<path> …`): the claim is missing from the daemon's namespace
    (`persistentvolumeclaim "<claim>" not found`), or the node's mount failed (`mount failed: …`,
    such as `mount.nfs: Connection timed out` for a server the nodes cannot reach, or `access denied
    by server` for an export it does not have). Create the claim, or check that the nodes reach the
    server and the export exists. `… could not start its container probe over its mounts, which
    gVisor could not read …` is a share the node mounted but cannot read: check the server's export
    and its NFS version. With two or more claims the refusal reads `… cannot mount PersistentVolume
    "<pv>", bound to one of the claims runtime.kubernetes.pod.volumes gives volumes <a>, <b> from …`:
    `kubectl get pv <pv> -o jsonpath='{.spec.claimRef.name}'` names the claim. A CSI driver's
    `Aborted`, `DeadlineExceeded`, `Unavailable`, `ResourceExhausted` or `Canceled` is left to the probe's
    budget while the kubelet retries it; a claim must be `ReadWriteMany`, since every issue pod mounts it from its own node;
  - the image names another NATS user than the daemon's seed: put the agents' seed in the providers
    Secret's `NATS_NKEY_SEED` key;
  - `capability <name> is missing: <detail>` in the quoted log: the image lacks a tool the capability
    check looks for (`chromium`, a language server, `go`, …), or an operator pod env such as
    `PUPPETEER_EXECUTABLE_PATH` names one that does not run. Rebuild the image from a commit whose
    Dockerfile carries it, or fix the variable; the worker-image workflow fails the same way on an
    image that lacks one;
  - `Succeeded without checking the capability list (its legion CLI predates the check)`: the image's
    `legion` is older than this daemon's capability check. Build the image from this daemon's
    commit.
  - `… does not take --session-id (omp-session-id=absent …)`, `… could not read whether its Oh My
    Pi … takes --session-id …` or `… its legion CLI predates the omp-session-id mark …`:
    `runtime.kubernetes.agent_secrets.exchange_audience` is set, so the daemon starts each new Oh My
    Pi role with `--session-id <id>`, and the image's Oh My Pi does not take that flag, or nothing
    shows that it does. The third message comes from an image whose `legion` speaks this daemon's
    contract but prints no `omp-session-id` mark. An image whose `legion` is older than this release
    is refused for its daemon contract instead (the first cause above). Use a worker image with an
    Oh My Pi from the cybermonklabs/oh-my-pi release `v18.18.6-sami.20261117-074351` or a later
    one, and a `legion` from this daemon's release or a later one, or unset `exchange_audience`.
    The Oh My Pi that this release's `.omp-pin` names is that release or a later one, so an image
    built on that pin passes. Under tmux with `dispatch_token_broker: true` each fresh Oh My Pi pane
    starts with `--session-id <id>` too. The boot does not check the flag there: an Oh My Pi without
    it fails the pane's launch with its own error. Point `omp_invocation` or `LEGION_OMP_PATH` at an
    Oh My Pi that takes it.
  - `… does not take --resume-in-cwd (omp-resume-in-cwd=absent …)`, `… could not read whether its
    Oh My Pi … takes --resume-in-cwd …` or `… its legion CLI predates the omp-resume-in-cwd mark …`:
    every Oh My Pi resume carries `--resume-in-cwd`, so the session runs in the issue workspace and
    not in the directory it was saved in, and the image's Oh My Pi does not take that flag, or
    nothing shows that it does. Every deployment needs the flag, since the architect runs on Oh My
    Pi alone. Use a worker image with an Oh My Pi from the cybermonklabs/oh-my-pi release
    `v18.18.6-sami.20261203-024609` or a later one, and a `legion` from this daemon's release or a
    later one. The Oh My Pi that this release's `.omp-pin` names takes the flag, so an image built
    on that pin passes. Under tmux the boot gate refuses the same Oh My Pi: `boot gate: the
    configured Oh My Pi invocation <invocation>, version <version>, does not take --resume-in-cwd …`,
    or `boot gate: the daemon could not read whether …` where its help failed. Point
    `omp_invocation` or `LEGION_OMP_PATH` at an Oh My Pi that takes it.
  - `… refused role <role>'s Oh My Pi overlays: <file> cannot be read: …` (or `Oh My Pi refuses
    <file>: error: …`, quoting Oh My Pi's own error): a file `role_config_files` names for that
    role is not in the mount you gave it, or Oh My Pi cannot parse it. Add the key to the ConfigMap
    the mount serves (an `items` entry too, when the volume lists them), or fix the file or the
    path; `its legion CLI has no -role-config-files` is an image older than the key, built before
    this daemon's commit. Under tmux the boot gate refuses the same way: `boot gate:
    role_config_files.<role>: the <role>'s Oh My Pi would not start: Oh My Pi refuses <file>: …`.

  A model key that fails at boot refuses the boot even when the cause is a passing network blip,
  since the probe cannot tell the two apart. Start the daemon again once the cause is gone.

## An edited instructions file does not reach the workers

A running daemon reads the deployment's `instructions` file, and each declared arm's, again before
every launch, so an edit reaches each role at its next launch. A role that is running keeps the
prompt it launched with until then.

- **The daemon logs `legion daemon launches with the instructions it last read: the file no longer
  reads` at WARN.** The file `file` names was missing, unreadable or blank when a launch read it
  (`error` says which). Launches go on carrying the text the daemon read last. Fix the file: the
  next launch reads it again and logs `legion daemon read an edited instructions file`, or
  `legion daemon reads an instructions file again` when it holds the text the daemon kept.
- **The daemon logs `legion daemon launches with the instructions it last read: its copy could not
  be replaced` at ERROR.** The daemon read the edit but could not write its own copy under the state
  directory, which the prompt is composed from (`error` names the path and the cause). Launches go
  on carrying the old text while the old copy is still there. Never delete the copy yourself: while
  the write fails, each launch whose prompt reads that copy fails to compose it. For the deployment's
  copy that is every launch, the controller's included; for an arm's copy, the memory block's among
  them, it is each launch of a unit drawn into that arm. Fix what `error` names:
  - `permission denied`: give the daemon's user write access to the copy's directory.
  - `file exists`: a directory stands at the copy's path, so the old copy is already gone and each
    launch that reads it fails. Remove that directory.
  - `not a directory`: a file stands where the copy's directory should be. Remove that file.
  - `no space left on device`, `disk quota exceeded` or `read-only file system`: free space or
    quota on the state directory's volume, or remount it writable.

  The next launch writes the copy and logs the edit.
- **The daemon logs none of these lines, and the edit is still not in a new launch's prompt.**
  Under Kubernetes, check how the daemon's pod mounts the file: the kubelet updates a ConfigMap
  mounted as a directory, but never a file mounted by `subPath`, so the daemon goes on reading the
  text of its pod's start. The kubelet also takes up to its sync period, about a minute, to update
  a mounted ConfigMap.

The daemon logs each refusal once, so a launch with no new line carries the same text as the last.

## The daemon stops

| It says | What to do |
| --- | --- |
| `pid <n> is running and its control endpoint <path> does not answer (…)` | Check the cause in parentheses and the daemon's supervisor. `legion stop` signals no process when the endpoint does not answer. |
| `control identity mismatch: want …, got …` | The socket answered with another daemon's identity. Check the registry and the state directory before stopping either daemon. |
| `pid <n> belongs to a daemon of the previous release` | Stop that daemon through its supervisor once; this release does not signal the PID in its registry entry. |

When `legion stop`, SIGTERM, a rollout or a node drain stops the daemon, it logs `legion daemon stopping`, with
`deciding` naming each claim whose decision is in flight and its event. It cuts short every
relaunch it started itself and, once it is ready, the boot steps still running. A request in
flight from the operator or an agent gets up to 8 seconds to finish, so a stop whose agent is
already exiting is recorded. An operator request that would
change a claim and that the daemon accepted before the stop began, but had not started deciding,
is answered `503` (`<request> refused: the daemon is stopping; ask again once it is back`); one
sent once the stop has begun gets the same 503, or finds no daemon listening once the daemon has
closed its API listener. Repeat either once the daemon is back. It logs `legion daemon stopped`
once it has recorded the boot's end. It waits at most 10 seconds for its own work before it records
that, so it stops well inside a pod's termination grace. It ends no agent: the next boot re-adopts
every pod or pane still running and relaunches each launch the stop cut short.

A signal that comes before the daemon is ready ends the boot step under way when that step runs on
the signal's context, as the plugin gate, the store's open, the GitHub Apps' key proof, the image
probe and the NATS and Dispatch readiness checks do; a step that runs on the boot's own budget, as
migrating the store does, is not cut short and runs to its end, within 30 seconds. A daemon with the
workflow (`dispatch_url` set) records its boot once its key proof has passed, before its image
probe and its readiness checks: a signal during the record leaves no boot, and a signal after it
leaves a boot it stamps as it stops, which `daemon.boots` counts; a daemon without the workflow
records no boot before it is ready. The daemon stops at the step the signal ended, at the next step
that runs on the signal's context, or once it is ready, and stamps any boot it recorded.

- **`legion daemon stopped draining the API`.** A request was still in flight after those 8
  seconds. The daemon cut it short, the caller got an error, and the next boot takes its claim up;
  repeat the request once the daemon is back.
- **`legion daemon stopped waiting for its work`.** Some of the daemon's work had not ended when that
  wait ran out, which takes a call into a process that does not answer; `deciding` names each claim
  whose decision was still running, with its event. The daemon stopped anyway, and the next boot
  takes those claims up.

## The controller

- **The daemon logs `controller not registered; run legion controller start`.** Nobody is running
  the controller. Start it ([Start the controller](/legion/legion/running-legion/#start-the-controller)).
- **The daemon logs `controller not registered; run legion controller start only under controller:
  operator; this daemon launches its own controller and relaunches it`.** The controller the daemon
  launches has not registered, or its session is gone. The line's `claimState` says where its claim
  is: `launching` while a launch is in flight or its launch is held, for its failed launches or
  for a failure budget, `failed` or `queued` while the daemon waits to retry it. For a launch that
  keeps failing, see "The daemon-launched controller keeps failing" below.
- **`legion controller start` is refused: `this daemon launches the project's controller itself
  (controller: daemon), so legion controller start has none to start`.** The daemon runs its own
  controller, as a pod in the cluster or a pane under tmux; reach it through Dispatch instead.
- **The daemon-launched controller keeps failing.** `legion claims list` shows its claim,
  `legion-<project>-controller`, and the daemon logs why each launch failed, when it retries a
  failed one, and, once a failure budget runs out, when it launches the held controller again
  (`supervise: the controller's failure budget ran out`, in the log lines below).
  `kubectl -n <namespace> describe pod legion-<project>-controller` and its logs show the pod's own
  side.
- **The daemon refuses to boot: `stop legion-<project>-controller, the controller an earlier boot
  under controller: daemon launched, since this daemon leaves the controller to its operator
  (controller: operator): …`.** `legion.yaml` was switched back to `controller: operator`, and the
  daemon could not stop the pod it launched before; the end of the line says why (most often the
  cluster refused the Sandbox's deletion). The refusal leaves the pod and its registration as they
  were. Fix the cause and start the daemon again, or set `controller: daemon` back, which re-adopts
  that controller with its registration, grants and wakes still working.
- **The daemon refuses to boot: `end the registration of legion-<project>-controller, the controller
  an earlier boot under controller: daemon launched, since this daemon leaves the controller to its
  operator (controller: operator): …` (or `read the controller record to end the registration of
  …`).** The daemon stopped its controller's pod but could not write the controller record; the end
  of the line is the store's error. Start the daemon again once Postgres answers: the next boot finds
  the claim queued, running nothing, and ends the registration before it serves anything. The record names the
  stopped pod's session until then, but no refused boot serves the state; it shows as the state's
  `controllerLocator` only if you set `controller: daemon` back before an operator boot succeeds.
  Nothing can act as that session, since the process that held its registration secret ended with
  the pod; the pod's Secret held no registration secret, only its boot token, which an operator's
  daemon refuses (409), and the launch's Envoy and Dispatch bearers.
- **`… the daemon answered 403 Forbidden: Invalid operator token — the operator token does not match
  the daemon's operator_token_file`**, or **`…/legion/v1/state: the daemon answered 403: {"error":"Invalid
  state read credential: …"} — the operator token does not match the daemon's operator_token_file`**.
  Your `operator_token_file` holds a different value than the daemon's.
- **`legion state` answers `the daemon … answered 403: {"error":"Invalid state read credential: …"}`.**
  The state and an issue's record answer only a credential of the daemon (daemon API contract
  entry 20261130025255). Run `legion state` with `--operator-token-file <file>`, or with `--config`
  naming a `legion.yaml` whose `operator_token_file` holds the daemon's operator token. In an
  agent's pane, read the issue's record through the `legion` tool's `read_record`, or the state
  through the controller's `read_state`, which present the session's own registration.
- **`legion state` answers `503: {"error":"state changed while reading"}`.**
  The state version changed during each of the daemon's three attempts to take a consistent snapshot.
  Run `legion state` again to read a new snapshot.
- **`could not reach the Legion daemon at <daemon_url>: …; is the port-forward running?`** Fix
  `daemon_url`, pass `--daemon-url`, or start the tunnel; the command never tries another address.
- **`… is readable by its group or others (mode 0640); chmod 0600 it`.** The operator token and the
  NATS seed must be readable by you alone.
- **`stdin is not a terminal: Oh My Pi would run headless print mode, …`** Run
  `legion controller start` at a terminal. With no terminal, Oh My Pi would run the controller's
  start command headless, after the daemon had already revoked the running controller, so the
  command refuses before it asks the daemon for anything.
- **`unknown key "<key>" in the controller configuration; …`** The controller reads its own small
  file, not `legion.yaml`; compare with `deploy/kubernetes/daemon/controller.yaml.example`.
- **The plugin refusal.** `legion controller start` probes your Oh My Pi before it asks the daemon
  for a controller credential, and refuses one that does not load Legion's plugin or loads one speaking another
  daemon contract. Install the plugin from the same image as the daemon.

Whether the daemon sees a controller:

```sh
legion state --config legion.yaml --json | jq .controllerLocator
```

## An issue does not start

The daemon answers this itself for every issue that is not working now, in `why` on the issue:

```sh
legion state --config legion.yaml --json | jq '.issues["<KEY>"] | {why, waitingLine}'
```

`why.state` is `waiting` for an issue in the admission line or waiting in `verifying` for Dispatch to verify its close.
`blocked` names a Dispatch blocker or open child, and `unlisted` covers an issue that the record holds in the workflow and no admission list places.
`why.reason` explains the state.
An answered root in the admission line reads `waiting`.
An issue at work whose worker runs, one `held` and a root
whose ask a person has not answered yet, which `waitingOn` answers for, read nothing. Neither
does an issue the record does not hold in the workflow (`done`, `backlog`, `icebox`,
`triage`). For a daemon release older than contract 85, use the fallback list below.

If `why` names a blocker, check its status in Dispatch.
The issue waits for the blocker to reach `done`.

Check, in order:

1. **The label.** The issue must carry the Dispatch label `legion`. A root without it is never
   admitted, whatever its status.
2. **The status.** A root runs from `todo`. In `triage`, a person's `legion` label is queued by the
   daemon, and the root moves to `todo` itself; a label a session set waits for the controller. A
   root the daemon recorded that a person moved back to `triage` is never queued again: it runs
   again only from `todo`. In `backlog` or `icebox` it does not run.
3. **The project and its repository.** The issue's project must be the daemon's, under `projects`
   in `legion.yaml`. The issue may name any `owner/name`. An issue
   whose repository resolves to none, or to one a role App is not installed on, is not admitted: the
   daemon says why on the issue (`Legion did not admit this issue: …`), once until the cause
   changes. For one that resolves to none, set the issue's repository (the issue header's
   Repository picker, or `dispatch issue-update --repo owner/name`), or the project's default
   repository, in Dispatch; for the other, install the missing App. Then move the issue to `todo`
   again. A child of a tree is told the same way, and the architect that owns its parent
   (the tree's architect when its parent is not recorded in the tree) gets a `child-not-recorded`
   notice.
4. **The slots.** When every slot is taken the issue waits its turn:

   ```sh
   legion state --config legion.yaml --json | jq .admission
   ```

   `active` lists the issues holding a slot, roots and children alike.
   `waiting` lists the issues in line, `trees` lists the roots of the live trees, `cap` is
   `admission_cap` (which counts only holders that are not P0), `p0Holders` counts the holders
   that are P0 outside `cap`, and `p0Bound` gives the P0 bound in force.
   A P0 issue needs no free regular slot and starts outside `cap` while below any P0 bound.
   Under a plan that names no role, a parent whose own first phase waits for its open children is in `blocked`, with each child it
   waits for.
   So is a parent in phase `awaiting_children`, whose phases had started: it holds no slot, `held`
   names it `awaiting_children`, and it goes on by itself once no child under it is open
   ([Concepts](/legion/legion/concepts/#trees-and-the-architect)).

   Each waiting issue's `waitingLine` says where it stands and why.
   `priority` gives the decision's band, not the issue's own priority, and only in a decision of a Dispatch release before the one board order.
   `partPlace` and `partLength` count within the same band and part.
   `holdsSlot` is true when the issue already holds a slot.
   The entry carries `since` for returned work, or `ownRank` and `rootKey` for a new start.
   The entry also carries `reason`, the daemon's
   own sentence. Plain `legion state` prints that sentence for the first ten waiting issues under
   the `admission:` counts, each line reading `<KEY> <place> of <N>, <part>: <reason>`, and then
   `and <N> more`. It prints `waiting line: none` while nothing waits, and `waiting line: the
   daemon sent no reasons at this caller's contract` where the daemon served this caller no
   sentence.
   Dispatch's delivery rank decides the order: one board order across projects, where no
   priority and no project orders an issue.
   Within each band, returned work stands before new starts, oldest first.
   Dispatch decides one band, `board_rank_alone`, and `waitingLine.priority` is then absent; only
   a Dispatch release before the one board order decides priority bands.
   Check `admission.rank.unread` or the `rank:` line if the daemon starts nothing from the line.
   While Dispatch's decision is not current, the daemon asks Dispatch for a new decision.
   It still starts the issues that the last decision ranks, in that decision's order.
   It starts no issue that the last decision does not rank.
   Where `admission.rank.unread` says `Dispatch has no delivery-rank route: it runs a release before the reader release`, the daemon still starts the line, in the order it used before the reader release, priority first.
   It logs `delivery rank fallback` at each such read.

5. **Someone else holds it.** A root's architect's first act is to claim the root in Dispatch.
   When a person or another session already holds that claim, the root's architect starts nothing
   and asks the holder, on the root, to release it or take the issue back; the tree keeps its slot
   meanwhile. A child's own architect claims nothing in Dispatch.

## A worker cannot prepare its task branch

Read the worker's `legion working-copy` error. Check the repository, branch and start revision
in its brief. For `--from`, use the first input commit in the brief, or the default branch tip
if there are no inputs. The command creates a missing branch through the GitHub REST API.
If GitHub refuses branch creation, check the Implement App's permissions (`Contents: Read and write`) and
the ruleset on that branch. Do not force a push to create the branch.

For a task with an implementation step, merge the exact commits in the brief. Resolve conflicts
on the task's branch.

## A tree waits on a person

When a root's architect asked a person a question on the root and nothing else of its tree runs,
its phase is `awaiting_person`: it keeps the slot it took when the daemon started it, while its
architect stays live to read the person's comments and replies. Read the wait:

```sh
legion state --config legion.yaml --json |
  jq '.issues["<KEY>"] | {phase, waitingOn, designGate, gatedSteps}'
```

`waitingOn.kind` is `ask` for a wait on a question, with `waitingOn.ask` the question, or `gate`
for a wait on the spec's approval, with `gateVersion` and `artifactId`; `since` is Dispatch's time
of the hand-back the wait began at. `answeredAt` means the wait was answered, and `answeredBy`
names how — not always by a person: `ask` or `reply` (a person's act on an ask of the root),
`changes_requested` (a person's changes request on the spec), `version` (a newer spec version once
the approval request is on the architect's turn), `closed` (a session or anyone else who is not a
person closed the question), `turn` (a session handed it back to the agent's turn), `retracted`
(Dispatch's settlement), and `approved` also when the spec's gate stands open with nobody's
approval on a deployment that gates no step, or when the last gated step was taken out of
`gates.design` while the root waited on it. The root is in `admission.active` throughout, since an
issue in `awaiting_person` keeps its admission slot
([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label));
once it is answered it stands in `admission.waiting` too,
within its band of Dispatch's delivery rank, among the issues whose work came back, oldest first, until the pass that resumes it. That resume
takes no further slot, so it happens however full the cap is, whether or not the design gate has
opened. While the root stands in the line, `waitingLine` on the
issue gives its place in the line and the line's length, its `part` `returned`,
its `kind` `answered`, its `holdsSlot` true and a `reason` saying a person answered it and that it holds
its slot already, and its `why.state` is `waiting`.
`waitingLine.priority` gives the decision's band only in a decision of a Dispatch release before the one board order.
If the last decision does not rank the root, such as when it was answered after that decision's read, the root waits behind the issues the decision ranks until the daemon reads the next decision,
and the root's `reason` says that Dispatch's last delivery rank decision does not rank it, so it waits behind the issues that decision ranks.
If no decision ranks the line, the daemon lists the waiting issues but starts none of them from the line, this resume included,
and the root's `reason` says that the daemon starts no issue from the line until it reads Dispatch's delivery rank decision.
Where Dispatch serves no delivery-rank route, the daemon resumes the root in the order it used before the reader release,
and the `reason` says that Dispatch serves no delivery-rank route, so the line takes the order before the reader release.
Nothing is sent to its architect about
the wait, and the daemon resumes the root by itself on that pass, so neither the
place nor the wait is anything to act on.
Do not park it or
start it by hand. Without `answeredAt`, check, in order:

1. **The question is still with the person.** `dispatch read <KEY>` shows the root's asks. A
   person's answer, resolution or reply on any ask of the root wakes it, whichever ask the wait
   names, and so does their approval or changes request of the spec, or the spec's gate standing
   open (`designGate.approvedVersion` equal to `currentVersion`) on the next admission pass. A
   question Dispatch retracted or a session closed, or one a session handed back to the agent's
   turn, wakes it once nothing else is with the person. An agent's answer or resolution of another
   ask never wakes it, nor does a person's act from before the wait began.
2. **The hand-over label.** A root whose `legion` label was taken off is not resumed: the daemon
   takes it out of the workflow (`phase: done`) and tells nobody; `legion state` shows the root at
   `phase: done` beside the status it ran with. Put the label back and set the root to `todo` to
   queue it again.
3. **The Dispatch claim.** `dispatch read <KEY>` shows `Claimed by:`. A claim held by a person or a
   session outside the tree stops the resume and takes the root out of the workflow the same way:
   Legion never resumes work another owner took. Release the claim, then `todo` with the label
   queues the root again.
4. **An answer the daemon never saw.** When `dispatch read <KEY>` shows the person already
   answered after `since` and none of the above holds, the answer's event never reached the
   daemon, and nothing re-reads a waiting root's asks until the next boot. Restarting the daemon
   (`legion restart`) catches the root up from its catch-up cursor: the boot applies the root's
   Dispatch event log after the cursor, with the root held until the whole window is in, then
   decides it once. A restart does not read an answer recorded before the root's first catch-up
   on this release, for a root recorded before the catch-up cursor existed and given no work
   since: that first catch-up only sets the cursor to the issue's latest sequence and replays
   nothing, and a boot whose read of the root Dispatch refused leaves it with no cursor, so the
   next boot's catch-up is that first one. In that case, or without a restart, have the person (or
   anyone acting as them) add a reply in the thread of any ask of the root, one that leaves the
   turn with the agent: that new act wakes the root on its own event.

A root whose design gate the daemon records while the approval request waits on the person is in
`awaiting_person` with `waitingOn.kind` `gate`, once nothing else of its tree is at work; one still
`admitted` waiting on its design gate stays there for one of the reasons above, or because
Dispatch shows the request on the architect's turn (a reply or a newer version since the request),
when the architect has nothing handed to the person.
It keeps its slot there,
unless its gate has opened once and it waits on another issue
([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
A root waiting on its gate at a daemon's deploy
is recorded as waiting at that daemon's first boot, keeping its slot. The gate stays closed until a person approves the
spec at its current version; `designGate.approvedVersion` is `null`, or lower than `currentVersion`,
until someone approves the latest version from the document's header or the Inbox. An approval of an
earlier version does not count: the spec changed since. The gate holds the tree's start and its
merger's start, and work already in flight goes on. `gatedSteps` carries one entry for each step
that holds the tree, each with its own `artifactId`, `currentVersion`, `approvedVersion` and
`status` (`unregistered`, `waiting`, `approved`, `changes_requested`, and, recorded before this
release only, `open_on_basis` or `pending_on_basis`): one per step `gates.design` lists, then
`criteria` where the deployment's list names `spec` and not `criteria` and the daemon holds a
`criteria` record of the root. The tree waits until every entry reads `approved` or
`open_on_basis`, and `designGate` beside it is the `spec` step's record alone.

Nothing registers a design-gate step: Dispatch reads the approval of the issue's documents itself.
The person approves the document in Dispatch, and the work that needs that approval starts then.
The daemon's former registration route, `POST /legion/v1/gates/register`, answers every request
`410 ROUTE_REMOVED` with this message and records nothing; an older plugin that still calls the
route shows the message to its agent:

```text
This route is removed: Dispatch reads the approval; there is nothing to register. Request approval of the issue's documents in Dispatch. Legion starts the work that needs the approval when a person approves.
```

A step on an ancestor's approval, recorded before this release only, reads `open_on_basis`: it is
open, and no person approved the root's own version. `basis` names the ancestor `issue`, its
`artifactId`, the approved `version`, the `approver` and `approvedAt`, and `approvedVersion` is the
root's version that the step was recorded at. A step that reads `pending_on_basis` is closed until
a person approves the ancestor's version that `basis` names; `basis.askId` is the open approval
request, so read that request on the ancestor, not an approval request on the root. A root that
leaves the workflow ends the wait. The daemon then drops the read of the request it had queued, and
a read that runs after the wait ended reads nothing of Dispatch. On a root, `treeRuns` says whether
its tree runs: `false` on a root that lingers, or that waits in the line for its tree to open after
a re-admission, whatever its architect's claim reads.

<a id="an-approval-that-opened-no-gate"></a>**An approval that opened no gate.** A gate opens only
on an approval that Dispatch records as a person's, or on Dispatch's carry of one
([The design gate](/legion/legion/concepts/#the-design-gate)). Dispatch records an approval as a
person's when its actor is of kind `user` with an id and its review is of kind `person`. A review
whose record holds no kind reads as `person`, the default of Dispatch's column. Any other approval
opens no gate, ends no step's wait on an ancestor's approval and queues no parked root. For each
such approval the daemon writes the info line `intake: an approval Dispatch does not record as a
person's opens nothing`: once when it applies the approval's event, and once for each of its own
reads of Dispatch that shows the approval. Those reads are the gate seed's, the pending-basis
seed's, the design news, and the read of an issue's Verification document that the judge of its
close makes. The line has these fields:

- `issue` and `artifact`: the issue and the document that the review is on.
- `version`: the version of the document that the review is of.
- `actor`: the reviewer as Dispatch records it, as `<kind>:<id>`. `session:<id>` is an agent
  session that approved with its own credential, `github_app:<slug>` is a GitHub App, and an empty
  value names nobody.
- `review_kind`: the review's kind as Dispatch records it. It is `person` on an approval made
  through Dispatch's review route, whoever made it, so on a line with `person` the actor is the
  cause. It is `plan_review` on a plan review's approval, an empty string where Dispatch's record
  holds `kind` as null or as a value that is no string, and null where the record holds no `kind`.
- `carries_version`: the version of the approval that the review is Dispatch's carry of, or null
  for a review that is no carry. `carry_known` says whether Dispatch sent the `carries_version` key
  at all: it is `false` from a Dispatch that does not serve it.
- `seq`: the sequence of the review's event in the issue's Dispatch event log. A line about a
  review from a document's list of reviews has no `seq`.
- `read`, on the lines of the design news and of the close's read only: the read that showed the
  review. The design news writes `design_news`, with `tree`, the root of the tree whose news it is,
  and with no `issue` and no `seq`. The close's read writes `close_checks`, for the approvals of the
  issue's Verification document that it passed over when it read the newest version a person
  approved.

To open the gate, a person approves the current version, from the document's header or from the
approval question in their Dispatch Inbox.

<a id="a-dispatch-event-that-dispatch-does-not-store"></a>**A Dispatch event that Dispatch does not
store.** Before the daemon acts on a Dispatch event from the `ENVOY_NOTIFICATIONS` stream, it
reads that event back by the number in the envelope's `event_id` (`dispatch-<id>`).
It reads an issue event on the issue feed named by the message's subject.
This includes a watched foreign issue's event that can invalidate the delivery rank decision.
It reads a project update on Dispatch's global event log, which includes events of every owner.
The daemon applies the stored event, not the delivered payload.
A rank cue's `processed_events` id is `rank:<project>:dispatch-<n>`, where `<project>` is the daemon's own project.
The envelope's id is still `dispatch-<n>`.

An empty issue-feed answer (`[]`) confirms that Dispatch stores no event of that id on that issue.
On the global log, a first event whose id is higher than the requested id confirms a gap below the safe horizon.
No later write can fill that gap.
In either case, the daemon acknowledges the message, applies nothing and writes no processed marker.
It logs the warning `intake: a Dispatch event that Dispatch does not store was dropped`.
The fields are `event_id` (the envelope's id), `issue` and `project` (the subject's owner; the other is empty),
`seq` (the sequence the delivered payload claims), `subject`, `stream_seq` and `delivery_seq`.
The line's `dispatch_answer` is `[]` for an issue-feed miss, or says the global log's first id is higher.
An `event_id` that is not `dispatch-<n>` names no event, so the daemon drops it without a read.
That warning has `reason` instead of `dispatch_answer`.

Read an issue event yourself, with the warning's `issue` as `<KEY>` and its envelope id's number as `<id>`:

```sh
dispatch api --path '/api/v2/issues/<KEY>/events?ids=<id>' | jq .items
```

For a project update, read the global log instead.
Replace `<id - 1>` with the envelope id's number minus one:

```sh
dispatch api --path '/api/v2/events?after=<id - 1>&limit=1'
```

The page's `items` holds the first event after `<id - 1>`.
A `400` with `POSITION_INVALID` means that `<id - 1>` is above every event id Dispatch has written, so it stores no event of that id yet.

An empty global-log page proves neither a hit nor a gap, because the log stops at its safe horizon.
The daemon treats it as a failed read and retries until the event becomes readable or the intake gives up at its bound.
Retries and the give-up write no `processed_events` row.
The real cue of that id can still invalidate the rank decision when Dispatch stores and delivers it.

Dispatch publishes an event only after it stores it, so an event that Dispatch published never reads as not stored.
For a confirmed miss, find which NATS users can publish on `notifications.dispatch.issue.>` or `notifications.dispatch.project.>`.
A replay takes the same read.
A confirmed miss closes its give-up record as `no fact`, with `replay` on the warning instead of `delivery_seq`.
A failed read drops nothing: the delivery fails with `read the Dispatch event back` and comes again
([A message the intake gave up](#a-message-the-intake-gave-up)).

## A parked tree did not come back after a decision

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
A root in `backlog` or `icebox` runs again when a person sets it to `todo` with its `legion` label
on, when a person asks the controller to start it, when a person approves its spec and it keeps its
`legion` label and has no parent or a parent of another project (the daemon then sets it to `todo`
itself; an approval Dispatch
carries from an earlier one does not count, and neither does an approval the daemon applies after
the root's status changed again, because it reached the daemon late or the operator replayed it),
or, when the controller parked it for a hold of its own, once the controller judges that a
person's decision gives its work a next step or its walk finds the hold's cause gone or its event
happened. The controller marks such a park with a comment on the root that begins
`Parked by Legion while it waits on:`. First find whether the daemon kept the decision for the
tree's next architect. Its JSON log names the issue and the root on each of these lines but one,
which the list says:

- `outbox parked decision kept for its tree's next start` or `workflow: a person's decision on a
  parked tree is kept for its tree's next start`: the daemon keeps the decision, and the
  architect of the tree's next start or catch-up is told of it. No controller is told: when the
  decision gives the root a next step, a person sets the root to `todo`. A changes request that
  the person's approval followed is not kept: a queued one ends with `workflow: a queued changes
  request finished unpublished at its generation's clear: the person's approval followed it`,
  which names the approved version.
- `workflow: a person's approval of a parked root is older than a change of the root's status; the
  root is not queued as their handover` (a warning with `approval_seq`, `status_change_seq` and
  `kept`): the root's status changed after a person approved its spec, so the approval queues
  nothing. `approval_seq` is the Dispatch event of the approval, and `status_change_seq` is the
  later event that changed the status. `kept=true` says that the daemon kept the approval for
  the tree's next architect. For a root the daemon does not record, `kept` is `false` and the
  warning is all that is left of it. Set the root to `todo` to run it.
- `outbox parked decision not relayed: the person's approval followed it`: the person approved
  that version or a later one after the decision, so the daemon does not keep a decision the
  approval replaced. The line names the approved version. The same rule ends a changes request
  queued for a tree's own architect, with `outbox changes request finished without publishing:
  the person's approval followed it`, the one line here that names the issue and not the root.
- `outbox parked decision not relayed: the gate no longer holds the approval it reports`: the
  decision is an approval, and the gate holds it no more: a later changes request cleared it, or
  the step's record now names another document. The line names the approval's version.
- `outbox parked decision not relayed: a newer changes request of its document replaced it`: a
  later changes request of the same document is kept under the same reference, so the tree's
  architect is told that one and not this one. The line names the reference and the version.
- `outbox parked decision not relayed: it names no person`: the gate opened on a deployment that
  gates no step, so no person made the decision.
=======
A root in `backlog` or `icebox` runs again only when a person sets it to `todo` with its `legion`
label on. No decision on its tree does that, whoever parked the root: a person's answer, reply or
resolution on one of its asks, and a person's approval or changes request of its spec, leave its
status as it is. The daemon writes no status for the decision, copies it to nobody, the controller
included, and opens no ask about a restart, and the controller moves no parked root back to
`todo`. Dispatch keeps the decision where the person made it. After the person's `todo`, the root
takes its place in the waiting line and its architect starts once. Its first task names the root
but not the decision, and ends with `Read the tree's questions, answers and approvals in Dispatch
before continuing.` When the root's design gate holds the person's approval of an older version of
the spec than its current one, the task also names both versions and tells the architect to request
approval of the current one. So set the root to `todo` to run it. The daemon's JSON log shows what
it did with a decision on a parked tree:

- No line, for any decision on a parked tree: an answer, a reply or a resolution on one of its
  asks, or an approval or a changes request of its spec. The daemon gives each Dispatch event of
  the tree's issues to its issue worker, which acts on none of these decisions.
- `outbox notice finished undelivered: its architect stopped with its finished tree`: a notice for
  the tree's architect that was queued before the park met the parked tree, and nobody is told.
  The line before it names the issue and the root and begins `outbox parked decision`. For a root
  in `backlog` or `icebox` it is `outbox parked decision not relayed: its tree hears it`, though
  no architect hears it then. `outbox parked decision handled
  before under this key` says the same notice came through before; `outbox parked decision not
  relayed: its root has no record` says the daemon keeps no record of the root; and `outbox parked
  decision not relayed: the person's approval followed it`, `outbox parked decision not relayed:
  the gate no longer holds the approval it reports` and `outbox parked decision not relayed: a
  newer changes request of its document replaced it` say that a later act on the spec replaced the
  decision.
- `outbox changes request finished without publishing: the person's approval followed it`, naming
  the issue: the person approved that version of the spec or a later one after the changes
  request, so the notice ends before it reaches the tree. When the person's `todo` re-admits the
  root before the row runs, the clear of the tree's old generation ends it instead, with
  `workflow: a queued changes request finished unpublished at its generation's clear: the person's
  approval followed it`. Both lines name the approved version.
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
- `outbox parked decision not relayed: its root is not parked` or `workflow: a decision on a
  lingering root someone moved back into the workflow is not relayed`: someone moved the
  lingering root back to a status of the workflow (`in_progress` and the like), so it is nobody's
  parked tree.
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
- `outbox parked decision not relayed: its tree hears it` or `outbox parked decision not relayed:
  its root has no record`: the tree runs and its architect hears the decision, or the daemon keeps
  no record of the root.
- `outbox parked decision handled before under this key`: the same notice came through again (a
  copy that an earlier release queued, or a run of its row again); the first line logged under that
  key says what became of it.
- `outbox parked decision kept for its root's start, which waits for its slot` or `workflow: a
  person's decision on a tree waiting for its slot is kept for its architect's start`: the root was
  set to `todo` already, and its architect's start names the decision.
=======

After the person's `todo`, while the root waits for its admission slot:

- `outbox parked decision kept for its root's start, which waits for its slot` or `workflow: a
  person's decision on a tree waiting for its slot is kept for its architect's start`: the root is
  `todo` already, so its architect's start names the decision.
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
  The daemon keeps the decision under the issue it was made on, so the architect it is owed to is
  the one of the tree that issue stands in now: a child handed over into a tree of its own, an
  orphaned child, a queued root adopted into a live tree, and a member of a closed or a parked
  tree that a release adopts (a parked tree's member with every issue of that tree beneath it)
  each take what was decided on them with them. It is kept until the one start or catch-up that
  names it has told an architect of that tree — a catch-up at its publish, a start's task at the
  moment the turn that takes it starts — and one that reaches no architect hands it to a fresh
  catch-up of that tree's current architect (`outbox start finished without giving its claim the
  task; the decisions it named are handed over`), or leaves it for the next start while the tree
  is parked.
- `outbox parked decision not relayed: it names no person`: the gate opened on a deployment that
  gates no step, so no person made the decision.
- `workflow: a session's decision on a tree waiting for its slot is not kept`: an agent wrote it.
  It stays on the ask for the person who asked.
- `supervise: the root of this task's tree has no architect to hear it; the task stays pending`: a
  root architect's start task met a parked, lingering or waiting tree. It is sent when the tree's
  next start runs; nothing to do.
- `supervise: this held task is written again as the record stands at this send, without any item
  that is no longer this tree's to tell now`, or `supervise: nothing this held task named is this
  tree's to tell now; it is retired rather than sent`: while the task waited, the record moved under
  what it named, and the send writes it again from the record as it stands then.
  It drops an item for reasons such as these: the person's later word superseded it; the step's
  gate now stands open while it holds the kept approval it named, opened by the person's approval
  or by an ancestor's approval while the gate keeps the person's apart, so no approval is owed for
  it; the step of the kept approval it named was told open and a newer version of its document
  still owes Dispatch's digest, so the send withholds that approval and keeps it for the tree's
  next start or ready, which names it once the digest reports the approval not current; the
  deployment no longer gates the step of that approval; or it was decided on an issue that left
  this tree. A rewrite can also drop nothing, where the kept approval it names is now named at a
  later version of its document. What left is owed to the tree it stands in now, whose architect
  is written a catch-up naming it at once; nothing to do.

## An agent keeps failing

**A model provider error does not stop the issue.** A turn that ends in an error the model's
provider returned keeps its task: the daemon sends the same task to the same session again after 30
seconds, then 60, then 120, doubling to at most 10 minutes between sends, with no attempt limit and
no new session. Each such turn logs the warning `supervise: the turn this task's prompt ran ended
in a provider error; the task is kept and sent again`, which names the model, the HTTP status and
whether the provider marked the error retryable, and the send that follows it logs `supervise: this
provider error can clear; the task goes to the same session again after a wait`, with the attempt
and the wait. The re-sent prompt tells the agent the turn stopped, names the HTTP status the
provider answered when it answered one, and carries none of the provider's own words.
A content filter is sent again because Oh My Pi's router has already cooled the model that refused, so while that model is still cooling, the next prompt goes to the next model of its fallback chain that is not cooling.
OpenAI's refusal coded `cyber_policy` is the exception: nothing cools the model for it, so the router chooses the model of the next prompt as it does for any run (below).
A 429, a 408, a 401, a 403, a 5xx and an error the provider answered no status for are sent again too: a credential error is the fleet's rather than this claim's work, so it climbs the ladder like any other and the `provider-errors` notice at six (below) is what tells a person.
A session that
reached Oh My Pi's cost cap (`session.maxCost`; Oh My Pi gives the result the code `cost_cap` and
sends no request) climbs the ladder too: the re-sent prompt and the notice name the cost cap, and
the next send after a person raises the cap goes through. A turn that no model the session may
use can serve (Oh My Pi's router gives the result the code `no_route` and sends no request: each
model of the chain is above the effort cap or held back by spent usage or a usage reserve) climbs
the ladder too, and the re-sent prompt and the notice name `no model this session may use can
serve its turn (no_route)`. pi-legion reports such a run, and any run Oh My Pi ended before its
first request with no reply, as refused, so a clean report no longer ends the run of errors before
the notice at six. A newer
task for that claim replaces the one the error took back and is sent at once, so it does not wait
out a ladder that reaches ten minutes a step; while that claim's session is being compacted it
waits for the compaction's end instead, as everything the claim is owed does. An update round
waits for none of this: the daemon publishes the round's message to the role's own topic, and the
round ends at its bound whether or not a turn of that role succeeds.

**One provider error fails the claim**: an error whose HTTP status is a client error, 400 to 499,
that is none of 401, 403, 408 and 429, and that does not carry the code `cyber_policy` (below). A
malformed request is the case it exists for. The claim fails with `why` reading `a provider error
that cannot clear ended this claim's turn: <cause>`, where the cause names the status or, for a
cost cap or no route, the class Oh My Pi gave the error, and the
workflow decides how to handle that failure, as for any failed claim. The claim's own
record carries that failure under the cause word `provider_error`, with the same sentence as its
`detail`.

**OpenAI's refusal coded `cyber_policy` clears, whatever status it came with.** Oh My Pi gives that
refusal of the session's content the code `cyber_policy` (a gateway relays it as a 503 or a 400).
Oh My Pi ends the request OpenAI refused, and that request's own fallback walk sends the refused
content to no other OpenAI model and to no chat model whose family its catalog cannot tell (a web
search engine and an on-device model still proceed), and goes on to a model of another family in
the session's `retry.fallbackChains` where one is left; where none is left, the turn ends refused.
Oh My Pi itself cools no route for this refusal and keeps nothing of it past that request's walk,
so no later request, the next turn's among them, skips a route for it (`RefusalWalk`,
`packages/ai/src/refusal-walk.ts` of the pinned build).
pi-legion reads the refusal as a content filter, as it reads every provider's, but records nothing
for it: a `cyber_policy` refusal is about the content of the one request OpenAI refused, not about
the route, so pi-legion cools no route for it either, and makes no switch of its own. So the
refusal adds no cooldown, whether a model of another family took over the refused turn or it ended
in place, and Oh My Pi's router chooses the route of the session's next run as it does for any
run. pi-legion keeps no deadline, and makes no return of its own. The daemon sends the task again
on the ladder above, as for every error that clears, and the re-sent prompt and the
`provider-errors` notice name `OpenAI's cyber_policy refusal of this session's content`. A run the
router sends to OpenAI sends the session's history again, the refused content included, so OpenAI
may refuse that turn too, which then falls back the same way. The
cyber_policy ladder that retried the refused request four times inside the turn is removed, with
its `LEGION_CYBER_POLICY_*` settings.

**A claim a daemon before this release failed under `cyber_policy` is retried as any claim a
provider error failed.** One rule holds for every model fallback
(dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98):
the turn goes on in the same session on the next model of the chain, the model that failed waits
out a cooldown, and only the end of that cooldown sends the session back to it; OpenAI's
`cyber_policy` refusal, above, starts none. That daemon failed
such a claim and held it: it refused every start of its own of the claim, and launched its agent
again only for a start someone decided, in a new session. This release holds no claim. Store
migration `20261205174728_release_cyber_policy_holds` clears `claims.held_for`, so each claim that
daemon held reads as failed under `provider_error`, with its session and its failure sentence, and
every start retries it on that session: a role's next phase start, a child architect's next phase
start, the starts a re-admission gives the tree's members, the
operator's `legion claims retry`, and the keeper of the daemon's own controller. Its `worker-died`
notices promise the same start as any
failure's. The same migration takes the outbox key `decided`, which that daemon wrote on a start
someone decided, off each queued start, since this release refuses a row that carries it.

**A rollback past this release holds nothing it released.** The column `claims.held_for` stays,
empty on every row, so the release before reads each claim it let go as failed under
`provider_error` and holds none of them, and reads a start with no `decided` as one nobody decided.
A claim that release fails under `cyber_policy` after the rollback it holds again, and this release
reads that claim as failed under `provider_error` once it is back, since it reads no `held_for`.
That release also writes `decided` on each start someone decides, which this release refuses. The
migration's way back, the last paragraph of its header, deletes its version row alone,
so the roll-forward runs the migration again and takes the key off, and clears `held_for`, again.

**A turn that no prompt of the daemon's ran** — a phase reminder the plugin starts itself, an Envoy
message, a background job's result — has no prompt result, so the daemon judges it from the
plugin's turn-outcome report, which carries the HTTP status the provider answered, the code
`cyber_policy` where Oh My Pi's own classifier marks the refusal as one, and marks the turn
`unprompted`. The same rule holds: a status that cannot clear, on a report with no code
`cyber_policy`, fails the claim at once, with `why` reading `a provider error that cannot clear
ended a turn this claim's agent ran with no prompt of the daemon's: <cause>`, under the cause word
`provider_error`, and so ends the plugin's reminders; the workflow decides how to handle it.
Any other refusal fails nothing, a report with the code `cyber_policy` whatever its status among
them, and one whose report carries no status and no code, and logs `supervise: a turn that
ran no prompt of the daemon's ended in a provider error`; the reminders keep their pace of one
every 5 minutes, and the turn counts in the claim's run of provider-error turns below, unless its
report reaches the daemon after the report of a later turn that ended with no provider error: the
run that refusal was part of ended at that later turn, so it counts in none. A report too old for
the window of reports the daemon keeps for the claim, or of an earlier launch, is judged not at
all: it fails nothing and counts in no run. Nothing is sent again
for such a turn: it carried no task. The code comes from Oh My Pi's own classifier alone: on a
build without it, pi-legion warns and reports the refusal with no code, and the daemon judges that
refusal by its status alone, so an uncoded 400 fails the claim as above.

**After six turns of one claim in a row have ended in a provider error**, whether a prompt of the
daemon's ran them or not, the daemon tells once, as `provider-errors on <KEY>`, with the run, the
model where the prompt's result named one, and the cause
(`supervise: a run of turns that ended in a provider error; it is handed to ProviderErrorRunReached`).
For a Claude Code claim, a prompt's provider error counts in no run if the daemon already holds
another turn's clean report numbered after the prompt's turn. If the error arrives first, it counts
like any other, until a clean turn ends the run. Either way, its task is still sent again on the
ladder when the error can clear.
A run of a phase worker's claim is told to the architect that owns the issue, and a run of a
child's own architect's claim to the architect above that child. A run of the tree root's
architect's own claim is told to nobody: the notice would wake the very session the provider keeps
refusing. A provider outage sends the project's controller no notice. Nothing is held
and nothing is stopped by that count. A prompt's task is still kept and still sent again on the
ladder, and the notice says so; a turn that no prompt of the daemon's ran carried no task, so
nothing is sent again for it, the reminders keep their pace, and a notice whose sixth turn was such
a turn says that the daemon sends no task again for it. The run goes back to zero three ways: at a
turn of that claim that ends with no provider error (for a Claude Code claim, the bridge numbers
each turn's report by when the provider answered its last own step: such a turn's clean report
ends the run only if no report of a later turn reached the daemon before it, and a prompt's clean
result ends it unless the newest report the daemon holds is another turn's provider error numbered
after it), at a compaction of
its session that ran (`legion claims compact`, or the controller's `compact`; one Oh My Pi refused
or skipped resets nothing, since the session is as it was), and when the claim's recorded session
is left behind, by `legion claims retry --fresh-session` or the controller's `fresh_session`.
Only after one of those can another notice go. The architect's notice is the claim's own, so two
claims of one issue each tell their architect.

**When the store refuses a write of a claim**, the daemon tells once, as
`claim-write-refused on <KEY>`, with the claim's role and generation, the store call, the state the
claim's row holds, the state the daemon tried to write, the SQLSTATE and the constraint. A refusal
the store made itself has no SQLSTATE and names the store's rule as the constraint: a value the
store refused before it sent a statement, or `other-delivery`, a retirement the store refused
because the claim's row holds another delivery than the one the retirement deletes. The daemon
keeps none of the refused decision: it reads the claim again from the store,
so its memory holds what the store holds, and before it sends a ready or idle claim a task no turn
has confirmed, it asks the agent for its state (`supervise: a claim write the store refused` and
`supervise: the claim was read again from the store after a refused write`, in
[A pod does not come up](#a-pod-does-not-come-up)).
A refusal of a phase worker's claim is told to the architect that owns the issue, and a refusal
of a child's own architect's claim to the architect above that child. Each refusal of an issue's
claim, including the tree root architect's claim, also produces an alert keyed by its outbox row.
The daemon [sends it to the alert topic](/legion/legion/running-legion/#alerts).
The controller never hears it.
A refusal of the controller's own claim is told to nobody. Its log lines are the whole record.
A second refusal of the same claim at the same generation with the same SQLSTATE and constraint
tells nobody, even after a restart. The architect acts only when the role stays stuck for more
than one probe interval (`probe_interval_seconds`).
If a person needs to act, the architect opens a Dispatch ask with the claim and notice.
The operator files the daemon defect, including the claim, its two log lines, SQLSTATE and constraint.
The notice tells the operator where to find those lines.

**When the memory guard of the controller's own pod ends one of the controller's programs**, the
daemon writes one line of that kill in its log
(`workflow: the memory guard ended a program of the controller`), and the controller gets no
notice of it. The line names the program by its executable, with none of its arguments, and its
pid, the memory it held, the pod's reading and the pod's limit. The controller's session and the
pod's other processes go on; nothing is held. Each kill is a line of its own, and a report the
launcher sends twice is still one line. The command that was ended fails in the turn that ran it.
An `eval` cell of the controller that answered `Kernel died during execution` or
`kernel died mid-cell` at that moment is that kill.

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
When a worker's or the controller's budget runs out (launches that failed, deaths with work
outstanding, prompts it never took a turn on) the supervisor stops relaunching it on its own and
ends its claim `exhausted`. A provider error that cannot clear ends its claim `failed`. An
architect, root or child, has no such budget: it keeps launching, spaced by the backoff and the
hour hold below, until it starts or a stop ends it. Each time its failed launches in a row reach a
multiple of `launch_failure_limit`, its issue gets one `worker-died` notice that names the
failure. A child architect's notice goes to its current parent and is dropped if the child starts
first. A root architect's notice waits on its own issue for the architect that starts next. The
project's controller hears of a root architect once, until that architect was ready again. A phase worker's failed or exhausted claim holds nothing: the workflow owes the step's
=======
When an agent's budget runs out (launches that failed, deaths with work outstanding, prompts it
never took a turn on), or a provider error that cannot clear ends its turn, the supervisor stops
relaunching it on its own and fails its claim. The relaunch after each death the daemon charges
counts as one failed launch, for every role, and the agent's ready keeps that count: a process
that dies within an hour of each ready, idle or not, ends its claim once the count reaches
`launch_failure_limit`, with `deaths with work outstanding ran out` where each of those deaths
came with work outstanding, as in the middle of a turn, and no turn ended between them, and
otherwise with `launch failures ran out`. A death that ends a run that stayed up for an hour
starts the count of failed launches over; deaths with work outstanding count to the same limit
until a turn ends, however long each run stayed up. Two claims are handled differently. A root's
architect whose issue still has a `refresh-held` notice queued does not end when its launch
failures run out, but its deaths with work outstanding still end it; while that notice waits, a
relaunch waits out the hour once its failed launches since its last ready fill the limit (the
hold below). The daemon-launched controller (`controller: daemon`) never ends on a failure budget:
where one runs out, its process goes and its next launch is held, until the oldest of its failed
launches within the hour is an hour old where they fill the limit and otherwise for an hour, and
then it is launched again (the line `supervise: the controller's failure budget ran out`, below).
A phase worker's failed claim holds nothing: the workflow owes the step's
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
entry again, so the claim is started again with that entry, and its architect is told one
`worker-died` for each attempt that failed. A worker that has finished its step, or works another
one than the issue stands in, is not started again and its architect is not told: the daemon's log
says `a claim that does not work the issue's phase failed` with the cause. The workflow counts those failures itself, for each run
of a step, with no time window: once `launch_failure_limit` of them have fallen at that run,
however far apart, whatever ended them and whether or not the agent reached ready in between, it
starts that worker no more and tells the architect once, with a `worker-restarts-stopped` notice. So
a worker that never reaches ready, whose failures the hold below spaces about an hour apart, is
stopped as surely as one that fails every minute. A new run of the step counts from none. That
notice names the claim and the run, and the way on: the architect finds what ends the sessions,
then opens a Dispatch ask if a person must retry the claim (`legion claims retry`).
A retry starts the worker once more, and the failures already counted still count.
Separately, a claim whose launches failed
`launch_failure_limit` times within the hour is not launched again until the oldest of those
failures is an hour old (the line `supervise: this claim's launches failed launch_failure_limit
times within the hour`), and that hold tells no one more. The daemon logs JSON lines, and the one
to look for is the error whose `msg` is `supervise: claim exhausted`, whose `why` says which budget ran
out (`launch failures ran out`, `deaths with work outstanding ran out`, `prompt retirements ran
out`):

```text
{"level":"ERROR","msg":"supervise: claim exhausted","why":"launch failures ran out","launchFailures":3,"deaths":0,…}
```

The log is no longer the only place that cause lives. The daemon keeps it on the claim itself, as
`failure`. Its `cause` is one word out of `launch_refused`, `died`, `never_registered`,
`stale_plugin`, `prompt_retires_exhausted`, `provider_error`, `cyber_policy` and `unrecorded`, the
last for a claim that failed before this release. Beside it stand `detail`, the sentence the log
line wrote, `at`, the moment it failed, and `attempts`, the four counts. A claim carries the record
from its failure until it is given another run. The issue's architect reads it with the `legion`
tool's `read_record`, the project's controller with `read_state`, and an operator with
`legion claims list`, which prints the cause word after the claim's state word and `-` for a claim
the daemon holds no cause and sentence for, or with `legion claims list --json` for the whole
record.

**A launch the shared public leak check refused** has a sentence of its own on the claim, as
`leakCheckCause`. Under the Kubernetes runtime the daemon reads that check at the tag the worker
image pins, from the repository the deployment names (`LEGION_LEAK_CHECK_REPOSITORY` and
`LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment, or `leak_check.repository` and
`leak_check.manifest_sha256` in `legion.yaml`), and pushes it to the pod's launcher, which installs
it before any role of the pod starts
([Worker image](https://github.com/sjawhar/legion/blob/main/docs/kubernetes/worker-image.md#worker-image)). A
deployment that names no check runs none: the daemon logs `daemon: the deployment leak check is
not configured` once at boot, and no launch is refused for the check and no claim carries this
sentence.
A start whose check could not be installed is not sent, and it is charged as a launch failure, so
a worker's claim that keeps meeting it ends exhausted with `launch failures ran out: <the refusal>` and the cause
word `launch_refused`, or `died` where the refused launches were the relaunch of a process that
died. The sentence is the reason:

```text
the shared public leak check could not be installed: <what happened>
```

Every launch try sets it: to that sentence when the check refused the try, and to nothing when
the try started or failed for another reason. It is not cleared while the claim waits between
tries. It shows in `legion state --json`, `read_state` and `read_record` for a workflow role's
claim, and in `legion claims list --json` and the last column of `legion claims list` for every
claim. The project's controller is on no claim view of the state, so its sentence shows in the
listing alone. What follows the colon says where to look. Each sentence names the repository the
deployment configured (`leak_check.repository`, or `LEGION_LEAK_CHECK_REPOSITORY` in the daemon's
environment), written `<owner>/<repository>` below, and its owner, `<owner>`:

- `the daemon runs with no GitHub App, so it cannot read <owner>/<repository>`, or `the daemon
  could not mint its read-only token for <owner>/<repository>: …`: the daemon's GitHub App
  configuration, and the implement App's installation on `<owner>`.
- `GitHub refused the daemon's implement App the reading permissions on <owner>, …`: what the
  account grants the implement App's installation on `<owner>`. The read lease needs contents,
  pull requests and metadata read. The daemon asks for no wider token in its place.
- `GitHub answered the read of <owner>/<repository> at <tag> with HTTP <status>…`, or `the
  tarball of <owner>/<repository> at <tag> …`: check that the tag the worker image pins exists
  in that repository and holds its `leak-check` directory.
- `the daemon could not read <owner>/<repository> at <tag>: …`, `the daemon's read of
  <owner>/<repository> at <tag> did not finish within <bound>`, `the daemon could not ask
  GitHub for …` or `the daemon could not slice the check it read at <tag>: …`: the daemon's own
  connection to GitHub, or what GitHub sent. The daemon keeps no failed read, so the next launch
  reads again.
- `the start stopped waiting for the daemon's read of <owner>/<repository> at <tag>: …`: the
  launch reached its own bound before the daemon's read ended. The read goes on, and the next
  launch takes what it read.
- `the pod asked for the tag "<tag>", which is not of the published shape leak-check-v<n>`: the
  worker image's `ARG LEAK_CHECK_TAG` holds another shape of tag.
- `the pod's launcher did not answer the install of <tag> within <bound>`: the launcher's install
  took longer than the push's bound. The install goes on, and the next launch is answered at once
  when it is in place. The pod's log then shows `launcher: installed the shared public leak check
  <tag> at /legion/scratch/leak-check, served by the daemon (sha256 …)`: in the `roles` container
  of an issue pod, behind the role's prefix, and in the `controller` container of the
  controller's pod.
- every other sentence the pod's launcher gives, such as `the pod's launcher could not unpack the
  check the daemon served: …`, `the served check did not answer: …`, `the staging directory could
  not be made: …` or `the staged install could not be moved to …`: the launcher could not unpack,
  verify or move the check into place on the pod's disk. The sentence on the claim is the whole
  record, because the launcher writes no log line for a refusal.

**A pod launch whose system prompt is too large for one start frame** is refused before anything
starts, and its claim fails at once, charged no launch failure, since every try would compose the
same text from the same files. The prompt reaches the pod's launcher in one frame, which holds at
most 1048576 bytes. The daemon logs the error `supervise: the role's system prompt is too large
to launch; failing the claim, charging no launch failure`; the claim's `failure` carries the cause
word `launch_refused` (`died` where the refused launch was the relaunch of a process that died)
and a `detail` reading `launch refused, charged no launch failure: …: the <role>'s system prompt is
<N> bytes, and the start frame that carries it to its pod's launcher would be <F> bytes, larger
than the 1048576 bytes a launcher reads in one frame`, the part before the sentence naming the
claim and the launch step that measured the frame, and its `lastStartFailure` carries the same
sentence, both read with `read_state`. Cut the prompt: the deployment's instructions, the role's
prompt, or an experiment arm's instructions.

Once the cause is fixed, `legion claims retry --claim <token>` starts a failed or exhausted claim again. The
daemon launches a claim that has not failed yet again on its own, after the backoff below.

The controller's `stop`, `retry`, `compact` and `fresh_session` each take `claim`, the agent token from `read_state`.
In a shell of its session, `legion controller compact`, `new-conversation` and `cancel-turn` take the same token as `--claim`.

For an operator command's `--claim` option, find the token in `legion state --json` under `issues.<KEY>.claims` or in `legion claims list`.

Before the `supervise: claim exhausted` line come `supervise: launch failed` or `supervise: process
died` warnings, one per attempt, each but the last followed by `supervise: waiting before the
next launch`: the tries are spaced by
a backoff (1–2 s, then 2–4 s), so a fault that lasts a moment cannot spend the whole budget. Under
the Kubernetes runtime, a launch whose requests the API server answers overloaded (a 429, or a 5xx
such as `etcdserver: throttle: too many requests`) waits the server out and is charged nothing;
its `sandbox runtime: the API server answered a launch's request overloaded` warning comes first,
and the launch fails only when the server is still overloaded at the launch's own deadline. The
state shows it too:

```sh
legion state --config legion.yaml --json | jq '.issues["<KEY>"] | {phase, architect, workers}'
```

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
A failed or exhausted worker does not change its issue's phase. The claim's `state` is `exhausted`
when its budget ran out and `failed to start` for any other failure, with its `failure` beside it
until the workflow starts it again. A reader older than the `claims-exhausted` contract entry sees
`failed to start` for both. If the same step run reaches its restart
limit, the architect receives `worker-restarts-stopped` and can use `escalate` to ask the
controller for a retry after the cause is fixed.
A root's architect that failed (`architect.state` is `failed to start` on the root) leaves nobody to act on the
notices that come to it, and the controller is woken. Unless the root's `phase` is `done`, the
controller relaunches the architect with `retry`, which keeps its session.
When the failure's cause stays, it moves the tree to the backlog and names it in the daily view.
A child's own architect
that failed holds nothing and wakes no controller. The architect above it takes the child's
notices, and the child's next phase start starts it again. The failed architect answered for
the workers of the child's team, and of each issue beneath it that has no running architect of its
own. Each of them that runs and has an open task is told the role that answers now, also when its
team took the task from another issue, and the architect above is not told. Without such a worker, and at the child's acceptance, the architect above is
told with a `worker-died`. The same workers are told when an operator or the controller stops a
child's own architect.
What brings a root's architect back depends on where its tree stands:
=======
A failed worker does not change its issue's phase. The claim's `state` is `failed to start` with its
`failure` beside it until the workflow starts it again. If the same step run reaches its restart
limit, the architect receives `worker-restarts-stopped` and can ask a person in Dispatch for a retry after the cause is fixed.
When a root's architect fails (`architect.state` is `failed to start` on the root), the daemon logs
the failure and addresses the `worker-died` notice to that architect, except where a budget ran out
and a person is asked instead (below).
A child's own architect
that failed holds nothing and wakes no controller: the architect above it takes the child's
notices, and is told with a `worker-died` while the child is in the workflow and its tree does
not linger, unless the child's task was stopped at its acceptance. The child's next phase start
starts its architect again;
where the child waits in its acceptance for that architect,
[An acceptance waits and its architect says nothing](#an-acceptance-waits-and-its-architect-says-nothing)
says what starts it.
What brings a root's architect back depends on why its claim failed and where its tree stands:
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31

- **Its tree runs and does not linger, and the claim failed for a cause that no budget counts:**
  the daemon starts it again at once, whatever phase but `done` the root stands in, held or not
  (a stopped task aside, below), and the `worker-died`'s reason says that the daemon starts it
  again now, or
  that a start of it is queued already.
  Such a claim's `failure` starts with none of `launch failures ran out`, `deaths with work
  outstanding ran out` and `prompt retirements ran out`. The causes include a system prompt too
  large to launch, a GitHub token not minted within the hour, a provider error that cannot clear,
  and `session name not its own`, after which the start takes a fresh session.
  Each such start counts as one failed launch toward `launch_failure_limit`, and the architect's
  ready keeps that count; only a failure that ends a run that stayed up for an hour after its
  ready starts the count over.
  So a cause that fails every start, before ready or soon after it, ends the claim with
  `launch failures ran out: <cause>` once the starts spend that budget, and the next case applies.
  If the starts keep failing, read the claim's `failure` and the daemon log.
- **Its tree runs and does not linger, and a budget ran out:** nothing starts it again
  automatically, wherever the root stands, `accepting` too. Its claim stays `failed to start`.
  Three things start it again: a person's `legion claims retry --claim <token>`, the controller's
  retry, and a person's re-admission of the root after a park (a move back to `todo`). Every
  other start launches nothing: it ends with `outbox start finished without launching: its claim
  is a tree root architect's that spent a failure budget, …`, a start whose own launches spent the
  budget is not run again, and a start that carries a person's ended wait waits for a person's or
  the controller's retry, and ends if the root is parked or closed. The daemon sends no `worker-died`. It asks a person one Dispatch question on the root,
  an issue
  message that Dispatch notifies to the first of the root's assignee and the project's default
  assignee who is a person that can see the project, and logs `workflow: a root architect whose
  claim ended with a failure budget spent is not started again automatically; the root's
  assignee is asked what to do`. The question names the claim's token, its `failure`, the three
  ways back and two choices. Once the cause is fixed, retry it
  (`legion claims retry --claim <token>`), as
  [A tree does not move after a restart](#a-tree-does-not-move-after-a-restart) shows.
  The daemon relaunches it with fresh budgets on the session it kept, or on a new one if that
  session is gone, and the tree carries on at the generation and phase it stands at.
  Or park the root: move it to `backlog` or `icebox`.
  The question is asked once for each ended claim: a daemon restart or a send run again asks no
  second question, and a retried claim that runs out again asks again. Where Dispatch notifies
  no person, the daemon posts the same text on the root as a comment and logs
  `outbox root architect ran-out question reached no person; it is posted on the root as a
  comment` (below).
- **Its root is held because its task was stopped** (`holdReason` is `task-stopped`): nothing
  starts it again, whatever ended its claim. Retry it once the cause is fixed, as the case above
  says.
- **Its root is parked or lingers, or a person restarted the tree** (`backlog`, then the person's
  own `todo` once the root's claims have stopped):
  leave the claim as it is. The tree's re-admission retries
  it at a new generation; a retry by hand would run it outside the admission cap, and it would be
  sent no catch-up. To restart the tree by hand, write
  the same pair, each at the `last_seq` of a reading made right before it: the `backlog` write
  moves the root's `last_seq`, and so do the tree's roles as they stop, so read it again before the
  `todo`, once `legion state` shows the root's claims stopped.

  ```sh
  dispatch api --path '/api/v2/issues/<KEY>?exclude=artifacts' | jq .last_seq
  dispatch issue-update --issue <KEY> --status backlog --expected-sequence <last_seq>
  dispatch api --path '/api/v2/issues/<KEY>?exclude=artifacts' | jq .last_seq
  dispatch issue-update --issue <KEY> --status todo --expected-sequence <last_seq>
  ```

`legion claims retry --claim <token>` relaunches a failed architect with fresh budgets.
It also retries a failed phase worker, or a queued one whose session ended, at its current step entry, if that worker still owns the entry.
It keeps the recorded session unless you use `--fresh-session` or the session is already gone.
A worker that runs nothing, and whose step needs an admission slot, starts only when its issue holds one, also with `--fresh-session`.
While another issue still blocks its issue, the command says so and names that issue.
Retrying an existing step run does not reset its restart count.
The daemon-launched controller (`controller: daemon`) is its keeper's to retry once its claim failed, which comes only from a cause that no budget counts; a controller whose launch is held, for its failed launches or for a failure budget, takes `legion claims retry --claim <token>`, which launches it at once.
`legion claims retry --failed` asks the same of every failed claim the daemon holds, in turn,
prints each one it retried, and exits 1 naming each it refused: run it once the cause of a run of
failed launches is gone (a host moved onto tmux, a broken key replaced). It passes over a stopped
claim, which is queued rather than failed, so name that one with `--claim`.
If it prints nothing while `legion claims list` shows a claim `failed`, this `legion` and the daemon are
of different releases: run the daemon's own release, or name each claim with `--claim`.

`legion claims compact --claim <token>` is the first recovery for a claim whose session a
provider keeps refusing: the daemon has Oh My Pi write a handoff document of that session, with
Oh My Pi's `handoff` request and never its `compact` request, whose summary request Anthropic
refuses for a long Claude session, and then sends the claim whatever task it owed again, so the
session, its workspace and everything the worker knows of its issue stay, and only the
transcript the provider is asked to read gets shorter.
It reaches a claim whose agent is ready or idle, a root architect included, and refuses a
queued or failed claim naming what starts it again: `--fresh-session` for a workflow
role, and the daemon's controller keeper for the project's own controller claim, which only
`--claim` can name and which `--fresh-session` refuses in every state.
It also refuses a claim whose launch is in flight, a claim whose agent has registered and is not
ready yet, which `--fresh-session` reaches, a claim left working under a relaunch the wake pacing
parked, and a claim whose role runs on Claude Code behind Legion's shim, which has no Oh My Pi session.
An agent whose program the pod's launcher runs itself (a role in `acp_roles`) is compacted by that
program: the daemon asks the launcher (`launcher_compact`), and the launcher gives the program its
`/compact` command with the daemon's instructions, in a turn of its own.
A compaction in a turn is refused `CLAIM_IN_A_TURN`, and the refusal names that turn.
The controller can cancel it (`POST /legion/v1/claims/cancel-turn` with the `turn`), which ends the
turn as a person's stop does: the launcher starts no new try, and the agent stays with its
conversation.
`ORDER_OUTCOME_NOT_KNOWN` means that the launcher's answer did not come, so the agent can have
followed the order.
The compaction of such an agent changes the conversation alone, and `dispatch task start` asks
Dispatch which task the agent may work.
For a claim the daemon records as working it reads that claim's process at the runtime, at the
moment of the request, rather than the daemon's memory of an older report, which a daemon restart
forgets, and that read records what it finds as the sweep's report of the process would: where
it finds the process running and clears a death charge, it writes the claim as the daemon holds
it, as that report's write does.
Where it finds the process alive over a compaction a false death dropped whose end already came,
the read also does what that compaction's end would have done — giving the claim back and sending
the task it owes, running what was held for that end (a stale-plugin relaunch, whose ready then
sends the task), or leaving the claim working for a turn that started under the compaction;
otherwise it stops, forgets, takes back and starts nothing, and the refusal it answers does none
of those either way.
A process that read finds running is refused
`CLAIM_IN_A_TURN`, because Oh My Pi refuses a handoff in a turn, and that turn may be the one
ending the run of refusals. A claim whose session is being compacted takes that code too.
A claim no longer stored working after that read, as one the read gave back can be, still takes
`CLAIM_IN_A_TURN`, with a sentence that says it is no longer stored working and names its state. A
claim whose process the runtime would not answer for, and a claim that records no process to
read, are refused `CLAIM_UNSETTLED` instead, each left exactly as the request found it, since
nobody read whether a turn of it runs. A claim stored working that no process stands behind is
refused
`CLAIM_NOT_RUNNING`, naming `--fresh-session` as what starts it again, because this command has
no agent to ask; for the project's own controller claim, which `--fresh-session` refuses, it
names `legion claims stop --claim <token>`, after which the keeper launches the queued
controller.
A handoff Oh My Pi refused — one asked for in a turn, a session with nothing to hand off — or
answered with no document, or with a result that is not an object (`Oh My Pi gave a handoff
result that is not an object. The daemon cannot say if the session changed.`), is printed with
its reason, and whatever task the claim owes goes again all the same.

`legion claims retry --claim <token> --fresh-session` is the recovery for a claim the compaction
left refused, and for a claim stored working that no process stands behind, which the compaction
refuses by name: it forgets the session that claim recorded and starts the claim in a new session
with its phase's task. It reaches a claim whose agent is registered, ready or idle, one that is
failed or queued, and one stored working that the same read of its process finds nothing behind,
which is the dead role a project's controller has no other way back from, so it is what starts a
claim the compaction could not reach, and a new session loses everything the old one held. It
forgets that session before it starts the phase, because the start runs the moment the restart
commits and would otherwise resume the very session you are dropping. A retry the daemon then
refuses has forgotten the session all the same: the claim keeps its state and its task, the
daemon's log names the session it dropped, and the same command works once the refusal's cause
is gone. A forget or a start the daemon refuses after this command stopped the claim is answered
200 instead, with that refusal and the claim's state printed under the claim's line: the same
command run again starts the claim, unless the refusal left it in a state that starts by itself,
such as `launching` with its launch tried again at the probe interval.
What a refusal does on its own, before any of this, is in the paragraphs above.
When the workflow refused that phase's restart — a lingering tree, whose members stay where they
stood, is the usual cause — the command prints a second line under the claim's own, saying the
claim is back in a new session owing no task and why nothing restarted its phase, and the
controller's `fresh_session` answers that same sentence as `phaseNotRestarted` rather than an
empty answer: the claim is running with no work, so clear what the line names and run the
command again to hand the claim its phase's task. `phaseNotRestarted` carries at most one
sentence: that one; a start that waits for an admission slot its issue does not hold, naming the
issues the issue waits on, where a failed or queued claim stays so until the slot comes, and a
claim that was running runs in its new session with its task waiting; a start refused after the recorded session was already left behind, with
the state that leaves the claim in; or the forget or the start that was refused after the claim
was stopped. The plain `legion claims retry` prints the wait's sentence the same way, and the
controller's own `retry` answers it in the `phaseNotRestarted` of its answer.

To see why the launches failed, read the failed role's lines of the `roles` container's log in the
issue's pod. The launcher prefixes each role's lines with the role's name:

```sh
kubectl -n legion get pods -l legion.dev/issue=<KEY>
kubectl -n legion logs <pod> -c roles | grep '^<role>: '   # e.g. '^implementer: '
kubectl -n legion describe pod <pod>     # scheduling, image pulls, mounts
```

## A tree does not move after a restart

If the operator set a positive `worker_wakes_per_minute`, a restart's wakes go out at that pace
(with `worker_wake_burst` 1 by default), so a tree whose process has not come back yet may simply be
waiting its turn. A wave sustains about two thirds of the configured rate. At 8 wakes a minute,
a hundred claims take about twenty minutes. A wake for a role that has an Envoy message waiting,
the relaunch of a role whose own process died, and the merger's start after an architect signs off an issue wait in a first
queue that the pacing lets out ahead of the rest, which keep one turn in four
([legion.yaml](/legion/legion/running-legion/#legionyaml)).
The line `supervise: wake ran` of a wake that queue let out names its current `reason` (`message`,
`death` or `sign-off`) when one stands; a restored first-queue position whose old reason cleared
names none.
An issue's numeric priority gives no wake a preference.

A controller's or operator's stop keeps a waiting launch's queue position with the
claim: its queue, the original join's boot ID, sequence and time, and its turn counter.
A retry or fresh session returns the next launch before later joins of its queue.
A kept first-queue place survives clearing a charged death. A current first-queue reason,
including sign-off, promotes a kept second-queue place. A let-out that wins the race with the
stop spends the place.

The claim stores the place until its next let-out, an unpaced launch run or a ready agent, so it
survives a daemon restart, after which it returns ahead of places that later boots joined in its
queue.
The operator's direct retry of a launch that still waits runs immediately, without a paced turn.
The pacing reads no rank. Where shared effective delivery rank orders a queue, the saved
sequence orders only launches of equal rank in that queue. A launch of higher effective delivery
rank goes first there.

A first-queue wake runs within `k + 2 + floor(k/3)` turns of its latest entry into that queue.
The entry is its join, a later message or sign-off mark, or the return of a kept place. The bound
holds while it stays in that queue until its let-out. `k` counts first-queue let-outs ahead of it
in that interval, including returned kept places. An older kept place can delay a newer one.
The log's `joinedAt` names the original join; `turnsWaited` counts from that join within one
daemon boot, or from the kept place's return after a restart.

A daemon restart forgets each waiting wake's place but a kept one.
Boot takes up unfinished launches with no recorded process locator, queued claims still owed a
replacement, and relaunches for recorded process deaths.
When pacing is enabled, boot orders eligible relaunches within each queue by the time their held
tasks were queued, oldest first. Claims with no queued time go last.
The stale-plugin pass takes its places as it reaches the gate.
While the project is paused, unfinished launches wait for resume.
A relaunch that reaches its gate an interval
or more after the pacing let out the place the boot took for it — its admission waits behind every
other launch's — joins its queue afresh, at the back unless the pacing has drained, and the daemon
logs `supervise: this launch reached the wake gate an interval or more after the pacing let out the
place its caller took` with the moment it is now `due`. Read what the pacing still holds before you
act on anything below:

```sh
legion state --config legion.yaml --json | jq '.wakesWaiting'
```

`legion state` prints the same as a `wakes waiting:` line, and prints no such line when nothing
waits.
Each entry names the `claim`, its `issue` and `role`, the `kind` of wake (`launch`, a role
process about to start; `plugin-refresh`, the relaunch of a session whose plugin speaks an
earlier daemon contract, which the daemon replaces at that one wake and asks nothing of first;
`catch-up`, the notice a start writes to an architect that is already running)
and `dueAt`, the pacing's estimate, at the read, of the moment it lets that wake out, as the
queues stand. The pacing's estimate counts each turn ahead at the pace the daemon really keeps, the
interval plus the mean of the jitter, so a wake that nothing passes runs close to its `dueAt`; the
jitter spreads a
single wake around it, by about 4 intervals at 200 turns ahead. A change to the queues can move
that moment earlier or later, so two reads can name two moments: for example, a wake ahead of it
in its own queue that leaves moves it earlier, and a wake that joins the first queue while it
waits in the second moves it later.
The daemon logs both: the wake's own line when it runs, `supervise: wake ran`, names `dueAtJoin`, `passedBy`, `leftAhead` and `laterThanDue` for a recorded wait at the latest join.
`dueAtJoin` is that join's due moment.
`laterThanDue` measures how much later than that the work started, read as the work starts rather than at the pacing's let-out.
`passedBy` counts wakes that went ahead after that join.
`leftAhead` counts wakes ahead that gave their place up.
For a returned kept place, these four fields describe the wait at its return, not its original join.

A kept place's return can release immediately yet report `waited=true` and `waitedFor` from the original join, without those four fields.
`joinedAt` still names the original join; after a daemon restart, `turnsWaited` counts from the return.

A `turnLate` there is a turn, or the daemon's decision after it, that came more than one interval late.
A `catch-up` that waited names the same fields, its work starting when the outbox publishes it.
It names `letOutAt` but no `joinedAt`, since its notice records no join.
To see why one claim waits, read its lines in the daemon's log: `supervise: this launch waits for
its turn in the wake pacing` when it joined, with the turns and both queues ahead of it, and
`supervise: the launch waiting for its turn in the wake pacing was dropped` with the `cause`, where
a decision took it off the pacing rather than run it.
An empty array says the wave has
gone out; the latest `dueAt` in it is the pacing's estimate of when the last of the wave goes.
A claim on that list needs
nothing from you: its wake holds a place and it runs when the pacing lets that place out.
To run one now: `legion claims retry --claim <token>` runs the launch of a claim that runs no
process, and a task you send (`legion claims deliver`) runs the launch over a process the claim
still records. Each takes the waiting wake out of its queue, and the wakes behind it move up.
A claim whose launch the daemon holds out of the pacing is not on that list, and it does need you:
its role failed to start `launch_failure_limit` times within the hour, and the workflow's own
retries do not launch it inside the hour. Its `wake` (the claim's entry under `.issues` of the
same `legion state --json` body) reads `launch-held`, with `dueAt` the moment the hold ends.
Read the `cause` on its line,
`supervise: this claim's launches failed launch_failure_limit times within the hour; …`, fix it,
and retry the claim (`legion claims retry --claim <token>`): a retry by a person or the
controller, or a person's re-admission of its issue (a move of it or of its tree's root back to
`todo`), clears the count and launches the claim at once. For a failed or exhausted task claim, the
first launch of a new attempt of its task does the same, and a repeat of the attempt that failed does not.

A claim whose process the daemon found dead before the restart is on that list as well.
Its record says the death was charged, and the boot raises the relaunch that death raised again, in
the restart's own wave and in the pacing's first queue, ahead of the launches the previous daemon
did not finish, without waiting for the runtime to report the death a second time.
A merger started after an architect's sign-off whose launch had not run before the restart is on
that list too, in the first queue: the daemon keeps that sign-off's mark on the merger's claim
until the merger's session is ready or takes a turn, a later start of the merger runs, or the
marked launch fails, its issue leaves the start or the claim is over, so a restart and a pause
keep it there, while a later start of the merger in `merging` after a CI settlement or a retry
waits in the second queue.
A merger whose sign-off an earlier release made, which the store's records could not prove owed,
gets no sign-off priority, though a waiting message or a charged death still puts it first, and
the daemon names its start at Warn with the reason (`workflow: the merger's start has no proved
sign-off priority: ...`); each boot logs how many such sign-offs still stand.
A claim whose pod something outside it ended is on that list too: its record says that end was
charged nothing, so it is relaunched charged nothing, in its own session, whichever of the boot's
relaunch and the runtime's report of the ended pod reaches it first.
That relaunch charges no death, so it waits in the pacing's second queue with the restart's
backlog, which the pacing still lets out one turn in four.
Where that end cut off its role's work, the role is told that its pod was ended from outside it;
an end that cut off no work tells the role nothing, on purpose.
Until its turn, such a claim reads the word of the state it was in when its process ended, most
often `running` in a turn (`inTurn` true) or `starting`, and its `wake` (the claim's entry under
`.issues` of the same `legion state --json` body) names the launch it waits for.
For a death, `lastDeathCause` names it (after an issue pod's `roles` container was killed for
memory and restarted, `launcher reports no child; container roles restarted`); an end from outside
the pod writes no `lastDeathCause`, so the field keeps whatever an earlier death left there.
The controller's `fresh_session` refuses such a claim with `CLAIM_UNSETTLED` while it reads
`running` in a turn, or `starting` with its launch in flight: its launch is already in flight, and
runs when the pacing lets it out.
The `dueAt` the list names is the pacing's estimate of that moment at the read, and it can move:
a later read can name an earlier or a later one.
A claim that reads `running` out of a turn, or `starting` with its agent registered, it starts
again in a fresh session at once.
Project Pause holds the relaunch until Resume releases eligible work.

After a boot onto a new plugin contract, the wakes alone understate the wave: the stale-plugin
lane holds at most one minute of the pacing at a time, so what it has reserved is a minute's
worth and what it has left is `.claimsToRefresh` of the same body.

```sh
legion state --config legion.yaml --json | jq '.claimsToRefresh'
```

That is how many sessions are still on an earlier plugin and owe a task their process has not
taken, each waiting for the lane to relaunch it, one paced wake each. A session on an earlier
plugin that owes no task is not in the count: a new release alone restarts no agent.
It falls to 0 as the wave drains.
A number that stands still over several minutes while no `plugin-refresh` wake waits is most often
a stale claim whose relaunch waits for a turn to end: the lane cuts no turn, so such a claim keeps
its place in the count and takes its one wake at the turn's end.
Read the claim the count still names (`legion state --json | jq '.issues'`): a claim in a turn
(`inTurn` true) is that wait, and nothing is owed of you.
Only a count that stands still while every claim it names is out of a turn is the reading worth acting on:
the daemon can relaunch no session onto a plugin at all, and its log says so once per claim at boot
(`this daemon knows no plugin versions to relaunch it onto`), which under Kubernetes means
`runtime.kubernetes.plugins` names no plugin pair.

That reading has a second cause, and the daemon keeps no record of it.
The lane's relaunch of a claim is refused for as long as the launch path refuses it — a tree
lifecycle cleanup already reserved for the claim's tree, an epoch the claim has moved past, or a
store that did not answer — and the sweep raises the relaunch again at each tick that has a credit
of the refresh gate free for it, until the refusal clears.
The claim keeps its place in the count through all of it, and it is handed no task either: a claim
whose `legion` calls this daemon refuses is given its task only once the process its relaunch
starts registers on this daemon's contract and reports ready, so the issue's phase waits for the
whole of the refusal.

Nothing the daemon keeps says that of one claim: the state carries no per-claim record of a
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
refresh that is not finishing, and no notice to the project's controller names one.
=======
refresh that is not finishing, and the `update-stalled` notice the issue's architect gets is of
a pod update round, never of a refresh.
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
What is left is the count and three log lines.
`claimsToRefresh` is the count for the class: it stands at what the lane has left to do, is 0 when
it has nothing left, and names no claim.
The lines name a claim, and each says less than the whole:

- **`supervise: the process speaks another plugin contract; relaunching it onto the current
  plugin`** at Warn, with `claim=`, is written once for each relaunch the lane starts, so a claim
  whose relaunch is refused has no such line at all.

- **`api: refused a call from a process on another plugin contract`** at Warn, with `claim=` and
  `route=`, is what the stale process's own `legion` calls are answered with, so a process that is
  idle writes none, and the line says the claim is stale rather than that it is stuck.

- **`supervise: an event failed`** at Error, with `claim=`, `event=supervise.StalePlugin` and the
  refusal under `error=`, is what each refused attempt leaves behind.
  An attempt whose relaunch only waits for its launch to be allowed writes the same line at Warn,
  and an attempt that only the project release holds back writes it at Debug.
  It is the nearest thing to a per-claim signal: it is written once per attempt rather than once
  per claim, and only while something is refusing or holding back the relaunch.

So read the two together: a `claimsToRefresh` that does not fall while every claim it names is
idle, and, in the log, either the boot's one line per claim for the degraded daemon above or
`supervise: an event failed` naming the claim whose relaunch keeps being refused.

A restart re-adopts every process still running.
A phase start brings back a worker, and admission starts the tree's architect.
A child's phase start also brings back its own architect when that role is absent.
A root architect's notice waits when its start is queued.
If the architect will not hold its role again, the daemon records that the notice ended without delivery.
A notice for a child whose own architect does not hold its role goes to the architect above.
The daemon resumes an agent's saved conversation when the role starts again and that session is available.
A tree can show as active while it waits for a failed claim or a stopped role.
Read each claim's `state` with `legion claims list --json`.
The claim words are `queued`, `starting`, `running` and `failed to start`.
A claim of an issue has the token `legion-<project>-<issue, lowercased>-<role>`.

- **A failed root architect:** while its tree runs and does not linger, the daemon starts it again
  at once after a failure that no budget counts, wherever the root stands, and each such start
  counts toward its launch budget. After a budget ran out, nothing starts it automatically, and
  while the root's task is stopped nothing starts it, in `accepting` too
  ([An agent keeps failing](#an-agent-keeps-failing) lists the cases and the ways back), and the
  tree stops at the first decision that needs its architect.
  Once the cause is fixed, retry it.
  The daemon relaunches it with fresh budgets on the session it kept, or on a new one if that
  session is gone.
  The architect's catch-up after it is ready describes the tree as it stands, including issues waiting for its acceptance.

  ```sh
  legion claims retry --config legion.yaml --operator-token-file operator-token --claim legion-widgets-widgets-14-architect
  ```

  When a tree's architect and its workers fail together, retry the architect first so it can
  receive notices about the workers.
  If the starts keep failing, read the claim's `failure` and the daemon log for the cause.

- **A failed phase worker, or a claim a close or a stop ended while its tree runs, whatever its role:**
  `legion claims retry --claim <token>` retries the worker if it still owns the current step.
  A workflow start can also bring back the role.
  `legion claims retry --failed` leaves out ended claims; name an ended claim with `--claim`.
  A failed claim ignores `legion claims deliver`, and an ended claim queues the task and starts nothing.

Something else still starts every other claim: a worker whose phase is not its own is started
again when its phase comes, a parked tree's claims wait for its re-admission, and an issue whose
start waits for a free slot has that start queued already. A root in `awaiting_person` is
different: its architect stays live while it waits for the person's answer, and the answer's task
is delivered on the pass that reads the answer, which takes no slot for it. Never retry by hand a
claim of a lingering tree, an issue parked out of the workflow, or an issue paused in `backlog`;
re-admission or the issue's return to `todo` starts it. To stop a tree's work on purpose, move its
root to `backlog` in Dispatch, and back to `todo` to start the same work again.
A child's own architect that does not hold its role takes nothing: the architect above it takes
the child's notices, and a later start of the role brings it back, as the daemon's supervise table
decides for the state the claim stands in. The workflow's own starts of it, an operator's retry and
the controller's `fresh_session` are among such starts.

## A pull request merged but its task still waits

The merger checks the pull request on GitHub and reports its merged head, merge commit and base.
Dispatch records that delivery and the daemon reads it from Dispatch.
Until the delivery is recorded, the issue's architect owns the wait for the merge result.
It declares that wait with the events that end it and a deadline, and at the deadline the daemon tells that architect.
The architect asks the merger to check that pull request on GitHub.
The controller gets no list of overdue merges: its tick sends it nothing.

## A worker that stopped taking turns

The issue stands in its phase, its worker does nothing, and the daemon's record of it reads like a healthy one.
The claim is up and the state shows the tree at work.
The daemon sends no task to such a worker on its own because it is silent, and it writes no notice about it.
The worker's own plugin asks the daemon for the task instead.

While its phase is open, a phase worker's plugin keeps a reminder timer: five minutes after a turn that did not complete the phase (`LEGION_STALL_REMINDER_MS`), and two minutes after a resume (`LEGION_STALL_RESUME_MS`).
When the timer comes due between turns, the plugin asks for the claim's current task (`POST /legion/v1/claims/task`), for a phase worker and an architect alike and whatever the owed answer (`POST /legion/v1/claims/owed`) says, unless a wait the worker declared stands.
The daemon answers from its record: the task delivery the claim holds that no turn has confirmed, or else the phase's resume task (`Engine.ResumeTask`).
A phase worker, or a tree root's own architect, behind the entry it stands on is answered no task; its ask queues it that entry's start, which comes as a delivery.
The reminder carries that task, so a delivery that never reached a turn is recovered without a new attempt.
While a wait the worker declared stands, the plugin asks for no task, and the daemon answers none before the wait's time ([A worker has declared a wait](#a-worker-has-declared-a-wait)).

So for a worker that stays quiet, check two things:

- The worker's session: each reminder shows in it, with the task the daemon answered.
- The claim's plugin contract, `pluginContract` on `legion claims list` and in `legion state --json`.
  A plugin built before the daemon API contract entry that adds `POST /legion/v1/claims/task` does not ask.
  The daemon relaunches such a session onto its own plugin with the work the session owes: a task the workflow's start builder queues for a phase worker's step, and the boot's owner step for an architect, names that entry as its floor, so its send relaunches a session registered below the floor with that task (a task queued elsewhere, at a wait's due time or by a wake, carries no floor), and at each boot a live claim registered below the floor that holds an open step and runs no turn is given its recorded task the same way.
  The floor refuses no registration: the task alone waits for a process on a plugin that meets its floor.
  The stale-plugin rule still refuses, as before, the registration of a session whose launch installs a plugin other than the daemon's.

For a worker that stays quiet after both checks, have the architect message the role and the controller start its session again with `fresh_session`.

A worker whose process comes back is given its phase's task at its ready, unless a rule says it needs none.
The daemon then logs `workflow: a ready phase worker is given no phase task`, with `reason` naming that rule.
One reason is `this session completed the assignment`: the session the worker resumed already ran its phase task to its end, so the daemon sends nothing, and the worker's plugin reminds it of the owed phase 2 minutes after the resume (`LEGION_STALL_RESUME_MS`).
Another is `the claim holds work of the phase`: the claim still holds a task, and its send delivers that task.
Another is `a queued start or stop covers the role`: a start row the outbox still holds carries the phase's task, and delivers it when it runs, or a stop is about to end the claim.
The boot writes no start row for a claim whose unfinished launch its own relaunch takes up, so a worker the boot relaunched is given its task at its ready.

### A retro still holds a pod after its issue closes

Read the issue key from the pod's `legion.dev/issue` label and run `dispatch steps --issue <KEY>` to find a `retro` run marked `running`.
Match its agent claim to `token` in `legion claims list --issue <KEY> --json --operator-token-file <FILE>`, then check that session's transcript for progress.

## An acceptance waits and its architect says nothing

The issue stands in `accepting`, and its architect writes nothing on it.
The acceptance is the step of the issue's own architect, never of an architect above it: the record of the step names that architect, and the notice `owner-step` goes to it alone.
The move into `accepting` tells it the step once, beside the reviewer's `phase-finished`, and so does a parent's return from `awaiting_children` to its acceptance.

One notice can reach no turn: it can be dropped, refused by the listener, or reach an agent that died or stopped.
The architect's own plugin recovers such a step: two minutes after its session starts and five minutes after each turn ends, where no turn has come since, it asks the daemon for the architect's task (`POST /legion/v1/claims/task`), and while the architect owes the step of an open acceptance the daemon answers that step, which the plugin hands the architect.
The daemon tells no step again because the architect is silent.
It tells the step again itself, with one more `owner-step`, while the run of the acceptance is open, no `owner-step` of that run waits to go, and the architect holds no task of that run that no turn has confirmed (the boot's owner step for an architect on an older plugin, held for its relaunch), only:

- after each catch-up the architect gets, where the last `owner-step` of the run did not reach the session the architect runs in: the catch-up after a launch, the launch after the operator's retry and the daemon's own restart of a failed architect among them, and the catch-up of a hand-over of a person's decision kept for the tree;

- once per project, at the first boot that applies the repair, after the boot's fact, for an acceptance a release before left with no owner at work: a run it started under the architect above, or an owner it left failed, unless that owner's failure ran out a budget, which the repair does not start again.
  The daemon records the repair under one event per project, `owners-acceptance-repair:<project>`, so a later boot applies nothing.
  A repair that fails is tried again until it lands; if the daemon stops first, the next boot tries it.

The architect's plugin asks again at `reminderMs` (5 minutes) when it finds no task recorded, for as long as the architect is between turns, so an acceptance that opens after that timer asked is still sent its step.
Each telling again writes one line to the daemon's log, `workflow: the owner of an acceptance that no turn heard is told it again`, with the issue, the run and the path that told it.
An architect whose plugin was built before the daemon API contract entry that adds `POST /legion/v1/claims/task` does not ask: check its `pluginContract` as for a phase worker ([A worker that stopped taking turns](#a-worker-that-stopped-taking-turns)); the daemon relaunches it onto its own plugin with the step it owes.

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
An architect of a child that fails at the child's acceptance is started again at once, each time, and the architect above is told with a `worker-died`.
If the child architect fails on each start, its managing architect can stop the local team by moving the active child to Backlog in Dispatch.
From the managing architect's proven session, run `dispatch issue-update --issue <KEY> --status backlog`.
The child stays open and its tasks stay in the plan.
When the work meets the close requirements, request verified close with `close_root`.
To cancel a task of a task-form plan when another authored task will remain, remove it from the next plan version and call `register_plan` with that version and the removed task's ID and reason in `cancellations`.
A plan with ordered steps takes no cancellations; stop its work with the move to Backlog above.
Dispatch requires an archive for cancelled unmerged implementation.
If the entire unfinished child is no longer needed, the current managing architect can request a reasoned cancellation in Dispatch once the child has no open children.
A root's architect that fails at its acceptance is started again the same way, and the controller is told with a `worker-died`; where it fails at each start for a cause that stays, the controller asks whether to park the root.
=======
An architect of a child that fails at the child's acceptance is started again at once, and the architect above is told with a `worker-died`, while the child is in the workflow, its tree does not linger and its task was not stopped; otherwise nothing starts it and no one is told.
Each such start counts as one failed launch toward `launch_failure_limit`, and the architect's ready keeps that count unless the run then stays up for an hour, so a cause that stays ends the claim with `launch failures ran out: <cause>` once the starts spend that budget.
Where it fails at each start for a cause that stays, the architect above stops the child's task with `stop_task`; where the child's experiment's group runs the project's default steps, `stop_task` answers `PLAN_NOT_TAKEN`, and the architect above asks a person whether to park the child instead.
After a budget ran out, the daemon does not start it again, and the architect above is told to ask a person whether to retry it or to park the child.
When a root's architect fails at its acceptance, the daemon starts it again only after a failure that no budget counts, as anywhere else, and addresses the failure notice to that architect; after a budget ran out, nothing starts it automatically, and the daemon asks the root's assignee, or the project's default assignee, one Dispatch question on the root: retry the claim or park the root ([An agent keeps failing](#an-agent-keeps-failing) names the ways back).
If the starts keep failing, read the claim's `failure` and the daemon log.
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31

## Which role made a commit

Two trailers in a commit's message name the session and the role that made the commit: `Omp-Session: <session id>` and `Legion-Role: <role>`.
Each role process writes them from its own environment, so the workspace that the roles of an issue share does not mix them up.
A jj commit gets them from the role's jj overlay: the `omp-attribution-<session id>.toml` file that the role's harness plugin writes and puts at the end of `JJ_CONFIG`.
The overlay sets `templates.commit_trailers`, `templates.revert_description` and `templates.duplicate_description`, so a `jj revert` gets the two lines too.
So does a `jj duplicate` of a commit that already carries a `Legion-Role` line, or whose author is the role's own identity, the `JJ_EMAIL` of the role's process.
A `git commit` gets them from the git wrapper first on the role's `PATH`, which hands the commit to `legion git`: the image's `/opt/legion/bin/git` in a pod, and under tmux the `git` in the state directory's `bin/`, or the image's wrapper where that is the first git on the daemon's `PATH`.
`Omp-Session` holds the role's session id, and `Legion-Role` holds the role process's `LEGION_ROLE`.
Read the two lines of each commit on a branch with this template:

```sh
jj log --no-graph -r 'trunk()..remote_bookmarks(exact:"<branch>", exact:"origin")' -T '
  commit_id.short() ++ " " ++ description.first_line() ++ "\n"
  ++ trailers.filter(|t| t.key() == "Omp-Session" || t.key() == "Legion-Role")
    .map(|t| "  " ++ t.key() ++ ": " ++ t.value() ++ "\n").join("")'
```

Nothing adds the two lines to these commits:

- A commit that a process with no overlay made outside a role's shell.

- A `jj duplicate` of a commit that carries no `Legion-Role` line and whose author is not the role's own identity, such as a contributor's pull request commit or a person's commit from `main`.
  That commit may carry an `Omp-Session` line alone, as a commit from a person's own session does.
  The duplicate keeps the description and the author of the commit it copies, and with no `Legion-Role` trailer it keeps that author through the push.

- A commit that a git command other than `git commit` made: a merge, a revert, a cherry-pick or a rebase.

- A `git commit` when the git whose version `legion git` reads is older than 2.32, the first git with `git commit --trailer`: the real git in a pod, and under tmux the first git on `PATH` after `bin/` that is a compiled program.
  A host's git wrapper script that runs another git older than 2.32 makes the commit fail on the two `--trailer` options instead.

- A `git commit` whose caller asks git for an isolated configuration, as hermetic tests do: `GIT_CONFIG_NOSYSTEM` set to a value git reads as true, such as `1`, or `GIT_CONFIG_GLOBAL=/dev/null`.
  `legion git` then hands the commit to git as written, so its message and commit id are what git alone makes.

- Under Claude Code, a jj commit from a subagent's shell that lacks the session's environment file (Claude Code issue 46696).
  That subagent's `git commit` still gets the `Legion-Role` line.

**Inside the shared working copy, the git author and committer can name another role.**
jj sets a commit's git author and committer by its own rules in the shared workspace.
They depend on which role's jj command made or last rewrote the shared working-copy commit `@`, and not on which role committed.
So inside the shared working copy, a commit can still show the GitHub App of another role as its author, and its trailers still name the role that made it.

**Each push sets the author from the `Legion-Role` trailer.**
Before each `jj git push`, the push step of `legion jj` gives each commit that the push sends the author of the role that its first `Legion-Role` trailer names, with the exceptions below.
It takes that role's identity from `LEGION_ROLE_IDENTITIES`, which the daemon writes into every workflow role's process.
It prints one line for each commit it rewrote: `legion jj: <role>: <old commit id> -> <new commit id>`.
A commit with no `Legion-Role` trailer keeps the author that jj gave it.
So do a commit whose role has no identity in the table, a commit that a remote bookmark holds, and an immutable commit.
So does a commit that only a git tag or another ref of git's other than `HEAD` and a local branch names, and every commit of a push where the step prints that it could not read what the push sends or could not set the author, but one with an empty author that the step filled first.
A role process with no table runs no step, such as a pane of a release without daemon API contract entry `20261125161436`.
In a pod the image's jj wrapper hands each push to the step.
Under tmux the `jj` in the state directory's `bin/` does, or the image's wrapper where that is the first jj on the daemon's `PATH`.

**The delivery of a task changes no working copy.**
The daemon sends a ready task at once, to a role as its working copy stands: it sets no author, moves no `@`, makes no working copy, and waits for no turn or background work of another role.
What a working copy needs, the role does in its own turn, from its task's text:

- A task on its own branch names the branch and its working copy's directory. For an implementation
  step, use the brief's `legion working-copy --branch legion/<KEY>.<slug> --from <revision>` command.
  Use the first input commit in the brief, or the default branch tip if there are no inputs.
  A tester or reviewer uses the checkout command in its brief for the branch the implementer prepared.
  The command creates or updates the task's working copy and prints its directory. The tester and reviewer reuse this copy.
  It fetches in the shared clone, keeps commits the fetch leaves unreachable, and does not snapshot the issue's working copy.
  If your binary lacks the required command or flag, use the fallback in the brief. For a branch
  you must prepare, the fallback creates the missing ref through the GitHub REST API before it creates the working copy.

- For a next change on the issue's own branch, use the command in the brief before you edit:
  `legion working-copy --branch legion/<KEY> --base <base> --merged-head <head>`.
  Use the final head of the merged pull request for `<head>`, not the merge commit.
  The command creates a missing branch at the base tip. It also moves the branch there if it still
  points to the merged head or one of its ancestors. It leaves any branch tip outside that ancestry in place.
  The command refuses to move a working copy if that move would leave work behind. The fetch can still update the bookmark.
  The `jj` fallback can only check out the branch when origin needs no change.
  If origin needs a creation or reset, use a Legion binary that supports the preparation command above.
  If a local bookmark conflicts with origin or differs from it, follow the remedy in the error.
  For an implementing task on its own branch, use `--from` instead, as in the previous item.

A daemon of an earlier release adopts the shared working copy under the role's App identity before it sends a phase task, so on such a daemon a commit can carry the App of the role that the next phase task went to.
Its log names each adoption with `supervise: the working copy was adopted for the phase task`, whose `claim` is that role's claim.

**Other paths that change an author.**

- A role's own jj command in the shared workspace snapshots the working copy under that role's identity.
  An architect's `jj git fetch`, a jj command in the shell of a subagent and a role's `legion working-copy` are three such commands.

- `jj split` keeps the author of the commit that it splits, so a role that splits a commit that another role made keeps that other role's App on both halves.

**Where jj reads the identity and the trailers.**

- jj keeps one configuration file for each repository, `${XDG_CONFIG_HOME:-$HOME/.config}/jj/repos/<id>/config.toml`, and every workspace of that repository reads it.
  In an issue pod it holds `trunk()` and `git.abandon-unreachable-commits`, and no identity and no trailer.
  Print it with no jj command, from the `.jj` directory of the issue's workspace: `cd "$LEGION_WORKSPACE/.jj" && cat "${XDG_CONFIG_HOME:-$HOME/.config}/jj/repos/$(cat "$(cat repo)/config-id")/config.toml"`.

- A `templates.commit_trailers` in that file replaces the overlay's trailers: a commit then carries the trailers of that file, and neither line of the overlay.

- `JJ_USER` and `JJ_EMAIL` rank above every jj configuration file, and only `--config` and `--config-file` on the command line rank above them.

So a role sets no `user.name`, no `user.email`, none of the overlay's three templates and no `trailer.*` key in any jj or git scope.

## A pod does not come up

- **`Pending`.** Usually scheduling: a pod reserves its roles' cpu and memory (2 CPU and 8 GiB for
  an issue pod at the defaults) and lands wherever the pool has room, so a pool at its limits leaves
  the next pod unscheduled until the daemon reads it dead past `worker_boot_timeout_seconds` and,
  once its launch failures run out, fails the claim. `kubectl -n legion describe pod <pod>` names the
  reason. `admission_cap` counts the issues the daemon has started rather than the pods, and an
  issue can keep its pod where it holds no slot — in `accepting`, `retro` or `merging` before the
  reviewer approved its current head, in `verifying` from its merge to its close, or while it waits
  on another issue — so keep the pods a
  deployment's open trees run within what the pool's limits
  can place ([The cluster](/legion/legion/running-legion/#the-cluster)). A pod replaced on another
  node waits for no volume to detach: an issue's disk is its own pod's, created with it and
  deleted with it, so a replacement brings a disk of its own. The image probe pod,
  `legion-probe-<project>-<digest prefix>`,
  Pending Unschedulable at boot is the one pod the daemon waits on instead: it logs `boot probe is
  waiting on capacity; running it again` with the scheduler's reason and creates the pod again every
  5 minutes, serving nothing until one is placed and passes, and then reports the `pool-capacity`
  capability open with the count and the reason. Make room in the pool, or raise its limits; the
  probe pod itself needs only 500m and 1Gi.
- **The `workspace-init` container fails.** It provisions the issue's workspace on the pod's disk
  (the pod's own, or a kept volume, below), and its refusals name what to do, sometimes a `jj`
  command to run against the issue's clone (a local bookmark deleted and never pushed, or a
  conflicted one). Read it with

  ```sh
  kubectl -n legion logs <pod> -c workspace-init
  ```

  Nothing is registered before a refusal, so every later attempt in that pod refuses the same way.
  A pod whose `workspace-init` refuses runs no `roles` container, so there is no shell in which to
  run the commands it names; the remedy is letting the pod be replaced, and the issue's next launch
  provisions a fresh clone and workspace from its pushed branch on a disk of its own, except on a
  kept volume (below). Run no `jj`, `git` or `omp` in a running issue pod either: any role can
  plant configuration in its clone or workspace that starts a program with every role's
  credentials in reach.
  Before you open a shell on a running issue's disk, stop and ask the Legion owner.

  On a kept volume (`runtime.kubernetes.sandbox.microvm.keep_volume`), a failure of an init
  container can come from the volume itself. So the issue's next launch that can reset the
  volume gives the issue a new, empty one, except in these cases, which keep the volume:

  - The container exited with code 2 or 3.
  - The container ended as `OOMKilled`, or as `ContainerStatusUnknown`, which the kubelet writes
    when the node or its container runtime restarts.
  - The pod is being deleted.
  - The kubelet ended the pod itself, for example in an eviction for node pressure or for a
    storage limit, or in a graceful node shutdown.

  On an ordinary kept volume, a Codex launch that needs its saved session home there fails
  instead of resetting the volume, and a later launch can reset it; the reset deletes that session
  home with the rest of the volume. An issue admitted under `codex_issues` is never reset this way:
  it keeps its volume after any failed init container.
  Before you reset a kept volume by hand, stop and ask the Legion owner.
- **An issue's work is gone after its pod was replaced.** That is the shape of the runtime, not a
  failure: an issue's disk is its pod's own and is deleted with the pod, so a stop, a close, a
  node loss or a launch that replaces the pod takes the workspace with it. What survives is what
  was pushed to `legion/<issue>` and each Oh My Pi or Claude Code role's conversation, which the
  session database holds; the next pod provisions the workspace from that branch, and the agent
  is told its workspace is newer than its conversation before its next turn. A Codex role's
  session home is on the issue's volume, so it survives only where that volume does.
  A non-virtual microVM issue pod under `runtime.kubernetes.sandbox.microvm.keep_volume` is the exception: its
  volume stays through a node loss and a replacement of the pod, and the next pod finds the
  workspace as the last pod left it. That volume goes when the issue leaves the workflow, or when a
  launch replaces its Sandbox after its disk's shape changes or resets it after a failed init
  container.
  An issue admitted under `codex_issues` keeps its volume whether or not `keep_volume` is enabled.
  No launch deletes that volume. A changed storage class or size stops the launch.
- **`worker-stream: rejected hello (stale worker generation)`** in the daemon's log is the fence
  working: a pod from an older generation of a claim tried to connect after a newer one replaced it.
  Nothing to do.
- **`worker-stream: could not resolve a hello's boot token; the shim redials`** means the daemon's
  Postgres did not answer while a pod's shim said hello. The hello is not refused: the shim
  redials, and the hello is accepted once the store answers. If the line keeps coming, look at the
  database, not the pod.
- **`supervise: the agent registered and never said it was ready; retired its process`** means an
  agent registered and its ready never came within the registration deadline
  (`worker_boot_timeout_seconds × worker_boot_registration_deadline_intervals`, 6 minutes at the
  defaults), often because the registration's answer never reached it. The daemon resumes the same
  session one generation later and counts a launch failure; after `launch_failure_limit` of them
  the claim of a worker or the controller ends exhausted, and an architect keeps launching. The line
  carries `claim`, and `launchFailure` with `limit`, the launch failure this retirement counts and
  the limit it counts toward. A daemon-launched controller that cannot claim its Envoy role for that
  long at its start, because the listener is not reached, does not answer or answers `503`, or
  because its session has no relay subject, lands here, and its waits are in the Oh My Pi log of its
  session; a controller whose Oh My Pi session changed is refused when it registers the new session
  (`SameAgentRefusal`, `409`), exits, and is relaunched on its recorded session.
  While the tree's cleanup is reserved (the tree is closing), the retirement waits: the process is
  kept, nothing is counted, and the deadline is tried again at the probe interval
  (`probe_interval_seconds`, 30 seconds at the default). Each try logs **`supervise: timer`** at
  Error with `timer=registration` and `error="retire <claim>, whose agent registered and never said
  it was ready: launch claim <claim>: bind work of tree <tree>: tree cleanup is reserved"` (`whose
  agent never registered` for an agent that never registered). A prompt retirement waits the same
  way, its error `retire <claim> after <n> prompt failures: launch claim <claim>: bind work of tree
  <tree>: tree cleanup is reserved`, on the Error line of the prompt failure that reached the limit,
  `supervise: timer` with `timer=turn`: only a prompt that started no turn and got no answer is
  counted, since a prompt the agent refused or ran no turn for is an answer and charges nothing.
  Nothing to do: the lines stop once the tree has closed.
- **`claim of Envoy role <claim> did not land at attempt <n>; claiming it again in 30000 ms: …`** (or
  `was answered 503 at attempt <n>`), every 30 seconds in a worker's own log, means the worker is up
  and works on its task, but holds no Envoy role, so messages to its role do not reach it.
  The daemon counts nothing and does not relaunch it.
  The end of the line gives the reason.
  Where the listener is not reached, does not answer or answers `503`, repair the listener.
  A `503` with the code `handover_unrecorded` is the exception to "holds no Envoy role": the claim
  stands, and only the handover of the role is not recorded yet. The next try records it.
  Where the session holds no relay subject, the line says why it could not be opened: repair what it
  names, such as the worker's NATS connection or its credential.
  The worker tries again at most 30 seconds after each failed try, so it needs no restart.
  If the lines go on after that, stop the claim and start it again with `legion claims stop --claim
  <claim>` and `legion claims retry --claim <claim>`, which keeps its conversation.
- **`supervise: the agent answered, so its run of silent prompt failures ends`** (INFO) means an
  answer reset the count of silent prompt failures; the retirements stay counted until a turn
  starts, the pending task is delivered (a turn took it), or a production check look's report is
  recorded. The answer's record on its send and the task's count are written only in the write that
  stores that reset; if that write fails, the daemon drops both. After a write the store did not
  take, the claim's repair writes the reset; after a refused write, the daemon rebuilds the claim
  from its row, so the reset goes too and the silent failures before the answer stand again. A
  replay of the answer counts once and ends the run. **`supervise: the far side keeps answering the
  pending task's sends with a failure; the issue's architect is told`** (WARN) means
  `prompt_failure_limit` sends of one task failed with an answer other than a busy answer since it
  was queued, and the notice's row is written: the issue's architect gets a `worker-stalled` notice
  once for the task, the worker is kept, and the task is sent again at each sweep. Read the notice's
  last failed send's error for the cause. **`supervise: the notice that the far side keeps answering
  the pending task's sends with a failure was not written; it is told at the next sweep`** (WARN)
  means that row's write failed; the next sweep tells it. The notice goes only after the write that
  records the answer has landed.
- **`supervise: the daemon's store did not record the send before its prompt; the prompt was not
  sent and the delivery waits`** (WARN) means the write that records a send before its prompt goes
  out failed, or waited out the probe interval after a refused claim write: no prompt went out, and
  the task is sent at a later sweep once the store takes the write. A daemon started after a send reads
  the send from that record, so it counts the send's first answer and no repeat of it.
- **`supervise: the process speaks another plugin contract, so this daemon refuses its every legion
  call; the task waits for the process the refresh lane's relaunch starts`** (INFO) names, once per
  held task, a delivery the stale-plugin gate holds until the refresh lane relaunches the process
  onto this daemon's contract.
- **`supervise: a plugin floor holds the pending task back from this session's older plugin; it goes
  with the relaunch that brings a plugin at the floor`** (INFO) names, once per held task, a
  delivery whose plugin floor (`required`) is above the contract the session registered
  (`pluginContract`), held until a relaunch brings this daemon's plugin. Where no relaunch can bring
  one, the WARN line `supervise: the pending task needs a newer plugin than this session
  registered, and no relaunch of this daemon can bring one` says why instead.
- **`supervise: the launch waits for what its spec reads; trying it again after retryAfter, charging
  nothing`** (WARN) means the launch cannot go ahead yet, and the daemon tries it again. For
  example, the architect's issue is stopped, Dispatch no longer allows the architect to start, the
  issue stopped before the runtime made the process, or a read the launch needs has not caught
  up. The daemon charges no launch failure for it.
  A timer that retries and gets the same wait logs `supervise: a timer's relaunch waits again`.
  While the daemon runs, a start that an operator route answered while it ran and that ends in
  this wait alone logs `api: a start answered while it ran ended in an error` at Warn, and an event
  whose decision ends in this wait alone logs `supervise: an event failed` at Warn. Both lines stay
  at Error when a failure comes with the wait, such as a store or Dispatch read the launch could
  not make, and for every failure that is no wait.
  If a required pull request or input revision is missing, tell the architect which task and revision it needs.
  The plan can give the reviewer a prerequisite that prepares the checkout. An assigned review can name an existing pull request.
  If changing the prerequisites requires stopping the local team first, have the managing architect move an active child to Backlog in Dispatch. For a root, ask a person or its project controller to make the move.
  For a task in the selected plan, a message to a role that has yet to start can wait for that role.
  Dispatch must confirm the task's launch before the daemon sends the task and any kept inputs to its session.
  If the issue leaves the workflow while a launch is queued, the daemon ends any session attached
  to that launch and keeps the saved conversation. An over claim is `queued` and holds no role.
- **`supervise: this claim's launches failed launch_failure_limit times within the hour; it takes
  no turn of the wake pacing and is launched again when the oldest of those failures is an hour
  old`** (WARN) means a claim's role failed to start `launch_failure_limit` times within the last
  hour, and a launch of it, most often the workflow's retry of the failed claim, was held. The line
  carries `claim`, `failedLaunches`, `limit`, `until`, the moment the daemon launches the claim
  again, and `cause`, the latest failure in the daemon's words. The claim waits to launch with
  no process and takes no turn of the wake pacing. `legion state --json` names the held launch on
  the claim's `wake` as `launch-held`, due at `until`, and not under `wakesWaiting`; it leaves out
  the daemon-launched controller's claim, which `legion claims list` shows `starting`. The
  workflow's own retries start the launch budget over, except the start of a failed root
  architect, or of a failed child architect at the child's acceptance, after a failure that no
  budget counts, which adds one failed launch to it, and none clears the
  hour; the agent's ready, a retry by a person or the controller, or a person's re-admission of
  the issue (a move of it or its root back to `todo`) does, once. Fix the `cause`, then
  `legion claims retry --claim <token>` launches the claim at once.
- **`supervise: the controller's failure budget ran out; the controller never ends on a failure
  budget, so its launch is held and it is launched again at until`** (ERROR) means one of the
  failure budgets of the daemon-launched controller (`controller: daemon`) ran out where it would
  end any other claim. The line carries `claim`, `reason`, the failure that budget would have
  ended the claim with, `until`, the moment the daemon launches the controller again, `cause`,
  `window`, and the counts `launchFailures`, `deaths` and `promptRetires` with `limit` and
  `promptRetireLimit`. The launch is held until the oldest of the controller's failed launches
  within the hour is an hour old where they fill `launch_failure_limit`, and otherwise for an
  hour. The controller's process is gone and no notice goes out; where the process's end cut off
  work, the end's cause is `a failure budget of its claim ran out, so its next launch is held:`
  with the `reason` (the line `supervise: the relaunch ended work the agent had running`, below),
  and the controller's next launch is told it. `legion claims list` shows the claim `starting`
  with no failure cause (`-`), and the line's `until` is the time of its next launch;
  `legion state --json` leaves the controller's claim out. The claim keeps its counts, so a
  failure after the next launch while a count is still spent is held again: the launch failures
  start over at a failure that ends a run that stayed up for an hour after its ready, the prompt
  retirements when a turn starts, and the deaths with work outstanding when a turn ends. The
  keeper leaves the held controller to the hold. `legion claims retry --claim <token>` launches
  it at once, with fresh budgets. That hold is kept in memory alone, so a daemon restart, or a
  reread of the claim after the store refused a write of it, ends it. Where the failed launches
  fill the hour, either holds the controller again until the same time; otherwise a restart
  launches it at boot, and a reread at the probe interval.
- **`workflow: a root architect whose claim ended with a failure budget spent is not started
  again automatically; the root's assignee is asked what to do`** (INFO) means a root's
  architect ran out a
  failure budget while its tree runs and does not linger and its task was not stopped. The line
  carries `issue`, `claim` and `failure`. The daemon queued one Dispatch question on the root for
  the root's assignee, or the project's default assignee (the first of them who is a person that
  can see the project), naming the claim, its failure, the ways back (a person's retry, the
  controller's retry, a re-admission after a park), `legion claims retry --claim <token>` and a
  park of the root in `backlog` or `icebox`, and sent no `worker-died`. Answer it:
  fix the cause and retry the claim, or park the root.
- **`outbox root architect ran-out question reached no person; it is posted on the root as a
  comment`** (ERROR) means Dispatch notified no person of that question: neither the root's
  assignee nor the project's default assignee is a person that can see the project, Dispatch
  refused the send for good (as with `MESSAGE_INPUT`, `only the issue project's daemon can notify
  its assignee`), or the daemon could not confirm the send within 24 hours of its first try. The
  line carries `row`, `issue`, `claim` and `error`. The daemon posts the same text on the root as
  a comment, which names no person. Read the `error`,
  then retry the claim or park the root yourself.
- **`supervise: the lifecycle check of the retired process's relaunch failed; trying it again at
  the probe interval`** means the daemon's Postgres did not answer the relaunch's lifecycle check
  after a retirement stopped the process. The claim waits `launching` with no process and keeps
  its task; the same relaunch is tried again every `probe_interval_seconds` until the store
  answers, and the agent is handed its task once it is ready. A daemon restart meanwhile launches
  the claim again as an unfinished launch. If the line keeps coming, look at the database.
- **`supervise: the launch could not be written; trying it again at the probe interval`** means
  the daemon's Postgres did not take a launch's write, after the launch had let the claim's process
  go. The process is stopped and nothing is started; the claim waits `launching` with no process,
  keeps its task, and the same launch is tried again every `probe_interval_seconds` until the write
  lands. If the line keeps coming, look at the database.
- **`supervise: a claim write the database did not take`** at Warn, with `store=` (the store
  method whose call failed) and `owed=true`, means the daemon decided something about a claim and
  its Postgres did not take the write. The cause is one that can end with the row unchanged: no
  connection, a deadline, the SQLSTATE classes 08, 40, 53, 55, 57 and 58 (a lost connection, a
  rolled-back transaction, a server out of resources, a lock it could not take, an operator's or a
  shutdown's cancel, a server's own system error), or `25006`, `42703` and `42P01` (a server a
  failover left read-only, a binary that runs ahead of its migration). The write is kept and made
  again at that claim's next write that lands, which is the repair at the head of its next
  decision or a later write that decision makes of the claim as the daemon holds it: the daemon's
  memory is ahead of the row. The mark is held in memory only, so a daemon that stops while a
  write is owed loses that write and the reports it carried, as a stop between a decision and its
  write always has. A write the daemon's own stop cut short writes the same line at Info, with a
  `context canceled` error: the database refused nothing, and the next boot takes the claim up
  from its row, as it does every decision the stop ends. A write that ran out its own deadline
  while the daemon stopped did wait on the database, and stays at Warn. In the probe interval
  after a refused write (below), the line carries the error `supervise: the claim's writes wait
  out the probe interval after a refused write`: the daemon held the write back and sent nothing.
  The line comes again at each decision whose repair fails again for such a cause. Such a repair
  drops nothing, and the decision goes on. A decision's own write that fails for such a cause
  drops the event that decision was handling, as it always has, and this line stands beside the
  `supervise: an event failed` error.
- **`supervise: the store holds no such delivery; the refusal is of a retirement it has already
  made`** at Warn, with `delivery=`, means the daemon retired a task and the store answered that
  the claim's row holds no delivery at all: the retirement this daemon already made, whose answer
  an earlier broken connection lost. The line is written for that refusal and for no other. Memory
  drops the delivery to match the row and the claim goes on deciding, and the line is followed by
  the one above with `store=RetireDelivery` and `owed=true`, since that transaction rolled the
  claim write back with the delete and it is made again at the claim's next decision. The store's
  other refusal of the same delete — `the claim's row holds another delivery`, naming both the
  delivery asked for and the one the row holds — is not this one and writes no line of its own. It
  means a write that put another delivery on the claim's row, a newer task's among them, committed
  after its answer was cut off, so the store holds one delivery where the daemon's memory holds
  another. That refusal fails the decision as any other store failure does, reaching the log as
  `supervise: an event failed` with the store's message, and owes no write: read as a retirement
  already made it would drop the delivery memory holds and leave the stored one pending and
  retired by nobody.
  The decision that met it is the one event lost. The daemon marks the delivery its memory holds
  unwritten, so it writes that delivery over the row the other write left, at the latest at the
  claim's next decision, and the retirement that follows it, once the task's turn is over, finds
  it under the id memory holds; the claim decides every event after the one the refusal cost, and
  no restart is needed to bring the row and memory together. A person's decision the other row
  held is not lost: the tree's next start or catch-up names it again, at worst a second time.
- **`supervise: a claim write landed, so the claim write the database did not take is owed no
  longer`** at Info, with `store=` (the store method that landed) and `state=` (the claim's state
  that write put in the row), is the close of that story: a write of the claim landed, and the row
  says what the daemon holds again. That write is the owed one made again, or another write of the
  whole claim that took its place, such as the admission of a spawn; `store=` and `state=` tell
  which. The reports the owed write carried — a turn that started, a claim that
  went ready or failed — are made right behind it, oldest first and before the report of the
  decision whose write landed, except one of a generation the claim has left (`supervise: an owed
  report is dropped; the claim has left the generation it was owed at`, at Info with its `state=`
  and `generation=`). A claim whose last `owed=true` line has no such line after it is still
  behind: while that daemon runs, the claim's next decision tries the write again, and a daemon
  that stopped since lost the mark, so its next boot takes the claim up from its row. One whose
  last line is `supervise: a claim write the store refused` (below) has dropped the write, and the
  daemon holds the claim as its row does.
- **`supervise: a claim write the store refused`** at Error, with `store=`, `stored=` (the state
  the claim's row holds), `refused=` (the state the daemon tried to write), `generation=`,
  `sqlstate=` and `constraint=`, means the store judged the row the daemon held and would refuse
  the same write again. The refusal is a check the row breaks (`23514`), a unique index another
  row holds (`23505`), any other SQLSTATE outside the owed ones above, or a refusal the store made
  itself. That last one has no `sqlstate`, and it names the store's rule as the constraint: a value
  the store refused before it sent a statement (`bigint-fit`, `int4-fit`, `json-encode`,
  `pause-stop`), or a retirement it refused because the claim's row holds another delivery than the
  one the retirement deletes (`other-delivery`). The daemon keeps none of that decision.
  It makes no other claim write of it and does nothing the decision was to do once its write
  landed: it revokes no capability, stops no registration and stops no process it had not stopped
  already. It reads the claim again from the store (the next line), so its memory holds what the
  store holds. A stop, a close, and a prompt retirement or registration deadline that relaunches
  its process ask the runtime to stop or release the process
  before their write, so after their refusal that process is gone. The daemon's next look at the
  claim finds it gone and recovers the claim as a daemon start over the same row would. A refused
  repair also carries `droppedReports=` and `droppedStops=`, the reports and any retained Pause
  stop records that the owed write held. The decision's event is dropped, with the `supervise: an event failed` error beside
  this line. The refusal is told once, as an alert and in a `claim-write-refused` notice to the
  architect described in [An agent keeps failing](#an-agent-keeps-failing). The line is a defect of the daemon or
  of its schema to file, not an outage.
- **`supervise: the claim was read again from the store after a refused write`** at Info, with
  `store=` (the refused call), `state=`, `generation=`, `delivery=` (the row's pending task, empty
  for none) and `writesWaitUntil=`, means the daemon built its memory of the claim again over the
  row it read, as a daemon start builds it. Until `writesWaitUntil`, one probe interval on, no write
  of that claim reaches the store. Each such write is owed, and the first decision after that time
  makes it, so a claim whose every write is refused tries one write in each probe interval and
  starts no process. Before it sends a ready or idle claim a task no turn has confirmed, the
  daemon asks the claim's agent for its state.
  An end the operator or the controller asks for inside that window is the one write it does not
  hold back: `legion claims stop` and the operator's close of a tree,
  whose stops of the tree's other claims are part of it. Such a request is not what the pacing is
  for: each makes one claim write and one read of the row, however often it is asked, while the
  pacing is there to stop a claim retrying a write the store keeps refusing. Holding one back told
  the asker to wait while the end stayed owed in memory alone — a daemon that stopped inside the
  window lost it, and the row kept the claim as it was, its session still listed in Dispatch with
  no process behind it. Each such request still passes its own refusals first: a stop still
  cannot end a tree's root, and a close is still put to the tree's own rule. A write the store
  refuses again fails the request with that refusal. The daemon's own decisions are paced as
  before (a boot's session conflict, the boot's stop of a controller an earlier boot launched).
  A read that fails or finds no row writes `supervise: the claim could not be read again from the
  store after a refused write` at Warn instead, with `store=`, `found=`, `error=` and `retry=`.
  The claim then decides nothing until a read lands, and the read is tried again every
  `probe_interval_seconds`. A request to the claim is answered with a wait. Every other event is
  dropped and counted, and the line of the read that lands names them (`dropped=`,
  `droppedEvents=`). If the Warn line keeps coming, look at the database.
- **`supervise: the task's confirmation rests on no result of its prompt; it waits for that
  result, and the task goes out again if none comes`** at Info, with `delivery=` (the pending task)
  and `event=` (`refused claim write`, `daemon restart`, `restart question` or `unanswered
  prompt`), means the daemon built the claim from the store after a refused write or at its start
  and found that task confirmed with no result of its prompt recorded, or confirmed it at a
  restart on the agent's word that it is in a turn, or (`unanswered prompt`) the task's prompt was
  written and no answer came within the send's wait: a slow agent takes such a prompt late and runs
  its turn. With `unanswered prompt` the line comes when a turn whose start named no prompt is
  taken for the task's, or, at a send's outcome, when a turn that started while that send was
  still out had already taken the task: the send whose prompt went unanswered, or a later send of
  the task that failed before its own prompt was written, which says nothing of the prompt that
  did go out. So a line naming a send that was never sent, "the prompt was never sent" or "the
  prompt is not sent", can stand beside this one: they are two sends of the one task.
  That turn may have been another input's, so the task is not
  retired at the turn's end: it waits for its own result. The result comes live after `agent_end`
  for a turn still running at the restart, for any turn after a refused write, whose connection
  stays, and for the turn of an unanswered prompt; for a turn that ended while the daemon was down,
  the shim replays it after its hello. With the result the task is retired once and nothing more is
  logged. Nothing to do; the next line says when no result came. If the agent refuses the
  unanswered prompt late instead, the daemon logs one of two lines. `supervise: the agent refused a
  prompt after its send's wait ran out; the turn taken for it was not its own, and the task goes
  back unread` at Warn comes when a turn had been taken for that prompt in doubt and no newer send
  of the task is out: the task is taken back at once, and that turn's end sends it again. `supervise:
  the agent refused a prompt after its send's wait ran out; no turn is taken for it` at Info comes
  in every other case: nothing is taken back, and no later turn is taken for that prompt (a newer
  unanswered send of the task keeps its own mark). Nothing to do for either.
- **`supervise: no result came for a task whose confirmation was in doubt; it is taken back and
  goes out again`** at Info, with `delivery=` (the delivery in doubt, which keeps its id) and
  `event=` (as above), means no result of that task came within
  `worker_rpc_timeout_seconds` after the turn's end as the daemon sees it (the hello, for a claim
  whose turn ended while the daemon was down), or by the end of the write window after a refused
  write if that is later, so the daemon took the task back and sends it again. The line records
  that decision: a pause or an answered update round holds the send, and a refused write of the
  take-back logs the line again for the same delivery. A shim that still
  holds the delivery answers the send from its record, the turn's result included, so the agent
  does not run the task twice; it never loses it.
  Nothing to do unless the line repeats for the same `delivery=`, the second time with
  `event=refused claim write`, which points at a refused write.
- **`supervise: a turn started`** and **`supervise: a turn ended`** at Info, each with the claim
  and its `generation`, and with `delivery=` where the turn is a task's, are how a reader tells a
  turn that started from one the daemon never saw, and a turn that ended from one still running.
  A start with no end means the turn is running, or that it ended another way: look for
  `supervise: process died`, `supervise: claim failed`, `supervise: claim exhausted`,
  `supervise: the agent reported its exit`,
  `supervise: the process
  speaks another plugin contract; relaunching it onto the current plugin`, or `supervise: the
  update round is over for this claim`, each of which says what became of the turn instead.
  An end names no `delivery=` though its start named one when an answer took the task back during
  the turn (a busy answer, a refusal, or a prompt that ran no turn): the turn was another input's,
  and the task is sent again at its end.
  A turn whose `agent_end` the worker stream lost when its connection broke still ends: the shim
  holds each turn end until the daemon acknowledges it (`turn_end_ack`), and after its next hello
  it sends again each end the daemon did not acknowledge, unless a later turn has started since.
  When Oh My Pi begins a new run while the daemon still holds the earlier turn open (no
  `agent_end` for it reached the daemon: a background job's wake or a queued follow-up started the
  next run), the daemon writes an end with `endRead=false` for the earlier turn and a start with
  `inOpenTurn=true` for the new run. The claim stays `working` and nothing else changes; the new
  run's own end closes the pair. Neither line names a `delivery=`: the new run confirmed no task.
  A start that names a delivery is the shim's replay of the running turn's start, answering a
  send of its task again, and writes neither line.
  A claim a daemon restart restored in a turn writes neither line for its first start, which may
  be the start of the turn the earlier daemon recorded.
- **`supervise: the shim sent again a turn end this claim's machine has taken; it ends no later
  turn`** at Info, with `turnEnd=` (the shim's number of the end) and `state=`, means the daemon
  recorded that turn end before the connection broke and its acknowledgement did not reach the
  shim, which sent the end again after its hello. The daemon acknowledges it again and does
  nothing else. **`supervise: the shim was not told that this turn end is recorded; it sends the
  end again when it next connects`** at Info, with `turnEnd=` and `error=`, is that
  acknowledgement failing to go out. Nothing to do for either.
- **`supervise: an answer of the task reached its send before the prompt was written; the prompt
  is not sent`** at Info, with the `delivery`, is a send whose prompt an answer of an earlier
  prompt of the task made moot while the send was still starting. The daemon writes no prompt and
  follows that answer: a result whose turn ran the task confirms it, and a refusal, a result with
  no turn or a provider error sends the task again under the same id. Where a refused claim write
  rebuilt the machine in between, the send's outcome is the Warn line
  `supervise: dropped a stale event` with `fence=answered` or `fence=send`, and no send failure is
  counted. Nothing to do.
- **`supervise: the agent's busy answer records the claim working; its task waits for the end of
  the turn the agent is in`** at Info, with the `delivery` and the prompt still `outstanding`, is
  Oh My Pi answering a prompt with `Agent is already processing`: at the send, after its
  acknowledgement, or in the prompt's result. That answer means the session is in a prompt, so a
  ready or idle claim is recorded `working`, with a `supervise: a turn started` line that names no
  delivery, and its task is held for that turn's end rather than sent again at every sweep and
  hello. When the turn's start arrives, **`supervise: the turn the agent reported has begun`**
  records the delivery it confirms, if any. The daemon logs no second start.
  The turn ends at its end on the agent's stream or at the end of the process.
  Oh My Pi releases differ when the prompt meets a run the agent started itself, such as one that a
  background job's result or an Envoy message starts. Some refuse the prompt with this busy answer.
  Others answer nothing and hold the prompt until that run ends, and then run it. There the send's
  wait ends with **`supervise: the prompt was lost to the transport; the delivery waits`**, nothing
  is charged, and a send made meanwhile carries the same delivery ID, so the worker shim passes no
  second prompt on.
- **`supervise: an abort dropped the prompt before Oh My Pi started it; the task goes back unread
  and is sent again`** at Info, with the `delivery`, is a person stopping a run the agent started
  itself while Oh My Pi held the task's prompt behind it. Nothing is charged. The task is sent again
  at the next turn end, sweep or hello. An abort of the task's own turn ends the task instead, as
  the end of any turn of it does. Nothing to do.
- **`supervise: the agent refused the prompt; it is busy with the turn of an earlier prompt of
  this task, whose result settles the task`** is a re-send of a task whose first prompt Oh My Pi
  acknowledged and is still preparing: its pre-turn work, such as a memory recall, outlasted the
  daemon's five-second wait for the turn. A re-send carries the task's one delivery id, so the
  worker shim answers one made after that wait from its record of the first prompt, and the line
  appears only for a re-send that reached Oh My Pi itself. The first prompt stays outstanding, its
  late turn confirms the task, and its result retires it, so a completion made in that turn is
  accepted and the task is not sent again after it. Nothing to do.
- **`supervise: the relaunch ended work the agent had running`** at Warn, with the `cause`,
  whether a `turn` and the task's turn (`taskTurn`) were cut off, the `background` work and its
  `kinds` the process last reported, and whether a report covers its last turn (`reported`), is
  a relaunch, a failure, a stop, or the daemon-launched controller's failure-budget hold, that
  ended the process while work of its agent ran. A stop is
  `legion claims stop`, the operator's close of a tree stopping its other claims,
  or the daemon stopping a controller it launched, and its cause is `its claim was stopped`:
  every retry that keeps the session resumes the stopped claim's session, which is told what the
  stop ended. That is `legion claims retry` without `--fresh-session`, the daemon's own retry of
  a stopped controller it keeps, the daemon's start of a stopped worker's task, and a child's next
  task start, which can start that child's own architect when an operator stopped it.
  The claim records what the process's end cut off (the `ended_work` column of its row), and the
  first prompt the next process is sent
  carries a sentence naming it: in front of the task the claim holds, or, for a claim that holds
  none, alone
  in a delivery of the daemon's own (`supervise: the claim holds no task; a delivery of the
  daemon's own tells its agent what the relaunch ended`, whose id starts `relaunch:` and which a
  newer task replaces while no prompt of it is outstanding). That delivery is also given when the
  claim's held task is dropped at its send: the issue left the task's phase, the task is an ask
  an older daemon queued for an update round, or a root architect's held task names nothing any
  more. A root
  architect's catch-up opens with the same sentence, and the daemon-launched controller reads it
  in front of its start message. Every turn cut off is told that its subagents and background
  jobs are gone. A process whose newest activity report is older than the start of its last
  turn is told the background work that report named, and that the daemon has no report of what
  that turn started. A process in no turn that has no report of its last turn (it left no report,
  or only one older than that turn) is told that the daemon has no report of the background work
  of its last turn, and so that every subagent and background job it started is gone. Nothing to
  do; the agent checks what that work did before it repeats it.
- **`supervise: a turn took the prompt that told the agent what its relaunch ended`** and
  **`supervise: a turn took the prompt that told the agent of the session its claim abandoned`**
  at Info, each with the `delivery`, mark the claim's record told. A record is told when a turn
  confirms a prompt that carried its sentence, and never when Oh My Pi only acknowledges the
  prompt, since it can acknowledge and then answer busy. Nothing to do.

- **`supervise: the confirmation of the prompt that told the agent what became of its earlier
  work was taken back; the next prompt tells it again`** at Info, with the `delivery`, is the
  turn that confirmed the task no longer counted as the agent reading that prompt: the turn was
  another input's (an Envoy notice's, say), the prompt came to nothing (a refusal, a busy answer,
  or no turn), a provider error failed a model call of the turn, or the process ended in a turn
  that confirmed the task before the prompt's result came (while its send was in flight or it
  waited on its result), since only that result says the turn was
  the prompt's.
  The record is untold again, and the next prompt carries the sentence.
  Nothing to do.

- **`supervise: the claim abandons its session, so the record of what the old session's process
  ended is not told to the fresh agent; the abandoned session's sentence says that work is
  gone`** at Info is a fresh session: the claim's first task names the session it left behind,
  and the record of the old process's end is marked told with no prompt.
  A record written later, of the fresh session's own process, is told after the abandoned session's
  sentence, in the same prompt.
  Nothing to do.

- **`supervise: the daemon's own delivery of a relaunch's record has nothing to say, since that
  record no longer tells; it is dropped rather than sent`** at Info is a `relaunch:` delivery
  that the claim still held when its record was told by other means, as a fresh session's
  start tells it.
  Nothing to do.

- **`supervise: restoring a launch the previous daemon did not finish as launching; no
  process is recorded for it`** at boot names a claim the store held live with no process, with the
  state it was stored in (`stored=`): a launch the previous daemon began and never recorded.
  The daemon relaunches its session once its orphan reconciliation has run.
  Nothing to do.

- **`supervise: refused a registration: the launch at its generation records no process`** and
  **`supervise: dropped a stale event`** with `event=StreamHello fence=process` mean a process
  registered or said hello for a launch the claim records no process for: a launch the daemon's
  stop cut short, or a retired process whose relaunch is waiting.
  The registration is refused with 409 and the claim stays `launching`; the next boot, or the
  relaunch, starts the claim's process.
  Nothing to do.

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
## A pod no reader can read

No issue pod stays because no reader can read its workspace.
The daemon reads no workspace before an update round replaces a pod, or before it closes the pod of an issue that left the workflow.
So it records no `workspace_unread` or `workspace_no_reader` hold, and no `unowned_` form of either.
At boot, it ends each `unpushed_work`, `workspace_unread` or `workspace_no_reader` hold, or `unowned_` form of one, that an earlier release recorded.
It also deletes each `workspace-no-reader` notice that was not sent.
`legion state --json` no longer has the `podReleaseRecords` key.

The daemon does not shut down an issue's pod for idle time.
When an issue other than its tree's root leaves the workflow while its tree still runs, the daemon's idle pass, which runs once a minute, closes the issue's pod.
If that pod still stands, read what keeps it:

```sh
legion state --config legion.yaml --json | jq '.issues["WIDGETS-12"].podHold'
```

`reason` names the hold, such as `paused`, `in_turn` or `background_work`.
For `background_work`, `detail` names the background work that a role reports.
No confirmation lets a pod go: [Confirm the release of a pod no reader can read](/legion/legion/running-legion/#confirm-the-release-of-a-pod-no-reader-can-read) says what the daemon does instead.

=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
## The work loops or stops

These arrive as comments on the Dispatch issue:

- **`Legion hook work-back fired at 5 moves back: testing to implementing. Prompted: implementer, tester, reviewer.`**
  A hook of your `legion.yaml` ([hooks](/legion/legion/running-legion/#legionyaml)) counted that
  move back and fired: the daemon wrote the hook's words to each role the line names, on that
  role's own topic, and posted this record of it. Nothing is held: the phase the move opened
  started its worker, and each role answers in its own turn. No hook writes to an architect: the
  daemon's own wake to an architect is a notice. For an issue with a plan, the moves back are one
  task's, and the line ends with that task: `… Prompted: implementer, tester, reviewer. Task: a.`
- **A review round whose pull request has already merged.** The reviewer submits its review of the
  task's own pull request through the retained review route (`POST /legion/v1/reviews/submit`,
  which an existing plugin's `submit_review` sends) as for an open one, and the daemon posts it at the
  merged head its record holds. An approval an earlier round submitted does not decide this one, so
  the reviewer submits its approval again, which ends the round. After a `request_changes`, Legion
  sends nothing back and tells the reviewer to complete its step; that completion is taken even
  where the reviewer had completed before, and records a defect of the issue for its next change.
  Send no `failed_tasks` with it unless the step reads another task's work and that work failed.
  Where the reviewer's review assignment names a head the pull request left before it merged, a
  review submitted with no `head` is refused with `REVIEW_HEAD_MOVED`: the reviewer reads the merged
  head and names it.
- **The merger merges nothing.** It merges nothing while the head conflicts with its base, which
  GitHub can neither merge nor start pull-request CI for: the merger merges the base forward itself
  while the issue stays in `merging`, and it merges the new head once the checks the repository
  requires pass. If the earlier approval still counts and covers the pull request's changes, a
  clean merge needs no separate review; for a conflict it resolved by hand, it waits for the
  reviewer's `COMMENT` on a correct resolution, or repairs a faulty one, which the reviewer
  reports with `REQUEST_CHANGES` (in `comment` mode, in its `COMMENT`). Otherwise
  it follows the ordinary review procedure at the new head. On a
  merge-queue base it enqueues whatever the repository's
  `squash_merge_commit_message` reads, and asks no person. A merge GitHub refuses is the merger's to decide
  on, quoting GitHub's own answer: wait for what GitHub waits for, merge again at the head it
  re-reads, fix in its merge of the base what the base's newer code breaks, send the issue back
  for a change to the change's own logic, or tell the architect what only a person can change.
  A pull request a person already merged needs no second merge.
  The issue still runs its ordinary remaining task steps before `verifying`, then waits for
  [the close conditions](/legion/legion/concepts/#the-close).
- **An implementer's completion refused `HANDOFF_NO_PULL_REQUEST`.** Check the task's pull request
  in Dispatch.
  The refusal names a pull request that closed without merging or one that merged at a commit
  other than the one the implementer reported.
  With no pull request recorded yet, the daemon can record the completion and hold the task
  until Dispatch records its pull request.
  An own pull request merged before `merging` keeps the ordinary remaining task steps.
  Use the matching remedy.

  - For repository work, open a new pull request and complete on it.
  - For a next change after a retained predecessor merge, with no own pull request and only an
    external record corrected, send the architect the exact changed record, version and evidence,
    then stop. Create no empty commit or pull request and claim no completion.
    Follow the [independent-result procedure](/legion/legion/concepts/#a-next-change-without-a-pull-request).
    This route does not accept `handoff_complete` without a pull request.

  When the refusal names a closed pull request, the architect decides whether the work should
  continue. To continue, open a pull request from the task's branch to its base and complete again.
  When it names a different merged head, check the delivered revision before you complete at that head.
- **A worker's completion refused `HANDOFF_STALE_ENTRY`.** The phase the completing turn was
  working ended under that turn, and the role has since been handed the phase's work again: the
  issue left the phase and came back, as when a request for changes ended a review round the
  reviewer had not completed. The daemon ends no turn, so the turn reporting the completion is of
  an entry behind the one the role's phases row names, and nothing is recorded. The refusal
  names the issue, the role and the phase, the entry the completion is of and the entry the
  role's phases row is on, and then what decided it, which is one of four readings: the
  completion is at another commit than the head the record holds, or the record holds no pull
  request for the issue; it names no commit at all, so it says nothing about any head; the phase
  ends with no handoff record this role writes — retro, merging, and `step`, the phase of a role of the issue's plan — so nothing the completion
  names says which entry's work it is, and no head it reports on answers for it; or the move
  that handed the phase out again moved the issue back, which asks for this phase's work to be
  done again whatever head the completion names. When the task of that entry already waits on
  the claim, the refusal says the turn began before it reached the session. It then tells the
  worker what to do in the same words the `legion` tool's description gives for the code: end
  the turn without completing; the daemon has queued the task of the entry the phase is on to the claim,
  in the same request as the refusal, and that task comes as the worker's next prompt; and that
  task is work of its own, done at the head it names and completed with a report of its own,
  never the refused completion's report, commit or verdict. A testing entry after such a move is
  for the head the fix pushed, and the verdict on the head before it answers for nothing there.
  A completion at the head the record holds is taken rather than refused, where the phase ends
  with a handoff record this role writes and no move back raised the entry it is behind: the
  phase was handed out again at that same head, so the work the new entry's task asks for is the
  work that turn did. The same code on a completion of an entry above the one the phases row
  names is one the record never produces, since the daemon raises the row in the transaction
  that composes the entry's task; that refusal tells the worker to end the turn and tell the
  architect. Either refusal comes only while the role works the phase the issue stands in. A
  completion of another entry than the role's phases row names, from a role that no longer
  works the issue's phase — a taken completion sent again once it has moved the issue on —
  is answered `HANDOFF_NOT_CURRENT_PHASE` instead, in the words the
  workflow answers that code with, `the <role> does not run phase <phase> of <KEY>; this
  completion changed nothing`, and nothing is recorded: the task of that role's entry was
  queued for the phase the issue has left, so the daemon drops it unsent and owes the claim
  none.
- **A worker's completion refused `HANDOFF_NOT_CURRENT_STEP`.** The completion is of the phase its
  task stands in, but not of the task's own current run at the step the task stands at: the run
  it reports is of another step of the task in the same phase (a late report of a step the task
  has left, or of a step ahead of it that it ran before a return), its role has no step on the
  task's line, or the task waits for its agent at its step, so no run of it is current there,
  whatever another task runs at that role. No task moves, no completion fact is recorded, no pass
  is counted and the completion's key stays unspent. The refusal names the role, the task, the issue and the
  step the task stands at, and tells the worker to end the turn without completing, in the same
  words the `legion` tool's description gives for the code; the daemon sends any next task
  itself. The owed answer tells the claim of a plan's task it owes nothing, so
  no reminder asks for the completion again.

The daemon reads no merge state, conflict or merge of a pull request from GitHub, and applies no
synchronize or merge-queue event.
The review round judges the merge state, its read time and the conflict read that the record
holds for the pull request.
The merger reads the merged head, merge commit and base from GitHub and reports them, and Dispatch
records the delivery, which Legion reads from Dispatch.
The final heads the record holds are the issue's merge head, the head a next change starts from,
and the head of each pull request the record holds as merged.
Verified close needs that delivery.

The daemon tells a conflict only where the record names the open pull request's current head as
conflicting with its base, while the issue is in the workflow. It tells the agent of the pull
request's task when that agent starts: `Pull request <url> at <head> conflicts with <base>. The
merger handles the conflict during merging.` A recorded conflict does not hold an approved review
round, and the daemon asks no implementer to merge the base.

An approved head that is behind can advance to the merger. If GitHub reports a real conflict
or the repository requires an up-to-date head, the merger updates the branch. A clean base
merge preserves the approval. GitHub still enforces the repository's rules.

Read Dispatch's workflow snapshot for the pull request's state and recorded checks.
The merger checks the base branch's requirements and the head's checks on GitHub.
GitHub decides whether the pull request can merge.

## A repository change is not applied yet

The issue says `Legion did not move this issue off <owner/name>: <why>. <what to do> <when>`.
`<why>` names the GitHub App not installed on `<other>`, as `the implement App is not installed on
<other>` (or the review App's, or `the implement and review Apps are not installed on <other>`),
and `<what to do>` is `Install it on <other>, or set another repository (…).`
A repository GitHub does not have reads the same way, because GitHub answers its installation
read as it answers an App not installed.
A name that is no `owner/name` is said with what is wrong with the name in place of `<why>`, and,
since no App can be installed on such a name, `<what to do>` is `Set its repository (…).`
`<when>` is `Legion moves the issue at its next event or at Legion's next boot, once both Legion
Apps are installed on <other>.`, and for a name that is no `owner/name` `Legion moves the issue at
its next event or at Legion's next boot, once Dispatch resolves it to a repository both Legion Apps
are installed on.`

An issue's repository is the one Dispatch resolves for it: the issue's own, else its nearest
ancestor's in its own project, else the project's default.
The record follows that resolution.
A change of it moves the record onto the new repository in the next pass that reads the
resolution:
an event of the issue from Dispatch,
the hand-over that completes a child handed to Legion,
or the pass over every recorded issue that the daemon makes once a boot is over.
When GitHub does not answer that pass's reads of the repository (a failure, its rate limit, or no
answer in time), the issue is told nothing and nothing waits on the record:
the daemon reads the issue again from Dispatch's listing and GitHub until GitHub answers,
and then moves it, or says why not with the line above, with no event of the issue and no restart.
That read comes at once unless one already owed covers the issue (one owed for it, or the read of
every recorded issue a boot asks for);
otherwise, and after each read GitHub still does not answer, it comes at the latest at the next
run of one backoff all owed reads share, 30 s doubling to 10 min, which starts again at 30 s only
once no read is owed.
A pass that read the record before another pass moved it moves nothing either, since two reads of
Dispatch at one sequence cannot be ordered (a hand-over, or an event that arrives late, after a
pass over the listing):
the daemon owes that issue the same read of Dispatch's listing and GitHub, and the record ends on
what Dispatch resolves then.
The move sends nothing to the backlog, reruns nothing and starts no new generation, so the issue keeps its phase
and whatever runs for it.

A repository a role App is not installed on, or one GitHub does not have, is the one case the
daemon does not move the record onto.
The record keeps the repository it has, the daemon writes the line above on the issue once, and the
record carries the change that waits:

```sh
legion state --config legion.yaml --json | jq '.issues["<KEY>"] | {repo, repoChangePending, repoChangeReason}'
```

`repoChangePending` is the repository Dispatch resolves the issue to now, and `repoChangeReason` is
why the daemon has not applied it, the `<why>` of the line above.
Install both Apps on it, as for any repository the daemon leaves out
([The daemon will not start](/legion/legion/troubleshooting/#the-daemon-will-not-start)), or set
the issue's repository to one they are installed on.
When you install a missing App, nothing tells the daemon, and nothing it reads again on a timer
moves the issue.
The daemon uses no read kept from an earlier pass to write the correction: it reads both Apps, the
repository's name and its default branch from GitHub afresh at the issue's preparation, so the
issue moves at the issue's next event from Dispatch or at the daemon's next boot.
The boot's own listing writes nothing for the change; the boot asks for the pass over every
recorded issue instead, which reads GitHub once the boot is over.
Installing the App starts no pass by itself.
Before #4493 the daemon read Dispatch's repository mapping, and a read that served a mapped
repository again moved the issues waiting on it; the daemon reads no mapping now, so every waiting
change, on a mapped repository or not, waits for the issue's next event or the next boot.
To move the issue at once, restart the daemon.
Create no new issue for the work.

Dispatch resolving the issue to no repository is said the same way, as `Legion did not move this
issue off <owner/name>: its repository resolves to none. Set its repository (…).` followed by
`Legion moves the issue at its next event or at Legion's next boot, once Dispatch resolves it to a
repository both Legion Apps are installed on.`,
and leaves nothing waiting on the record:
there is no repository to move to until the issue, an ancestor or the project names one.

Under `runtime: kubernetes`, once the daemon has moved the record it replaces the issue's pod,
because that pod holds the clone, the gh directories and the token of the repository the issue has
left.
The update round asks no role anything; it replaces the pod once nothing holds it, as for any
other pod replacement.
The issue's branch and its pull request are on the repository the issue left, and the
replacement makes no rescue: work a role has not pushed when the pod goes is lost with the pod,
except on a kept volume (`runtime.kubernetes.sandbox.microvm.keep_volume`, or the volume of an issue
admitted under `codex_issues`), where it stays in the old repository's workspace on the volume,
beside the workspace the next pod makes of the new repository.
Closing the issue or resetting it by hand deletes the volume.
The daemon can also delete a volume kept solely by `keep_volume` during a reset or replacement.
A deployment on `runtime: tmux` reaches none of that: a pane is in no pod, so nothing is replaced
and no update round is opened, and each pane works the repository the issue left until its next
launch, which provisions it a workspace of the new repository on the daemon's host.
The next task of each worker of the issue names the new repository, the one the issue left and the
moment of the move, which `legion state --json` also shows on the issue as `repoBefore` and
`repoCorrectedAt`.

## A status change did not stick

Dispatch commits the issue status. An authorized change on a running issue stands, including a
person's `in_progress` or `needs_review` on an issue in `verifying`. A change
to `done`, `backlog`, `icebox` or `triage` takes the issue out of the workflow. The controller can
pause an issue in `verifying` with `backlog` or `icebox` and keep its checks. To resume
verification, move the issue to `todo` or another status in the workflow.
Dispatch moves an admitted `todo` issue to `in_progress` before its first turn.
The daemon asks Dispatch for verified close when the work is ready to close.
Read the issue's task records for work in progress.

## An issue's stop or start waits behind its own launch

An issue's lifecycle rows, such as a launch, stop or workspace removal, run one at a time, oldest
due first. A stop or later start waits while
the row it names runs. Most often that row is a start whose pod is still launching
([A pod does not come up](/legion/legion/troubleshooting/#a-pod-does-not-come-up)). Other issues
are not held, and the issue's messages and notices run meanwhile.
A close also waits for an older `task-finished` notice on the same issue before it ends the architect's session or suspends the issue's pod.
`legion state` says so on its `held lifecycle rows` line, naming the row that has waited longest:

```text
held lifecycle rows: 1; the longest waiting, supervise row 802 of WIDGETS-12, has waited 2m30s behind row 801
```

`legion state --json` lists each waiting row under `heldOutboxRows`, with its `id`, `kind`, `issue`, `waitedSeconds` since it became due, and `waitsOn`, the id of the row that holds it.
For a running lifecycle row that holds another row past two minutes, the daemon also logs `outbox row held behind its issue's running lifecycle row` with `row`, `kind`, `issue`, `waitsOn` and `waited`.

## Intake events wait

A Dispatch event, an Envoy wake report or a stored notice of an unread role message waits on the
`ENVOY_NOTIFICATIONS` stream until the daemon's durable consumer reaches it.
`legion state` shows how far behind each consumer is on
its `consumer` lines ([Running Legion](/legion/legion/running-legion/#observe)), and `--json`
under `consumers`:

```sh
legion state --config legion.yaml --json | jq '.consumers[] | {name, waiting, oldestAgeSeconds, lastHandledAt, stalled, unavailable}'
```

- **`waiting`** is how many messages the consumer has not handled: not yet delivered, or delivered
  and not yet acknowledged. It counts the events the daemon acknowledges without acting on too.
  `0 waiting` is a consumer that is caught up.
- **`oldest`** (`oldestAt`, `oldestAgeSeconds`) is how long ago the oldest waiting message was
  stored: how long the event at the back of the line has waited. Seconds are normal. Minutes that
  keep growing are a consumer behind its stream, and once it handles the first delivery of a
  message stored more than five minutes before, the daemon logs `intake: a durable consumer is
  behind its stream; …` ([GitHub, NATS and the Secrets Broker](#github-nats-and-the-secrets-broker)). They can
  also be one event that keeps failing: a retried event keeps the time it was first stored, and the
  consumer hands on every event stored after it while it waits out its retry, so only that event
  waits. The daemon gives this age from the messages it holds, and gives none rather than an
  estimate: `oldest unknown`, with the reason under `unavailable`.
- **`STALLED`** (`stalled`) is messages waiting and none of that consumer's handled for 60
  seconds, since the last one (`lastHandledAt`) or, before the first, since the daemon started.
  The daemon is handling none of them: each delivery fails and is put back to retry (the database
  out of reach, say), or the message in hand does not finish. A message put back waits longer after
  each failure, from one second up to five minutes, and once JetStream has delivered it 21 times and
  an hour has passed since its first failure, the daemon gives it up and it waits no more
  ([A message the intake gave up](#a-message-the-intake-gave-up)). Search the daemon's log for
  the warnings that carry `retry_in` and `delivered` and name a `subject` of that consumer. The
  daemon writes one for each failed delivery: its message is the step that failed (each is
  listed under [A message the intake gave up](#a-message-the-intake-gave-up)), `error` says what
  fails, `delivered` how many times JetStream has delivered the message and `retry_in` how long
  the daemon waits for its next delivery.
  The issue worker is the exception: its warning has no `retry_in` and comes at most once a minute for each issue.
  Its event comes again after 1 second, then 2, then 4 and so on, up to 30 seconds.
  A handler that does not
  finish writes none of those lines while it holds
  ([a handling that outlives its window](#a-handling-that-outlives-its-window)).
  The stall is all that shows until the handler passes the intake handler limit and the daemon
  writes `an intake handler outran its limit and was cut`, so search for that line too
  ([GitHub, NATS and the Secrets Broker](#github-nats-and-the-secrets-broker)), whose entry
  says the limit this deployment runs with and where the daemon prints it. A consumer that
  stops is not a stall: it stops the daemon (`workflow intake stopped: …`).
- **`unavailable`** names what NATS did not answer in time, or refused, or says that the number or
  the oldest of the waiting messages is not known; the rest of the state is
  served all the same. Every consumer is read at the same time, each within two seconds,
  so one consumer's read that does not answer leaves the others' as they are. `read the consumer's
  info: …` leaves `waiting` 0 and `stalled` false, since neither is known: check that the daemon
  reaches NATS and that the consumer exists (`nats consumer info ENVOY_NOTIFICATIONS <name>`).
  `the number of waiting messages is not known yet: …` leaves `waiting` 0 and `stalled` false too:
  NATS still counts the messages for that consumer, for example after its leader changed. Read
  again later.
  `the age of the oldest waiting message is not known: …` is no failure of NATS: `waiting` and
  `stalled` are right, and the daemon is still to receive the oldest of those messages. After a
  restart it ends once JetStream delivers again what the daemon before had put back: within five
  minutes, or after a longer retry delay. While the daemon works
  through a backlog, a reading taken between two messages can show it too: read again. When it
  stays, the daemon takes no messages from that consumer: read its `STALLED` entry and the daemon's
  log.
  `read the oldest waiting message: …` leaves `waiting` and `stalled` standing and the oldest
  unknown (`oldest unknown` on the text line); that read has one second of its own, and the daemon
  makes it only when it does not hold the oldest message itself, and never with
  `scoped_nats_intake`. NATS refuses a
  request the daemon's user has no grant for without answering it, so a missing grant shows as
  `context deadline exceeded`, with the daemon's error line `NATS refused the daemon a permission:
  its NATS user lacks that grant` naming the subject. With subject
  `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` it is the stored-message get
  ([Envoy](/legion/dispatch/envoy/#the-nats-grant-a-legion-daemon-needs)).

While NATS does not confirm the last matching Dispatch event, recovery changes nothing and tries
again. The `error` of its line then holds `read notification stream target`. The line is `workflow:
the issues of the repositories to recover were not recovered from Dispatch's listing; recovering
them again`.
With shared intake, if a hold persists while the consumer reports no waiting messages, look for
`read Dispatch stream coverage for a quiet consumer`. This means the daemon could not confirm the
hold's target sequence. For each of these lines, check the logged `error` and any NATS permission
refusal for the leader probes on
`$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<consumer>-probe-leader` and
`$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<consumer>-probe-empty`.
Without the grant for these probes, recovery tries again without end, and a hold that already stands lasts longer, until the consumer itself reaches its target.

A hold counts only the Dispatch consumer that it was made with. Where NATS or an operator made that
consumer again, or its rank projects changed, the daemon reads a new target through the one that
runs and logs `admission: a hold waits for a new Dispatch target, since its own is not of the
consumer that runs` once, at INFO. While it cannot read one, it logs the warning `admission: a hold
has no Dispatch target of the consumer that runs, and none can be read yet` at each look, every two
seconds, and keeps the hold: an event whose project the daemon no longer follows can be the reason
until it is handled. Its `error` says why.

## A message the intake gave up

The daemon takes Dispatch events, Envoy wake reports and stored notices of unread role messages
through its durable intake consumers ([Intake events wait](#intake-events-wait)).

When the handling of a message fails, the daemon puts the message back, and JetStream delivers it
again: one second after the first failure, and twice as long after each later failure, up to five
minutes. When a retry calls for a longer wait, the daemon waits that long. Each failure but those of
the issue worker (below) writes one warning, which carries the failure's `error`, the wait
(`retry_in`), JetStream's count of the message's deliveries (`delivered`), and the message's
`subject` and `stream_seq`. Search for `retry_in` and `delivered` together to find every one of
them, because the warning's message is the step that failed.

When issue reconciliation fails and intake returns the notification to JetStream, intake logs `intake: the issue worker could not settle the notification and is returning it for retry`.
The warning includes `issue`, `revision`, `event`, `delivered` and `error`.
It carries no `retry_in` and warns at most once a minute for each issue.
JetStream redelivers after 1 second, then 2, then 4 and so on, up to 30 seconds.

A Dispatch event that the issue worker does not take, such as one of a project, takes these four
steps before every other step, for its read-back
([A Dispatch event that Dispatch does not store](#a-dispatch-event-that-dispatch-does-not-store)):

- `read whether the Dispatch fact is applied`: the daemon's database did not answer whether the
  daemon applied an event of this id already.
- `record the Dispatch fact applied already`: the daemon applied an event of this id already, and
  the database did not take the write that records this delivery as a duplicate.
- `read the Dispatch event back`: Dispatch did not answer, returned a non-2xx status or redirect,
  or returned an invalid event page.
  An empty global-log page also fails the read: it cannot establish whether a project update exists beyond the safe horizon.
  An empty issue-feed page confirms a miss instead, including for a watched foreign issue.
- `decode the Dispatch event read back`: Dispatch stores the event, and the daemon cannot decode
  what Dispatch answered for it.

A failure in the transaction that applies a message logs `retryable intake processing failure`.

A hand-off, a message for a stopped agent that the listener gives to its daemon, has one step of its
own:

- `hand-off not recorded; it is delivered again`: the daemon did not record what it did with the
  message.

A message that changes nothing by itself has one more step, such as an event that Dispatch does not
store, and an issue event that the daemon's issue worker has settled:

- `delete the open failure of a message acknowledged unapplied`: the database did not take the
  delete of the message's recorded failure, which the daemon makes before it acknowledges the message.

Two more name a write of the record itself, which failed, so the message waits for its next
delivery rather than being given up: `record the give-up of a message that does not decode` and
`give up a message whose delivery did not end`. A record write that fails after a failed handling writes the warning
`intake: the give-up record of a delivery was not written; the delivery goes on without it`, then
the warning for the step that failed.

From the first failure the daemon keeps the whole message in its database, with the error of the
last failure.

The record names one of these reasons for giving up a message.

- **`bound`**: JetStream has delivered the message 21 times, and its first failure is at least an
  hour old. With the waits above, both are true at the 21st delivery, about 64 minutes after the
  first.
- **`did not end`**: one delivery ended in no recorded failure, because the daemon stopped or
  crashed while it ran or because the record of its failure was not written, and the bound is
  reached. The next delivery gives the message up before its handler runs again.
- **`retention`**: the stream would delete the message before its next delivery.
- **`undecodable`**: the message does not decode. The daemon gives it up at its first delivery.
- **`consumer moved past`**: the consumer moved past the message without delivering it again,
  because the consumer was made again past it or the stream deleted it. A sweep finds such a
  message within a few minutes. Its record keeps the error `the consumer moved past it without
  delivering it again`, so the error of its handling is in the earlier failure warnings (those
  that carry `retry_in` and `delivered`) with the same `stream_seq`.

A message given up is terminated: JetStream does not deliver it again, and its consumer counts it
as handled and moves past it. The daemon writes one error line, `intake: a message was given up`,
with `consumer`, `subject`, `stream_seq`, `delivered`, `reason`, `record`, `record_kept` and the
start of the `error`. Where the error is cut, the lines `intake: a given-up message's error in
full; …` with the same `record` carry the whole of it.

A give-up of an event of an issue that the daemon records in a Legion tree keeps its record, which
stays open until a replay or a discard closes it, and the issue's architect is told: one
`message-refused` notice goes a minute after the issue's first give-up, counts each give-up of
that minute and names up to 20 of them by record id, consumer and subject, with the commands an
operator runs on them. A give-up of an event of an issue that no Legion tree records keeps only
the error line, with `record_kept=false`: no record and no notice. Any other give-up (a GitHub
event, a wake report, a handoff, or a message whose subject names no issue) keeps its record for
an operator, and nobody is told. The controller is not told of give-ups.

A give-up of a Dispatch message also has the daemon read the issue it was about from Dispatch at
once, and apply that issue's status, `legion` label or parent, where its record shows another,
down the path the event of that move takes: a person's `backlog` or `done` whose event was given up
still stops the issue, and a removal of the label still takes a root waiting in the line out of it.
When the daemon makes the Dispatch consumer again, at the next message or at the place that the
database keeps for it, the stream may have passed events that the consumer never delivered. So the
daemon then reads every issue of its project the same way, in one listing; at boot, the boot's own
listing is that read. Neither
read writes anything to Dispatch of its own: a write either queues through the outbox, as that
event's own write would, or does not happen. The daemon writes no line for a field that it repairs
this way. A read that fails is logged at `WARN` as `workflow: the issue reconcile could not read an
issue from Dispatch; it reads it again`, or for the listing as `workflow: the issue reconcile could
not read Dispatch's listing; it reads it again`. A read that could not be applied is logged as
`could not reconcile current admission work`. The daemon reads each of these again on its own
backoff; where Dispatch answers nothing at all, the reads after it wait for that backoff too.

An operator acts on the records with `legion intake replay` and `legion intake discard`
([Running Legion](/legion/legion/running-legion/#replay-or-discard-a-message-the-intake-gave-up)),
and the controller with its `legion` tool's `replay_give_up` and `discard_give_up`. Each takes one
record by its id (`--give-up`, or `giveUp`), or every open record of one consumer at or below a
stream sequence (`--consumer` with `--through-seq`, or `consumer` with `throughSeq`).

1. **Read the give-ups.** `legion state` prints one line for each consumer with open give-ups,
   with how many and the newest stream sequence among them, and one line for each of the ten
   newest:

   ```text
   intake give-ups legion-go-WIDGETS-dispatch: 1 open, newest seq 48213
   intake give-up 412 legion-go-WIDGETS-dispatch notifications.dispatch.issue.WIDGETS.WIDGETS-14.issue.updated seq 48213 gave up 2026-10-03T08:55:02Z after 1 deliveries (undecodable): Envoy envelope payload is not JSON
   ```

   `legion state --config legion.yaml --json | jq .intakeGiveUps` lists the 50 newest, each with
   the first 300 characters of its `lastError` ([Running Legion](/legion/legion/running-legion/#observe)).
   The issue's architect reads the record ids in its `message-refused` notice, and the controller
   reads the counts in `read_state`'s summary, as `intake give-ups <consumer> open <n> newest seq <seq>`.
2. **Find the cause in the last error.** An issue event uses `notifications.dispatch.issue.<PROJECT>.<KEY>.…`.
   A wake report uses `notifications.legion.wake`, which every project shares, or a subject of its
   own project: `notifications.legion.<token>.wake`, where `<token>` is the project's letters and
   digits in lower case, or the private `private.<PROJECT>.notifications.legion.wake`.
   A notice about a message to a role uses `notifications.envoy.kept.daemon.<PROJECT>.<role>`.
   To decode that notice, the daemon needs its `Nats-Msg-Id` header and a role-lane exception
   as a JSON object with fields of the expected types.
   Search the daemon's log for the give-up line with `record=<id>`.
   A replay of the record by its id shows the error again. A replay that returns `failed`
   leaves the record as it was. [Notice body and handling](/legion/dispatch/envoy/#notices-of-a-role-message-envoy-did-not-deliver)
3. **Clear the cause.** If the database or Dispatch is unavailable, continue once it answers again.
   Retry after a rate limit clears.
   If the daemon caused the failure, hand the defect over as an issue for Legion.
4. **Replay once the fix runs in the daemon.** A replay applies the stored message through the
   handling a live delivery takes, and publishes nothing to the stream. It judges the fact against
   the records as they stand now: however late the replay comes, a fact older than what an issue
   or a pull request holds moves no record back, and it wakes no worker for a head the pull
   request has left. Replay one record by its id, an open one or a discarded one, or every open
   record of one consumer at or below a stream sequence. The newest sequence on the consumer's
   line takes all of them:

   ```sh
   legion intake replay --config legion.yaml --operator-token-file operator-token --give-up 412
   legion intake replay --config legion.yaml --operator-token-file operator-token --consumer legion-go-WIDGETS-dispatch --through-seq 48213
   ```

   Read the outcome of each record. Outcomes of `applied`, `already applied` and `no fact` close
   the record. A Dispatch event that Dispatch does not store is one example of `no fact`.
   `no fact` can also mean that somebody discarded another copy of the same wake report: a replay of
   a consumer's records skips it and closes its record as discarded, with a reason that names the
   other give-up.
   A replay by the id of either record applies the wake.
   `failed` leaves the record open with its error. A replay from the retired GitHub consumer
   fails with an unsupported durable subject.
   One call takes at most 100 records, the lowest stream sequences first, and `remaining` counts
   the open records left after it. Run the same call again. A record that fails stays open and comes
   first again at the next call, so once 100 records keep failing, no bulk call reaches the
   records after them. Discard those that can never apply, or replay a record after them by its
   id.
5. **Discard a message that can never apply**, with the reason: most often a payload that does
   not decode, which its producer should not have published. A discard applies nothing. Its record
   stays, with the time, who discarded it (`operator`, or `controller session <id>`) and the
   reason, so a replay by its id undoes a wrong discard. A discard of a wake report holds for its
   copies on the other wake subjects too, until a replay by the id of one of its records. A discard of
   a consumer's records passes over a record that a running replay holds.

   ```sh
   legion intake discard --config legion.yaml --operator-token-file operator-token --give-up 412 --reason 'the payload is not JSON, so no release can apply it'
   ```

The daemon refuses a discard whose reason is blank or longer than 2,048 characters
(`400 GIVE_UP_REQUEST_INVALID`), an id of no give-up of this project (`404 GIVE_UP_NOT_FOUND`), a
replay of a record a replay closed and a discard of a closed record (`409 GIVE_UP_CLOSED`, naming
how and when it closed), an id that a running replay holds (`409 GIVE_UP_BEING_REPLAYED`), and
every call to a daemon that runs no intake (`503 NO_INTAKE`).

## An issue whose Dispatch event log cannot be read

The daemon logs the error line `workflow: the listing leaves out of admission an issue whose
Dispatch event log cannot be read` with four fields:

- `issue`: the issue's key.
- `event`: the place of the event that the daemon cannot read in the issue's Dispatch event
  log, counted from 1.
- `seq`: the Dispatch sequence of that event where the event itself decoded, and 0 where it did
  not.
- `error`: the error, which names the issue and the cause.

The boot's listing of Dispatch's issues, or the listing of a repository recovery
([Running Legion](/legion/legion/running-legion/#the-projects-repositories)), found a root in
`triage` that carries the `legion` label and that the daemon does not record. For such a root,
the daemon reads the issue's whole Dispatch event log to learn who set the label: the daemon moves
the root to `todo` itself only for a label a person set. The daemon could not read this log, for
one of two causes:

- The log holds an event that the daemon cannot decode. It is an event that does not decode as a
  Dispatch event, or an `issue.created`, `issue.updated` or `issue.closed` event whose payload is
  no JSON object, whose `status` is not a string or whose `labels` is not a list of strings (a
  `null` reads as absent).
- A page of the log holds an event that the daemon cannot read: the event does not decode as an
  object with a whole-number `seq`, or its `seq` is not above the `seq` before it (0 before the
  first event). Its `error` holds `page issue events for <KEY>:`.

So the daemon cannot tell who set the label. It leaves the root out of admission: it records
nothing, queues nothing and writes nothing to Dispatch. The rest of the listing applies. The line
comes back at every boot and at every recovery of the root's repository, because the daemon reads
the whole log from its start and Dispatch never rewrites a log.

While the daemon does not record the root, a live event that still shows the root labelled and in
`triage` reads the log too. Its preparation fails the same way, with the warning `prepare the
issue's repository`, and the intake gives the message up at its bound
([A message the intake gave up](#a-message-the-intake-gave-up)). The daemon keeps no record of that
give-up, because no Legion issue owns the event: the give-up line, with `record_kept=false`, is all
that is left of it.

A person ends the line, whatever its cause. Either the person moves the issue to `todo`, which
admission takes without reading the log, or the person takes the `legion` label off. Any other
move out of `triage` ends the line too.

Any other failed read of the log, every refusal of it included, is not this line: it fails the
whole listing and leaves no root out. A recovery reads the listing again later. The boot does one
of two things:

- It waits and reads the listing again when Dispatch is out of reach: no answer, a 5xx, a `401`,
  `403`, `408` or `429`, or a 4xx without a Dispatch error code.
- It stops and names the error on every other failed read: the `400 INVALID_QUERY` of a query
  out of the route's bounds, the `404` with the message `no route for …` from a Dispatch that
  does not have the events route yet, any other 4xx with a Dispatch error code, a refusal of the
  transport (for example a TLS alert), or an answer whose body is not a page of events.

An issue history read returns `404 ISSUE_NOT_FOUND` if the daemon cannot read the issue's project.
The history route also gives this answer for a missing issue when it checks project visibility.
With no private project, an unrestricted caller bypasses that check and gets an empty event log for a missing issue.
If project access was lost after the boot's credential check, check the project's grant for the person in `BROKER_EXCHANGE_ACCOUNTS`.

A `500` can be about one issue: an ask event in its log whose stored payload Dispatch cannot read makes that log read fail.
The boot waits on that issue and logs `prepare who set the label of <KEY> for admission`.
To let the boot complete, move the issue to `todo` or remove its `legion` label.
The next attempt does not read the issue's log.

### A recorded issue whose listing needs a status source

The same unreadable-log line also comes from preparing a newer listing of a recorded issue.
Every issue still in the workflow needs this read when the listing's sequence is newer than the record's `LastDispatchSeq`, even when their statuses match or no marked status write is open.
Outside the workflow, a committed close (phase `done` with status `done`) needs the read when the listed status differs; any other recorded issue needs it only when the status differs and an open marked-write identity needs matching.
Equal or older sequenced listings read no history.
The read recovers the author of the listed status's actual change and any marked-write identity, including the `write_id` of a next change's own `todo`.
This lets the daemon preserve a committed close through an earlier daemon status echo without hiding a fresh person's move.

`EventsAfter` reads the issue's log after the record's `LastDispatchSeq` through the log's current end, in 200-event pages.
`NewestStatusChange` then selects the newest status change at or below the listing's sequence; that sequence bounds selection, not the network read.
Comments, messages and claims can advance the log without advancing the issue record's `LastDispatchSeq`.
An in-workflow record can therefore trail the listing even when no issue field changed, adding a paged walk for each such issue at boot or retry.

An unreadable event page, or an event the daemon cannot decode at or below the listing's sequence, produces the unreadable-log line above, naming the issue, event, sequence and error.
The daemon leaves that one issue out of admission, keeping its record and marked-write identity unchanged while the rest of the listing applies.
When Dispatch answers the history read with a 5xx, the daemon instead logs `workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the retry after the boot reads it again`, with the fields `issue`, `status`, `code` and `error`, and leaves that one issue out too.
Every other failure of that read, including no answer at all, any 4xx or an answer whose body is not a page of events, fails the whole listing.

An issue left out for an unreadable log or a 5xx is owed a retry after the listing commits.
After the boot, once the daemon has prepared the repositories its records name, it reads the project's listing and each owed issue's history again, first after 30 seconds and then at a doubling interval up to 10 minutes.
The boot's listing attempt has a five-minute context deadline; a production retry pass has a 15-second context deadline for its listing, preparation and reconciliation.
History reads run in listing order, one issue at a time.
Each failed attempt is logged.
Once the reads succeed, the prepared listing goes through the same admission and status-source rules as the boot's listing, including a hold while the consumer catches up.
A successful retry pass keeps an obligation only for an issue it leaves out again.
It drops an obligation if the record disappears, the listing no longer returns the issue, or the record reaches or passes the omitted summary's sequence.
It also drops the obligation if the issue was in the workflow when omitted and has since left it other than by a close, such as a park or a hand-over; an issue already out of the workflow when omitted can still need its history retried.
A close moves no sequence, so an issue at phase `done` with status `done` stays owed while its record trails the omitted summary's sequence: the retry reads its history, applies a person's move that only the history holds, and keeps the close over the daemon's own status echo.
A failure of the whole retry listing leaves every obligation owed for the next attempt.

A temporary 5xx needs no issue edit: once Dispatch answers the read, the next successful attempt prepares the listing again.
An event the daemon cannot decode fails each attempt that still includes it, because Dispatch never rewrites a log.
The line comes back at each attempt, every 10 minutes once the interval reaches its cap.
A person can end the repeated line with an edit or move that writes the issue's next event: once the daemon applies that event at or past the omitted summary's sequence, the retry owes no further read.

## GitHub, NATS and the Secrets Broker

- **`github_app_not_installed: <role> not installed on <owner>`.** Install that GitHub App (the
  implement or the review App) on the repository's owner.
- **`NATS refused the daemon a permission: its NATS user lacks that grant`** (an error line with
  the `operation` and `subject`). The daemon's NATS user is missing a grant;
  [Envoy](/legion/dispatch/envoy/) lists the subjects it needs. A daemon can boot healthy and
  consume events with one grant missing, so search the log for this line after a NATS change.
  A daemon of an earlier release subscribes to `notifications.envoy.exceptions.notifications.role.>`, a right that the auth service and a `daemon: true` hub user no longer give.
  It logs this line for that subject once at each sign-in and works on: it does not need those reports.
  A hub user with a `permissions` list of its own keeps the right until its list changes.
  Take the subject out of such a list before the first project turns private, since each report carries the text of a role message of any project.
- **`intake: an earlier release's durable consumer's delete was not answered in time, …`** (a
  warning with `consumer`, `subject`, `bound` and `error`). Once its consumers are open, each
  start requests deletion of `legion-go-<project>-dispatch-server`.
  With unscoped intake it also requests deletion of `legion-go-<project>-github`.
  It waits `bound` for each answer.
  When the `NATS refused the daemon a permission` line names the same `subject`, the daemon's NATS
  user lacks the grant for that delete and the consumer stays on the stream.
  With no such line, the request timed out and NATS may still delete the consumer.
  The daemon starts either way. Give the user that delete,
  with the denies that a hub does not add to such a user
  ([Envoy](/legion/dispatch/envoy/#the-nats-grant-a-legion-daemon-needs)), and the next start
  deletes the consumer. A daemon that connects with a service token on a `daemon/-/*` entry
  gets the auth service's daemon grant (`natsgrant.Daemon()`) whole, which holds no consumer
  delete. Expect both lines for those deletes at each start. Search its log for refusals
  of other subjects. `intake: an earlier release's durable consumer could not be deleted, …`
  is a delete that failed with another error, which the line's `error` names.
- **`intake: a durable consumer is behind its stream; every event it has not reached yet waits for
  it`** (a warning with `consumer`, `behindSeconds`, `pending` and `delivered`, which is always 1).
  The daemon is handling the first delivery of events JetStream stored more than five minutes
  before; it says so at most once a minute per consumer. An event delivered again writes no such
  line, however old: it keeps the time it was first stored, so its age is its own, and the consumer
  hands on the events stored after it while it waits out its retry. Each failure of such an event
  writes the warning with `retry_in` and `delivered` instead, and a wait that is no failure writes
  `an intake fact waits and is applied again after its delay` at INFO
  ([Intake events wait](#intake-events-wait)); a
  second delivery of an event that had already applied writes `an intake fact was delivered again
  and dropped as already applied` ([a handling that outlives its window](#a-handling-that-outlives-its-window)).
  The Dispatch consumer can hold a status change, each of the three wake consumers a wake report and
  the kept consumer a notice of an unread role message.
  A new or lost consumer of the project's own wakes (`legion-go-<project>-wake-project` or
  `-private-wake`) reads its subject from the beginning, so the line that it is behind its stream is
  no fault while it passes old wakes. In a measurement that took 4 to 5 s for each 1,000 wakes.
  `legion state` shows the count, the age of the oldest waiting message and whether the consumer
  has stalled ([Intake events wait](#intake-events-wait)).
- **`admission: pass`** (an info line with `fact`, `owed`, `began`, `duration`, `paid`, `reads`, `paused`, `admitted` and `released`).
  One admission pass committed: the read of the project's live records that releases the slots no issue needs any more, admits the waiting line while slots are free and judges the admission block.
  A pass holds the fact lock that every fact takes, so while passes are long and close together every consumer waits behind them.
  An ordinary fact that wrote records the pass reads, the release of a boot catch-up hold, and a task confirmation (`intake.TaskConfirmed`, whatever it wrote), owe a pass and run none.
  A fact whose settle writes a phase worker's start that waits for a slot of an issue holding none, such as the start of a parent back from its children, owes a pass too, even where it ran its own: that pass judged the line before the start was written.
  A fact owes one pass however many of these reasons it has.
  The daemon then applies one owed pass as a fact of its own, which writes this line with `fact` `intake.OwedPass` and `owed` true, once the rest since the last pass of any kind ended has passed: twice the summed `duration` of every pass that began since the last rest ran out, owed or not, and never less than two seconds.
  So an issue that a fact made ready is admitted within one rest and one pass of the fact.
  A fact that keeps its own pass, such as the controller tick, the boot or a rank read, writes the line with its own type (`intake.ControllerTick`, `intake.DaemonBooted`, `intake.RankDecisionRead`) and `owed` false.
  Boot listing reconciliation and repository recovery also write the line, with `fact` `admit.Reconcile` or `admit.Recover` and `owed` false.
  Both listing passes contribute their committed duration and end to the timer's rest, just as a fact's pass does.
  `began` is when the pass began, under the fact lock, and `duration` runs from then to its commit (integer nanoseconds in the JSON log).
  `paid` is the count of passes owed since the daemon started, as the pass read it when it began: the pass pays every owe up to that count, whatever its `fact`, so no owed pass follows it until a fact owes again.
  `reads` counts the reads of the project's live records the pass's fact or listing made, never a read outside the applied operation such as the state route's, `paused` is true where the project's pause stopped the pass before its promotion (such a pass reads the project only to judge the admission block, where it pays the owe of a fact that wrote records), and `admitted` and `released` count the issues it admitted and the slots it released.
  A pass whose transaction rolled back writes no line.
- **`admission: the owed pass failed; the pass stays owed`** (a warning with `error` and `failures`).
  The daemon could not apply its owed admission pass: `error` says why. The daemon writes this line once, at the first failure in a row.
  A try that fails after another pass has paid the count it was for starts no new run of failures and writes no new warning or cap line: nothing stays owed. It can still write the line that ends an earlier run, where that pass paid the count the run failed on.
  The pass stays owed. Each try comes the rest after the failure, doubled for each failure in a row before it, and never more than five minutes after the failure, even where the rest is longer. The daemon sets that wait when the try fails, from the rest at that moment, so a pass of another fact that pays nothing it failed on moves no try, even where it makes the rest longer. Once the wait reaches five minutes, each later try of that run of failures comes five minutes after the failure before it, even where the rest falls; the time a try takes to fail is not part of that wait. The rest counts the time the failed apply took as it counts a committed pass's `duration`, except where the daemon cannot tell whether the apply committed; a pass owed with no failure before it waits the whole rest.
  While the owed pass fails no owed pass commits, and an issue that a fact made ready waits for the pass of a fact that keeps its own, such as the controller tick's, which pays what is owed.
- **`admission: the owed pass keeps failing; it tries again at its longest wait until a try applies`** (an error with `error`, `failures` and `every`).
  The wait between tries of the owed pass reached its longest: `every` (integer nanoseconds in the JSON log) is five minutes.
  The daemon writes this line once in a run of failures, and keeps trying at that wait while the pass stays owed.
- **`admission: the owed admission work applied after the owed pass failed`** (an info line with `failures` and `by`).
  The owed pass's failures in a row ended. `by` names the pass that first paid the count the owed pass failed on: `the owed pass` where its own try paid it, or `another pass` where the pass of another fact paid it, also while a try of a newer count ran, whether that try failed or applied. A pass that pays a later count after that does not change `by`.
  The next owed pass waits the plain rest again.
- **`admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass`** (a warning with `issue`, `seq`, `failures`, `limit` and `error`).
  The owed pass applies each listing that admission held for it on its own, and this one failed: `error` says why.
  Its changes rolled back, the other listings and the pass applied, and the next owed pass tries the listing again. `failures` counts its failures in a row, up to `limit`.
- **`admission: a retained listing failed in owed passes in a row and is dropped; a later listing of its issue queues it again`** (an error with `issue`, `seq`, `failures` and `error`).
  The listing failed in 6 owed passes in a row, and the owed pass stopped trying it. Dispatch's change at `seq` is not applied to the issue's record; the pass's other work commits.
  Five minutes after the first drop of a wait, the daemon asks the issue reconcile to read each issue dropped since (the next line); a later drop joins that wait, so its issue is asked for sooner. That reconcile reads the issue from Dispatch and queues the listing again where the record still differs; a boot or another listing of the issue does too.
  Where the same `error` comes back each time, fix its cause.
- **`admission: the issues of dropped retained listings are listed again`** (an info line with `issues` and `after`).
  `after` (five minutes) after the first drop of a wait, the daemon writes this line and then asks the issue reconcile to read each issue in `issues` again; drops within that wait join it. Where the daemon is already stopping when the wait ends, it writes no line and asks for no read; a stop that begins just after can still leave the line and the queued reads.
  The line announces the batch: the reads are queued after it, not done. The issue reconcile reads each issue next; where a read fails, admission owes the issue another read, which the issue reconcile makes at its retry interval.
- **The Envoy listener published no settlement event for a head.** Check the head's CI state in Dispatch.
  The Envoy listener's logs show whether it published a settlement for that head.
  Look in the logs of every listener pod of the machine: only the pod that held the delivery lease then
  logged it.
  - The listener writes `checks held a head` for a head's record that it has
    not settled after 10 minutes with no event. The line names what holds the record: `running`
    names each check run that has not finished and holds the record, which a job of an earlier
    attempt or of a re-run that has ended does not, `suites` names each check suite that holds it,
    with its App: a suite not completed that is GitHub Actions' or whose App the record does not
    know, or a GitHub Actions suite of a workflow run waiting for a person to approve it (a fork's
    pull request from a first-time contributor), which GitHub reports completed with
    `conclusion=action_required` and no pull request listed, and which the record holds as
    `status=waiting conclusion=action_required` until the approved runs are read; the same suite
    listing its pull request, as a bot's review wait on a head in the pull request's own
    repository, holds nothing. `held` names each check suite whose record is incomplete, by its id
    and a reason, once for each reason, and can be the only hold named: `running` and `suites` are then both empty.
    `overflowed`, `event_refused` (the head's event was past its size limit, or NATS refused it),
    `no_run_id`, `legacy` and `claimed` name the other holds. It is a warning when the record holds a check run and
    `running` is empty. The listener reads the record from the bucket's stream leader for this
    line; when that read fails, the line is a warning with `record_unread`, the read's error, and
    names the head and its holds without `running`, `suites`, `held` or `no_run_id`. A read that finds no record writes no line: the bucket has moved on
    from that record, and a later record that is still held gets its own line.
  - The reasons in `held`:
    - `run's suite missing`: the record holds a run or a started workflow, and no check suite for it.
    - `suite short of its runs`: GitHub counts more runs in the suite than the record holds for its
      newest attempt.
    - `suite's newest attempt running`: a re-run started, and the suite's recorded end is an earlier
      attempt's.
    - `suite's run count unknown`: the suite completed, and the record has no count of its runs.
    - `completion of suite's newest attempt unknown`: the record cannot tell which attempt the
      suite's recorded end belongs to.
  - Such a head settles once the missing fact arrives: from a webhook of the run, the suite or the
    workflow run that holds it, or from a read of GitHub. The listener asks Dispatch for that read
    after the same 10 minutes, or sooner for a re-run of some jobs, and asks again on waits that
    double up to 6 hours. It logs `checks asked Dispatch to read a held head from GitHub` with
    `next_ask_in`. It asks for no read of a head that is `overflowed`, or of one that no webhook
    recorded and that only waits for a run or a suite to finish: before `ci-lane serve`, the
    passes of Dispatch's CI reconcile read that one.
  - Dispatch's CI verify loop answers those requests, also after `ci-lane serve`
    ([CI lane controls](/legion/dispatch/server/ci-lane/)). It runs in a server that has NATS, the
    GitHub App's configuration and the `worker` role. That server's rate reading counts its calls
    under `ci_verify`. `github.ci_reconcile.state` in `GET /healthz` says nothing about it: that is
    the CI reconcile, which is `off` while the lane serves.
    Without that loop, a held head still settles if a later webhook or a repair answer brings the
    missing fact. A webhook cannot bring every fact: a re-run of only the failed jobs keeps the
    others, and GitHub sends no webhook for a job that it keeps.
  - Dispatch's own CI record is separate from the listener's record. [CI repair](/legion/dispatch/server/ci-repair/) reads an object only when a retained receipt names its lost copy. If the broker still has the copy, repair leaves it to the normal intake.
  - The listener writes `checks settlement published` for each settlement it publishes.

  Legion reads `checks` and `ci_failures` from the issue's workflow snapshot in Dispatch.
  If Dispatch has the updated checks and the task still waits, check the Dispatch consumer's lag
  ([Intake events wait](#intake-events-wait)).
  For a failed Dispatch event, see [A message the intake gave up](#a-message-the-intake-gave-up).
- **`an intake handler outran its limit and was cut`** (a warning with `consumer`, `event_id`,
  `fact` and `limit`). One message's handling ran past `limit`, the handler limit
  `worker_rpc_timeout_seconds` derives for this deployment, so the daemon cancelled the
  handling's context and naked the message: nothing of that event was applied. Intake reports
  the message in progress only until the limit, and the handler returns once the step that is
  running honours the cancelled context, which every step does at once today; only then is
  this warning written and the message naked. The event is sent again, and its `delivered` count
  goes up by one, no sooner than that return: one nak delay after the nak (a second after the first
  failure, twice as long after each later one, up to five minutes), or at the consumer's next pull
  where the step held the handler past about one acknowledgement window
  after the limit ([a handling that outlives its window](#a-handling-that-outlives-its-window)).
  The reports stop at the limit, so a handler cut there has had no report for whatever it ran
  past the limit. A step that ignored the cancelled context would hold the message, and this
  warning, for the whole of its own run. Between this
  warning and the nak the daemon writes one more line under the same `event_id`, naming the
  step that was running, with the error `context deadline exceeded`; this warning is the one
  that names the cut. Every step is a `pgx` call or a Dispatch or GitHub read that gives up on
  a cancelled context, so the wait for the return is short, and each read is cut on its own at
  the acknowledgement window, so a handling that reaches the limit is most often waiting on the
  database. Two Postgres advisory locks are what it most often waits on. The first is the
  project's barrier, `pg_advisory_xact_lock(1208004, hashtext('<project>'))` with `<project>` the
  daemon's `project` in legion.yaml, which every fact takes exclusive for the length of its
  transaction, and the daemon's other lifecycle writes take too, so the holder is as often one of
  those as another fact. The second is the key `pg_advisory_xact_lock(hashtext('legion.apply_fact'))`,
  which every exclusive holder of every project in the database takes right after its barrier
  (`legion_take_exclusive`): where several projects' daemons share one database, a write of one
  project can hold its own barrier and wait on that key behind another project's write. A write
  of the same daemon waits first in the daemon's own fact gate, which holds no connection and so
  is not in `pg_locks`: there the query below shows only the holders and the writes already past
  the gate, this daemon's or another's. Ask the daemon's database who holds the two locks rather
  than guessing:

  ```sql
  select a.pid, l.granted,
         case l.objsubid when 2 then 'barrier' else 'shared key' end as lock,
         pg_blocking_pids(a.pid) as blocked_by,
         (select string_agg(distinct split_part(h.application_name, ' ', 2), ', ')
            from pg_locks b
            join pg_stat_activity h
              on h.application_name like 'legion % boot %'
             and (hashtext(split_part(h.application_name, ' ', 2))::bigint & 4294967295)::oid = b.objid
           where b.pid = a.pid and b.locktype = 'advisory'
             and b.classid = 1208004 and b.objsubid = 2) as project,
         a.client_addr, a.xact_start, a.query
    from pg_locks l
    join pg_stat_activity a on a.pid = l.pid
   where l.locktype = 'advisory'
     and l.database = (select oid from pg_database where datname = current_database())
     and ((l.classid = 1208004
           and l.objid = (hashtext('<project>')::bigint & 4294967295)::oid
           and l.objsubid = 2)
       or (l.classid = ((hashtext('legion.apply_fact')::bigint >> 32) & 4294967295)::oid
           and l.objid = (hashtext('legion.apply_fact')::bigint & 4294967295)::oid
           and l.objsubid = 1))
   order by l.granted desc, a.xact_start;
  ```

  The rows with `granted` true are the holders, the rest are waiting, and `blocked_by` names the
  process each waits behind. An advisory lock blocks only within its database, while `pg_locks`
  lists the whole server's, so the query reads the locks of the database it runs in: run it on the
  daemon's database. `project` is the project whose barrier the process holds or waits
  for: the `objid` of its barrier row is that project's `hashtext`, which the query compares with
  the hash of the project each daemon's hold session names in its `application_name`,
  `legion <project> boot <id> pid <pid> host <host>`. The daemon's pool connections set no
  `application_name`, and a write's `query` is only its last statement
  (`select legion_take_exclusive($1)` while it waits), so neither says whose write it is. A holder
  of the shared key whose `project` is not `<project>` is another project's write. An empty
  `project` means no hold session on the database names that project. Then read the process's
  barrier row, `select objid from pg_locks where pid = <pid> and classid = 1208004 and
  objsubid = 2`, and compare it with `select (hashtext('<a project>')::bigint & 4294967295)::oid`
  for each project you suspect, or compare the process's `client_addr` with each hold session's.
  `xact_start` says how long each has held. The next delivery of the same event
  takes the same path and is cut the same way, until the daemon gives the event up at its bound
  ([A message the intake gave up](#a-message-the-intake-gave-up)).

  The limit this deployment runs with is in the daemon's log at every boot, in a line beginning
  `intake: one fact's handling is cut after <n>s`, at warn when the limit is above an hour,
  where the cut comes too late to return a wedged handler's message while an operator is still
  looking. At the ten-minute floor that line names the floor as what decided the limit; above
  it, `legion config check` prints the same sentence, which an operator can read before
  a rollout. The limit is one acknowledgement window for each of a review's three bounded reads
  and one more for the fact's transaction and its wait for the barrier, never below ten
  minutes, so `worker_rpc_timeout_seconds` is the key that changes it.

- <a id="a-handling-that-outlives-its-window"></a>**`an intake fact outlived its acknowledgement window and was held in progress while it ran`**
  (an info line with `consumer`, `event_id`, `delivered` and `took`). The handling took longer
  than the consumer's acknowledgement window (`worker_rpc_timeout_seconds`), and intake reported
  the delivery in progress for `took`. The fact was applied: this is a fact that is slow, not one
  that failed, and this is the only line that says how long a fact took.
  One of them asks nothing of an operator.
  A `took` creeping towards the handler limit, or many at once, names where to look for the slow read behind them.

  The three entries above link here rather than say this again. Four things decide whether a
  second delivery of one event follows.

  - Nothing reaches this consumer while a handler runs. It asks for one message at a time and has
    no pull outstanding until that handler returns, except where the client reconnects and asks
    again.
  - The progress report keeps the message from falling due at all, while each report reaches the
    server before the window lapses: each report starts the window again.
  - A report that reaches the server late lets the message fall due while the handler still runs.
    An acknowledgement that is late, which goes out only after the handler returns, lets it fall
    due after that return.
  - An event that fell due is delivered again, and that delivery races the acknowledgement or nak
    the handler's return sends. Either side can win. Each measurement was made under one
    condition: with no progress report at all, the second delivery reached the consumer in 12 runs
    of 20; where a handler's step ran on after the cancelled context and held the message past the
    window, the second delivery won all 15 runs on an idle machine and lost to the nak only under
    load. Neither is the rate where the progress report reaches the server in time, nor where a
    cut handler stops on its cancelled context while its reports and its nak all reach the server
    inside the window: the event then never falls due, and the nak alone decides when it comes
    back. Where the nak is worked first, it takes the event out of the redelivery queue and resets
    its timer, so the event comes one nak delay later instead.

  What says a second delivery happened is a second line under the same `stream_seq`, `an intake
  fact was delivered again and dropped as already applied` with `delivered` one higher (the entry
  below). This line's own `delivered` is that delivery's count: the handling that outlived the
  window writes the line before its own acknowledgement.
- **`an intake fact was delivered again and dropped as already applied`** (an info line with
  `consumer`, `source`, `event_id`, `subject`, `stream_seq`, `delivery_seq` and `delivered`, or
  `replay` in place of `delivery_seq`). Intake was handed a fact it had already applied, so it ran
  no handler and wrote no record: it acknowledged the message or, on a replay, closed the give-up
  as `already applied`. `delivered`, `subject` and `replay` say where the second reading of the
  fact came from. A line with `replay=<record id>` is a replay of a message the
  intake gave up ([A message the intake gave up](#a-message-the-intake-gave-up)), and its
  `delivered` is the count the record kept. A `delivered` above 1 on a line with no `replay` is a
  JetStream redelivery of the same message. A `delivered` of 1 is a second reading of one fact.
  For example, the listener can publish a review or comment on each of its mention topics under
  one dedupe key. The second copy of a wake report writes no line, since the listener stores each
  report on more than one subject. A durable consumer created again at the last message it applied
  also reads that message once more (see `intake: a missing durable consumer is created at the last message it
  applied` below).
  A stored role notice is a duplicate when the daemon has already applied its `Nats-Msg-Id`.
  [Notice identifiers](/legion/dispatch/envoy/#notices-of-a-role-message-envoy-did-not-deliver)
  A `delivered` of 0 is no reading of a drop at all: the daemon's read of the message's
  metadata failed, so the line carries five fields, with an empty `consumer` and no sequences.
  The line asks nothing of an operator on its own. The total of these lines is no count of fact
  locks taken in vain: a copy of a wake report, or of a fact that this consumer applied a short time
  ago, is found applied before the lock. The lines whose `delivered` is above 1 and that carry no `replay` are the rate at which
  JetStream delivers again a fact this consumer had already applied. The daemon writes a line only
  for a copy it finds already applied, so that rate counts no redelivery of an event that carries
  no fact, and none of an event not yet applied. A recreated consumer's delivery of its last
  applied message reads 1 and stands outside the rate, although JetStream did hand the fact over
  twice.
- **`intake: an issue fact at or below its unrecorded issue's applied sequence left the issue as it
  was`** (an info line with `event_id`, `issue`, `seq`, `applied`, `subject`, `stream_seq` and
  `delivery_seq`, or `replay` in place of `delivery_seq`). An issue event, or Dispatch's view
  prepared in its place, of an issue the daemon records nothing of reached intake at or below the
  sequence of the newest issue event or view of it the daemon had applied: `seq` is its sequence in
  the issue's log and `applied` that newest one's (`dispatch_issues.applied_seq`). An event at
  `applied` or below, and a view below it or with no sequence, would set the issue back to what
  Dispatch said before. So intake gave an event to every handler marked outdated. The copy of
  Dispatch's issues refused the older reading by its own sequence checks. The workflow still took
  its cue for the steps that wait on the issue. Admission still observed it for the rank (at most
  one more rank read) and applied the preparation's fresh re-reads of queued roots' chains.
  Neither recorded a child or a root,
  queued a handover or woke anybody. A view reached no handler. The message was acknowledged or,
  on a replay, the give-up closed as applied. A common source is a JetStream redelivery, or the
  replay of a give-up, of an event whose first handling failed,
  delivered once the issue's next event had applied. The line asks nothing of an operator. An
  answer, comment, ask, claim or result of the issue is no issue event and never writes it. An
  issue the daemon records writes it neither: its record's own sequence fences an older event in
  each handler.
- **`webhook App missing on <repo>: <reason>`** in `legion state` (its entry in
  `repositories.withoutWebhookApp` in `--json`). Dispatch's GitHub App, the Envoy App whose
  webhook carries GitHub's events, is not known to be installed on a repository a live record
  names. With `Dispatch's GitHub App is not installed on <repo>: …`, GitHub sends Dispatch none of
  that repository's events and nothing redelivers them.
  The repository is worked, but the daemon reads a pull request's state, checks and delivery only
  from Dispatch, so an issue waiting on one of them waits until the App is installed.
  An operator installs Dispatch's GitHub App on the repository ([The GitHub Apps](/legion/legion/running-legion/#the-github-apps));
  the daemon asks Dispatch again on its own, 30 s doubling to 10 min, and the line goes at the
  first answer that the App is installed.
  `the webhook App check failed: GITHUB_APP_UNCONFIGURED: …` is a Dispatch that holds no App key
  (`DISPATCH_APP_CLIENT_ID`, `DISPATCH_APP_PEM_B64`); `GITHUB_UNREADABLE` is Dispatch's read of
  GitHub failing; `this Dispatch does not answer the webhook App check` is a Dispatch older than
  the check: upgrade it. None of these leaves the repository out or stops the daemon.
  For a linked pull request, a failed lookup, including `BROKER_UNAVAILABLE`, leaves its read incomplete rather than refusing it as unserved.
  The boot queues incomplete reads in the durable outbox even when the link is saved as unserved or unreadable, and a failed read is made again 1 s later, then twice as long after each failure, up to an hour, and a merge or close of the pull request reads it again at once.
  A change of the issue's links does not make a failed read again; it reads a new link, and a link saved as unserved or unreadable.
  A linked pull request's read of an issue out of the workflow ends after its 24th failed attempt, and a gate seed of such an issue at its first failure a day or more after it was queued.
  Each ends with one ERROR line, `outbox row ends: its issue is out of the workflow and its read kept failing past its bound`, which names the issue, the kind, the bound and the last error.
  A re-admission reads the links again and seeds its gates again, and a next change reads the links again.
  Once the lookup answers that the App is installed, a retry records eligible pull requests and clears their saved refusals without editing links or restarting again.
  Confirmed `installed:false` and a missing webhook-check route remain deterministic unserved refusals, checked again at a later boot or a change of the issue's links.
- **`intake: a missing durable consumer is created at the last message it applied`** (an info line
  with `consumer` and `start`).
  One of the daemon's durable consumers was gone when the daemon opened it, for example after the stream was recreated,
  and the daemon created it again starting at the
  stream time of the last message it applied, so the messages published while it was missing are
  delivered; the one at `start`, applied already, is dropped as a duplicate. The stream keeps 72
  hours of messages, so where `start` is older than that, the messages between may be gone. The
  daemon reads every issue from Dispatch again at each start, at each reconnect and when it makes
  its Dispatch consumer again, which repairs the issues' state. A wake report or a stored notice
  among those messages stays lost. A
  consumer the daemon has no applied message recorded for starts at the next message instead, with
  no line. The two readers of the project's own wakes, `legion-go-<project>-wake-project` and
  `-private-wake`, start at the beginning of their subject instead, with no line: the daemon
  acknowledges the wakes it applied and those somebody discarded, and applies none of them again.

- **`agent-secrets: the token login failed; retrying`** (an error line with the `service` the login
  asked for, the cause, the class it was sorted into and the retry schedule that class takes).
  With `runtime.kubernetes.agent_secrets` set, the daemon logs in to the
  [Secrets Broker](/legion/broker/) with its own ServiceAccount token, read from `token_file`, at
  every start and again before each credential expires; pods wait to be enrolled until a login
  succeeds.
  For `403 ACCOUNT_NOT_LISTED`, check the account, issuer and service in `BROKER_SERVICE_LOGINS`.
  The service shown in the log is `launcher_service`, which defaults to `legion-daemon`.
  If the account is absent, add it for the service shown in the log.
  If the token's issuer is outside the entry's allowed issuers, update that entry to include it and keep any issuers still in use.
  Redeploy the broker after changing `BROKER_SERVICE_LOGINS`.
  If the account is listed under a different service, set `launcher_service` to that service and restart the daemon, which reads the setting at startup.
  The broker accepts only one entry per ServiceAccount.
  Other causes include `TOKEN_EXPIRED` or `TOKEN_INVALID` (the
  token file is stale, or not a token of an issuer the broker's `BROKER_K8S_OIDC_ISSUER` names for
  its audience: check the daemon's projected-token volume), `ISSUER_UNAVAILABLE` (a `503` with
  `Retry-After`: the broker has not read the issuer of the daemon's cluster yet, which its boot line
  `broker: kubernetes issuer … read=false` says, or the token names a key the broker does not hold
  while it cannot read that issuer's key set, which it logs as
  `broker: kubernetes issuer cannot be read`), `TOKEN_TOO_LONG_LIVED` (the
  token lives longer than an hour from its issue: set the projected token's `expirationSeconds`,
  or `kubectl create token`'s `--duration`, to at most an hour), `TOKEN_LOGIN_OFF` (the broker
  trusts no Kubernetes token issuer), `read the ServiceAccount token` (the file is missing), a
  `404` from a broker too old to have the token route, or a network fault.
  After a failed attempt, `.agentSecretsLogin` reads `"state": "failed"` if the daemon holds no unexpired credential.
  The daemon retries automatically and token login has no approval step.
  The line names the failure class (`class`), retry schedule (`schedule`), wait before the next login (`retry_in`) and cause (`error`).
  When a login got no HTTP answer, or a 408, a 429 or a 5xx answer from the broker or its front
  door (the broker is down, out of reach, cannot reach its database, cannot read the discovery
  document or the key set of the token's issuer, or will not take a login yet), the daemon retries
  2 s later, doubling to at most 10 s, so it logs in within about 10 s of the broker serving again.
  After a 429 it waits at least as long as the answer's `Retry-After` asks, at most 5 minutes, and
  after a 503 at least as long as its `Retry-After` asks, at most a minute: the broker answers
  `503 ISSUER_UNAVAILABLE` with `Retry-After` while it cannot read that discovery document or key
  set, and the daemon sends nothing to the route that answered so (its login, a pod's enrollment, a
  session's registration or a release) before the wait has passed.
  After any other failure it retries 30 s later, doubling to at most 5 minutes: a refusal the broker decided (any other 4xx), a
  token file it could not read, and a fault on the daemon's own side — a TLS handshake that failed,
  or a host name that does not resolve — which no wait of seconds fixes.

  ```sh
  legion state --config legion.yaml --json | jq .agentSecretsLogin
  ```
- **`runtime.kubernetes.agent_secrets.token_file is required`.** The daemon logs in with its own
  ServiceAccount token, so the block names where it is mounted.
- **`runtime.kubernetes.agent_secrets.operator was removed (LEGION-664)`.** No person approves the
  daemon's login, so the block names no approver. Delete the key.
- **`supervise: agent-secrets: the broker found the pod token expired; keeping the key for a fresh
  token`** (`403 POD_TOKEN_EXPIRED: the projected token has expired (oidc: token expired at
  <time>)`). The token the daemon presented for the pod expired before the broker checked it. The
  daemon reads a fresh token from the shim when the one it holds is about to expire, so from a
  current daemon this means the broker's clock runs more than a minute ahead of the daemon's. The
  daemon keeps the pod's key, asks the shim for the pod's current token at its next observation,
  and enrolls the key with it; check the two hosts' clocks.
- **`supervise: agent-secrets: enrollment refused; waiting for the shim's next hello`** with
  `403 POD_IDENTITY_MISMATCH: the projected token does not identify this pod`. The token is not
  this pod's: it names another pod UID, it is not signed by an issuer the broker's
  `BROKER_K8S_OIDC_ISSUER` names, or it is for another audience. An expired token is answered
  `POD_TOKEN_EXPIRED` instead, and a token the broker cannot check, because it cannot read the
  discovery document or the key set of the token's issuer, `503 ISSUER_UNAVAILABLE`, which decides
  nothing about the pod: the daemon logs
  `supervise: agent-secrets: enrollment failed; retrying on the next observation`, keeps the pod's
  key and enrolls it again no sooner than the answer's `Retry-After` allows.
