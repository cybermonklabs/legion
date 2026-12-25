#!/usr/bin/env bash
set -euo pipefail

here=$(dirname -- "${BASH_SOURCE[0]}")
# The launcher resolves its own directory, so the fixture uses physical paths too: a test
# directory under a symbolic link must not make the paths differ.
tmp=$(cd -P -- "$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/activity-preview.XXXXXX")" && pwd -P)
trap 'rm -rf -- "$tmp"' EXIT
state="$tmp/state with spaces/legion-activity-preview"
memory="$tmp/memory with spaces/legion-activity-preview"
first=1111111111111111111111111111111111111111
second=2222222222222222222222222222222222222222
bad=3333333333333333333333333333333333333333
mkdir -p "$tmp/bin" "$state/releases" "$memory" "$state/change-effect-mirrors/acme/x.git"
printf 'ref: refs/heads/main\n' > "$state/change-effect-mirrors/acme/x.git/HEAD"
cp -- "${1:-$here/activity-preview.sh}" "$state/activity-preview.sh"

cat > "$tmp/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 3 && $1 == --user && $3 == legion-activity-preview.service ]]
case "$2" in
    reset-failed) rm -f -- "$FIXTURE_STATE/.start-limit" ;;
    restart)
        # systemd refuses a start after the unit hit its start limit, until reset-failed.
        if [[ -e $FIXTURE_STATE/.start-limit ]]; then
            : > "$FIXTURE_STATE/running"
            printf 'start-limit-hit\n' >&2
            exit 1
        fi
        env ACTIVITY_REVISION=wrong ACTIVITY_WEB_DIST=wrong ACTIVITY_DB_PATH=wrong \
            ACTIVITY_DISCOVERY_DB=wrong ACTIVITY_PORT=wrong SQLITE_TMPDIR=wrong \
            bash "$FIXTURE_STATE/activity-preview.sh" serve > "$FIXTURE_STATE/running"
        if [[ ${FIXTURE_START_LIMIT:-} == 1 ]]; then
            : > "$FIXTURE_STATE/.start-limit"
        fi
        if [[ ${FIXTURE_INTERRUPT:-} == 1 ]]; then
            kill -KILL "$PPID"
        fi
        ;;
    stop) rm -f -- "$FIXTURE_STATE/running" ;;
    *) exit 2 ;;
esac
EOF
cat > "$tmp/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
header= status_only= read_out= url=
while (( $# )); do
    case "$1" in
        --header) header=$2; shift ;;
        --write-out)
            if [[ $2 == '%{http_code}' ]]; then status_only=yes; else
                [[ $2 == $'\n%{http_code} %header{retry-after}' ]]; read_out=yes; fi
            shift ;;
        --noproxy) [[ $2 == '*' ]]; shift ;;
        --output) [[ $2 == /dev/null ]]; shift ;;
        --max-time|--retry|--retry-max-time) shift ;;
        --disable|--silent|--show-error|--fail|--retry-connrefused) ;;
        http://127.0.0.1:8790/api/preview | 'http://127.0.0.1:8790/api/timeline/summary?hours=24') url=$1 ;;
        *) exit 2 ;;
    esac
    shift
done
[[ -n $url ]]
check() { "$@" || { printf 'fixture curl check failed: %s\n' "$*" >&2; exit 1; }; }
IFS=$'\t' read -r revision web model candidates port temporary < "$FIXTURE_STATE/running"
check test "$web" = "$FIXTURE_STATE/releases/$revision/web"
check test "$model" = "$ACTIVITY_PREVIEW_MEMORY_DIR/read-model.sqlite"
check test "$candidates" = "$FIXTURE_STATE/candidates.sqlite"
check test "$temporary" = "$ACTIVITY_PREVIEW_MEMORY_DIR/tmp"
check test -d "$temporary"
check test ! -L "$temporary"
check test "$port" = 8790
# The Timeline read of the activation. FIXTURE_SUMMARY: ok, no-generation (200 without one),
# crash (read workers fail), warming-once, warming, model-building or model-unavailable (no
# generation yet; the first refresh still runs, or it failed).
if [[ $read_out == yes ]]; then
    [[ $url == *'/api/timeline/summary?hours=24' ]]
    [[ $header == 'Tailscale-User-Login: activity-preview-probe@localhost' ]]
    mode=${FIXTURE_SUMMARY:-ok}
    if [[ $mode == warming-once ]]; then
        if [[ -e $FIXTURE_STATE/.summary-warmed ]]; then mode=ok; else : > "$FIXTURE_STATE/.summary-warmed"; mode=warming; fi
    fi
    case $mode in
        ok) printf '{"receipt":{"generation":"g1"}}\n200 ' ;;
        no-generation) printf '{"receipt":{}}\n200 ' ;;
        crash) printf '{"error":{"code":"unavailable","message":"No read worker."}}\n503 ' ;;
        warming) printf '{"error":{"code":"warming","message":"Building."}}\n503 1' ;;
        model-building) printf '{"error":{"code":"model_building","message":"Building."}}\n503 10' ;;
        model-unavailable) printf '{"error":{"code":"model_unavailable","message":"No refresh."}}\n503 ' ;;
    esac
    exit 0
