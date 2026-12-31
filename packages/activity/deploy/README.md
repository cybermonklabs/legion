# Activity branch preview

The preview runs a built artifact of one pushed commit as a systemd user service on one host. The service listens on `127.0.0.1:8790` only. Tailscale Serve is the only remote entry point: it publishes the port on the private network and sets `Tailscale-User-Login` to the caller's login, which replaces any value the caller sent. The service refuses a request without that header (`401 identity_required`). Any process on the host that reaches `127.0.0.1:8790` can send the header with any login, so run the preview only on a host whose other accounts and processes are trusted, and do not forward port `8790` in any other way, including to containers or through a TCP proxy.

## Layout

| Path | Contents | Lifetime |
|---|---|---|
| `$state` = `${XDG_STATE_HOME:-$HOME/.local/state}/legion-activity-preview` (systemd `%S`) | the launcher `activity-preview.sh`, `releases/<commit>/`, `current` (active and previous commit), `candidates.sqlite` (Discovery candidates and decisions), `change-effect-mirrors/` (git mirrors), `secrets/git-token` | persistent disk |
| `/dev/shm/legion-activity-preview` | `read-model.sqlite` and its WAL, `tmp/` (SQLite temporary files), and a link `change-effect-mirrors` to `$state/change-effect-mirrors` | memory: kept by a restart and a rollback, lost by a reboot |
| `$config` = `${XDG_CONFIG_HOME:-$HOME/.config}/legion-activity-preview` (systemd `%E`) | `preview.env`, the private settings, mode `0600` | persistent disk, never in a repository |

The read model stays in memory because a read from cold disk can exceed the request deadline. The slice `legion-activity-preview.slice` forbids swap for the service, so the kernel cannot move those pages to disk. After a reboot the directory is empty and the writer builds the read model again. The launcher refuses a memory directory that is a link, that another account owns or that other accounts could write, and a database file that is a link, because any account can create names in `/dev/shm`. Keep the host's systemd lingering on for this account. Without lingering, logind removes the account's `/dev/shm` files when its last session ends.

Measure peak memory during a first build with the intended retention window and read worker count. Allow room for the read model, its write-ahead log, SQLite temporary files, the service and its workers. Allow for the larger SQLite page cache the writer uses during a publish. The slice has no memory limit.

When the writer builds the first generation, `/healthz` reports `warming` and includes the build stage. The page shows the same state.

## Private settings

`$config/preview.env` holds `NAME=value` lines for systemd, not a shell script. It names the store address and identity, the model gateway and its identity audience, the scope names Ask refuses, the change-effect cases, the git token file and its source, the fleet contexts, the Experiment page's `ACTIVITY_EXPERIMENT_PROJECT`, the Experiment page's MLflow record settings, and `PATH`. Do not set `ACTIVITY_PORT`, `ACTIVITY_REVISION`, `ACTIVITY_WEB_DIST`, `ACTIVITY_DB_PATH`, `ACTIVITY_DISCOVERY_DB` or `SQLITE_TMPDIR`: the launcher sets them. Change effect needs git 2.44 or later on `PATH`.

