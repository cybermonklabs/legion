#!/usr/bin/env bash
set -euo pipefail
umask 077

scripts=$(cd -- "$(dirname -- "$0")" && pwd)
root=$(cd -- "$scripts/../.." && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-snapshot.XXXXXXXX")
repo=$work/history
mkdir -p "$repo/.github/workflows" "$work/bin" "$work/steps"
real_git=$(command -v git)
local_git() {
  "$real_git" --no-lazy-fetch --no-replace-objects -C "$repo" "$@"
}
commit() {
  local_git add -A
  local_git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgSign=false commit -qm "$1"
  local_git rev-parse HEAD
}
local_git init -qb main
cp "$root/.github/workflows/release.yaml" "$repo/.github/workflows/"
cp "$root/.github/release-version-args.json" "$repo/.github/"
source=$(commit 'Reserved source')
printf 'first\n' > "$repo/change"
initial=$(commit 'First healthy main observation')
jq 'del(.legion_envoy)' "$root/.github/release-version-args.json" > "$repo/.github/release-version-args.json"
bad=$(commit 'Descendant missing a shared profile')
cp "$root/.github/release-version-args.json" "$repo/.github/"
later=$(commit 'Later healthy descendant')
[[ $(local_git rev-parse "$bad^") == "$initial" && $(local_git rev-parse "$later^") == "$bad" ]]
[[ $(local_git diff --name-only "$initial" "$bad") == .github/release-version-args.json ]]
local_git -c user.name=Fixture -c user.email=fixture@example.invalid tag -am 'Fixture reservation' fixture-reservation "$source"
annotated=$(local_git rev-parse refs/tags/fixture-reservation)
printf 'fixture source=%s first=%s bad=%s later=%s\n' "$source" "$initial" "$bad" "$later"

cat > "$work/bin/git" <<'GIT'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == --no-replace-objects ]]; then shift; fi
observe() {
  local tip=$FIRST
  case $MODE in
    bad-first) tip=$BAD ;;
    later) tip=$LATER ;;
    split) if [[ -f $STATE/fetched ]]; then tip=$BAD; fi ;;
  esac
  printf '%s %s\n' "$1" "$tip" >> "$TRACE"
  printf '%s\n' "$tip" > "$STATE/fetched"
  if [[ $MODE == late-higher ]]; then
    : > "$STATE/higher"
    echo 'HIGHER_VISIBLE during source fetch' >> "$TRACE"
  fi
}
tag_rows() {
  local kind=$1 object=$PACKAGE_TAG_OBJECT
  printf 'TAG_READ %s\n' "$kind" >> "$TRACE"
  if [[ $MODE == failed-family && $kind == family ||
        $MODE == failed-exact && $kind == exact && -f $STATE/fetched ]]; then
    printf 'TAG_READ_FAILED %s\n' "$kind" >> "$TRACE"
    return 97
  fi
  case $MODE in
    malformed-direct) object=${object:1} ;;
    nul-direct) printf '%s\000%s\trefs/tags/%s\n' "${object:0:12}" "${object:12}" "$TAG"; return ;;
    nul-exact)
      if [[ $kind == exact && -f $STATE/fetched ]]; then
        printf '%s\000%s\trefs/tags/%s\n' "${object:0:12}" "${object:12}" "$TAG"
        return
      fi ;;
  esac
  printf '%s\trefs/tags/%s\n' "$object" "$TAG"
  case $MODE in
    malformed-peeled) printf '%s\trefs/tags/%s^{}\n' "${GITHUB_SHA:1}" "$TAG" ;;
    nul-peeled) printf '%s\000%s\trefs/tags/%s^{}\n' "${GITHUB_SHA:0:12}" "${GITHUB_SHA:12}" "$TAG" ;;
    valid-peeled) printf '%s\trefs/tags/%s^{}\n' "$GITHUB_SHA" "$TAG" ;;
  esac
  if [[ $kind == family && ( $MODE == higher-before || $MODE == failed-visibility || -f $STATE/higher ) ]]; then
    printf '%s\trefs/tags/%s1.2.4\n' "$LATER" "${TAG%1.2.3}"
  fi
}
case "$*" in
  "ls-remote --tags origin refs/tags/${TAG%1.2.3}*") tag_rows family ;;
  "ls-remote --tags origin refs/tags/$TAG refs/tags/$TAG^{}" | \
  "ls-remote origin refs/tags/$TAG refs/tags/$TAG^{}") tag_rows exact ;;
  'rev-parse --is-shallow-repository') echo false ;;
  'fetch --quiet --filter=tree:0 --no-tags origin refs/heads/main')
    [[ -z ${GH_TOKEN+x}${GITHUB_TOKEN+x} ]]
    observe FALLBACK_FETCH ;;
  'fetch --quiet --filter=tree:0 --no-tags origin +refs/heads/main:refs/remotes/origin/main')
    [[ $SUBJECT == held || -z ${GH_TOKEN+x}${GITHUB_TOKEN+x} ]]
    observe SOURCE_FETCH ;;
  'rev-parse --verify FETCH_HEAD^{commit}') cat "$STATE/fetched" ;;
  'cat-file blob '*':.github/release-version-args.json')
    [[ -z ${GH_TOKEN+x}${GITHUB_TOKEN+x} ]]
    printf 'SHARED_BLOB %s\n' "$3" >> "$TRACE"
    if [[ $MODE == failed-shared ]]; then exit 97; fi
    exec "$REAL_GIT" --no-lazy-fetch --no-replace-objects -C "$FIXTURE_REPO" "$@" ;;
  'merge-base --is-ancestor '*" origin/main") exec "$REAL_GIT" --no-lazy-fetch -C "$FIXTURE_REPO" merge-base --is-ancestor "$3" "$FIRST" ;;
  'rev-list --ancestry-path '*)
    printf 'ORDERING %s\n' "$3" >> "$TRACE"
    exec "$REAL_GIT" --no-lazy-fetch --no-replace-objects -C "$FIXTURE_REPO" "$@" ;;
  'cat-file blob '*|'merge-base --is-ancestor '*|'diff-tree --no-commit-id '*)
    exec "$REAL_GIT" --no-lazy-fetch --no-replace-objects -C "$FIXTURE_REPO" "$@" ;;
  *) printf 'Unexpected Git call: %s\n' "$*" >&2; exit 92 ;;
