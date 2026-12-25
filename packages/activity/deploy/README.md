# Activity branch preview

Run this procedure as the preview account on the preview host. The application listens on `127.0.0.1:8790`. Tailscale Serve is the only remote entry point. The application trusts `Tailscale-User-Login` from that proxy. Direct loopback access is for trusted processes only. Do not forward port `8790`, including to containers or through a TCP proxy.

## Stage the pushed integration revision

Run the staging command from a Legion checkout. Set `expected_integration` to the full commit hash of the approved integration revision. The command refuses to build if the pushed `INFRA-9398/activity-v4` tip differs. It builds from an isolated source tree. It saves the commit in `REVISION` and the artifact checksums in `SHA256SUMS`. If staging fails, do not install or activate the release.

```bash
state="${XDG_STATE_HOME:-$HOME/.local/state}/legion-activity-preview"
config="${XDG_CONFIG_HOME:-$HOME/.config}"
revision=$(bash packages/activity/stage-preview.sh "$expected_integration")
```

For the first deployment, also set `expected_reviewed` to the full reviewed pull request commit hash. Use these commands after the pull request merges. The second command stages the reviewed commit only if it is the integration merge's second parent.

```bash
reviewed=$(bash packages/activity/stage-preview.sh "$expected_integration" --merged-pr "$expected_reviewed")
```

Record the returned hash with the deployment evidence. Keep the active and previous release directories. The installed service needs no checkout or Bazel cache at runtime.

## Configure and activate

`state` and `config` above must match the user service manager's `%S` (state) and `%E` (configuration). Use absolute paths. Keep both SQLite files outside `releases/`:

- `$state/read-model.sqlite`: the service's read model.
- `$state/candidates.sqlite`: the Discovery candidate store and decisions. An artifact rollback does not roll back SQLite data.

Use a new private configuration file, `$config/legion-activity-preview/preview.env`. Add the application settings for the approved store accounts. Use `NAME=value` assignments for systemd, not a shell script. Keep it out of the artifact. Use the credential sources each reader expects. Do not paste credentials into the deployment record. Do not set `ACTIVITY_PORT`, `ACTIVITY_REVISION`, `ACTIVITY_WEB_DIST`, `ACTIVITY_DB_PATH`, or `ACTIVITY_DISCOVERY_DB` in this file. The launcher sets them from the installed release and state directory.

```bash
install -d -m 0700 "$config/legion-activity-preview"
(umask 077; set -o noclobber; : > "$config/legion-activity-preview/preview.env")
```

If the file exists, keep its contents. Check that the account owns it and its mode is `0600`. Edit the required settings before activation.

Install the launcher and unit only on the first deployment. Later activations use the installed files. On the first install, `ss -H -ltn 'sport = :8790'` must show no listener.

```bash
release="$state/releases/${reviewed:?stage the reviewed revision first}"
(cd "$release" && sha256sum --check --strict --quiet SHA256SUMS) &&
    mkdir -p "$config/systemd/user" &&
    install -m 0700 "$release/activity-preview.sh" "$state/.activity-preview.sh.new" &&
    mv -Tf -- "$state/.activity-preview.sh.new" "$state/activity-preview.sh" &&
    install -m 0644 "$release/legion-activity-preview.service" "$config/systemd/user/" &&
    systemctl --user daemon-reload
```

For the first deployment, activate `$reviewed` first. Verify it locally before activating `$revision`. For a later deployment, activate only the newly staged `$revision`.

```bash
bash "$state/activity-preview.sh" activate "$reviewed"
# Verify locally before running the next command.
bash "$state/activity-preview.sh" activate "$revision"
```

Activation checks the staged manifest before restarting. It then checks the exact revision, the local probe identity, and denial without identity. Only then does one rename record both verified revisions in `$state/current`. The first line is active. The second line is previous, or blank on first activation. A failed activation leaves that record unchanged and tries to restart the verified active release. A first failed activation stops the service.

If activation is interrupted, restart the service to select the verified active release. An interrupted first activation has no verified release to start. Read `journalctl --user -u legion-activity-preview.service` if the service cannot restart. Do not edit `$state/current` or either database during recovery.

This artifact installs no Discovery service or timer.

## Prove identity overwrite on an isolated edge

Do not route the application through port `8450` yet. Inspect `tailscale serve status` and check for listeners on `8451` and `8791`. Use those test ports only if free. Use an allowed, user-owned tailnet client. Before publishing, verify that the tailnet policy grants port `8450` only to the intended users. Do not use Tailscale Funnel.

