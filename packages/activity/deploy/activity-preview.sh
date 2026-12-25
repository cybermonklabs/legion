#!/usr/bin/env bash
set -euo pipefail
umask 077

state=$(cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# The read model lives in memory so that reads never wait on disk. The directory survives a
# service restart and a rollback, but not a reboot: the writer then builds it again.
memory=${ACTIVITY_PREVIEW_MEMORY_DIR:-/dev/shm/legion-activity-preview}
unit=legion-activity-preview.service
port=8790
url="http://127.0.0.1:$port/api/preview"
# The read the page makes first: the summary of all projects over one day.
summary_url="http://127.0.0.1:$port/api/timeline/summary?hours=24"
probe_caller=activity-preview-probe@localhost
# How long a started service may answer "busy" or "warming" to that read. A restart on a kept
# read model answered within 6 s on the preview host.
read_seconds=${ACTIVITY_PREVIEW_READ_SECONDS:-30}
[[ $read_seconds =~ ^[1-9][0-9]*$ ]] || { printf 'ACTIVITY_PREVIEW_READ_SECONDS must be a positive number.\n' >&2; exit 1; }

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

# The release must hold exactly the regular files its manifest names, with their checksums, and
# no link or other kind of file.
verify_checksums() {
    local release="$state/releases/$1"
    [[ -f $release/SHA256SUMS && ! -L $release/SHA256SUMS ]] || fail "Release $1 has no SHA256SUMS manifest."
    if [[ -n $(find "$release" -mindepth 1 ! -type f ! -type d -print -quit) ]]; then
        fail "Release $1 holds a link or a special file."
    fi
    if ! (
        cd -- "$release" &&
            find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
    ) | cmp -s -- "$release/SHA256SUMS" -; then
        fail "Release $1 does not match its SHA256SUMS manifest."
    fi
}

# The read model directory, its SQLite temporary directory, and the link from it to the git
# mirrors, which stay on persistent disk because a new clone is slow and the mirrors are small.
# The umask above makes each new directory private. Any account can create names in /dev/shm,
# so a directory that others could write, or a database name that is not this account's regular
# file, is refused rather than repaired.
prepare_directories() {
    local mode name
    mkdir -p -- "$memory" "$state/change-effect-mirrors"
    [[ -d $memory && ! -L $memory && -O $memory ]] ||
        fail "The read model directory $memory must be a directory this account owns, not a link."
    mode=$(stat -c %a -- "$memory")
    (( (8#$mode & 8#022) == 0 )) ||
        fail "Other accounts could write $memory (mode $mode). Remove it; the service builds it again."
    # A leading zero also clears a set-group-ID bit inherited from the parent directory.
    chmod 00700 -- "$memory"
    for name in read-model.sqlite read-model.sqlite-wal read-model.sqlite-shm read-model.sqlite-journal; do
        if [[ -e $memory/$name || -L $memory/$name ]]; then
            [[ -f $memory/$name && ! -L $memory/$name && -O $memory/$name ]] ||
                fail "$memory/$name must be a regular file this account owns."
        fi
    done
    mkdir -p -- "$memory/tmp"
    [[ -d $memory/tmp && ! -L $memory/tmp && -O $memory/tmp ]] ||
        fail "$memory/tmp must be a directory this account owns, not a link."
    local link="$memory/change-effect-mirrors"
    if [[ -e $link && ! -L $link ]]; then
        fail "$link must be the link to $state/change-effect-mirrors."
    fi
    ln -sfn -- "$state/change-effect-mirrors" "$link"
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

# One real Timeline read with the probe caller. It must answer 200 with a generation. It may
# answer 503 "busy" or "warming" for a while after a start; the read waits as Retry-After says,
# up to read_seconds. On a read model that was empty before the start, "warming",
# "model_building" or "model_unavailable" (no generation yet) is accepted: the writer builds the
# first one.
read_probe() {
    local empty=$1 deadline=$((SECONDS + read_seconds)) response status retry body code
    while true; do
        response=$(curl --disable --noproxy '*' --silent --show-error --max-time 10 \
            --header "Tailscale-User-Login: $probe_caller" \
            --write-out $'\n%{http_code} %header{retry-after}' "$summary_url") || response=$'\n000 '
        read -r status retry <<< "${response##*$'\n'}"
        body=${response%$'\n'*}
        if [[ $status == 200 ]] && jq -e '.receipt.generation | strings' <<< "$body" > /dev/null 2>&1; then
            return 0
        fi
        code=$(jq -r '.error.code // empty' <<< "$body" 2> /dev/null || true)
        if [[ $status == 503 && $empty == yes && ($code == warming || $code == model_building || $code == model_unavailable) ]]; then
            return 0
        fi
        if [[ $status == 503 && ($code == busy || $code == warming) ]] && ((SECONDS < deadline)); then
            [[ $retry =~ ^[0-9]+$ && $retry -gt 0 ]] || retry=1
            sleep "$((retry < deadline - SECONDS ? retry : deadline - SECONDS > 0 ? deadline - SECONDS : 1))"
            continue
        fi
        printf 'The local preview did not answer a Timeline read (HTTP %s %s).\n' "$status" "${code:-}" >&2
        return 1
    done
}

restart_and_probe() {
    local empty=no
    [[ -s $memory/read-model.sqlite ]] || empty=yes
    systemctl --user restart "$unit" && probe "$1" && read_probe "$empty"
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
            # The failed start can have used up the unit's start limit; clear it so the restart runs.
            systemctl --user reset-failed "$unit" 2>/dev/null || true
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

# Run the private token source and replace the token file in one rename. Change effect reads the
# file at each git call, so a new token takes effect without a restart. The token never reaches
# this script's output: a source message that holds it is dropped.
refresh_git_token() {
    local file=${ACTIVITY_GIT_TOKEN_FILE:-} source=${ACTIVITY_GIT_TOKEN_COMMAND:-} token next messages
    [[ $file == /* && $source == /* && -x $source ]] ||
        fail 'Set ACTIVITY_GIT_TOKEN_FILE and ACTIVITY_GIT_TOKEN_COMMAND (an executable) to absolute paths.'
    mkdir -p -- "$(dirname -- "$file")"
    messages=$(mktemp -- "$file.messages.XXXXXX")
    if ! token=$("$source" 2> "$messages"); then
        # The output may hold a token even on failure, so only lines without one are kept.
        if [[ -n $token ]]; then grep -vF -- "$token" "$messages" >&2 || true; fi
        rm -f -- "$messages"
        fail "The git token source failed. $file keeps its last token."
    fi
    if [[ ! $token =~ ^[^[:space:]]+$ ]]; then
        rm -f -- "$messages"
        fail "The git token source did not print exactly one token. $file keeps its last token."
    fi
    grep -vF -- "$token" "$messages" >&2 || true
    rm -f -- "$messages"
    next=$(mktemp -- "$file.XXXXXX")
    # -T refuses to move the token into a directory that the name points to.
    if ! { printf '%s\n' "$token" > "$next" && mv -Tf -- "$next" "$file"; }; then
        rm -f -- "$next"
        fail "Could not replace $file."
    fi
    printf 'Replaced the git token in %s\n' "$file"
}

case "${1:-}" in
    refresh-git-token)
        [[ $# == 1 ]] || fail 'Usage: activity-preview.sh refresh-git-token'
        refresh_git_token
        exit 0
        ;;
    serve)
        [[ $# == 1 ]] || fail 'Usage: activity-preview.sh serve'
        revision=$(live_candidate)
        if [[ -z $revision ]]; then
            read_current
            revision=$old
        fi
        [[ -n $revision ]] || fail 'No verified preview release is installed.'
        validate_release "$revision"
        verify_checksums "$revision"
        prepare_directories
        cd -P -- "$state/releases/$revision"
        # Keep assets and the executable on the same release even if current changes.
        exec env ACTIVITY_REVISION="$revision" ACTIVITY_WEB_DIST="$PWD/web" \
            ACTIVITY_DB_PATH="$memory/read-model.sqlite" ACTIVITY_DISCOVERY_DB="$state/candidates.sqlite" \
            SQLITE_TMPDIR="$memory/tmp" ACTIVITY_PORT="$port" ./activity-server
        ;;
    activate) [[ $# == 2 ]] || fail 'Usage: activity-preview.sh activate <full Git commit hash>' ;;
    rollback) [[ $# == 1 ]] || fail 'Usage: activity-preview.sh rollback' ;;
    *) fail 'Usage: activity-preview.sh activate <full Git commit hash> | rollback | serve | refresh-git-token' ;;
esac

# Staging and activation take one lock on the state directory, so a staging cannot prune a
# release that an activation is about to start.
exec {lock_fd}<"$state"
flock -n "$lock_fd" || fail 'Another preview staging or activation is in progress. Try again when it ends.'
# Holding the lock, no other activation runs, so a scratch directory left by a killed one goes.
for stale in "$state"/.activation.????????; do
    [[ -d $stale && ! -L $stale ]] && rm -rf -- "$stale"
done
read_current
if [[ $1 == rollback ]]; then
    [[ -n $old && -n $previous && $old != "$previous" ]] || fail 'There is no previous release to restore.'
    next=$previous
else
    next=$2
fi
validate_release "$next"
verify_checksums "$next"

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