esac
GIT
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  "api repos/example/release/releases/tags/$TAG") printf 'gh: missing (HTTP 404)\n' >&2; exit 1 ;;
  "api repos/example/release/releases/tags/${TAG%1.2.3}1.2.4 --jq "*)
    if [[ $MODE == failed-visibility ]]; then
      echo 'gh: fixture read failed (HTTP 503)' >&2
      exit 1
    fi
    echo 'HIGHER_READ public' >> "$TRACE"
    echo public ;;
  "release create $TAG --repo example/release --verify-tag --title $TAG --notes-file "*)
    [[ -f ${10} && -f ${11} ]]
    printf 'RELEASE_WRITE %s\n' "$TAG" >> "$TRACE" ;;
  *) exit 92 ;;
esac
GH
cat > "$work/bin/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  "buildx imagetools inspect --format {{.Manifest.Digest}} $IMAGE:1.2.3"|"buildx imagetools inspect --raw $IMAGE:latest")
    printf 'ERROR: %s: not found\n' "${@: -1}" >&2; exit 1 ;;
  "buildx imagetools create --tag $IMAGE:"*" $IMAGE@$DIGEST") printf 'IMAGE_WRITE %s\n' "$5" >> "$TRACE" ;;
  "buildx imagetools inspect --format {{.Manifest.Digest}} $IMAGE:latest") printf '%s\n' "$DIGEST" ;;
  *) exit 92 ;;
esac
DOCKER
chmod +x "$work/bin/"*
printf -v digits '%064d' 0
modes=(healthy split bad-first later)
if [[ ${SNAPSHOT_SUBJECT:-candidate} != held ]]; then
  modes+=(higher-before late-higher valid-peeled malformed-direct malformed-peeled
    nul-direct nul-peeled nul-exact failed-family failed-exact failed-shared failed-visibility)