On the preview host, start an echo server in a terminal. It serves no application data. It reports all values of the identity header so a duplicate cannot hide behind the first value.

```bash
python3 - <<'PY'
import json
from http.server import BaseHTTPRequestHandler, HTTPServer

class Echo(BaseHTTPRequestHandler):
    def do_GET(self):
        body = json.dumps(self.headers.get_all('Tailscale-User-Login', [])).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        self.wfile.write(body)

HTTPServer(('127.0.0.1', 8791), Echo).serve_forever()
PY
```

In a second terminal, run the direct control. Expect `["spoof@example.invalid"]`. Start the isolated Serve route if the control passes. Keep it in the foreground.

```bash
curl --noproxy '*' --fail --silent --show-error --max-time 3 \
    -H 'Tailscale-User-Login: spoof@example.invalid' http://127.0.0.1:8791/
sudo tailscale serve --https=8451 http://127.0.0.1:8791
```

On the allowed tailnet client, set `tailnet_host` to the preview host's Tailscale DNS name. Set `expected_login` to the client's known Tailscale account login. Require exactly one value, equal to that login, in each response.

```bash
edge="https://$tailnet_host:8451"
(
    set -euo pipefail
    curl --noproxy '*' --fail --silent --show-error --max-time 5 "$edge/" |
        jq -e --arg login "$expected_login" '. == [$login]'
    curl --noproxy '*' --fail --silent --show-error --max-time 5 \
        -H 'Tailscale-User-Login: spoof@example.invalid' \
        -H 'tailscale-user-login: other-spoof@example.invalid' "$edge/" |
        jq -e --arg login "$expected_login" '. == [$login]'
)
```

If either check fails, leave port `8450` unchanged. Stop the isolated Serve route and the echo server. Confirm that `tailscale serve status` no longer lists `8451`.

## Verify locally, restart, and roll back

Before publishing, run the following from the preview host. Expect exactly one listener, at `127.0.0.1:8790`. Both the page and the API must return `401` or `403` without identity. With the trusted local probe header, the API must report the staged hash and the probe caller. Check the response for `Cache-Control: no-store`.

```bash
ss -H -ltn 'sport = :8790'
for path in / /api/preview; do
    curl --noproxy '*' --silent --show-error --max-time 3 --output /dev/null \
        --write-out '%{http_code}\n' "http://127.0.0.1:8790$path"
done
curl --noproxy '*' --fail --silent --show-error --max-time 3 --include \
    --header 'Tailscale-User-Login: activity-preview-probe@localhost' \
    http://127.0.0.1:8790/api/preview
```

From a different machine, try the host's LAN and Tailscale addresses on port `8790`. The connection must fail, even with the probe header. A response from the API on either address fails the check. Use the same client to reach an allowed port on the host as a connectivity control.

Record a known read-model result. Restart the service without changing `$state/current`. Repeat the local checks. Check that the result remains and the Timeline meets its first-paint requirement after restart.

From `packages/activity` in a checkout with the pinned Bun dependencies and Chromium, run both viewport checks. Restart before each check so both get a cold process. The probe also reloads each viewport on the same process.

```bash
systemctl --user restart legion-activity-preview.service &&
    bun perf/hosted.ts http://127.0.0.1:8790 "$revision" 1280x800
systemctl --user restart legion-activity-preview.service &&
    bun perf/hosted.ts http://127.0.0.1:8790 "$revision" 390x844
```

Before the rollback test, preserve the legacy store using the next section. Verify that both staged releases can run with the retained state. Rollback verifies the retained artifact again but does not undo database migrations.

```bash
bash "$state/activity-preview.sh" rollback
# Verify the previous hash and retained data, then return to the integration head:
bash "$state/activity-preview.sh" activate "$revision"
```

Repeat the local revision and data checks after each switch. Confirm the Timeline still draws. Use `systemctl --user enable legion-activity-preview.service` if the service should start with the user manager. This command does not enable a timer.

## Preserve the legacy candidate store before rollback

Stop the legacy web process and Discovery before copying the store. Do this after the local and isolated edge checks, before the rollback test. The legacy URL is unavailable until cutover or recovery. Stop the timer first so no new run starts.

```bash
systemctl --user stop legion-activity-discovery.timer &&
    systemctl --user stop legion-activity-discovery.service legion-activity.service
```

Take the backup outside all worktrees. Do not overwrite an existing preview store. If this block fails, leave the legacy store in place.

