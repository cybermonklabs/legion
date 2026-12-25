#!/usr/bin/env bash
set -euo pipefail
umask 077

state=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
unit=legion-activity-preview.service
port=8790
url="http://127.0.0.1:$port/api/preview"
probe_caller=activity-preview-probe@localhost

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

validate_release() {
    local revision=$1 release
    [[ $revision =~ ^[0-9a-f]{40}$ ]] || fail 'Use a full 40-character Git commit hash.'
    release="$state/releases/$revision"
    [[ ! -L $state/releases && ! -L $release && -d $release ]] || fail "Release $revision is not staged."
    [[ ! -L $release/REVISION && -f $release/REVISION && $(<"$release/REVISION") == "$revision" ]] ||
        fail "The REVISION file does not match release $revision."
    [[ ! -L $release/activity-server && -f $release/activity-server && -x $release/activity-server &&
        ! -L $release/web && -d $release/web && ! -L $release/web/index.html && -f $release/web/index.html ]] ||
        fail "Release $revision needs an executable activity-server and web/index.html."
}

verify_checksums() {
    local release="$state/releases/$1"
    [[ -f $release/SHA256SUMS && ! -L $release/SHA256SUMS ]] || fail "Release $1 has no SHA256SUMS manifest."
    if ! (
        cd -- "$release" &&
            find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
    ) | cmp -s -- "$release/SHA256SUMS" -; then
        fail "Release $1 does not match its SHA256SUMS manifest."
    fi
}

read_current() {
    local -a pair=()
    old=''
    previous=''
    if [[ -e $state/current || -L $state/current ]]; then
        [[ -f $state/current && ! -L $state/current ]] || fail 'Invalid verified release record.'
        mapfile -t pair < "$state/current"
        [[ ${#pair[@]} == 2 && ${pair[0]} =~ ^[0-9a-f]{40}$ ]] || fail 'Invalid verified release record.'
        [[ -z ${pair[1]} || ${pair[1]} =~ ^[0-9a-f]{40}$ ]] || fail 'Invalid previous revision.'
        old=${pair[0]}
        previous=${pair[1]}
    fi
}

live_candidate() {
    local fd status revision
    if ! { exec {fd}< "$state/.candidate"; } 2>/dev/null; then
        return 0
    fi
    # Only a live activation can authorize booting a candidate instead of the verified release.
    if flock -sn -E 75 "$fd"; then
        return 0
    else
        status=$?
    fi
    [[ $status == 75 ]] || fail 'Could not check the candidate lock.'
    IFS= read -r revision <&"$fd" || fail 'Could not read the candidate revision.'
    printf '%s' "$revision"
}

probe() {
    local expected=$1 body denial
    body=$(curl --disable --noproxy '*' --silent --show-error --fail \
        --max-time 2 --retry 5 --retry-max-time 10 --retry-connrefused \
        --header "Tailscale-User-Login: $probe_caller" "$url") || return 1
    if ! jq -es --arg revision "$expected" --arg caller "$probe_caller" \
        'length == 1 and (.[0] | .revision == $revision and .caller == $caller)' <<< "$body" >/dev/null; then
        printf 'The local preview did not report revision %s and the probe caller.\n' "$expected" >&2
        return 1
    fi
    denial=$(curl --disable --noproxy '*' --silent --show-error --max-time 2 \
        --output /dev/null --write-out '%{http_code}' "$url") || return 1
    if [[ $denial != 401 && $denial != 403 ]]; then
        printf 'The local preview did not deny a request without caller identity (HTTP %s).\n' "$denial" >&2
        return 1
    fi
}

restart_and_probe() {
    systemctl --user restart "$unit" && probe "$1"
}

discard_candidate() {
    rm -f -- "$state/.candidate"
}

finish() {
    local status=$?
    trap '' HUP INT TERM
    if [[ $pending == yes ]]; then
        if [[ -n $old ]]; then
            printf 'Activation failed. Restoring %s.\n' "$old" >&2
            if ! discard_candidate || ! restart_and_probe "$old"; then
                printf 'Could not verify restoration of %s. Inspect %s and the service journal.\n' "$old" "$unit" >&2
            fi
        elif ! discard_candidate || ! systemctl --user stop "$unit"; then
            printf 'Could not stop the unverified service. Inspect %s and the service journal.\n' "$unit" >&2
        fi
    fi
    rm -f -- "$scratch/current" "$scratch/candidate"
    rmdir -- "$scratch"
    exit "$status"
}

case "${1:-}" in
    serve)
        [[ $# == 1 ]] || fail 'Usage: activity-preview.sh serve'
        revision=$(live_candidate)
        if [[ -z $revision ]]; then
            read_current
            revision=$old
        fi
        [[ -n $revision ]] || fail 'No verified preview release is installed.'
        validate_release "$revision"
        cd -P -- "$state/releases/$revision"
        # Keep assets and the executable on the same release even if current changes.
        exec env ACTIVITY_REVISION="$revision" ACTIVITY_WEB_DIST="$PWD/web" \
            ACTIVITY_DB_PATH="$state/read-model.sqlite" ACTIVITY_DISCOVERY_DB="$state/candidates.sqlite" \
            ACTIVITY_PORT="$port" ./activity-server
        ;;
    activate) [[ $# == 2 ]] || fail 'Usage: activity-preview.sh activate <full Git commit hash>' ;;
    rollback) [[ $# == 1 ]] || fail 'Usage: activity-preview.sh rollback' ;;
    *) fail 'Usage: activity-preview.sh activate <full Git commit hash> | rollback' ;;
esac

exec {lock_fd}>"$state/.activation.lock"
flock -n "$lock_fd" || fail 'Another preview activation is in progress.'
read_current
if [[ $1 == rollback ]]; then
    [[ -n $old && -n $previous && $old != "$previous" ]] || fail 'There is no previous release to restore.'
    next=$previous
else
    next=$2
fi
validate_release "$next"
verify_checksums "$next"
if [[ -n $old && $old != "$next" ]]; then
    validate_release "$old"
    verify_checksums "$old"
fi

scratch=$(mktemp -d -- "$state/.activation.XXXXXXXX")
pending=no
trap finish EXIT
trap 'exit 1' HUP INT TERM
if [[ -n $old && $old != "$next" ]]; then
    previous=$old
fi
printf '%s\n%s\n' "$next" "$previous" > "$scratch/current"
printf '%s\n' "$next" > "$scratch/candidate"
exec {candidate_fd}<> "$scratch/candidate"
flock -x "$candidate_fd"
pending=yes
mv -Tf -- "$scratch/candidate" "$state/.candidate"
# The shell owns both locks. A process it starts must not keep them after it exits.
restart_and_probe "$next" {candidate_fd}>&- {lock_fd}>&- || fail "Preview activation failed for $next."
# One rename commits both revisions. A handled signal must not undo a committed switch.
trap '' HUP INT TERM
mv -Tf -- "$scratch/current" "$state/current"
pending=no
discard_candidate
printf 'Preview is serving %s\n' "$next"