fi
for item in 'listener:version:Tag the verified Listener image' 'listener:latest:Advance the latest Listener image' \
  'listener:release:Publish the Listener archives and grants' 'infra:release:Publish the Pulumi component'; do
  IFS=: read -r family effect name <<< "$item"
  workflow=$root/.github/workflows/release-envoy-$family.yaml
  yq -e -o=json '.jobs.publish.steps' "$workflow" | jq -er --arg name "$name" '.[] | select(.name==$name).run' > "$work/steps/$family-$effect"
  prefix=legion-envoy
  if [[ $family == infra ]]; then prefix=envoy-infra; fi
  for mode in "${modes[@]}"; do
    dir=$work/$family-$effect-$mode
    mkdir -p "$dir"/{tmp,assets,infra-assets,payload}
    ln -s "$root/.github" "$dir/.github"
    printf 'fixture bytes\n' > "$dir/payload/file"
    tar -czf "$dir/assets/legion-envoy-linux-amd64.tar.gz" -C "$dir/payload" file
    tar -czf "$dir/infra-assets/envoy-infra.tar.gz" -C "$dir/payload" file
    printf '{}\n' > "$dir/assets/dispatch-grant.json"
    printf '{}\n' > "$dir/assets/listener-grant.json"
    : > "$dir/trace"
    rc=0
    object=$source
    if [[ $mode == *peeled ]]; then object=$annotated; fi
    (cd "$dir" && env -i PATH="$work/bin:$PATH" LC_ALL=C GIT_ALLOW_PROTOCOL=file GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
      REAL_GIT="$real_git" FIXTURE_REPO="$repo" STATE="$dir" TRACE="$dir/trace" MODE="$mode" SUBJECT="${SNAPSHOT_SUBJECT:-candidate}" \
      FIRST="$initial" BAD="$bad" LATER="$later" TAG="$prefix-v1.2.3" GH_TOKEN=fixture-only \
      GITHUB_WORKSPACE="$dir" GITHUB_REPOSITORY=example/release GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$source" \
      GITHUB_OUTPUT="$dir/output" GITHUB_STEP_SUMMARY="$dir/summary" RUNNER_TEMP="$dir/tmp" TMPDIR="$dir/tmp" VERSION=1.2.3 \
      PACKAGE_TAG_OBJECT="$object" FRESHNESS_RESULT=success AWS_VERSION=1.0.0-infra8591.1 HAS_NOTES=false \
      IMAGE=ghcr.io/example/release-listener DIGEST="sha256:$digits" \
      bash -eo pipefail "$work/steps/$family-$effect") > "$dir/effect.log" 2>&1 || rc=$?
    writes=$(awk '/^(IMAGE_WRITE|RELEASE_WRITE) /{n++} END{print n+0}' "$dir/trace")
    printf '%s %s %s exit=%s writes=%s\n' "$family" "$effect" "$mode" "$rc" "$writes"
    cat "$dir/trace"
    printf '%s\n' "$rc" > "$dir/effect.exit"
    if [[ ${SNAPSHOT_SUBJECT:-candidate} == held ]]; then
      first=$initial second=$initial
      if [[ $mode == split ]]; then second=$bad; fi
      if [[ $mode == later ]]; then first=$later second=$later; fi
      if [[ $mode == bad-first ]]; then
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fq 'invalid release arguments for legion_envoy' "$dir/effect.log"
        [[ $(grep -E '^(SOURCE_FETCH|FALLBACK_FETCH) ' "$dir/trace") == "FALLBACK_FETCH $bad" ]]
      else
        [[ $rc == 0 && $writes == 1 ]]
        printf 'FALLBACK_FETCH %s\nSOURCE_FETCH %s\n' "$first" "$second" |
          cmp - <(grep -E '^(SOURCE_FETCH|FALLBACK_FETCH) ' "$dir/trace")
        grep -Fxq "ORDERING $source..$second" "$dir/trace"
      fi
      if [[ $mode == bad-first ]]; then first=$bad; fi
      [[ $(grep '^SHARED_BLOB ' "$dir/trace") == "SHARED_BLOB $first:.github/release-version-args.json" ]]
      continue
    fi
    case $mode in
      bad-first)
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fq 'invalid release arguments for legion_envoy' "$dir/effect.log"
        [[ $(grep -E '^(SOURCE_FETCH|FALLBACK_FETCH) ' "$dir/trace") == "SOURCE_FETCH $bad" ]]
        grep -Fx "SHARED_BLOB $bad:.github/release-version-args.json" "$dir/trace" >/dev/null
        if grep -q '^ORDERING ' "$dir/trace"; then exit 1; fi ;;
      higher-before|late-higher)
        [[ $writes == 0 ]]
        grep -Fxq "SOURCE_FETCH $initial" "$dir/trace"
        grep -Fxq "SHARED_BLOB $initial:.github/release-version-args.json" "$dir/trace"
        awk '/^SHARED_BLOB /{decoded=NR} /^TAG_READ family$/{family=NR} /^HIGHER_READ public$/{higher=NR}
          END{if(!(decoded && decoded<family && family<higher))exit 1}' "$dir/trace"
        if [[ $mode == late-higher ]]; then grep -Fxq 'HIGHER_VISIBLE during source fetch' "$dir/trace"; fi ;;
      malformed-*|nul-*)
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fq 'invalid remote tag records' "$dir/effect.log"
        if grep -Fq 'ignored null byte' "$dir/effect.log"; then exit 1; fi ;;
      failed-family|failed-exact)
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fxq "TAG_READ_FAILED ${mode#failed-}" "$dir/trace" ;;
      failed-shared)
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fxq "SHARED_BLOB $initial:.github/release-version-args.json" "$dir/trace"
        if grep -Fxq 'TAG_READ family' "$dir/trace"; then exit 1; fi ;;
      failed-visibility)
        [[ $rc != 0 && $writes == 0 ]]
        grep -Fq 'fixture read failed (HTTP 503)' "$dir/effect.log" ;;
      *)
        tip=$initial
        if [[ $mode == later ]]; then tip=$later; fi
        [[ $rc == 0 && $writes == 1 ]]
        [[ $(grep -E '^(SOURCE_FETCH|FALLBACK_FETCH) ' "$dir/trace") == "SOURCE_FETCH $tip" ]]
        grep -Fx "SHARED_BLOB $tip:.github/release-version-args.json" "$dir/trace" >/dev/null
        grep -Fx "ORDERING $source..$tip" "$dir/trace" >/dev/null ;;
    esac
  done
done