```bash
(
    set -euo pipefail
    umask 077
    legacy="$HOME/src/infra-9398-research/app/discovery/candidates.sqlite"
    backup_dir=$(mktemp -d "$state/.legacy-backup.XXXXXXXX")
    sqlite3 -batch -readonly "$legacy" ".backup \"$backup_dir/candidates.sqlite\""
    test "$(sqlite3 -batch -readonly "$backup_dir/candidates.sqlite" 'PRAGMA integrity_check;')" = ok
    test ! -e "$state/candidates.sqlite"
    test ! -L "$state/candidates.sqlite"
    cp -- "$backup_dir/candidates.sqlite" "$state/candidates.sqlite"
    printf 'Retained backup: %s\n' "$backup_dir/candidates.sqlite"
)
```

Record the candidate and decision counts. Record a checksum of the candidate rows before rollback, after rollback, and after returning to the integration revision. The checksum must match at all three points. If the decision count is zero, report that the legacy store held no decisions. The fixture check separately preserves a synthetic dismissed decision.

```bash
(
    set -euo pipefail
    sqlite3 -batch -readonly "$state/candidates.sqlite" \
        "SELECT count(*) AS candidates, count(CASE WHEN status IN ('confirmed', 'dismissed') THEN 1 END) AS decisions FROM candidates;"
    sqlite3 -batch -readonly "$state/candidates.sqlite" '.dump candidates' | sha256sum
)
```

If backup, rollback, or cutover fails, resume the legacy web process. Do not restart the legacy Discovery job or timer.

```bash
systemctl --user start legion-activity.service
```

## Publish and retire the legacy deployment

Do not change the `8450` route until local denial, loopback isolation, identity overwrite, restart, and rollback all pass. Save `tailscale serve status --json` for comparison. Confirm the old route serves only Activity and record its target. The commands below assume the root path on `8450` points to the legacy gateway at `127.0.0.1:8789`.

Keep the legacy web process and Discovery stopped after the verified snapshot. Keep the candidate backup even if the current preview does not expose candidates.

```bash
sudo tailscale serve --bg --https=8450 http://127.0.0.1:8790
tailscale serve status
```

From the allowed tailnet client, repeat the plain and spoofed requests on `https://$tailnet_host:8450/api/preview`. Both must return the real login and the current integration hash, with `Cache-Control: no-store`. A tailnet client outside the allowed policy and a client outside the tailnet must not get preview data. Do not disable certificate verification. Keep the other Serve routes unchanged.

If cutover fails, start the legacy web process and restore the recorded `8450` target before retiring anything. For the legacy target above, use `sudo tailscale serve --bg --https=8450 http://127.0.0.1:8789`. Verify the old route. Leave Discovery stopped. Do not use `tailscale serve reset`.

After the checks pass, retain the test results, the staged hashes, the previous artifact, and the decision backup. Obtain approval before deleting old files. Read the units again and remove only the legacy wiring that serves this app. Stop the four persistent legacy units before removing their exact unit files and reloading the manager:

```bash
systemctl --user disable --now legion-activity-discovery.timer
systemctl --user stop legion-activity-discovery.service
systemctl --user disable --now legion-activity-gateway.service legion-activity.service
systemctl --user cat agentbox-tailnet-8450.service
```

The legacy Discovery service is a oneshot. Stop it even if it has no enable entry. Keep `agentbox-tailnet-8450.service`. The `ensure_tailnet_serve` function in the host's `scripts/agentbox:2388–2400` creates this relay. It sends TLS to the host's tailnet address, not to the application port. Serve assigns these requests the host's tailnet login. A decision from a box records that login, not a separate box identity.

Before removing `$HOME/src/legion-9398-time-deploy`, confirm its history exists in the canonical repository. Archive any uncommitted work. Remove the worktree through its owning Git repository. Archive `$HOME/src/infra-9398-research/app/discovery/worker.js` before approved removal. Do not delete the legacy decision database or its backup. Check both paths after retirement. Verify the preview again from the tailnet client.

## Local fixture check

The fixture runs the real activation command and launcher with private SQLite databases. It substitutes `systemctl` and the HTTP boundary. To check that it detects the interruption defect, set `pre_fix_launcher` to a saved copy of the launcher that changed the release pointer before its probe. Run these commands in order:

```bash
bash packages/activity/deploy/activity-preview.test.sh "$pre_fix_launcher"
bash packages/activity/deploy/activity-preview.test.sh
```

The first command must exit `1` with `FAIL: restart served an unverified revision after interrupted activation`. The second must exit `0` and report that verified releases and both SQLite databases were preserved. The commands print their fixture paths for inspection and cleanup.