The MLflow record settings are `ACTIVITY_MLFLOW_URL` (the MLflow server's HTTPS address), `ACTIVITY_MLFLOW_EXPERIMENT` (the MLflow experiment that holds one run for each experiment ID), `ACTIVITY_MLFLOW_AUDIENCE` (the audience of the ID token that the proxy in front of MLflow admits) and `ACTIVITY_MLFLOW_IMPERSONATE` (the email of a service account that the proxy admits). The proxy refuses the preview host's own account, so the preview needs `ACTIVITY_MLFLOW_IMPERSONATE`: the service uses the host's own account to get an ID token for the named account, and the host's account needs leave to make ID tokens for it. Without these settings the page's record reads unknown and names the missing setting. The package README describes each setting.

`ACTIVITY_GIT_TOKEN_COMMAND` names a private executable that prints one token that can read the mirrored repositories. The timer `legion-activity-git-token.timer` runs `activity-preview.sh refresh-git-token` every 30 minutes. That command writes the token to `ACTIVITY_GIT_TOKEN_FILE` in one rename and keeps the last token when the source fails. Change effect, where the deployed head has it, reads the file at each git call, so a new token needs no restart. A source message that holds the token is dropped from the log.

## Stage a commit

From a Legion checkout, stage a full commit hash. The commit must be on the branch you name on `origin`, at its tip or older (the default branch is the integration branch). The script builds `//packages/activity:preview` from `git archive` of that commit and checks that the extracted files equal the commit's tree, so local edits, replacement objects and local archive attributes never reach the artifact. It saves the commit in `REVISION` and the file checksums in `SHA256SUMS`. It refuses a saved release with a changed, missing or extra file, or a link. The build runs in a new directory under `/dev/shm` (set `ACTIVITY_PREVIEW_BUILD_ROOT` to change it) that holds the unpacked commit and Bazel's output root, and the script deletes that directory at the end, so a build writes nothing to persistent disk except the release. Once a release is active, staging keeps the active and the previous release and the one it staged, and removes the others.

```bash
revision=$(bash packages/activity/stage-preview.sh "$commit")
reviewed=$(bash packages/activity/stage-preview.sh "$pull_request_head" "$pull_request_branch")
```

## Install and activate

Install the launcher and units from a staged release. Do this on the first deployment and when a release changes these files.

```bash
release="$state/releases/$revision"
(cd "$release" && sha256sum --check --strict --quiet SHA256SUMS) &&
    install -m 0700 "$release/activity-preview.sh" "$state/.activity-preview.sh.new" &&
    mv -Tf -- "$state/.activity-preview.sh.new" "$state/activity-preview.sh" &&
    mkdir -p "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user" &&
    install -m 0644 "$release"/legion-activity-*.{service,slice,timer} \
        "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/" &&
    systemctl --user daemon-reload &&
    bash "$state/activity-preview.sh" activate "$revision" &&
    systemctl --user enable legion-activity-preview.service legion-activity-git-token.timer
```

`activate` checks the release's checksums and that it holds no other file and no link, restarts the service on it, and checks that `/api/preview` reports the commit and the probe caller, that a request without identity gets `401`, and that a real Timeline read (the summary of all projects over 24 hours) answers 200 with a generation. That read may answer `busy` or `warming` for up to 30 s after the start (`ACTIVITY_PREVIEW_READ_SECONDS`); on a read model that was empty before the start, `warming`, `model_building` or `model_unavailable` passes, because the writer is building the first generation. Only then does one rename record the new active and previous commits in `$state/current`. A failed activation clears the unit's start limit and restarts the last verified release. If an activation stops part way, a restart of the service selects the last verified release. The service checks the release's checksums again at each start and refuses to run a changed file.

## Check, restart and roll back

```bash
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8790/api/preview   # 401
curl -s -H 'Tailscale-User-Login: activity-preview-probe@localhost' http://127.0.0.1:8790/api/preview
curl -s http://127.0.0.1:8790/healthz
systemctl --user restart legion-activity-preview.service
bash "$state/activity-preview.sh" rollback
bash "$state/activity-preview.sh" activate "$revision"
```

`/healthz` reports `ready`, `warming`, `degraded` or `unavailable` with a `started` UUID.
After a restart, the response has a new `started` value, which stays the same as readiness changes.
The authenticated `/api/preview` response carries the same `started` and reports the host's one-minute load average in `load1`.

If `$state/current` is damaged, `serve`, `activate` and `rollback` refuse to guess. Stop the service, write the active and previous commits into `$state/current` (two lines, the second may be empty), and activate again.

A restart and a rollback change only the artifact. The read model, the candidates, the decisions and the mirrors stay where they are. A rollback does not undo a migration that the newer release applied. To roll back past a read-model migration, first stop the service and move the read model aside (`mv /dev/shm/legion-activity-preview/read-model.sqlite /dev/shm/legion-activity-preview/read-model.sqlite-wal /dev/shm/legion-activity-preview/read-model.sqlite-shm` to a scratch directory), then run `rollback`. The older release starts on an empty read model, the activation's Timeline read accepts `warming`, and the writer builds the read model again. Check one Timeline read after the first generation. The candidates and decisions stay as they are. `rollback` works also when the active release no longer matches its checksums.

The first useful paint of the Timeline, from `packages/activity` with `agent-browser` on `PATH`:

Replace the example keys with a root issue and a related issue that have activity in the selected window.

```bash
bun perf/hosted.ts http://127.0.0.1:8790 "$revision" 'root=MAPLE-3001&related=MAPLE-3002&hours=168' 2000 result
```

It waits for the rows and the density chart's bars (`rows` for a window with no activity, `empty` for the empty result). `ACTIVITY_HOSTED_DELAY_ROWS_MS=3000` or `ACTIVITY_HOSTED_DELAY_CHART_MS=3000` delays the rows or the chart, and must make the check fail. The Bazel test `preview_api_budget` is a budget for the API read on the built artifact, not the page's speed.

Staging and activation take one lock on the state directory. Staging waits for an activation to end; an activation refuses while a staging runs, with a plain message.

## Publish

Publish only after the local checks pass. Use HTTPS on the private network, never Tailscale Funnel.

```bash
sudo tailscale serve --bg --https=8450 http://127.0.0.1:8790
```

From a client on the private network, `/api/preview` must report the active commit and the client's own login, also when the client sends a `Tailscale-User-Login` header of its own. A client outside the private network must get no answer.

Discovery has no job or timer in this artifact yet.