fi
[[ $url == http://127.0.0.1:8790/api/preview ]]
# FIXTURE_OPEN: a server that answers a request without identity. FIXTURE_CALLER: a server that
# reports another caller than the one the probe sent.
if [[ $status_only == yes ]]; then
    [[ -z $header ]]
    if [[ ${FIXTURE_OPEN:-} == 1 ]]; then printf '200'; else printf '401'; fi
else
    [[ $header == 'Tailscale-User-Login: activity-preview-probe@localhost' ]]
    if [[ $revision == "$FIXTURE_BAD" || ${ACTIVITY_PREVIEW_RED_CONTROL:-} == 1 ]]; then
        revision=0000000000000000000000000000000000000000
    fi
    printf '{"revision":"%s","caller":"%s"}\n' "$revision" "${FIXTURE_CALLER:-activity-preview-probe@localhost}"
fi
EOF
chmod 0755 "$tmp/bin/systemctl" "$tmp/bin/curl"

for revision in "$first" "$second" "$bad"; do
    release="$state/releases/$revision"
    mkdir -p "$release/web"
    printf '<html></html>\n' > "$release/web/index.html"
    printf '%s\n' "$revision" > "$release/REVISION"
    cat > "$release/activity-server" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
check() { "$@" || { printf 'fixture server check failed: %s\n' "$*" >&2; exit 1; }; }
check test "$PWD" = "$FIXTURE_STATE/releases/$ACTIVITY_REVISION"
# Change effect keeps its git mirrors next to the read model; they must live on persistent disk.
mirrors="$(dirname -- "$ACTIVITY_DB_PATH")/change-effect-mirrors"
check test -L "$mirrors"
check test "$(readlink -- "$mirrors")" = "$FIXTURE_STATE/change-effect-mirrors"
check test "$(stat -c %a -- "$(dirname -- "$ACTIVITY_DB_PATH")")" = 700
printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$ACTIVITY_REVISION" "$ACTIVITY_WEB_DIST" "$ACTIVITY_DB_PATH" \
    "$ACTIVITY_DISCOVERY_DB" "$ACTIVITY_PORT" "$SQLITE_TMPDIR"
EOF
    chmod 0755 "$release/activity-server"
    (
        cd "$release"
        find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS
    )
done
database() {
    if [[ $1 == read-model.sqlite ]]; then printf '%s/%s' "$memory" "$1"; else printf '%s/%s' "$state" "$1"; fi
}
for db in read-model.sqlite candidates.sqlite; do
    bun -e 'import { Database } from "bun:sqlite";
        const db = new Database(process.argv[1]);
        db.run("CREATE TABLE evidence (value TEXT)");
        db.run("INSERT INTO evidence VALUES (?)", process.argv[2]);
        db.close();' "$(database "$db")" "$db"
    if [[ $db == candidates.sqlite ]]; then
        bun -e 'import { Database } from "bun:sqlite";
            const db = new Database(process.argv[1]);
            db.run("CREATE TABLE candidates (id INTEGER PRIMARY KEY, status TEXT NOT NULL)");
            db.run("INSERT INTO candidates VALUES (1, ?)", "dismissed");
            db.close();' "$(database "$db")"
    fi
    cp -- "$(database "$db")" "$tmp/$db.before"
done

fixture() {
    env PATH="$tmp/bin:$PATH" FIXTURE_STATE="$state" FIXTURE_BAD="$bad" \
        ACTIVITY_PREVIEW_MEMORY_DIR="$memory" "$@"
}

run() {
    fixture bash "$state/activity-preview.sh" "$@"
}

expect_running() {
    local running
    IFS=$'\t' read -r running _ < "$state/running" && [[ $running == "$1" ]]
}

expect_current() {
    printf '%s\n%s\n' "$1" "$2" | cmp -- "$state/current" -
    expect_running "$1"
}

# A stale revision must not count as a successful first activation.
if ! run activate "$first"; then
    printf 'FAIL: first activation must accept its exact running revision\n' >&2
    [[ ! -e $state/current && ! -L $state/current && ! -e $state/running ]]
    exit 1
fi
expect_running "$first"
run activate "$second"
expect_running "$second"

# Kill the activation after the new server starts but before the health probe can commit it.
if FIXTURE_INTERRUPT=1 run activate "$bad"; then
    printf 'FAIL: interruption did not terminate activation\n' >&2
    exit 1
else
    [[ $? == 137 ]]
fi
expect_running "$bad"
fixture systemctl --user restart legion-activity-preview.service
if ! expect_running "$second"; then
    printf 'FAIL: restart served an unverified revision after interrupted activation\n' >&2
    exit 1
fi
expect_current "$second" "$first"

# A changed file must be rejected before the service is touched.
printf '<html>tampered</html>\n' > "$state/releases/$bad/web/index.html"
if FIXTURE_INTERRUPT=1 run activate "$bad"; then
    printf 'FAIL: activated an artifact with a checksum mismatch\n' >&2
    exit 1
else
    [[ $? == 1 ]]
fi
expect_current "$second" "$first"
printf '<html></html>\n' > "$state/releases/$bad/web/index.html"

# A successful restart with the wrong HTTP revision must restore the last good release.
if run activate "$bad"; then
    printf 'FAIL: accepted the wrong running revision\n' >&2
    exit 1
fi
expect_current "$second" "$first"

if run activate '../escape'; then
    printf 'FAIL: accepted a path instead of a full commit hash\n' >&2
    exit 1
fi
expect_current "$second" "$first"
run rollback
expect_current "$first" "$second"
run activate "$second"
expect_current "$second" "$first"

for db in read-model.sqlite candidates.sqlite; do
    cmp -- "$(database "$db")" "$tmp/$db.before"
    [[ $(bun -e 'import { Database } from "bun:sqlite";
        const db = new Database(process.argv[1], { readonly: true });
        console.log(db.query("SELECT value FROM evidence").get().value);
        db.close();' "$(database "$db")") == "$db" ]]
done
[[ $(bun -e 'import { Database } from "bun:sqlite";
    const db = new Database(process.argv[1], { readonly: true });
    console.log(db.query("SELECT status FROM candidates WHERE id = 1").get().status);
    db.close();' "$state/candidates.sqlite") == dismissed ]]
[[ $(cat -- "$state/change-effect-mirrors/acme/x.git/HEAD") == 'ref: refs/heads/main' ]]

# Another account can create a name in a shared memory directory first. Refuse a link there.
moved="$tmp/elsewhere"
mkdir -p "$moved"
mv -- "$memory" "$tmp/memory.saved"
ln -s -- "$moved" "$memory"
if fixture bash "$state/activity-preview.sh" serve; then
    printf 'FAIL: served from a read-model directory that is a symbolic link\n' >&2
    exit 1
fi
if [[ -n $(ls -A -- "$moved") ]]; then
    printf 'FAIL: wrote into the target of a read-model directory link\n' >&2
    exit 1
fi
rm -- "$memory"
mv -- "$tmp/memory.saved" "$memory"
chmod 0755 "$memory"
run rollback
expect_current "$first" "$second"
[[ $(stat -c %a -- "$memory") == 700 ]]

# The git token refresh writes the command's one token atomically and keeps the old token when
# the command fails or prints nothing usable.
token_file="$state/secrets/git-token"
source_command="$tmp/bin/token-source"
cat > "$source_command" <<'EOF'
#!/usr/bin/env bash
case ${FIXTURE_TOKEN_MODE:-good} in
    good) printf 'fixture-token-%s\n' "$FIXTURE_TOKEN_VALUE" ;;
    fail) printf 'fixture-token-ignored\n'; exit 3 ;;
    empty) printf '\n' ;;
    lines) printf 'fixture-token-a\nfixture-token-b\n' ;;
    fail-noisy)
        printf 'fixture-token-%s\n' "$FIXTURE_TOKEN_VALUE" >&2
        exit 3
        ;;
    noisy)
        printf 'fixture-token-%s\n' "$FIXTURE_TOKEN_VALUE" >&2
        printf 'a line for the journal\n' >&2
        printf 'fixture-token-%s\n' "$FIXTURE_TOKEN_VALUE"
        ;;
esac
EOF
chmod 0755 "$source_command"
refresh() {
    fixture env ACTIVITY_GIT_TOKEN_FILE="$token_file" ACTIVITY_GIT_TOKEN_COMMAND="$source_command" \
        "$@" bash "$state/activity-preview.sh" refresh-git-token
}
refresh FIXTURE_TOKEN_VALUE=1 > "$tmp/refresh.out" 2>&1
[[ $(cat -- "$token_file") == fixture-token-1 && $(stat -c %a -- "$token_file") == 600 ]]
if grep -q fixture-token "$tmp/refresh.out"; then
    printf 'FAIL: the refresh printed the token\n' >&2
    exit 1
fi
# A second name for the old token file keeps the old token: the refresh renames a new file
# into place and never writes the old one.
ln -- "$token_file" "$tmp/old-token"
refresh FIXTURE_TOKEN_VALUE=2
[[ $(cat -- "$tmp/old-token") == fixture-token-1 ]]
[[ $(cat -- "$token_file") == fixture-token-2 ]]
for mode in fail empty lines; do
    if refresh FIXTURE_TOKEN_MODE="$mode" > /dev/null 2>&1; then
        printf 'FAIL: the refresh accepted a token source that answered %s\n' "$mode" >&2
        exit 1
    fi
    [[ $(cat -- "$token_file") == fixture-token-2 ]]
done
[[ -z $(find "$state/secrets" -mindepth 1 ! -name git-token) ]]
# A source that also writes the token to its error output must not leak it through the launcher.
refresh FIXTURE_TOKEN_MODE=noisy FIXTURE_TOKEN_VALUE=3 > "$tmp/refresh.out" 2>&1
[[ $(cat -- "$token_file") == fixture-token-3 ]]
if grep -q fixture-token "$tmp/refresh.out" || ! grep -q 'a line for the journal' "$tmp/refresh.out"; then
    printf 'FAIL: the refresh leaked the token or dropped the source messages\n' >&2
    exit 1
fi
# A source that writes a token to its error output and then fails must not leak it either.
if refresh FIXTURE_TOKEN_MODE=fail-noisy FIXTURE_TOKEN_VALUE=5 > "$tmp/refresh.out" 2>&1; then
    printf 'FAIL: the refresh accepted a failing token source\n' >&2
    exit 1
fi
if grep -q fixture-token-5 "$tmp/refresh.out"; then
    printf 'FAIL: the refresh leaked the token of a failing source\n' >&2
    exit 1
fi
[[ $(cat -- "$token_file") == fixture-token-3 ]]
# A token path that is a link to a directory is replaced by the token file; the token never
# moves into the directory.
mkdir "$tmp/token-directory"
rm -f -- "$token_file"
ln -s -- "$tmp/token-directory" "$token_file"
refresh FIXTURE_TOKEN_VALUE=4 > /dev/null 2>&1
[[ -f $token_file && ! -L $token_file && $(cat -- "$token_file") == fixture-token-4 ]]
[[ -z $(find "$tmp/token-directory" -mindepth 1) ]]
rm -f -- "$token_file"

# A scratch directory that a killed activation left behind goes at the next activation.
mkdir -p "$state/.activation.abcdefgh"
run activate "$(head -1 "$state/current")" > /dev/null
[[ ! -e $state/.activation.abcdefgh ]]

# Activation reads the Timeline as the page does: the summary of all projects over one day.
active=$(head -1 "$state/current")
other=$(sed -n 2p "$state/current")
current_before=$(cat -- "$state/current")
if FIXTURE_SUMMARY=crash run activate "$other" 2>/dev/null; then
    printf 'FAIL: activated a release whose Timeline read fails\n' >&2
    exit 1
fi
[[ $(cat -- "$state/current") == "$current_before" ]]
expect_running "$active"
fixture systemctl --user reset-failed legion-activity-preview.service
rm -f -- "$state/.summary-warmed"
FIXTURE_SUMMARY=warming-once run activate "$other" > /dev/null
expect_current "$other" "$active"
if FIXTURE_SUMMARY=warming ACTIVITY_PREVIEW_READ_SECONDS=2 run activate "$active" 2>/dev/null; then
    printf 'FAIL: activated a release that stays warming on a kept read model\n' >&2
    exit 1
fi
expect_current "$other" "$active"
fixture systemctl --user reset-failed legion-activity-preview.service
# A 200 without a generation is no Timeline answer, and on a kept read model "no generation yet"
# means the release lost it: each is refused.
for mode in no-generation model-building model-unavailable; do
    if FIXTURE_SUMMARY=$mode ACTIVITY_PREVIEW_READ_SECONDS=2 run activate "$active" 2>/dev/null; then
        printf 'FAIL: activated a release whose Timeline read answered %s on a kept read model\n' "$mode" >&2
        exit 1
    fi
    expect_current "$other" "$active"
    fixture systemctl --user reset-failed legion-activity-preview.service
done
# On an empty read model, a release that is still building its first data set is accepted.
mv -- "$memory/read-model.sqlite" "$tmp/model.saved"
FIXTURE_SUMMARY=warming ACTIVITY_PREVIEW_READ_SECONDS=2 run activate "$active" > /dev/null
expect_current "$active" "$other"
FIXTURE_SUMMARY=model-unavailable ACTIVITY_PREVIEW_READ_SECONDS=2 run activate "$other" > /dev/null
expect_current "$other" "$active"
FIXTURE_SUMMARY=model-building ACTIVITY_PREVIEW_READ_SECONDS=2 run activate "$active" > /dev/null
expect_current "$active" "$other"
run rollback > /dev/null
expect_current "$other" "$active"
mv -- "$tmp/model.saved" "$memory/read-model.sqlite"

# Staging and activation share one lock on the state directory.
exec {held}<"$state"
flock "$held"
if run activate "$active" 2> "$tmp/lock.err"; then
    printf 'FAIL: activated while the state directory was locked\n' >&2
    exit 1
fi
grep -q 'Another preview staging or activation is in progress' "$tmp/lock.err"
exec {held}<&-
expect_current "$other" "$active"

# A server that answers without identity, or reports another caller, is not verified.
current_before=$(cat -- "$state/current")
for mode in FIXTURE_OPEN=1 FIXTURE_CALLER=someone-else@example.invalid; do
    if env "$mode" PATH="$tmp/bin:$PATH" FIXTURE_STATE="$state" FIXTURE_BAD="$bad" \
        ACTIVITY_PREVIEW_MEMORY_DIR="$memory" bash "$state/activity-preview.sh" activate "$second" 2>/dev/null; then
        printf 'FAIL: activation accepted a server with %s\n' "$mode" >&2
        exit 1
    fi
    [[ $(cat -- "$state/current") == "$current_before" ]]
done

# After a failed activation, the unit may have hit its start limit. Restoring the verified
# release must still work.
current_before=$(cat -- "$state/current")
if FIXTURE_START_LIMIT=1 run activate "$bad" 2>/dev/null; then
    printf 'FAIL: accepted the wrong running revision\n' >&2
    exit 1
fi
[[ $(cat -- "$state/current") == "$current_before" ]]
active=$(head -1 "$state/current")
if ! expect_running "$active"; then
    printf 'FAIL: a failed activation left the verified release down after the start limit\n' >&2
    exit 1
fi
fixture systemctl --user reset-failed legion-activity-preview.service

# A changed executable of the active release must not start. Rollback still reaches the
# verified previous release.
previous=$(sed -n 2p "$state/current")
cp -- "$state/releases/$active/activity-server" "$tmp/server.saved"
chmod u+w -- "$state/releases/$active/activity-server"
printf '# changed\n' >> "$state/releases/$active/activity-server"
if fixture systemctl --user restart legion-activity-preview.service 2>/dev/null &&
    expect_running "$active"; then
    printf 'FAIL: started a changed executable\n' >&2
    exit 1
fi
run rollback 2>/dev/null
expect_current "$previous" "$active"
cp -- "$tmp/server.saved" "$state/releases/$active/activity-server"

# A link inside a release is refused before the service restarts.
ln -s -- /etc/passwd "$state/releases/$active/web/linked"
if run activate "$active" 2>/dev/null; then
    printf 'FAIL: activated a release that holds a link\n' >&2
    exit 1
fi
expect_current "$previous" "$active"
rm -- "$state/releases/$active/web/linked"

# A database path planted as a link, or a memory directory that others could write, is refused.
ln -s -- "$tmp/elsewhere" "$memory/read-model.sqlite-wal"
if fixture bash "$state/activity-preview.sh" serve > /dev/null 2>&1; then
    printf 'FAIL: served with a read-model file that is a link\n' >&2
    exit 1
fi
rm -- "$memory/read-model.sqlite-wal"
chmod 0777 -- "$memory"
if fixture bash "$state/activity-preview.sh" serve > /dev/null 2>&1; then
    printf 'FAIL: served from a read-model directory that other accounts could write\n' >&2
    exit 1
fi
chmod 0700 -- "$memory"
printf 'PASS: verified releases survive interruption, checksum mismatch and failed activation; rollback preserved the read model, the candidates and the mirrors; the git token refresh keeps the last good token\n'
