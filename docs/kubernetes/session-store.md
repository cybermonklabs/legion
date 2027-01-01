# Session store

A Legion agent's conversation — its OMP session — is by default a JSONL file under `HOME`, so a pod that loses its disk loses the conversation.
The OMP fork the daemon pins (`OMP_FORK_PIN`) can store the session in a SQL database instead, selected by two environment variables the pod (or a tmux pane) carries.
Under the Kubernetes runtime the daemon sets them for you when `legion.yaml` says `runtime.kubernetes.session_store: postgres` or `cloudsql-iam`, its two database stores ([Selecting the store](selecting-the-store.md#selecting-the-store)); the tmux runtime has no such setting.

## The two variables

| Variable                   | Settings equivalent (`config.yml`) | Value                                                                        |
| -------------------------- | ---------------------------------- | ---------------------------------------------------------------------------- |
| `OMP_SESSION_STORAGE`      | `session.storage`                  | `sql`; unset (or `file`) is today's JSONL tree                               |
| `OMP_SESSION_SQL_DSN_FILE` | `session.sql.dsnFile`              | absolute path of a `0600` file whose trimmed contents are one `postgres://…` URL |

The environment wins over the setting, the same way `OMP_AUTH_BROKER_URL` wins over `auth.broker.url`.
The connection string is delivered as a file, never as an environment value or an argument
— the same rule as `DISPATCH_TOKEN_FILE` and every other `*_FILE` variable the daemon writes.
The dialect follows the URL scheme; Legion delivers Postgres.

## What Oh My Pi creates

On the first start with `sql`, Oh My Pi's own `SqlSessionStorage` runs `CREATE TABLE IF NOT EXISTS omp_session_files` (columns `path TEXT PRIMARY KEY`, `content TEXT NOT NULL`, `mtime_ms BIGINT NOT NULL`, `title TEXT`, `title_source TEXT`, `title_updated_at TEXT`, `byte_len BIGINT`), but loads no index rows until a caller asks for a scope.
It also makes `omp_session_leases` (one row per session a live process holds: `session_id`, `holder`, `host`, `pid`, `acquired_at`, `heartbeat_at`) and its index `omp_session_leases_holder` where they are missing, as whichever login starts it; a login that owns no table needs `SELECT`, `INSERT`, `UPDATE` and `DELETE` on that table, and its owner makes it first so that no agent login owns it (`docs/session.md` of the pinned tag gives the statements).
It also makes the blob table `omp_session_files_blobs` (one row per image a session names and cannot draw again: `sha256`, `content`, `byte_len`, `mime_type`, `created_ms`) and the reference table `omp_session_files_refs` (`path`, `sha256`) with its index `omp_session_files_rhash` on `sha256` the same way, and it refuses to start unless the reference table has an index on `sha256` and its login holds `INSERT`, `UPDATE` and `DELETE` on both tables.
It also makes the id table `omp_session_files_ids` (`path`, `session_id`: one row per stored file whose session header names an id) with its index `omp_session_files_sid` on `session_id`, where its login may create them.
A login that does not own that table needs `SELECT`, `INSERT`, `UPDATE` and `DELETE` on it.
With a new id table on PostgreSQL it also makes the index `omp_session_files_ids_cpath` on `path COLLATE "C"`, and it runs without that index where the table was there before.
Oh My Pi fills in no row for a file that was there before the table.
If the pod's session login cannot create tables, make all of the session tables as their owner first, `omp_session_files_ids` and its index `omp_session_files_sid` among them.
Set `OMP_SESSION_SQL_CREATE_TABLE: "0"` in `runtime.kubernetes.pod.env`.
Then neither Oh My Pi nor the Claude Code session keeper sends a `CREATE` statement, and startup refuses a missing table by name, except the id table: without it Oh My Pi and Legion find a session by its file's name.
Legion manages no schema and no migration: the tables are Oh My Pi's.
For Oh My Pi, one row is one session; `path` is the same string the session would have had as a file, `content` is the JSONL transcript.
For a Claude Code role, the launcher's keeper stores the transcript, phase state, host records and its reserved `.legion-keeper/<claim>/<session>` fence row in `omp_session_files` under their own keys; session listings exclude the fence row.

## Resume

`omp --resume=<row path>` — the value is exactly the session path the extension reports to the daemon at `/worker/started` as `ompSessionFile`, and in Postgres it is the row's `path` key:
`<sessions root>/<encoded cwd>/<timestamp>_<session id>.jsonl`.
The second child keeps that `ompSessionFile` field and carries the row path in it unchanged — no rename, no wire or contract change.
The key embeds the home-relative sessions root, so the resuming pod must carry the same two `OMP_SESSION_*` variables and the same `HOME` (and `OMP_PROFILE`) as the pod that wrote it, and the same `OMP_CONFIG_ROOT` or none: that variable replaces the home-relative root.
Nothing else about the resume's path changes: the daemon already relaunches a dead worker with `--resume=<recorded session file>`.

When an Oh My Pi resume finds another live process holding the session lease, it waits up to 35 seconds for the lease to become available.
Every Oh My Pi launch that resumes a recorded session carries `OMP_SESSION_EXCLUSIVE=1`.
A sandbox also sets it when the daemon assigns the ID for a fresh Oh My Pi session, and on each start of Oh My Pi over the Agent Client Protocol (`acp_roles`).
The variable goes in the generation's start command, or in a `-e` pair for a tmux pane.
With the variable set, Oh My Pi exits if the lease stays held at resume, if it loses its lease, or if another writer replaces its transcript.
Once a role has registered its session, the supervisor can relaunch it with the recorded ID.
A process that ends on SIGTERM or SIGINT gives its lease back before it exits, so a resume after an ordinary stop waits for no lease: measured on 2026-11-19 on `18.18.6-sami.20261119-162325` in an issue pod, an exclusive resume launched right after its holder ended on SIGTERM finished a one-turn run 4.0 and 4.8 seconds after its launch in two runs, and an RPC resume answered `get_state` 7.0 seconds after its launch in one, where the holder's own first start had taken 3.9 seconds.
A resume after the process that held the session was killed (the memory guard, an out-of-memory kill, a stop grace that ran out) waits, up to 30 seconds after the dead process's last heartbeat, before the agent starts: measured the same way, an exclusive resume launched right after such a kill finished a one-turn run 24.1 and 25.6 seconds after its launch, and an RPC resume answered `get_state` 28.7 seconds after its launch, well inside the registration deadline (`worker_boot_timeout_seconds` × `worker_boot_registration_deadline_intervals`, 360 seconds by default).
The runtime sets the variable after the operator's: neither `runtime.kubernetes.pod.env` nor `runtime.tmux.pane_env` may name it, and neither runtime's `provider_keys` may name it either.

Every Oh My Pi resume carries `--resume-in-cwd` right after the session it names, in each form a pod's launch sends: `--resume=<file>`, `--resume <id>` and `--resume=<id>` (`agentArgv`, `packages/daemon/internal/runtime/sandbox/manifest.go`).
Without the flag, Oh My Pi runs a resumed session in the directory it was saved in while that directory still exists, whatever directory the launch starts it in.
With it, the session runs in the issue workspace the launcher starts it in.
The flag picks the directory and nothing else: it grants no permission and adds no mount or command filter.
A fresh launch's `--session-id <id>` names an id the runtime chose just then, which no stored session holds, so it resumes nothing and carries no such flag.

A pod this daemon makes runs the configured image, which the image probe held to `omp-resume-in-cwd=taken`.
The known-support threshold is the `task-branch-adoption` entry (`api.DaemonAPITaskBranchAdoption`, read as `Contracts.ResumeInCWD`).
Its worker image pins Oh My Pi `18.18.6-sami.20261203-095017`, which takes the option, and the image probe requires the image's plugin to declare the maker's own contract.
Every later pin also takes the option.
So a pod alive at rollout whose maker is recorded at or above that entry resumes with the flag, even on another image than the configured one.
A launch that keeps a live pod on another image than the configured one, whose Sandbox records its maker below that entry or records none, cannot show that the pod's Oh My Pi takes the flag (`Contracts.BelowResumeInCWD`, `resumeDirectoryUnknown` in `packages/daemon/internal/runtime/sandbox/relaunch.go`).
It sends that pod neither the flag nor a resume without it.
The launch is refused before anything of the pod is touched, and the claim starts a fresh agent in the pod's launch directory in the same try, charged nothing (`SessionLossResumeDirectoryUnknown`).
That launch installs the current plugin pair into the kept pod, as a stale-plugin resume does, so the fresh agent registers on this daemon's contract and no stale-plugin relaunch follows it.
The issue and its architect are told in a `session-forgotten` notice that names the session and says why it was not resumed.
The saved session stays in the session store, and the workspace's files stay where they are.
Only the agent's conversation starts again, and any task the claim holds goes to the fresh agent.
So each resume of an Oh My Pi role in such a pod starts a fresh session, until an update round or another end of the pod replaces the pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
No launch waits for that replacement.

A role that the pod's launcher runs over the Agent Client Protocol (`acp_roles`) is the exception to both rules.
Its start carries no `--resume-in-cwd`, because the launcher names the directory when it loads the conversation.
The launcher of so old a pod does not run Oh My Pi in this way, so the launch is refused, and the claim keeps its conversation.

## Refusals

Every refusal is exit 1 with the message on stderr, and none falls back to file storage:

| condition                                                         | behaviour                                                                                                                                                                              |
| ----------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| both variables unset, settings at their defaults                  | JSONL files exactly as before; nothing is logged                                                                                                                                       |
| `OMP_SESSION_STORAGE=sql`, no file named by the variable or the setting | refuses, naming both `OMP_SESSION_SQL_DSN_FILE` and `session.sql.dsnFile`                                                                                                        |
| the named file is missing or unreadable                           | `OMP_SESSION_SQL_DSN_FILE names <path>, which could not be read: <reason>` (or `session.sql.dsnFile names …` when the setting supplied it)                                            |
| the named file is blank after trimming                            | `… names <path>, which is empty`                                                                                                                                                       |
| the file's contents are not a connection URL the driver accepts (for example the libpq keyword form `host=… user=… password=…`) | `… names <path>, but its contents are not a connection URL the database driver accepts` — the driver's parse error is not printed, since it embeds the whole string; never the contents |
| the database is unreachable or refuses the connection             | `… names <path>, but the session database could not be opened: <driver error> (<code>)` — for a closed port `Connection closed (ERR_POSTGRES_CONNECTION_CLOSED)`; the driver's error, never the connection string |
| any other `OMP_SESSION_STORAGE` value                             | `OMP_SESSION_STORAGE is "<value>"; expected "file" or "sql"`                                                                                                                           |
| the running Oh My Pi build predates the setting                   | the variables are ignored and the session stays on files — caught before it can happen: the session-storage launch probe (`verifySessionStorageSetting`, `boot-probes.ts`) runs in the image build through `legion probe-image` (see [The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)), fails on such a build so the image never publishes, and on a passing image prints `session-storage=probed` on the build's OK line, which `legion probe-image` prints only once that probe has passed, under every store ([The image guard](the-image-guard.md#the-image-guard)); the daemon's boot run of the command does not make the probe again and prints `session-storage=skipped`, and the daemon never probes a host OMP for it |

## What stays on the pod's disk

Only the transcript, the images it names, and a Claude Code role's phase state, host records and keeper fence row move, and only they survive the pod.
Tool artifacts, image blobs and `models.db` stay under the agent directory on local disk (`~/.omp/profiles/legion/agent/…`), and handoffs are records on each Dispatch issue.
The session store also keeps each image blob the transcript names and cannot draw again (`omp_session_files_blobs`), and the next pod's resume writes it back to that pod's disk.
A pod that dies loses the other local files, but not the conversation, its images or those saved records.
OMP's logs are under the agent's state home (`/legion/scratch/state/<agent>/omp/profiles/legion/logs`, [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), which is on the pod's own disk, the one directory of the issue's scratch named for the claim's agent, whatever role its step is on (every role of the issue can still write it):
those logs, Chromium's `browser-profiles`, the plugin generation a stale-plugin relaunch installs and the workspace's CodeGraph index (`.codegraph/` in the workspace, 185 MB for this repository, built by a role's shim or by the launcher after the role's agent starts) all live as long as the pod and no longer ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), except on a kept volume, where they live as long as the issue's Sandbox ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
Read a role's log from its pod's container while its pod is there; the pod that replaces it starts with none of it, unless the volume is kept.

## The extension under SQL storage

The Legion plugin (`@sjawhar/pi-legion`) recognises a `task` subagent inside a Legion worker without looking for the parent's transcript on disk:
its claim session records which session it bootstrapped on the interface the two plugins share, and a later session start in the same process with a different transcript path is a subagent (the check in `packages/pi-shared/src/subagent-session.ts`, which both plugins run).
Nothing in either plugin reads the two variables, and neither needs any other change for SQL storage.
The Envoy plugin reads a subagent's transcript for Dispatch's live view through the session's own storage (`sessionManager.getStorage()`), never by opening the path itself, so a transcript in a SQL store reads the same as one in a file.
