#!/usr/bin/env bash
set -euo pipefail

here=$(dirname -- "${BASH_SOURCE[0]}")
tmp=$(mktemp -d)
printf 'Fixture: %s\n' "$tmp"
state="$tmp/state with spaces/legion-activity-preview"
first=1111111111111111111111111111111111111111
second=2222222222222222222222222222222222222222
bad=3333333333333333333333333333333333333333
mkdir -p "$tmp/bin" "$state/releases"
cp -- "${1:-$here/activity-preview.sh}" "$state/activity-preview.sh"

cat > "$tmp/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 3 && $1 == --user && $3 == legion-activity-preview.service ]]
case "$2" in
    restart)
        env ACTIVITY_REVISION=wrong ACTIVITY_WEB_DIST=wrong ACTIVITY_DB_PATH=wrong \
            ACTIVITY_DISCOVERY_DB=wrong ACTIVITY_PORT=wrong \
            bash "$FIXTURE_STATE/activity-preview.sh" serve > "$FIXTURE_STATE/running"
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
header= status_only= url=
while (( $# )); do
    case "$1" in
        --header) header=$2; shift ;;
        --write-out) [[ $2 == '%{http_code}' ]]; status_only=yes; shift ;;
        --noproxy) [[ $2 == '*' ]]; shift ;;
        --output) [[ $2 == /dev/null ]]; shift ;;
        --max-time|--retry|--retry-max-time) shift ;;
        --disable|--silent|--show-error|--fail|--retry-connrefused) ;;
        http://127.0.0.1:8790/api/preview) url=$1 ;;
        *) exit 2 ;;
    esac
    shift
done
[[ -n $url ]]
IFS=$'\t' read -r revision web model candidates port < "$FIXTURE_STATE/running"
[[ $web == "$FIXTURE_STATE/releases/$revision/web" ]]
[[ $model == "$FIXTURE_STATE/read-model.sqlite" && $candidates == "$FIXTURE_STATE/candidates.sqlite" ]]
[[ $port == 8790 ]]
if [[ $status_only == yes ]]; then
    [[ -z $header ]]
    printf '401'
else
    [[ $header == 'Tailscale-User-Login: activity-preview-probe@localhost' ]]
    if [[ $revision == "$FIXTURE_BAD" || ${ACTIVITY_PREVIEW_RED_CONTROL:-} == 1 ]]; then
        revision=0000000000000000000000000000000000000000
    fi
    printf '{"revision":"%s","caller":"activity-preview-probe@localhost"}\n' "$revision"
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
[[ $PWD == "$FIXTURE_STATE/releases/$ACTIVITY_REVISION" ]]
printf '%s\t%s\t%s\t%s\t%s\n' "$ACTIVITY_REVISION" "$ACTIVITY_WEB_DIST" "$ACTIVITY_DB_PATH" "$ACTIVITY_DISCOVERY_DB" "$ACTIVITY_PORT"
EOF
    chmod 0755 "$release/activity-server"
    (
        cd "$release"
        find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS
    )
done
for db in read-model.sqlite candidates.sqlite; do
    bun -e 'import { Database } from "bun:sqlite";
        const db = new Database(process.argv[1]);
        db.run("CREATE TABLE evidence (value TEXT)");
        db.run("INSERT INTO evidence VALUES (?)", process.argv[2]);
        db.close();' "$state/$db" "$db"
    if [[ $db == candidates.sqlite ]]; then
        bun -e 'import { Database } from "bun:sqlite";
            const db = new Database(process.argv[1]);
            db.run("CREATE TABLE candidates (id INTEGER PRIMARY KEY, status TEXT NOT NULL)");
            db.run("INSERT INTO candidates VALUES (1, ?)", "dismissed");
            db.close();' "$state/$db"
    fi
    cp -- "$state/$db" "$tmp/$db.before"
done

fixture() {
    env PATH="$tmp/bin:$PATH" FIXTURE_STATE="$state" FIXTURE_BAD="$bad" "$@"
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
    cmp -- "$state/$db" "$tmp/$db.before"
    [[ $(bun -e 'import { Database } from "bun:sqlite";
        const db = new Database(process.argv[1], { readonly: true });
        console.log(db.query("SELECT value FROM evidence").get().value);
        db.close();' "$state/$db") == "$db" ]]
done
[[ $(bun -e 'import { Database } from "bun:sqlite";
    const db = new Database(process.argv[1], { readonly: true });
    console.log(db.query("SELECT status FROM candidates WHERE id = 1").get().status);
    db.close();' "$state/candidates.sqlite") == dismissed ]]
printf 'PASS: verified releases survive interruption, checksum mismatch and failed activation; rollback preserved both SQLite databases\n'
