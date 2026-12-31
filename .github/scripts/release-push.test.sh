#!/usr/bin/env bash
# Tests for release support: validated assets, provider releases, comparison pins,
# notices, private-name checks and Changie fragment checks.
set -euo pipefail
# Hermetic: the developer's global/system git config (commit.gpgsign,
# core.hooksPath, rerere, rebase.*) must not reach the seed repos or the script
# under test. Needs git >= 2.32.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# Nor may the Oh My Pi session it runs in, if any: CI runs it in no session,
# and a session's tools act on the variables that name one (a commit made with
# OMP_SESSION_ID set can carry a session trailer, which a test reading a
# commit's exact subject would read as part of the message).
unset OMP_SESSION_ID PI_SESSION_FILE

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
release_push="$script_dir/release-push.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# The leak guard's engine seam. .github/scripts/release-push.sh runs this
# repository's private-name rules over what each write to GitHub publishes,
# through the gitleaks it fetches unless $RELEASE_PUSH_LEAK_ENGINE names an
# engine to run instead. The archive-reuse cases package this stand-in in a
# fixture archive. The other cases run it directly. It reads the flags the
# lane passes and exits 1 when the rule file is missing or holds no `title =`
# line, as gitleaks exits 1 when it
# cannot load its configuration, and otherwise exits the --exit-code value when
# standard input holds $LEAK_REFUSE and 0 when it does not. It writes a line of
# its own on stderr when it refuses, which no refusal of the lane's may repeat.
# $leak_refuse is what the harness puts in LEAK_REFUSE for the next run; empty,
# which is how every case but the leak-guard ones leaves it, passes everything.
mkdir -p "$work/bin"
cat > "$work/bin/leak-engine" <<'ENGINE'
#!/usr/bin/env bash
config='' code=1
while [ $# -gt 0 ]; do
  case $1 in
    --config) config=$2; shift 2 ;;
    --exit-code) code=$2; shift 2 ;;
    *) shift ;;
  esac
done
material=$(cat)
grep -q '^title = ' "$config" 2> /dev/null || exit 1
if [ -n "${LEAK_REFUSE:-}" ] && [[ $material == *"$LEAK_REFUSE"* ]]; then
  echo "the stand-in engine found something" >&2
  exit "$code"
fi
exit 0
ENGINE
chmod +x "$work/bin/leak-engine"
export RELEASE_PUSH_LEAK_ENGINE="$work/bin/leak-engine"
leak_refuse=''
# A private internal host the rule file refuses, invented and spelled in
# pieces so no line of this file carries it whole, as
# check-private-names.test.sh spells its own fixtures. The refusing cases plant
# it in what a write publishes.
leak_internal="internal"
leak_host="quartz-lantern.$leak_internal.marble-otter"
leak_rules_file="$script_dir/../private-names.toml"
leak_rules_into() {
  mkdir -p "$1/.github"
  cp "$leak_rules_file" "$1/.github/private-names.toml"
}

identity() {
  git -C "$1" config user.name "release test"
  git -C "$1" config user.email "release-test@example.com"
}

# seed_lock <file>: a bun.lock as `bun install` writes one, with a workspace
# entry for packages/other at 2.0.0 and packages/pkg at 1.0.0.
seed_lock() {
  cat > "$1" <<'LOCK'
{
  "lockfileVersion": 1,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "seed",
    },
    "packages/other": {
      "name": "other",
      "version": "2.0.0",
    },
    "packages/pkg": {
      "name": "pkg",
      "version": "1.0.0",
    },
  }
}
LOCK
}

setup() {
  local dir=$1
  mkdir -p "$dir/seed/packages/pkg"
  git init -q -b main "$dir/seed"
  identity "$dir/seed"
  printf '{\n  "name": "pkg",\n  "version": "1.0.0"\n}\n' > "$dir/seed/packages/pkg/package.json"
  seed_lock "$dir/seed/bun.lock"
  printf 'seed line\n' > "$dir/seed/README.md"
  git -C "$dir/seed" add -A
  git -C "$dir/seed" commit -q -m "seed"
  git clone -q --bare "$dir/seed" "$dir/origin.git"
  git clone -q "$dir/origin.git" "$dir/a"
  git clone -q "$dir/origin.git" "$dir/b"
  identity "$dir/a"
  identity "$dir/b"
}

change() {
  local clone=$1 path=$2 subject=$3
  mkdir -p "$(dirname "$clone/$path")"
  printf '%s\n' "$subject" >> "$clone/$path"
  git -C "$clone" add "$path"
  git -C "$clone" commit -q -m "$subject"
}

# Local Git transport does not parse the key. The hook checks the file's bytes and mode.
printf '%s\n' 'fixture deploy key line one' 'fixture deploy key line two' > "$work/deploy"

# The origin's pre-receive hook lists what lies under TMPDIR while the push runs. With
# PUSH_NEED_KEY, which deploy_run sets, it exits 1 when no owner-only key file is there, as GitHub
# refuses ssh -i on a missing key; a push to this local path reads no key otherwise. With
# PUSH_REJECT it refuses every push.
record_hook() {
  cat > "$1/hooks/pre-receive" <<'HOOK'
#!/usr/bin/env bash
find "$TMPDIR" -type f -printf '%m %f\n' | sort > "$PUSH_SEEN"
if [ -n "${PUSH_NEED_KEY:-}" ]; then
  grep -qx '600 key' "$PUSH_SEEN" || exit 1
  key=$(find "$TMPDIR" -type f -name key -print)
  test "$(cat "$key")" = "$DEPLOY_KEY" || exit 1
fi
[ -z "${PUSH_REJECT:-}" ]
HOOK
  chmod +x "$1/hooks/pre-receive"
}

deploy_run() {
  local clone=$1 dir vars=()
  dir=$(dirname "$clone")
  shift
  while [ "$1" != -- ]; do
    vars+=("$1")
    shift
  done
  shift
  rm -rf "$dir/tmp" && mkdir "$dir/tmp"
  : > "$dir/seen"
  set +e
  out=$(cd "$clone" && env TMPDIR="$dir/tmp" PUSH_SEEN="$dir/seen" PUSH_NEED_KEY=1 \
    GITHUB_REPOSITORY=example/repo DEPLOY_KEY="$(<"$work/deploy")" GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0="url.$dir/origin.git.insteadOf" GIT_CONFIG_VALUE_0="git@github.com:example/repo.git" \
    "${vars[@]}" "$release_push" "$@" 2>&1)
  rc=$?
  set -e
  seen=$(<"$dir/seen")
  left=$(find "$dir/tmp" -mindepth 1 | wc -l)
}

echo "Case 11: release creates a missing release, publishes a draft, and reuses a published one"
# The stub gh, first on PATH. It logs each call to $GH_TEST_DIR/calls as one
# line, each argument in brackets, so an argument the script splits or joins
# shows up as a different log line. The REST tag route (`gh api
# repos/example/repo/releases/tags/<tag> --jq .draft`) answers a published
# release ($GH_TEST_DRAFT, else false, what its --jq prints) and a 404
# otherwise, as GitHub serves a published release alone there; with --jq
# '.assets[].name' it prints the names in $GH_TEST_ASSETS, the assets the
# published release holds, one a line; where $GH_TEST_FAIL is read it fails as
# a 502. The GraphQL release lookup (`gh api graphql
# ... -f tag=<tag> --jq ...`) answers for $GH_TEST_RELEASE what its --jq prints:
# none (GitHub answers a release that does not exist with null), draft or
# published (true or false), or odd (a value the lookup never prints), and is
# refused as GitHub refuses a GraphQL call where $GH_TEST_GRAPHQL_SPENT is set;
# `gh release view --json body -q .body` prints $GH_TEST_DIR/body.md, the
# release's body as the case left it, for the release-section cases below, or,
# where the case wrote $GH_TEST_DIR/views, answers its n-th read with the n-th
# line of that file (the last line again once they run out): `404` refuses the
# read as gh refuses a release GitHub does not show, and any other line names
# the file under $GH_TEST_DIR that read prints; and
# `--json name,body` prints $GH_TEST_DIR/name.md and that same body, the draft
# the lane reads back before it publishes it. An upload, edit or create fails
# when $GH_TEST_FAIL names it, and an upload fails with GitHub's refusal of an
# asset name taken since gh read the release (422, already_exists) where it is
# upload-taken. An upload without --clobber of a file named as one of
# $GH_TEST_ASSETS fails with gh 2.98.0's own refusal, which gh makes from its
# read of the release before it uploads anything. The file an
# edit's --notes-file names is copied to $GH_TEST_DIR/edited.md, the body that
# edit would write. Any other call fails as unexpected, so a call the command
# should not make shows up as an error. gh-read.sh's own read of the rate_limit
# route, which it makes after a command whose answer it cannot read exits 1, is
# answered apart, as its --jq filter reads a document with both budgets whole,
# or the graphql budget spent where $GH_TEST_GRAPHQL_SPENT is set, and logged
# to $GH_TEST_DIR/rate-calls.
mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then
  printf '%s\n' "$*" >> "$GH_TEST_DIR/rate-calls"
  graphql=5000
  [ -z "${GH_TEST_GRAPHQL_SPENT:-}" ] || graphql=0
  jq -n --argjson graphql "$graphql" --argjson reset "$(($(date +%s) + 3600))" \
    '{resources: {core: {remaining: 5000, reset: $reset}, graphql: {remaining: $graphql, reset: $reset}}}' |
    jq -r "$4"
  exit 0
fi
{ printf '[%s]' "$@"; printf '\n'; } >> "$GH_TEST_DIR/calls"
case "$1 $2" in
  "api repos/example/repo/releases/tags/"*)
    if [ "${GH_TEST_FAIL:-}" = read ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    elif [ "$GH_TEST_RELEASE" != published ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    elif [[ " $* " == *" .assets[].name "* ]]; then
      [ -z "${GH_TEST_ASSETS:-}" ] || printf '%s\n' "$GH_TEST_ASSETS"
    else
      echo "${GH_TEST_DRAFT:-false}"
    fi ;;
  "api graphql")
    if [[ " $* " != *" -f tag="* ]]; then
      echo "a GraphQL call that is no release lookup: $*" >&2
      exit 3
    elif [ -n "${GH_TEST_GRAPHQL_SPENT:-}" ]; then
      echo '{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 1."}]}'
      echo "gh: API rate limit already exceeded for installation ID 1." >&2
      exit 1
    else
      case $GH_TEST_RELEASE in
        none) echo none ;;
        draft) echo true ;;
        published) echo false ;;
        odd) echo null ;;
        *) echo "unknown GH_TEST_RELEASE $GH_TEST_RELEASE" >&2; exit 3 ;;
      esac
    fi ;;
  "release view")
    if [[ " $* " == *" --json name,body "* ]]; then
      cat "$GH_TEST_DIR/name.md" "$GH_TEST_DIR/body.md"
    elif [[ " $* " == *" --json body -q .body "* ]]; then
      if [ -s "$GH_TEST_DIR/views" ]; then
        reads=$(grep -c '^\[release\]\[view\].*\[--json\]\[body\]' "$GH_TEST_DIR/calls")
        answers=$(wc -l < "$GH_TEST_DIR/views")
        answer=$(sed -n "$((reads < answers ? reads : answers))p" "$GH_TEST_DIR/views")
        if [ "$answer" = 404 ]; then
          echo "release not found" >&2
          exit 1
        fi
        cat "$GH_TEST_DIR/$answer"
      else
        cat "$GH_TEST_DIR/body.md"
      fi
    else
      echo "view without --json name,body or --json body: $*" >&2
      exit 3
    fi ;;
  "release upload" | "release edit" | "release create")
    if [ "$GH_TEST_FAIL" = "$2" ]; then
      echo "HTTP 502: the test failed this $2" >&2
      exit 1
    fi
    if [ "$GH_TEST_FAIL" = "$2-taken" ]; then
      echo "HTTP 422: Validation Failed (https://uploads.github.com/repos/example/repo/releases/1/assets)" >&2
      echo "ReleaseAsset.name already exists" >&2
      exit 1
    fi
    if [ "$2" = upload ] && [[ " $* " != *" --clobber "* ]]; then
      for arg in "${@:4}"; do
        [ "$arg" != --repo ] || break
        if grep -qxF -- "${arg##*/}" <<< "${GH_TEST_ASSETS:-}"; then
          echo "asset under the same name already exists: [${arg##*/}]" >&2
          exit 1
        fi
      done
    fi
    while [ $# -gt 1 ]; do
      [ "$1" != --notes-file ] || cp "$2" "$GH_TEST_DIR/edited.md"
      shift
    done ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$work/bin/gh"
argv() { printf '[%s]' "$@"; }
rest_view=$(argv api repos/example/repo/releases/tags/pkg-v1.0.1 --jq .draft)
# The assets these cases name, as the files they are: the leak guard lists an
# asset's members, and an asset it cannot list is a setup failure, not a pass.
# The draft the lane reads back before publishing is $work/name.md and
# $work/body.md, which the release-section cases below overwrite for their own.
mkdir -p "$work/asset-tree/dist"
printf 'built\n' > "$work/asset-tree/dist/index.js"
tar -czf "$work/a.tgz" -C "$work/asset-tree" dist
cp "$work/a.tgz" "$work/b.tgz"
printf 'Pkg v1.0.1\n' > "$work/name.md"
printf 'Pkg v1.0.1, built from the tag.\n' > "$work/body.md"
echo "Case 11, add-asset: one new asset on a published release, never over one it holds"
# The same stub gh. add_asset_run <state> <fail> <arg>... runs `release-push.sh add-asset <arg>...`
# with the published release holding the assets $held_assets names and answering $draft_field for
# draft, and keeps every call of every add-asset case in add_asset_calls, which no call may
# carry --clobber in.
add_asset_calls=''
add_asset_run() {
  local state=$1 fail=$2
  shift 2
  : > "$work/calls"
  : > "$work/rate-calls"
  set +e
  out=$(cd "$work" && GITHUB_REPOSITORY=example/repo GH_TEST_DIR="$work" GH_TEST_RELEASE="$state" \
    GH_TEST_FAIL="$fail" GH_TEST_ASSETS="${held_assets:-}" GH_TEST_DRAFT="${draft_field:-}" \
    LEAK_REFUSE="$leak_refuse" PATH="$work/bin:$PATH" "$release_push" add-asset "$@" 2>&1)
  rc=$?
  set -e
  calls=$(<"$work/calls")
  add_asset_calls+=$calls$'\n'
}
printf '{"publish": {"allow": [], "deny": []}}\n' > "$work/grant.json"
names_view=$(argv api repos/example/repo/releases/tags/pkg-v1.0.1 --jq '.assets[].name')
grant_upload=$(argv release upload pkg-v1.0.1 grant.json --repo example/repo)
held_assets=$'SHA256SUMS\nlegion-envoy-amd64.tar.gz'
add_asset_run published "" pkg-v1.0.1 grant.json
check "published, lacking the name: exits 0" "$(is "$rc" 0)"
check "published, lacking the name: reads the release through the tag route, then uploads without --clobber, and nothing else" \
  "$(is "$calls" "$rest_view"$'\n'"$grant_upload")"
check "published, lacking the name: says it put the asset there" "$(contains "$out" '^Put grant\.json on the published release pkg-v1\.0\.1$')"
add_asset_run draft "" pkg-v1.0.1 grant.json
check "a draft (the tag route's 404): exits 1, after the read alone, uploading and publishing nothing" "$(is "$rc|$calls" "1|$rest_view")"
check "a draft: the error says it is no published release" \
  "$(contains "$out" '^::error::release-push\.sh add-asset: pkg-v1\.0\.1 is no published release, so nothing was put on it$')"
add_asset_run none "" pkg-v1.0.1 grant.json
check "no release (the tag route's 404): exits 1, after the read alone, creating nothing" "$(is "$rc|$calls" "1|$rest_view")"
check "no release: the error says it is no published release" \
  "$(contains "$out" '^::error::release-push\.sh add-asset: pkg-v1\.0\.1 is no published release, so nothing was put on it$')"
add_asset_run published read pkg-v1.0.1 grant.json
check "a read that fails as a 502: exits 1, after the read alone" "$(is "$rc|$calls" "1|$rest_view")"
check "a read that fails as a 502: gh's words, then a failed lookup, not a missing release" \
  "$(is "$(contains "$out" '^gh: Server Error (HTTP 502)$')|$(contains "$out" "^::error::release-push\.sh add-asset: GitHub's release lookup for pkg-v1\.0\.1 failed, as gh says above, so nothing was put on it$")|$(contains "$out" 'is no published release')" 'true|true|false')"
draft_field=true
add_asset_run published "" pkg-v1.0.1 grant.json
draft_field=''
check "a tag route that answers draft true: exits 1, after the read alone, naming the answer" \
  "$(is "$rc|$calls|$(contains "$out" "^::error::release-push\.sh add-asset: GitHub's release lookup for pkg-v1\.0\.1 answered true for draft, not false, so nothing was put on it$")" "1|$rest_view|true")"
held_assets=$'SHA256SUMS\ngrant.json'
add_asset_run published "" pkg-v1.0.1 grant.json
check "an asset of that name, which gh's own read finds: exits 3, the upload refused and the release read again" \
  "$(is "$rc|$calls" "3|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view")"
check "an asset of that name: says it was not replaced, for the caller to compare" \
  "$(contains "$out" '^release-push\.sh add-asset: pkg-v1\.0\.1 holds an asset named grant\.json already, and it was not replaced; compare it with grant\.json$')"
add_asset_run published upload-taken pkg-v1.0.1 grant.json
check "an asset that took the name after gh's read, refused by GitHub (already_exists): exits 3, the release read again" \
  "$(is "$rc|$calls" "3|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view")"
held_assets=SHA256SUMS
add_asset_run published upload pkg-v1.0.1 grant.json
check "an upload that fails otherwise (502), the name still free: exits 1, naming the failed upload" \
  "$(is "$rc|$calls|$(contains "$out" '^::error::release-push\.sh add-asset: uploading grant\.json to the published release pkg-v1\.0\.1 failed, as gh says above$')" "1|$rest_view"$'\n'"$grant_upload"$'\n'"$names_view|true")"
check "an upload that fails otherwise: gh's own error is shown" "$(contains "$out" '^HTTP 502: the test failed this upload$')"
held_assets=''
add_asset_run published "" pkg-v1.0.1
check "no asset: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
add_asset_run published "" pkg-v1.0.1 grant.json other.json
check "two assets: exits 2, calling no gh" "$(is "$rc|$calls" "2|")"
check "no add-asset case above passed --clobber to gh, and they did upload" \
  "$(is "$(contains "$add_asset_calls" '\[--clobber\]')|$(contains "$add_asset_calls" '^\[release\]\[upload\]')" 'false|true')"

echo "Case 11c: aws-provider-decision decides from the AWS provider's own release: build, nothing, refuse or finish"
# A bare origin and two clones, as the tag cases have them. The provider's tag is pushed from clone
# b, so clone a, which the command runs in, meets it only through the fetch the command makes. The
# stub gh, first on PATH in a directory of its own, logs each call to $APD_DIR/calls. The REST tag
# route answers GitHub's 404, as it does for a draft and for no release alike, unless
# $APD_DIR/release exists: that directory is then the published release, and the route applies
# the call's --jq to {draft: false, assets: [each file there]}. `gh release download` copies each
# --pattern file of it into --dir, and `gh release upload` copies each asset into it, refusing a
# name it holds without --clobber as gh 2.98.0 does. $APD_FAIL=read fails the lookup as a 502.
# gh-read.sh's read of the rate_limit route is answered with both budgets whole.
apd="$work/apd"
mkdir -p "$apd/bin"
cat > "$apd/bin/gh" <<'GH'
#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then
  jq -n --argjson reset "$(($(date +%s) + 3600))" \
    '{resources: {core: {remaining: 5000, reset: $reset}, graphql: {remaining: 5000, reset: $reset}}}' | jq -r "$4"
  exit 0
fi
{ printf '[%s]' "$@"; printf '\n'; } >> "$APD_DIR/calls"
release=$APD_DIR/release
case "$1 $2" in
  "api repos/example/repo/releases/tags/"*)
    if [ "${APD_FAIL:-}" = read ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    elif [ ! -d "$release" ]; then
      echo "gh: Not Found (HTTP 404)" >&2
      exit 1
    fi
    [ "$3" = --jq ] || { echo "a lookup without --jq: $*" >&2; exit 3; }
    (cd "$release" && ls -A) | jq -R . | jq -s '{draft: false, assets: map({name: .})}' | jq -r "$4" ;;
  "release download")
    dir='' patterns=()
    shift 3
    while [ $# -gt 0 ]; do
      case $1 in
        --dir) dir=$2; shift 2 ;;
        --pattern) patterns+=("$2"); shift 2 ;;
        --repo) shift 2 ;;
        *) echo "unexpected download argument: $1" >&2; exit 3 ;;
      esac
    done
    mkdir -p "$dir"
    for pattern in "${patterns[@]}"; do cp "$release/$pattern" "$dir/"; done ;;
  "release upload")
    assets=() clobber=false
    shift 3
    while [ $# -gt 0 ]; do
      case $1 in
        --repo) shift 2 ;;
        --clobber) clobber=true; shift ;;
        *) assets+=("$1"); shift ;;
      esac
    done
    for asset in "${assets[@]}"; do
      if [ -e "$release/${asset##*/}" ] && ! "$clobber"; then
        echo "asset under the same name already exists: [${asset##*/}]" >&2
        exit 1
      fi
    done
    for asset in "${assets[@]}"; do cp "$asset" "$release/"; done ;;
  *) echo "unexpected gh call: $*" >&2; exit 3 ;;
esac
GH
chmod +x "$apd/bin/gh"
apd_version=7.50.0-infra8591.1
apd_tag=envoy-infra-aws-v$apd_version
apd_record=pulumi-resource-aws-v$apd_version-build.json
apd_files=("pulumi-resource-aws-v$apd_version-source.tar.gz")
for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  apd_files+=("pulumi-resource-aws-v$apd_version-$target.tar.gz")
done
apd_identity=$(printf '1%.0s' $(seq 64))
apd_other=$(printf '2%.0s' $(seq 64))
# apd_release <identity>: the complete published release of $apd_tag: each file, the build record
# holding <identity>, and SHA256SUMS over them, as aws-provider-publish writes it.
apd_release() {
  rm -rf "$apd/release"
  mkdir -p "$apd/release"
  for name in "${apd_files[@]}"; do
    printf 'bytes of %s\n' "$name" > "$apd/release/$name"
  done
  jq -n --arg identity "$1" '{version: "7.50.0-infra8591.1", identity: $identity}' > "$apd/release/$apd_record"
  (cd "$apd/release" && sha256sum -- "${apd_files[@]}" "$apd_record" > SHA256SUMS)
}
# apd_run <sha> [<argument>...]: the command from clone a with $GITHUB_SHA <sha>, over the tag, this
# checkout's identity, the record and the files where no argument is given; sets out, rc, err and
# calls.
apd_run() {
  local sha=$1
  shift
  [ $# -gt 0 ] || set -- "$apd_tag" "$apd_identity" "$apd_record" "${apd_files[@]}"
  : > "$apd/calls"
  set +e
  out=$(cd "$apd/repo/a" && env GITHUB_SHA="$sha" GITHUB_REPOSITORY=example/repo APD_DIR="$apd" \
    APD_FAIL="${apd_fail:-}" PATH="$apd/bin:$PATH" "$release_push" aws-provider-decision "$@" 2>"$apd/err")
  rc=$?
  set -e
  err=$(<"$apd/err")
  calls=$(<"$apd/calls")
}
apd_lookup=$(argv api "repos/example/repo/releases/tags/$apd_tag" --jq '.draft, .assets[].name')
# The lookup, then one download of the record and SHA256SUMS alone, into a directory of the
# command's own.
apd_read_record() {
  local first=${calls%%$'\n'*} second=${calls#*$'\n'}
  [ "$first" = "$apd_lookup" ] && [[ $second != *$'\n'* ]] &&
    [[ $second == "[release][download][$apd_tag][--repo][example/repo][--dir]["*"][--pattern][$apd_record][--pattern][SHA256SUMS]" ]] &&
    echo true || echo false
}
setup "$apd/repo"
x=$(git -C "$apd/repo/a" rev-parse HEAD)

apd_run "$x"
check "no tag: action=build, with no call to GitHub" "$(is "$rc|$out|$calls" "0|action=build|")"

git -C "$apd/repo/b" tag "$apd_tag"
git -C "$apd/repo/b" push -q origin "$apd_tag"
change "$apd/repo/a" README.md "fix: a later commit"
y=$(git -C "$apd/repo/a" rev-parse HEAD)
apd_run "$x"
check "a tag on this commit with no published release: action=finish, after the lookup alone" \
  "$(is "$rc|$out|$calls" "0|action=finish|$apd_lookup")"
check "a tag another clone pushed: the command fetched it" \
  "$(is "$(git -C "$apd/repo/a" rev-list -n 1 "$apd_tag")" "$x")"
apd_run "$y"
check "a tag on another commit with no published release: refused, naming both commits, with no action" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: tag ${apd_tag//./\\.} names $x, not $y, the commit this run builds, and has no published release: only a run at $x finishes it, so nothing was built$")" "1||true")"

apd_release "$apd_identity"
apd_run "$y"
check "a complete release recording this checkout's identity: action=none" "$(is "$rc|$out" "0|action=none")"
check "a complete release recording this checkout's identity: reads the release, then its record and SHA256SUMS alone" \
  "$(apd_read_record)"
apd_run "$x"
check "a complete release recording this checkout's identity, from the tag's own commit: action=none" \
  "$(is "$rc|$out" "0|action=none")"
apd_run "$y" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a complete release recording another identity: refused before any build, naming both identities" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: the release ${apd_tag//./\\.} records the source identity $apd_identity, and this checkout's is $apd_other: the build inputs changed under a version a release holds, so give pins\.json a new version; nothing was built$")" "1||true")"
check "a complete release recording another identity: read no more than the record and SHA256SUMS" "$(apd_read_record)"

rm "$apd/release/pulumi-resource-aws-v$apd_version-darwin-arm64.tar.gz"
apd_run "$x"
check "a published release short of an archive, from the tag's commit: action=finish, naming what it lacks" \
  "$(is "$rc|$out|$(contains "$err" "^The published release ${apd_tag//./\\.} lacks pulumi-resource-aws-v${apd_version//./\\.}-darwin-arm64\.tar\.gz: this run builds it at its tag's commit and uploads those files alone$")" "0|action=finish|true")"
check "a published release short of an archive: read no more than the record and SHA256SUMS" "$(apd_read_record)"
apd_run "$y"
check "a published release short of an archive, from another commit: refused, naming both commits and what it lacks" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh aws-provider-decision: tag ${apd_tag//./\\.} names $x, not $y, the commit this run builds, and its published release lacks pulumi-resource-aws-v${apd_version//./\\.}-darwin-arm64\.tar\.gz: only a run at $x finishes it, so nothing was built$")" "1||true")"
apd_run "$x" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a published release short of an archive whose record holds another identity: refused, even from the tag's commit" \
  "$(is "$rc|$out|$(contains "$err" "records the source identity $apd_identity, and this checkout's is $apd_other")" "1||true")"
apd_release "$apd_identity"
rm "$apd/release/SHA256SUMS"
apd_run "$x"
check "a published release without SHA256SUMS, from the tag's commit: action=finish, naming SHA256SUMS" \
  "$(is "$rc|$out|$(contains "$err" "lacks SHA256SUMS: this run builds it")" "0|action=finish|true")"
apd_run "$y"
check "a published release without SHA256SUMS, from another commit: refused naming both commits" \
  "$(is "$rc|$out|$(contains "$err" "names $x, not $y, the commit this run builds, and its published release lacks SHA256SUMS")" "1||true")"
apd_release "$apd_identity"
rm "$apd/release/$apd_record"
apd_run "$x"
check "a published release without its record, from the tag's commit: action=finish, downloading SHA256SUMS alone" \
  "$(is "$rc|$out|$([[ ${calls#*$'\n'} == "[release][download][$apd_tag][--repo][example/repo][--dir]["*"][--pattern][SHA256SUMS]" ]] && echo true || echo false)" "0|action=finish|true")"
apd_release "$apd_identity"
jq -n --arg identity "$apd_other" '{identity: $identity}' > "$apd/release/$apd_record"
apd_run "$y" "$apd_tag" "$apd_other" "$apd_record" "${apd_files[@]}"
check "a record that is not the one SHA256SUMS lists: refused, even where it holds this checkout's identity" \
  "$(is "$rc|$out|$(contains "$err" "$apd_record of the release ${apd_tag//./\\.} is not the file its SHA256SUMS lists$")" "1||true")"
apd_release "$apd_identity"
grep -v -- "-linux-arm64.tar.gz$" "$apd/release/SHA256SUMS" > "$apd/sums" && mv "$apd/sums" "$apd/release/SHA256SUMS"
rm "$apd/release/pulumi-resource-aws-v$apd_version-linux-arm64.tar.gz"
apd_run "$x"
check "a published SHA256SUMS that does not list an archive the release lacks: refused before any build, from the tag's commit too" \
  "$(is "$rc|$out|$(contains "$err" "lists pulumi-resource-aws-v${apd_version//./\\.}-linux-arm64\.tar\.gz 0 times, not once, and a published checksum file is never changed")" "1||true")"
apd_release "$apd_identity"
printf '{}\n' > "$apd/release/$apd_record"
(cd "$apd/release" && sha256sum -- "${apd_files[@]}" "$apd_record" > SHA256SUMS)
apd_run "$y"
check "a record with no identity: refused" \
  "$(is "$rc|$out|$(contains "$err" "$apd_record of the release ${apd_tag//./\\.} records no source identity$")" "1||true")"
apd_release "$apd_identity"
apd_fail='read' apd_run "$y"
check "a lookup GitHub fails other than with its 404: refused, showing gh's words" \
  "$(is "$rc|$out|$(contains "$err" "GitHub's release lookup for ${apd_tag//./\\.} failed, as gh says above, so nothing was decided$")|$(contains "$err" 'HTTP 502')" "1||true|true")"

provider_malformed=(
  "no build number=7.50.0"
  "no N=7.50.0-infra8591"
  "an N of 0=7.50.0-infra8591.0"
  "an N with a leading zero=7.50.0-infra8591.01"
  "a base with a leading zero=07.50.0-infra8591.1"
  "a base of two fields=7.50-infra8591.1"
  "another issue's base=7.50.0-infra8592.1"
  "an extra suffix=7.50.0-infra8591.1-rc.1"
  "an extra field=7.50.0-infra8591.1.2"
)
for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  apd_run "$y" "envoy-infra-aws-v$v" "$apd_identity" "$apd_record" "${apd_files[@]}"
  check "a provider tag of $what: refused before git or GitHub is read" \
    "$(is "$rc|$out|$calls|$(contains "$err" "the tag envoy-infra-aws-v${v//./\\.} is not envoy-infra-aws-vX\.Y\.Z-infra8591\.N; refusing it$")" "1|||true")"
done
apd_run "$y" "envoy-infra-v$apd_version" "$apd_identity" "$apd_record" "${apd_files[@]}"
check "a tag of another prefix: refused" "$(is "$rc|$out|$calls" "1||")"
for bad in "${apd_identity:1}" "${apd_identity}1" "${apd_identity:1}g" "$(printf 'A%.0s' $(seq 64))" ''; do
  printf -v shown '%q' "$bad"
  apd_run "$y" "$apd_tag" "$bad" "$apd_record" "${apd_files[@]}"
  check "an identity that is not 64 lower-case hex ($shown): refused" \
    "$(is "$rc|$out|$calls|$(contains "$err" 'is not 64 lower-case hex; refusing it$')" "1|||true")"
done
apd_run "$y" "$apd_tag" "$apd_identity" "$apd_record" '*.tar.gz'
check "a file name gh would read as more than one file: refused" \
  "$(is "$rc|$out|$calls|$(contains "$err" "is not a file name of letters, digits")" "1|||true")"
apd_run not-a-sha
check "a \$GITHUB_SHA that is not 40 lower-case hex: refused" \
  "$(is "$rc|$out|$(contains "$err" 'GITHUB_SHA names the commit this run releases')" "1||true")"
apd_run "$y" "$apd_tag" "$apd_identity" "$apd_record"
check "no file: refused naming what is needed" \
  "$(is "$rc|$out|$(contains "$err" 'a tag, a source identity, a record and at least one file are needed')" "1||true")"

echo "Case: push-pin pushes release-pin, which moves the two-build tests' previous release to the tag's commit"
pp="$work/pp"
mkdir -p "$pp/tmp" "$pp/a/packages/envoy/scripts"
git init -q --bare "$pp/origin.git"
git init -q -b main "$pp/a"
# Not identity's "release test": a user named like the branch reads as a person's branch to a
# git wrapper that guards branch names.
git -C "$pp/a" config user.name "pin fixture"
git -C "$pp/a" config user.email "pin-fixture@example.com"
git -C "$pp/a" commit -q --allow-empty -m "before the release"
old_pin=4e54d8a5079f3d14d0cf0dcbce176686c1516e2f
printf '# the pins\nPREVIOUS_RELEASE_COMMIT=%s\nBASE_COMMIT=edb69e0d7588ec037847182e74a04a343a0664c9\n' "$old_pin" \
  > "$pp/a/packages/envoy/scripts/dispatch-build-pins.txt"
git -C "$pp/a" add -A
git -C "$pp/a" commit -q -m "the release"
release=$(git -C "$pp/a" rev-parse HEAD)
git -C "$pp/a" remote add origin "$pp/origin.git"
git -C "$pp/a" push -q origin "$release:refs/tags/legion-envoy-v9.9.9"
git -C "$pp/origin.git" update-ref refs/tags/unrelated-release "$release"
record_hook "$pp/origin.git"
mkdir "$pp/bin"
cat > "$pp/bin/git" <<'GIT'
#!/usr/bin/env bash
find "$TMPDIR" -type f -name key -print >> "$PIN_GIT_KEYS"
case $1 in
  ls-remote)
    for arg in "$@"; do
      if [[ $arg == origin && $* == *refs/tags/* ]]; then
        printf 'lookup\n' >> "$PIN_LOOKUPS"
        case ${PIN_LOOKUP_MODE:-} in
          fail)
            printf '%s\trefs/tags/%s\nlookup-output-marker\n' "$GITHUB_SHA" "$PIN_TAG"
            printf 'lookup-error-marker\n' >&2
            exit 7 ;;
          peeled-only)
            printf '%s\trefs/tags/%s^{}\n' "$GITHUB_SHA" "$PIN_TAG"
            exit 0 ;;
          empty)
            exit 0 ;;
        esac
      fi
    done
    ;;
  fetch)
    for arg in "$@"; do
      if [ "$arg" = origin ]; then
        find "$TMPDIR" -type f -name key -print >> "$PIN_FETCH_KEYS"
        [[ $* == *:refs/tags/* ]] || continue
        printf 'fetch\n' >> "$PIN_FETCHES"
        if [ -n "${PIN_FETCH_FAIL:-}" ]; then
          printf 'fetch-output-marker\n'
          printf 'fetch-error-marker\n' >&2
          exit 7
        fi
      fi
    done
    ;;
  cat-file)
    if [ "${3:-}" = "${PIN_SOURCE_READ:-}:packages/envoy/scripts/dispatch-build-pins.txt" ]; then
      case ${PIN_SOURCE_MODE:-} in
        fail)
          printf 'source-output-marker\n'
          printf 'source-error-marker\n' >&2
          exit 7 ;;
        malformed)
          printf 'PREVIOUS_RELEASE_COMMIT=%s\nPREVIOUS_RELEASE_COMMIT=%s\n' "$GITHUB_SHA" "$GITHUB_SHA"
          exit 0 ;;
      esac
    fi
    ;;
esac
exec "$PIN_REAL_GIT" "$@"
GIT
cat > "$pp/bin/rm" <<'RM'
#!/usr/bin/env bash
git --version > /dev/null
exec "$PIN_REAL_RM" "$@"
RM
cat > "$pp/bin/leak-engine" <<'ENGINE'
#!/usr/bin/env bash
git --version > /dev/null
if [ -s "$PIN_GIT_KEYS" ]; then
  printf 'key\n' >> "$PIN_GUARD_CALLS"
else
  printf 'guard\n' >> "$PIN_GUARD_CALLS"
fi
exec "$PIN_REAL_LEAK_ENGINE" "$@"
ENGINE
chmod +x "$pp/bin/git" "$pp/bin/rm" "$pp/bin/leak-engine"
pin_real_git=$(command -v git)
pin_real_rm=$(command -v rm)
push_pin() {
  local tag=$1
  shift
  : > "$pp/fetch-keys"
  : > "$pp/fetches"
  : > "$pp/lookups"
  : > "$pp/git-keys"
  : > "$pp/guard-calls"
  deploy_run "${pin_clone:-$pp/a}" GITHUB_SHA="$release" PATH="$pp/bin:$PATH" PIN_REAL_GIT="$pin_real_git" PIN_REAL_RM="$pin_real_rm" \
    PIN_TAG="$tag" PIN_LOOKUPS="$pp/lookups" PIN_LOOKUP_MODE= PIN_FETCH_FAIL= \
    PIN_FETCH_KEYS="$pp/fetch-keys" PIN_FETCHES="$pp/fetches" PIN_GIT_KEYS="$pp/git-keys" PIN_SOURCE_READ= PIN_SOURCE_MODE= \
    RELEASE_PUSH_LEAK_ENGINE="$pp/bin/leak-engine" PIN_REAL_LEAK_ENGINE="$work/bin/leak-engine" \
    PIN_GUARD_CALLS="$pp/guard-calls" "$@" -- push-pin "$tag"
  fetch_keys=$(<"$pp/fetch-keys")
  fetches=$(<"$pp/fetches")
  lookups=$(<"$pp/lookups")
  git_keys=$(<"$pp/git-keys")
  guard_calls=$(<"$pp/guard-calls")
}
# The origin's hook refuses a push under deploy_run's PUSH_NEED_KEY with no key file in TMPDIR,
# and takes one with the key there.
hook_push() {
  rm -rf "$pp/hook-tmp" && mkdir "$pp/hook-tmp"
  [ "$1" = keyless ] || (umask 077 && : > "$pp/hook-tmp/key")
  set +e
  TMPDIR="$pp/hook-tmp" PUSH_SEEN="$pp/hook-seen" PUSH_NEED_KEY=1 \
    git -C "$pp/a" push -q "$pp/origin.git" "$release:refs/heads/hook-probe" 2> /dev/null
  rc=$?
  set -e
  probe=$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/hook-probe || echo none)
  git -C "$pp/origin.git" update-ref -d refs/heads/hook-probe 2> /dev/null || true
}
hook_push keyless
check "the origin's hook: a push with no key file is refused" \
  "$([ "$rc" != 0 ] && is "$probe" none || echo false)"
hook_push key
check "the origin's hook: the same push with the key file is taken" "$(is "$rc|$probe" "0|$release")"
check "the remote release tag is absent locally before push-pin" \
  "$(! git -C "$pp/a" show-ref --verify --quiet refs/tags/legion-envoy-v9.9.9 && echo true || echo false)"
push_pin legion-envoy-v9.9.9
pinned=$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin) || pinned=
[ "$rc" = 0 ] || printf '%s\n' "$out" | sed 's/^/    push-pin: /'
check "pushes: exits 0, and origin holds release-pin" "$([ "$rc" = 0 ] && [ -n "$pinned" ] && echo true || echo false)"
check "pushes: acquires only the requested release tag and leaves the remote tags unchanged" \
  "$(is "$(git -C "$pp/a" tag --list)|$(git -C "$pp/origin.git" for-each-ref --format='%(objectname) %(refname)' refs/tags/)|$fetch_keys" "legion-envoy-v9.9.9|$release refs/tags/legion-envoy-v9.9.9"$'\n'"$release refs/tags/unrelated-release|")"
check "pushes: the branch's commit is on the release commit" \
  "$(is "$(git -C "$pp/origin.git" rev-parse "$pinned^")" "$release")"
check "pushes: it changes the PREVIOUS_RELEASE_COMMIT line alone, to the release commit" \
  "$(is "$(git -C "$pp/origin.git" diff "$release" "$pinned" | grep -E '^[-+][^-+]')" "-PREVIOUS_RELEASE_COMMIT=$old_pin"$'\n'"+PREVIOUS_RELEASE_COMMIT=$release")"
check "pushes: github-actions[bot] wrote it, and its message names the release" \
  "$(is "$(git -C "$pp/origin.git" log -1 --format='%an|%s' "$pinned")" "github-actions[bot]|ci(dispatch): the two-build tests' previous release is legion-envoy-v9.9.9")"
check "pushes: the clone's HEAD, index and work tree are as they were" \
  "$(is "$(git -C "$pp/a" rev-parse HEAD)|$(git -C "$pp/a" status --porcelain)" "$release|")"
check "pushes: the key and the pinned host keys were owner-only while the push ran" \
  "$(contains "$seen" '^600 key$')"
check "pushes: the Git observer sees the key after the guard permits the push" \
  "$(contains "$git_keys" '/key$')"
check "pushes: no Git call during initial construction or the guard sees the key" \
  "$([ -n "$guard_calls" ] && [[ $guard_calls != *key* ]] && echo true || echo false)"
check "pushes: nothing is left in TMPDIR, so the key is gone" "$(is "$left" 0)"
push_pin legion-envoy-v9.9.9 PIN_LOOKUP_MODE=fail PIN_FETCH_FAIL=1
check "an existing local tag needs no origin lookup or fetch and produces the same pin commit" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$lookups|$fetches" "0|$pinned||")"
pin_head=$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)
# pin-commit prints the commit push-pin writes for a release, with no key and no GITHUB_SHA, so a
# reader can compare the branch's head with it.
pin_commit() {
  rm -rf "$pp/tmp" && mkdir "$pp/tmp"
  set +e
  out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA TMPDIR="$pp/tmp" "$release_push" pin-commit "$@" 2>&1)
  rc=$?
  set -e
  left=$(find "$pp/tmp" -mindepth 1 | wc -l)
}
pin_commit legion-envoy-v9.9.9
check "pin-commit: exits 0 printing the commit push-pin pushed for the release, leaving nothing in TMPDIR" \
  "$(is "$rc|$out|$left" "0|$pinned|0")"
pin_commit legion-envoy-v0.0.0
check "pin-commit: a tag the clone lacks: exits non-zero with an ::error:: naming it" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: this clone has no tag legion-envoy-v0.0.0' || echo false)"
pin_commit legion-envoy-v9.9.9 extra
check "pin-commit: a second argument: exits non-zero with its usage" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: usage: release-push.sh pin-commit <tag>$' || echo false)"
push_pin legion-envoy-vmissing-tag-marker
check "an unpublished tag refuses without printing the tag, writing a key or changing the pin" \
  "$([ "$rc" != 0 ] && [[ $out != *missing-tag-marker* ]] && is "$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$fetches|$git_keys" "|0|$pin_head||" || echo false)"
refs_before=$(git -C "$pp/a" for-each-ref --format='%(objectname) %(refname)')
for tag in 'legion-envoy-vinvalid-ref-marker:refs/heads/unexpected' 'legion-envoy-v*'; do
  push_pin "$tag"
  check "invalid ref $tag: refuses before transport, without disclosing it, writing a key or changing refs" \
    "$([ "$rc" != 0 ] && [[ $out != *"$tag"* && $out != *invalid-ref-marker* ]] && is "$seen|$left|$lookups|$fetches|$git_keys|$(git -C "$pp/a" for-each-ref --format='%(objectname) %(refname)')|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "|0||||$refs_before|$pin_head" || echo false)"
done
git -C "$pp/a" commit -q --allow-empty -m "after the release"
after=$(git -C "$pp/a" rev-parse HEAD)
git -C "$pp/a" tag legion-envoy-v9.9.10
push_pin legion-envoy-v9.9.10
check "an existing local tag on another source refuses before key creation and leaves the pin unchanged" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: the tag legion-envoy-v9.9.10 names ')|$seen|$left|$lookups|$fetches|$git_keys|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true||0||||$pin_head" || echo false)"
TMPDIR="$pp/tmp" PUSH_SEEN="$pp/seed-seen" git -C "$pp/a" push -q origin "$after:refs/tags/legion-envoy-v9.9.18"
push_pin legion-envoy-v9.9.18
check "a fetched lightweight tag on another source refuses without a key, pin change or remote tag change" \
  "$([ "$rc" != 0 ] && is "$seen|$left|$git_keys|$(git -C "$pp/a" show-ref --verify --hash refs/tags/legion-envoy-v9.9.18)|$(git -C "$pp/origin.git" show-ref --verify --hash refs/tags/legion-envoy-v9.9.18)|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "|0||$after|$after|$pin_head" || echo false)"
git -C "$pp/origin.git" update-ref refs/heads/refs/tags/legion-envoy-v9.9.20 "$release"
git -C "$pp/origin.git" -c user.name="pin fixture" -c user.email="pin-fixture@example.com" \
  tag -a decoy/refs/tags/legion-envoy-v9.9.20 "$release" -m "suffix decoy"
decoy_refs=$(git -C "$pp/origin.git" for-each-ref --format='%(objectname) %(refname)')
push_pin legion-envoy-v9.9.20
check "same-source suffix branch and annotated decoy cannot replace an absent exact tag" \
  "$([ "$rc" != 0 ] && [ "$seen|$left|$fetches|$git_keys|$(git -C "$pp/origin.git" for-each-ref --format='%(objectname) %(refname)')" = "|0|||$decoy_refs" ] && ! git -C "$pp/a" show-ref --verify --quiet refs/tags/legion-envoy-v9.9.20 && echo true || echo false)"
push_pin legion-envoy-v9.9.24 PIN_LOOKUP_MODE=peeled-only
check "a peeled row without the direct tag row refuses without fetching, writing a key or changing the pin" \
  "$([ "$rc" != 0 ] && [ "$seen|$left|$fetches|$git_keys|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" = "|0|||$pin_head" ] && ! git -C "$pp/a" show-ref --verify --quiet refs/tags/legion-envoy-v9.9.24 && echo true || echo false)"
git -C "$pp/origin.git" -c user.name="pin fixture" -c user.email="pin-fixture@example.com" \
  tag -a legion-envoy-v9.9.21 "$release" -m "annotated release"
annotated_pin_tag=$(git -C "$pp/origin.git" show-ref --verify --hash refs/tags/legion-envoy-v9.9.21)
git -C "$pp/origin.git" update-ref refs/heads/refs/tags/legion-envoy-v9.9.21 "$after"
git -C "$pp/origin.git" -c user.name="pin fixture" -c user.email="pin-fixture@example.com" \
  tag -a decoy/refs/tags/legion-envoy-v9.9.21 "$after" -m "wrong-source suffix decoy"
push_pin legion-envoy-v9.9.21
check "an exact annotated tag beside wrong-source decoys pins its commit and preserves both tag objects" \
  "$(is "$rc|$(git -C "$pp/a" show-ref --verify --hash refs/tags/legion-envoy-v9.9.21)|$(git -C "$pp/origin.git" show-ref --verify --hash refs/tags/legion-envoy-v9.9.21)|$(git -C "$pp/origin.git" log -1 --format='%P|%s' refs/heads/release-pin)|$fetch_keys" "0|$annotated_pin_tag|$annotated_pin_tag|$release|ci(dispatch): the two-build tests' previous release is legion-envoy-v9.9.21|")"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
git -C "$pp/origin.git" -c user.name="pin fixture" -c user.email="pin-fixture@example.com" \
  tag -a legion-envoy-v9.9.25 "$after" -m "wrong-source annotated release"
wrong_annotated=$(git -C "$pp/origin.git" show-ref --verify --hash refs/tags/legion-envoy-v9.9.25)
push_pin legion-envoy-v9.9.25
check "a fetched annotated tag on another source refuses without a key, pin change or tag object change" \
  "$([ "$rc" != 0 ] && is "$seen|$left|$git_keys|$(git -C "$pp/a" show-ref --verify --hash refs/tags/legion-envoy-v9.9.25)|$(git -C "$pp/origin.git" show-ref --verify --hash refs/tags/legion-envoy-v9.9.25)|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "|0||$wrong_annotated|$wrong_annotated|$pin_head" || echo false)"
for failure in lookup fetch; do
  if [ "$failure" = lookup ]; then
    tag=legion-envoy-v9.9.23
    transport_failure=(PIN_LOOKUP_MODE=fail)
    expected_fetches=''
  else
    tag=legion-envoy-v9.9.22
    transport_failure=(PIN_FETCH_FAIL=1)
    expected_fetches=fetch
  fi
  git -C "$pp/origin.git" update-ref "refs/tags/$tag" "$release"
  push_pin "$tag" "${transport_failure[@]}"
  check "a failed $failure refuses without diagnostic bytes, a key, a local tag or a changed pin" \
    "$([ "$rc" != 0 ] && [[ $out != *"$failure-output-marker"* && $out != *"$failure-error-marker"* ]] && [ "$lookups|$fetches|$seen|$left|$git_keys|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$(git -C "$pp/origin.git" show-ref --verify --hash "refs/tags/$tag")" = "lookup|$expected_fetches||0||$pin_head|$release" ] && ! git -C "$pp/a" show-ref --verify --quiet "refs/tags/$tag" && echo true || echo false)"
done
printf 'PREVIOUS_RELEASE_COMMIT=%s\n' "$old_pin" >> "$pp/a/packages/envoy/scripts/dispatch-build-pins.txt"
git -C "$pp/a" commit -q -am "two pins"
twice=$(git -C "$pp/a" rev-parse HEAD)
git -C "$pp/a" tag legion-envoy-v9.9.11
push_pin legion-envoy-v9.9.11 GITHUB_SHA="$twice"
check "duplicate pins refuse before key creation and leave the pin unchanged" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: .*gives PREVIOUS_RELEASE_COMMIT no single commit')|$git_keys|$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true|||0|$pin_head" || echo false)"
pin_commit legion-envoy-v9.9.11
check "pin-commit, a pins file giving PREVIOUS_RELEASE_COMMIT twice: exits non-zero with an ::error::" \
  "$([ "$rc" != 0 ] && contains "$out" '^::error::release-push.sh pin-commit: .*gives PREVIOUS_RELEASE_COMMIT no single commit' || echo false)"
push_pin legion-envoy-v9.9.9 DEPLOY_KEY=
check "no DEPLOY_KEY: exits non-zero, with an ::error:: naming the command and the variable, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: DEPLOY_KEY')|$seen" 'true|' || echo false)"
# A refusal reaches the push only where the branch holds another commit: git sends nothing for a
# branch already at the commit, so the origin's hook never runs and the push exits 0 (the re-run
# case above).
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$release"
PUSH_REJECT=1 push_pin legion-envoy-v9.9.9
check "a refused push: exits non-zero with an ::error:: naming the head the branch still holds" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" "^::error::release-push.sh push-pin: pushing release-pin was refused; its head is $release,")|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true|$release" || echo false)"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
after=$(git -C "$pp/a" rev-parse "legion-envoy-v9.9.10^{commit}")
TMPDIR="$pp/tmp" PUSH_SEEN="$pp/seed-seen" git -C "$pp/a" push -q origin refs/tags/legion-envoy-v9.9.10
for later_tag in legion-envoy-v9.9.10 legion-envoy-v9.9.25; do
  pin_commit "$later_tag"
  after_pin=$out
  deploy_run "$pp/a" GITHUB_SHA="$after" -- push-pin "$later_tag"
  check "$later_tag: moves the branch to the later release's pin-commit" \
    "$(is "$rc|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$(git -C "$pp/origin.git" rev-parse "$after_pin^")" "0|$after_pin|$after")"
  tagless="$pp/tagless-$later_tag"
  git init -q "$tagless"
  git -C "$tagless" remote add origin "$pp/origin.git"
  git -C "$tagless" fetch -q --depth=1 --no-tags origin "$release"
  git -C "$tagless" checkout -q --detach FETCH_HEAD
  check "$later_tag: the older rerun starts shallow with zero local tags" \
    "$(is "$(git -C "$tagless" rev-parse --is-shallow-repository)|$(git -C "$tagless" tag --list)" "true|")"
  remote_tags=$(git -C "$pp/origin.git" for-each-ref --format='%(objectname) %(refname)' refs/tags/)
  pin_clone=$tagless push_pin legion-envoy-v9.9.9
  check "$later_tag: a tagless older rerun exits 0 with a notice, pushes nothing and leaves the later pin" \
    "$(is "$rc|$(contains "$out" "^::notice::release-pin already pins $after, ")|$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "0|true||0|$after_pin")"
  check "$later_tag: verifies the exact remote tag object without changing remote tags or acquiring unrelated tags" \
    "$(is "$(git -C "$tagless" show-ref --verify --hash "refs/tags/$later_tag")|$(git -C "$pp/origin.git" for-each-ref --format='%(objectname) %(refname)' refs/tags/)|$(git -C "$tagless" tag --list --no-contains "$after")" "$(git -C "$pp/origin.git" show-ref --verify --hash "refs/tags/$later_tag")|$remote_tags|legion-envoy-v9.9.9")"
  check "$later_tag: the guard still runs, and a rerun that pushes nothing writes no key" \
    "$([ -n "$guard_calls" ] && is "$git_keys" '' || echo false)"
done
for failure in lookup empty peeled-only fetch source malformed head; do
  case $failure in
    lookup) proof_failure=(PIN_LOOKUP_MODE=fail) ;;
    empty) proof_failure=(PIN_LOOKUP_MODE=empty) ;;
    peeled-only) proof_failure=(PIN_LOOKUP_MODE=peeled-only) ;;
    fetch)
      git -C "$tagless" update-ref -d "refs/tags/$later_tag" 2> /dev/null || true
      proof_failure=(PIN_FETCH_FAIL=1) ;;
    source) proof_failure=(PIN_SOURCE_READ="$after" PIN_SOURCE_MODE=fail) ;;
    malformed) proof_failure=(PIN_SOURCE_READ="$after" PIN_SOURCE_MODE=malformed) ;;
    head) proof_failure=(PIN_SOURCE_READ="$after_pin" PIN_SOURCE_MODE=fail) ;;
  esac
  pin_clone=$tagless push_pin legion-envoy-v9.9.9 "${proof_failure[@]}"
  check "unreadable proof of a later pin ($failure): an older rerun refuses, pushes nothing and leaves the branch" \
    "$([ "$rc" != 0 ] && [[ $out == *'::error::release-push.sh push-pin: '* && $out != *output-marker* && $out != *error-marker* ]] && is "$seen|$left|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "|0|$after_pin" || echo false)"
done
later_object=$(git -C "$pp/origin.git" show-ref --verify --hash "refs/tags/$later_tag")
git -C "$tagless" update-ref "refs/tags/$later_tag" "$release"
pin_clone=$tagless push_pin legion-envoy-v9.9.9
check "a local tag that conflicts with origin's later release: an older rerun refuses, keeping both tags and the branch" \
  "$([ "$rc" != 0 ] && is "$seen|$left|$(git -C "$tagless" show-ref --verify --hash "refs/tags/$later_tag")|$(git -C "$pp/origin.git" show-ref --verify --hash "refs/tags/$later_tag")|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "|0|$release|$later_object|$after_pin" || echo false)"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
# A head someone else wrote that pins a later commit is not a later release's pin: the earlier
# release's job replaces it. Here the head holds the later release's tree but is not its pin-commit.
forged=$(GIT_AUTHOR_NAME=forger GIT_AUTHOR_EMAIL=forger@example.invalid GIT_COMMITTER_NAME=forger \
  GIT_COMMITTER_EMAIL=forger@example.invalid git -C "$pp/origin.git" commit-tree "$after_pin^{tree}" -p "$after" -m "a pin no release wrote")
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$forged"
push_pin legion-envoy-v9.9.9
check "a forged head pinning a later commit: replaced by the release's pin-commit, exit 0, the key there while the push ran" \
  "$(is "$rc|$(contains "$out" '::notice::')|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)|$(contains "$seen" '^600 key$')" "0|false|$pin_head|true")"
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$release^"
push_pin legion-envoy-v9.9.9
check "a head that holds no pins file: replaced by the release's pin-commit" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "0|$pin_head")"
# After the pin pull request merged, its branch is deleted and main pins the later release: a re-run
# of the earlier release's job recreates no branch.
git -C "$pp/origin.git" update-ref refs/heads/main "$after_pin"
git -C "$pp/origin.git" update-ref -d refs/heads/release-pin
push_pin legion-envoy-v9.9.9
check "main pins a later release and the branch is gone: exits 0 with a ::notice::, recreating no branch" \
  "$(is "$rc|$(contains "$out" "^::notice::main already pins $after, ")|$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin || echo none)" "0|true|none")"
push_pin legion-envoy-v9.9.9 PIN_SOURCE_READ="$after_pin" PIN_SOURCE_MODE=fail
check "main's pins file cannot be read and the branch is gone: refuses, recreating no branch" \
  "$([ "$rc" != 0 ] && is "$seen|$left|$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin || echo none)" "|0|none" || echo false)"
git -C "$pp/origin.git" update-ref -d refs/heads/main
git -C "$pp/origin.git" update-ref refs/heads/release-pin "$pin_head"
# An agent's pane sets its own git identity and may set a commit encoding; pin-commit there still
# prints the commit push-pin pushed.
set +e
out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA GIT_AUTHOR_NAME=pane GIT_AUTHOR_EMAIL=pane@example.invalid \
  GIT_COMMITTER_NAME=pane GIT_COMMITTER_EMAIL=pane@example.invalid GIT_CONFIG_COUNT=1 \
  GIT_CONFIG_KEY_0=i18n.commitEncoding GIT_CONFIG_VALUE_0=ISO-8859-1 "$release_push" pin-commit legion-envoy-v9.9.9 2>&1)
rc=$?
set -e
check "pin-commit under another git identity and encoding: prints the commit push-pin pushed" "$(is "$rc|$out" "0|$pinned")"
# A config that shows signatures (log.showSignature) puts a signed release's verification lines in
# git log's output; pin-commit still prints the commit it prints without it. The release commit
# here carries a signature header, and a stand-in gpg reports it good.
signed=$(printf 'tree %s\nparent %s\nauthor a <a@example.invalid> 1700000000 +0000\ncommitter a <a@example.invalid> 1700000000 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n iQ\n -----END PGP SIGNATURE-----\n\na signed release\n' \
  "$(git -C "$pp/a" rev-parse "$release^{tree}")" "$release" | git -C "$pp/a" hash-object -t commit -w --stdin)
git -C "$pp/a" tag legion-envoy-v9.9.12 "$signed"
printf '#!/bin/sh\necho "gpg: Good signature from a stand-in" >&2\necho "[GNUPG:] GOODSIG 0 stand-in"\n' > "$work/gpg-stand-in"
chmod +x "$work/gpg-stand-in"
pin_commit legion-envoy-v9.9.12
plain_rc=$rc plain=$out
set +e
out=$(cd "$pp/a" && env -u DEPLOY_KEY -u GITHUB_SHA GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=log.showSignature GIT_CONFIG_VALUE_0=true \
  GIT_CONFIG_KEY_1=gpg.program GIT_CONFIG_VALUE_1="$work/gpg-stand-in" "$release_push" pin-commit legion-envoy-v9.9.12 2>&1)
rc=$?
set -e
check "pin-commit with log.showSignature on a signed release: prints the commit it prints without" \
  "$(is "$plain_rc|$rc|$out" "0|0|$plain")"
git -C "$pp/a" tag other-v1.0.0 "$release"
push_pin other-v1.0.0
check "a tag outside legion-envoy-v*: exits non-zero with an ::error::, pushing nothing" \
  "$([ "$rc" != 0 ] && is "$(contains "$out" '^::error::release-push.sh push-pin: the tag other-v1.0.0 is no legion-envoy-v\* release')|$seen|$(git -C "$pp/origin.git" rev-parse refs/heads/release-pin)" "true||$pin_head" || echo false)"
partial_pin="$work/partial-pin"
partial_pins=packages/envoy/scripts/dispatch-build-pins.txt
mkdir -p "$partial_pin/source/packages/envoy/scripts" "$partial_pin/tmp"
git init -q -b main "$partial_pin/source"
identity "$partial_pin/source"
printf 'PREVIOUS_RELEASE_COMMIT=%s\nBASE_COMMIT=%s\n' "$old_pin" "$old_pin" \
  > "$partial_pin/source/packages/envoy/scripts/dispatch-build-pins.txt"
printf 'This unrelated release input must stay absent from the partial clone.\n' > "$partial_pin/source/unrelated"
git -C "$partial_pin/source" add -A
git -C "$partial_pin/source" commit -qm "a filtered release"
partial_source=$(git -C "$partial_pin/source" rev-parse HEAD)
unrelated_blob=$(git -C "$partial_pin/source" rev-parse HEAD:unrelated)
git -C "$partial_pin/source" tag legion-envoy-v9.9.98
git clone -q --bare "$partial_pin/source" "$partial_pin/origin.git"
git -C "$partial_pin/origin.git" config uploadpack.allowFilter true
git -C "$partial_pin/origin.git" config uploadpack.allowAnySHA1InWant true
git clone -q --no-checkout "file://$partial_pin/origin.git" "$partial_pin/full"
git clone -q --filter=blob:none --no-checkout "file://$partial_pin/origin.git" "$partial_pin/filtered"
partial_before=$(git -C "$partial_pin/filtered" cat-file --batch-all-objects --batch-check='%(objectname)')
check "partial pin fixture: unrelated blob is actually missing before construction" \
  "$(is "$(contains "$partial_before" "^$unrelated_blob$")" false)"
full_pin=$(cd "$partial_pin/full" && env -u DEPLOY_KEY -u GITHUB_SHA TMPDIR="$partial_pin/tmp" \
  "$release_push" pin-commit legion-envoy-v9.9.98)
filtered_pin=$(cd "$partial_pin/filtered" && env -u DEPLOY_KEY -u GITHUB_SHA TMPDIR="$partial_pin/tmp" \
  "$release_push" pin-commit legion-envoy-v9.9.98)
partial_after=$(git -C "$partial_pin/filtered" cat-file --batch-all-objects --batch-check='%(objectname)')
check "partial pin construction: the complete pin commit is identical to full-clone construction" \
  "$(is "$filtered_pin" "$full_pin")"
check "partial pin construction: tree and parent retain the verified release identity" \
  "$(is "$(git -C "$partial_pin/filtered" rev-parse "$filtered_pin^{tree}")|$(git -C "$partial_pin/filtered" rev-parse "$filtered_pin^")" \
    "$(git -C "$partial_pin/full" rev-parse "$full_pin^{tree}")|$partial_source")"
check "partial pin construction: only the pins file changes" \
  "$(is "$(git -C "$partial_pin/filtered" diff-tree --no-commit-id --name-only -r "$partial_source" "$filtered_pin")" "$partial_pins")"
check "partial pin construction: the new pins blob preserves the other pin" \
  "$(is "$(git -C "$partial_pin/filtered" cat-file blob "$filtered_pin:$partial_pins")" \
    "PREVIOUS_RELEASE_COMMIT=$partial_source"$'\n'"BASE_COMMIT=$old_pin")"
check "partial pin construction: unrelated blob remains unfetched" \
  "$(is "$(contains "$partial_after" "^$unrelated_blob$")" false)"

echo
echo "Case: the leak guard refuses each write to GitHub, and lets a clean one through"
# Each write runs this repository's own private-name rules over what it is about to
# publish, through the engine $RELEASE_PUSH_LEAK_ENGINE names. Each write is driven twice over
# the same material: once with a stand-in that finds $leak_host in it, as the rule file's
# host rule finds it, and once with the same stand-in finding nothing. Refused, the write
# never reaches gh (or, for the tag and pin pushes, origin), and nothing of the material is published.
# An asset carrying it in a member name, one carrying it in its own file name and one that is no
# archive at all, whose bytes are read, each stand for a release's assets: the four archives and
# the SHA256SUMS a legion or envoy-infra release ships.
mkdir -p "$work/leak-tree/dist"
: > "$work/leak-tree/dist/$leak_host.txt"
tar -czf "$work/leaky-member.tgz" -C "$work/leak-tree" dist
cp "$work/a.tgz" "$work/$leak_host.tgz"
printf 'd41d8cd98f00b204e9800998ecf8427e  legion-%s.tar.gz\n' "$leak_host" > "$work/SHA256SUMS"
printf 'not a gzipped tar at all\n' > "$work/broken.tgz"
printf 'Pkg v1.0.1\n' > "$work/name.md"
leak_refuse=$leak_host
add_asset_run published "" pkg-v1.0.1 "$leak_host.tgz"
check "add-asset's upload, refused over the asset's file name: exits 1, the stub logged the read alone" \
  "$(is "$rc|$calls" "1|$rest_view")"
leak_refuse=''
add_asset_run published "" pkg-v1.0.1 "$leak_host.tgz"
check "add-asset's upload, a passing engine: uploaded, without --clobber" \
  "$(is "$rc|$calls" "0|$rest_view"$'\n'"$(argv release upload pkg-v1.0.1 "$leak_host.tgz" --repo example/repo)")"

scan() {
  set +e
  out=$(LEAK_REFUSE="$leak_refuse" "${scanner:-$release_push}" scan-release pkg-v1.0.1 "$@" 2>&1)
  rc=$?
  set -e
}
printf 'Notes naming %s.\n' "$leak_host" > "$work/leaky-notes"
printf 'Public notes.\n' > "$work/clean-notes"
leak_refuse=$leak_host
scan "$work/leaky-notes" "$work/a.tgz"
check "private names in release notes refuse publishing without printing the name" \
  "$(is "$rc|$(contains "$out" 'private-name rules refused')|$(contains "$out" "$leak_host")" '1|true|false')"
scan "$work/clean-notes" "$work/leaky-member.tgz"
check "private names in archive member names refuse publishing" "$(is "$rc" 1)"
scan "$work/clean-notes" "$work/SHA256SUMS"
check "private names in non-archive contents refuse publishing" "$(is "$rc" 1)"
leak_refuse=''
scan "$work/clean-notes" "$work/broken.tgz"
check "an unreadable archive refuses publishing and names its position, not its name" \
  "$(is "$rc|$(contains "$out" 'asset 1 of 1 could not be listed')|$(contains "$out" 'broken\.tgz')" '1|true|false')"
scan "$work/clean-notes" "$work/a.tgz"
check "the same scanner accepts a valid public archive and notes" "$(is "$rc" 0)"

# The network fails after the first write. Change only the archive pin in a
# fixture copy so the test can use the packaged stand-in without the network.
mkdir -p "$work/runner" "$work/cold-runner" "$work/scanner-checkout/.github/scripts"
leak_rules_into "$work/scanner-checkout"
cp "$script_dir/gh-read.sh" "$work/scanner-checkout/.github/scripts/gh-read.sh"
cp "$work/bin/leak-engine" "$work/gitleaks"
tar -czf "$work/scanner.tar.gz" -C "$work" gitleaks
scanner_digest=$(sha256sum "$work/scanner.tar.gz")
scanner_digest=${scanner_digest%% *}
scanner_script="$work/scanner-checkout/.github/scripts/release-push.sh"
while IFS= read -r line; do
  case $line in
    leak_engine_sha256=*) printf 'leak_engine_sha256=%s\n' "$scanner_digest" ;;
    *) printf '%s\n' "$line" ;;
  esac
done < "$release_push" > "$scanner_script"
chmod +x "$scanner_script"
cat > "$work/bin/curl" <<'CURL'
#!/usr/bin/env bash
set -euo pipefail
while [[ $1 != --output ]]; do shift; done
[[ ! -e "$GH_TEST_DIR/downloaded-scanner" ]] || exit 22
touch "$GH_TEST_DIR/downloaded-scanner"
cp "$GH_TEST_DIR/scanner.tar.gz" "$2"
CURL
chmod +x "$work/bin/curl"
cached_scan() {
  GITHUB_ACTIONS=true GH_TEST_DIR="$work" PATH="$work/bin:$PATH" RUNNER_TEMP="$1" \
    RELEASE_PUSH_LEAK_ENGINE='' scanner="$scanner_script" scan "$work/clean-notes" "$work/a.tgz"
}
cached_scan "$work/runner"
check "the first scan downloads and uses a pinned scanner" "$(is "$rc" 0)"
cached_scan "$work/runner"
check "another scan in that job reuses the pinned archive" "$(is "$rc" 0)"
cached_scan "$work/cold-runner"
check "a separate job refuses a scan during the outage" "$(is "$rc" 1)"
printf 'not the pinned archive\n' > "$work/runner/release-push-gitleaks-$scanner_digest.tar.gz"
cached_scan "$work/runner"
check "the archive bytes are checked again before scanning" \
  "$(is "$rc|$(contains "$out" 'archive is not the pinned bytes')" '1|true')"
rm -f "$work/bin/curl"

# The pin push puts the branch's name and the commit's message on GitHub, both of which name the tag.
leak_pin_tag="legion-envoy-v9.9.12-$leak_host"
git -C "$pp/a" tag "$leak_pin_tag" "$release"
pin_head_before=$(git -C "$pp/origin.git" rev-parse -q --verify "refs/heads/release-pin" || echo none)
push_pin "$leak_pin_tag" LEAK_REFUSE="$leak_host"
check "the private-name guard runs and refuses before any key exists, leaving release-pin unchanged" \
  "$([ "$rc" = 1 ] && [[ $out == *'private-name rules refused'* ]] && [ -n "$guard_calls" ] && [[ $guard_calls != *key* ]] && is "$git_keys|$seen|$left|$(git -C "$pp/origin.git" rev-parse -q --verify refs/heads/release-pin || echo none)" "||0|$pin_head_before" || echo false)"
push_pin "$leak_pin_tag"
check "the pin push, a passing engine: exits 0 and origin holds release-pin" \
  "$(is "$rc|$(git -C "$pp/origin.git" rev-parse -q --verify "refs/heads/release-pin" >/dev/null && echo held)" "0|held")"
echo "Case: check-built accepts a build of the Claude Envoy plugin and refuses what no build holds, writing nothing"
# The tars are made as a build job makes them (`tar -cf … -C <tree> dist legion`), from a tree
# each case fills and may doctor. Each run is from an empty directory outside any repository,
# with an empty TMPDIR, and the tars' directory is compared before and after: check-built needs
# no checkout, no credential and no network, and writes nothing.
pb="$work/built"
tars="$pb/trees"
mkdir -p "$tars"
# plugin_tree <dir> <marker>: the files a build of the plugin holds, under <dir>/dist and
# <dir>/legion, each naming itself and <marker>. Each row has its generated plugins under
# legion/roles/<role>: Legion's own with agents and hooks, plus superpowers and
# compound-engineering with their LICENSE. The implementer's superpowers plugin holds
# executing-plans and subagent-driven-development, whose scripts a skill runs by their path, so
# those alone are executable.
plugin_tree() {
  local dir=$1 marker=$2 file role plugin
  local helpers=legion/roles/implementer/superpowers/skills
  local files=(dist/envoy-channel.js dist/session-hook.js dist/session-title-hook.js dist/dispatch.js
    dist/THIRD_PARTY_NOTICES legion/codex-role-server.js legion/THIRD_PARTY_NOTICES)
  for role in architect planner implementer tester reviewer merger controller; do
    for plugin in legion superpowers compound-engineering; do
      files+=("legion/roles/$role/$plugin/.claude-plugin/plugin.json")
    done
    files+=("legion/roles/$role/superpowers/LICENSE" "legion/roles/$role/compound-engineering/LICENSE"
      "legion/roles/$role/legion/hooks/hooks.json" "legion/roles/$role/legion/skills/legion-fast-feedback/SKILL.md"
      "legion/roles/$role/legion/agents/spec-reviewer.md" "legion/roles/$role/legion/agents/deep-worker.md"
      "legion/roles/$role/superpowers/skills/systematic-debugging/find-polluter.sh")
  done
  files+=("$helpers/executing-plans/SKILL.md" "$helpers/executing-plans/scripts/task-done"
    "$helpers/executing-plans/scripts/task-start" "$helpers/subagent-driven-development/SKILL.md"
    "$helpers/subagent-driven-development/scripts/review-package"
    "$helpers/subagent-driven-development/scripts/sdd-repo"
    "$helpers/subagent-driven-development/scripts/sdd-workspace"
    "$helpers/subagent-driven-development/scripts/task-brief")
  for file in "${files[@]}"; do
    mkdir -p "$dir/${file%/*}"
    printf '%s %s\n' "$file" "$marker" > "$dir/$file"
  done
  (cd "$dir" && chmod 644 -- "${files[@]}")
  chmod 755 "$dir/$helpers/executing-plans/scripts/task-done" "$dir/$helpers/executing-plans/scripts/task-start" \
    "$dir/$helpers/subagent-driven-development/scripts/review-package" \
    "$dir/$helpers/subagent-driven-development/scripts/sdd-workspace" \
    "$dir/$helpers/subagent-driven-development/scripts/task-brief"
}
# built_tar <name> <marker> [<mutation> [<tar argument>...]]: $tars/<name>.tar, from a tree
# plugin_tree fills with <marker>, the shell text <mutation> then run in it, packed with the tar
# arguments (default: dist legion) after `-C <tree>`.
built_tar() {
  local name=$1 marker=$2 mutation=${3:-} dir="$tars/$1"
  shift 2
  [ $# -eq 0 ] || shift
  [ $# -gt 0 ] || set -- dist legion
  mkdir "$dir"
  plugin_tree "$dir" "$marker"
  [ -z "$mutation" ] || (cd "$dir" && eval "$mutation")
  tar -cf "$dir.tar" -C "$dir" "$@" 2>/dev/null
}
cb="$pb/cb"
check_built() {
  local before
  rm -rf "$cb" && mkdir -p "$cb/run" "$cb/tmp"
  before=$(cd "$tars" && find . -printf '%m %p\n' | sort && find . -type f -exec sha256sum {} + | sort)
  set +e
  out=$(cd "$cb/run" && env TMPDIR="$cb/tmp" "$release_push" check-built "$@" 2>&1)
  rc=$?
  set -e
  written="$(find "$cb/run" "$cb/tmp" -mindepth 1 | wc -l)|$(is "$(cd "$tars" && find . -printf '%m %p\n' | sort && find . -type f -exec sha256sum {} + | sort)" "$before")"
}
check_refused() {
  check "check-built, $1: exits 1, writing nothing" "$(is "$rc|$written" "1|0|true")"
  check "check-built, $1: the error names it" "$(contains "$out" "^::error::release-push\.sh check-built: $2")"
}
built_tar good rebuilt
check_built "$tars/good.tar"
check "check-built, a good build: exits 0, printing nothing and writing nothing" "$(is "$rc|$out|$written" "0||0|true")"
built_tar missing-codex-role rebuilt 'rm legion/codex-role-server.js'
check_built "$tars/missing-codex-role.tar"
check_refused "the native Codex role server is missing" ".*missing-codex-role\.tar lacks legion/codex-role-server\.js, a file every build of the plugin holds"
built_tar codex-role-link rebuilt 'rm legion/codex-role-server.js && ln -s ../dist/envoy-channel.js legion/codex-role-server.js'
check_built "$tars/codex-role-link.tar"
check_refused "a symlink in place of the Codex role server" "member legion/codex-role-server\.js of .*codex-role-link\.tar is a symlink"
# A role's skill is copied whole, including files nested below its SKILL.md.
built_tar nested rebuilt 'mkdir -p legion/roles/implementer/legion/skills/legion-fast-feedback/references && printf "x\n" > legion/roles/implementer/legion/skills/legion-fast-feedback/references/phases.md'
nested_listing=$(tar -tf "$tars/nested.tar")
check "the rebuilt-only tar holds a nested skill file, agents, hooks and a role manifest" \
  "$(is "$(contains "$nested_listing" '^legion/roles/implementer/legion/skills/legion-fast-feedback/references/phases\.md$')|$(contains "$nested_listing" '^legion/roles/implementer/legion/agents/spec-reviewer\.md$')|$(contains "$nested_listing" '^legion/roles/implementer/legion/hooks/hooks\.json$')|$(contains "$nested_listing" '^legion/roles/architect/legion/\.claude-plugin/plugin\.json$')" "true|true|true|true")"
check_built "$tars/nested.tar"
check "check-built, rebuilt plugins with nested skill files: exits 0, printing nothing and writing nothing" "$(is "$rc|$out|$written" "0||0|true")"
built_tar legacy-commands rebuilt 'mkdir legion/commands && printf "x\n" > legion/commands/run.md'
check_built "$tars/legacy-commands.tar"
check_refused "a member under legion/ that no role loads" "member legion/commands/ of .* is no part of a role's generated plugins"
built_tar stray-hook rebuilt 'printf "{}\n" > legion/roles/tester/legion/hooks/session.json'
check_built "$tars/stray-hook.tar"
check_refused "an extra hook file in a role's Legion plugin" "member legion/roles/tester/legion/hooks/session\.json of .* is no part of a role's generated plugins"
built_tar symlink rebuilt 'ln -s envoy-channel.js dist/link.js'
check_built "$tars/symlink.tar"
check_refused "a symlink member" "member dist/link\.js of .*symlink\.tar is a symlink"
built_tar hardlink rebuilt 'ln dist/dispatch.js dist/dispatch-copy.js'
check_built "$tars/hardlink.tar"
check_refused "a hard link member" "member dist/dispatch[-a-z]*\.js of .*hardlink\.tar is a hard link"
built_tar dotdot rebuilt '' --transform 's,^dist/dispatch\.js$,../dispatch.js,' dist legion
check "the ../ tar holds ../dispatch.js" "$(contains "$(tar -tf "$tars/dotdot.tar" 2>/dev/null)" '^\.\./dispatch\.js$')"
check_built "$tars/dotdot.tar"
check_refused "a ../ member" "member \.\./dispatch\.js of .* has a '\.\.' component"
built_tar dotdot-inner rebuilt '' --transform 's,^dist/dispatch\.js$,dist/../../dispatch.js,' dist legion
check_built "$tars/dotdot-inner.tar"
check_refused "a member climbing out through dist/../.." "member dist/\.\./\.\./dispatch\.js of .* has a '\.\.' component"
built_tar absolute rebuilt '' --transform 's,^dist/dispatch\.js$,/dispatch.js,' -P dist legion
check "the absolute tar holds /dispatch.js" "$(contains "$(tar -tf "$tars/absolute.tar" 2>/dev/null)" '^/dispatch\.js$')"
check_built "$tars/absolute.tar"
check_refused "an absolute member" "member /dispatch\.js of .* is an absolute path"
built_tar readme rebuilt 'printf "x\n" > README.md' dist legion README.md
check_built "$tars/readme.tar"
check_refused "a member outside the two directories, README.md" "member README\.md of .* is not dist, legion or a path under them"
built_tar src rebuilt 'mkdir src && printf "x\n" > src/x' dist legion src
check_built "$tars/src.tar"
check_refused "a member outside the two directories, src/x" "member src/ of .* is not dist, legion or a path under them"
built_tar space rebuilt 'printf "x\n" > "dist/a b.js"'
check_built "$tars/space.tar"
# %q quotes the space as 'dist/a b.js' or dist/a\ b.js, by bash version.
check_refused "a member whose name holds another character, a space" 'member .\{0,1\}dist/a\\\{0,1\} b\.js.\{0,1\} of .* is not dist, legion or a path under them'
built_tar executable rebuilt 'chmod +x dist/envoy-channel.js'
check_built "$tars/executable.tar"
check_refused "an executable member" "member dist/envoy-channel\.js of .*executable\.tar has the mode -rwx[-rwx]*, with an execute"
# A script a skill runs through its interpreter keeps no execute bit, though its package ships one.
built_tar skill-script rebuilt 'chmod 755 legion/roles/tester/superpowers/skills/systematic-debugging/find-polluter.sh'
check_built "$tars/skill-script.tar"
check_refused "an executable skill script no skill runs by its path" "member legion/roles/tester/superpowers/skills/systematic-debugging/find-polluter\.sh of .* has the mode -rwxr-xr-x, with an execute"
built_tar helper-group-write rebuilt 'chmod 775 legion/roles/implementer/superpowers/skills/executing-plans/scripts/task-start'
check_built "$tars/helper-group-write.tar"
check_refused "a script a skill runs by its path, writable by its group" "member legion/roles/implementer/superpowers/skills/executing-plans/scripts/task-start of .* has the mode -rwxrwxr-x, with an execute"
built_tar helper-not-executable rebuilt 'chmod 644 legion/roles/implementer/superpowers/skills/subagent-driven-development/scripts/task-brief'
check_built "$tars/helper-not-executable.tar"
check_refused "a script a skill runs by its path, not executable" ".*helper-not-executable\.tar lacks legion/roles/implementer/superpowers/skills/subagent-driven-development/scripts/task-brief as a file every user may execute (-rwxr-xr-x)"
built_tar helper-no-sibling rebuilt 'rm -r legion/roles/implementer/superpowers/skills/subagent-driven-development'
check_built "$tars/helper-no-sibling.tar"
check_refused "executing-plans without the skill whose scripts it runs" ".*helper-no-sibling\.tar gives the implementer the superpowers skill executing-plans without subagent-driven-development"
built_tar community-hooks rebuilt 'mkdir legion/roles/tester/superpowers/hooks && printf "{}\n" > legion/roles/tester/superpowers/hooks/hooks.json'
check_built "$tars/community-hooks.tar"
check_refused "a hook in a community plugin" "member legion/roles/tester/superpowers/hooks/ of .* is no part of a role's generated plugins"
built_tar stray-plugin rebuilt 'mkdir -p legion/roles/tester/other/.claude-plugin && printf "{}\n" > legion/roles/tester/other/.claude-plugin/plugin.json'
check_built "$tars/stray-plugin.tar"
check_refused "a plugin no role loads" "member legion/roles/tester/other/ of .* is no part of a role's generated plugins"
built_tar no-channel rebuilt 'rm dist/envoy-channel.js'
check_built "$tars/no-channel.tar"
check_refused "a tar missing dist/envoy-channel.js" ".*no-channel\.tar lacks dist/envoy-channel\.js, a file every build of the plugin holds"
built_tar no-dispatch rebuilt 'rm dist/dispatch.js'
check_built "$tars/no-dispatch.tar"
check_refused "a tar missing dist/dispatch.js" ".*no-dispatch\.tar lacks dist/dispatch\.js, a file every build of the plugin holds"
built_tar no-manifest rebuilt 'rm legion/roles/merger/superpowers/.claude-plugin/plugin.json'
check_built "$tars/no-manifest.tar"
check_refused "a tar missing a role's plugin manifest" ".*no-manifest\.tar lacks legion/roles/merger/superpowers/\.claude-plugin/plugin\.json"
built_tar no-agents rebuilt 'rm -r legion/roles/planner/legion/agents'
check_built "$tars/no-agents.tar"
check_refused "a tar with no file under a role's agents/" ".*no-agents\.tar holds no file under legion/roles/planner/legion/agents/"
for legacy_dir in .claude-plugin skills agents hooks; do
  built_tar "legacy-$legacy_dir" rebuilt "mkdir -p legion/$legacy_dir && printf 'x\n' > legion/$legacy_dir/retired"
  check_built "$tars/legacy-$legacy_dir.tar"
  check_refused "a tar retaining the legacy $legacy_dir directory" "member legion/$legacy_dir/ of .* is no part of a role's generated plugins"
done
check_built "$tars/no-such.tar"
check_refused "a tar that does not exist" "listing .*no-such\.tar failed"
check_built "$tars/good.tar" extra
check_refused "a second argument" "usage: release-push\.sh check-built <tar>$"

echo
echo "Case: extract-built replaces the two directories with exactly a checked build, and leaves them untouched when it refuses one"
# A checkout whose two directories hold the seed build and an untracked file of their own, as a
# job's checkout holds them once verify-build.sh has run. Neither directory is tracked: nothing
# commits them. extract-built runs from a subdirectory of the checkout with the tar's path
# relative to it, with no credential in its environment, as release.yaml's claude_envoy_build
# runs it.
xa="$pb/x"
mkdir -p "$xa/packages/claude-envoy"
git init -q -b main "$xa"
identity "$xa"
printf 'seed line\n' > "$xa/README.md"
git -C "$xa" add -A
git -C "$xa" commit -q -m "seed"
xbase=$(git -C "$xa" rev-parse HEAD)
plugin_tree "$xa/packages/claude-envoy" seed
printf 'stale\n' > "$xa/packages/claude-envoy/dist/stale.js"
built_tar land rebuilt 'rm legion/roles/tester/legion/agents/deep-worker.md && mkdir legion/roles/tester/legion/skills/new-skill && printf "new\n" > legion/roles/tester/legion/skills/new-skill/SKILL.md'
# extract_built <tar> [<arg>...]: runs `release-push.sh extract-built <tar> [<arg>...]` from
# $xa/packages; leaves its exit code in rc and its combined output in out.
extract_built() {
  set +e
  out=$(cd "$xa/packages" && env -u DEPLOY_KEY "$release_push" extract-built "$@" 2>&1)
  rc=$?
  set -e
}
x_tree() {
  (cd "$xa/packages/claude-envoy" && find dist legion -printf '%y %m %p\n' | LC_ALL=C sort &&
    find dist legion -type f -exec sha256sum {} + | LC_ALL=C sort)
}
x_before=$(x_tree)
extract_built ../../trees/executable.tar
check "extract-built, an executable member: exits 1, naming it" \
  "$(is "$rc|$(contains "$out" "^::error::release-push\.sh extract-built: member dist/envoy-channel\.js of .*executable\.tar has the mode -rwx[-rwx]*, with an execute")" "1|true")"
check "extract-built, an executable member: the two directories are untouched" "$(is "$(x_tree)" "$x_before")"
extract_built ../../trees/land.tar extra
check "extract-built, a second argument: exits 1 with its usage, the directories untouched" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh extract-built: usage: release-push\.sh extract-built <tar>$')|$(is "$(x_tree)" "$x_before")" "1|true|true")"
extract_built ../../trees/land.tar
check "extract-built, a good build: exits 0, printing nothing" "$(is "$rc|$out" "0|")"
check "extract-built, a good build: the two directories hold exactly the tar's files, the stale file and the one the build dropped deleted" \
  "$(is "$(cd "$xa/packages/claude-envoy" && find dist legion -type f | LC_ALL=C sort)" "$(cd "$tars/land" && find dist legion -type f | LC_ALL=C sort)")"
check "extract-built, a good build: the files hold the build's bytes" \
  "$(diff -r "$tars/land/dist" "$xa/packages/claude-envoy/dist" >/dev/null && diff -r "$tars/land/legion" "$xa/packages/claude-envoy/legion" >/dev/null && echo true || echo false)"
check "extract-built, a good build: HEAD and the index as they were, the rest of the tree untouched" \
  "$(is "$(git -C "$xa" rev-parse HEAD)|$(git -C "$xa" diff --cached --name-only)|$(git -C "$xa" status --porcelain -- README.md)" "$xbase||")"

echo
echo "Case: handed refuses a version or a hand-over a compromised build could make, and prints the tag"
# Each case fills a directory with the four archives a release of 0.1.0 ships (dummy bytes: the
# bytes are the build job's to choose), changes one thing, and runs `handed envoy-infra-v
# <version> <dir>` with the names publish builds from the version it is given. It runs in $hd, so
# a version that executed would leave its proof file there.
hd="$work/handed"
mkdir -p "$hd"
handed_targets=(linux-amd64 linux-arm64 darwin-amd64 darwin-arm64)
handed_run() {
  local name=$1 version=$2 mutation=${3:-} dir="$hd/$1" target names=()
  mkdir "$dir"
  for target in "${handed_targets[@]}"; do
    printf 'archive %s\n' "$target" > "$dir/pulumi-resource-envoy-infra-v0.1.0-$target.tar.gz"
  done
  [ -z "$mutation" ] || (cd "$dir" && eval "$mutation")
  for target in "${handed_targets[@]}"; do
    names+=("pulumi-resource-envoy-infra-v$version-$target.tar.gz")
  done
  set +e
  out=$(cd "$hd" && "$release_push" handed envoy-infra-v "$version" "$dir" "${names[@]}" 2>"$hd/$name.err")
  rc=$?
  set -e
  err=$(<"$hd/$name.err")
}
refused() {
  check "$1: exits non-zero, prints no tag" "$([ "$rc" != 0 ] && [ -z "$out" ] && echo true || echo false)"
}
a=pulumi-resource-envoy-infra-v0.1.0

handed_run real 0.1.0
check "the real set: exits 0" "$(is "$rc" 0)"
check "the real set: prints exactly the tag, the prefix and the version" "$(is "$out" envoy-infra-v0.1.0)"
check "the real set: says nothing on stderr" "$(is "$err" "")"

# shellcheck disable=SC2016 # the literal text a forged version would carry, never expanded
handed_run substitution '0.1.0$(id>pwned-version)'
refused "a version with a command substitution"
check "a version with a command substitution: is refused as not X.Y.Z" "$(contains "$err" 'is not X.Y.Z')"
check "a version with a command substitution: never runs" \
  "$([ ! -e "$hd/pwned-version" ] && [ ! -e "$hd/substitution/pwned-version" ] && echo true || echo false)"
handed_run leading-zero 0.01.0
refused "a version with a leading zero"
check "a version with a leading zero: names it" "$(contains "$err" 'version 0.01.0 is not X.Y.Z')"
handed_run two-fields 0.1
refused "a version of two fields"
check "a version of two fields: names it" "$(contains "$err" 'version 0.1 is not X.Y.Z')"
handed_run trailing-newline $'0.1.0\n'
refused "a version with a trailing newline"
check "a version with a trailing newline: is refused as not X.Y.Z" "$(contains "$err" 'is not X.Y.Z')"

handed_run another-release 99.0.0
refused "another release's version, over this release's archives"
check "another release's version: names the archives it expected" \
  "$(contains "$err" "lacks pulumi-resource-envoy-infra-v99.0.0-linux-amd64.tar.gz")"
check "another release's version: names the archives it was handed" \
  "$(contains "$err" "does not ship: .*$a-linux-amd64.tar.gz")"
handed_run missing 0.1.0 "rm $a-darwin-arm64.tar.gz"
refused "a missing archive"
check "a missing archive: names it" "$(contains "$err" "lacks $a-darwin-arm64.tar.gz")"
handed_run extra-file 0.1.0 "printf 'not legion\n' > legion-linux-amd64.tar.gz"
refused "an extra file"
check "an extra file: names it" "$(contains "$err" 'does not ship: legion-linux-amd64.tar.gz')"
handed_run build-sums 0.1.0 "sha256sum -- *.tar.gz > SHA256SUMS"
refused "a SHA256SUMS the build wrote (publish writes its own)"
check "a SHA256SUMS the build wrote: names it" "$(contains "$err" 'does not ship: SHA256SUMS')"
handed_run extra-dir 0.1.0 "mkdir sub && printf x > sub/x"
refused "an extra directory"
check "an extra directory: names it and what it holds" "$(contains "$err" 'does not ship: sub sub/x')"
handed_run newline-name 0.1.0 "printf x > \$'evil\nname'"
refused "an extra file whose name holds a newline"
check "an extra file whose name holds a newline: names it quoted" "$(contains "$err" "\$'evil\\\\nname'")"
handed_run symlink 0.1.0 "rm $a-linux-arm64.tar.gz && ln -s /etc/hostname $a-linux-arm64.tar.gz"
refused "an archive swapped for a symlink"
check "an archive swapped for a symlink: says it is not a regular file" \
  "$(contains "$err" "$a-linux-arm64.tar.gz in .* is not a regular file")"
check "an archive swapped for a symlink: does not call it missing" "$(is "$(contains "$err" 'lacks')" false)"
handed_run directory 0.1.0 "rm $a-linux-amd64.tar.gz && mkdir $a-linux-amd64.tar.gz"
refused "an archive replaced by a directory"
check "an archive replaced by a directory: says it is not a regular file" \
  "$(contains "$err" "$a-linux-amd64.tar.gz in .* is not a regular file")"

set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/no-such-dir" "$a-linux-amd64.tar.gz" 2>"$hd/no-dir.err")
rc=$?
set -e
err=$(<"$hd/no-dir.err")
refused "a directory that does not exist"
check "a directory that does not exist: names it" "$(contains "$err" 'no-such-dir is not a directory')"
mkdir "$hd/nested" && mkdir "$hd/nested/sub" && printf x > "$hd/nested/sub/x"
set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/nested" sub/x 2>"$hd/nested.err")
rc=$?
set -e
err=$(<"$hd/nested.err")
refused "a file named with a /"
check "a file named with a /: says each file is a name in the directory" "$(contains "$err" 'sub/x is not a file name')"
set +e
out=$("$release_push" handed envoy-infra-v 0.1.0 "$hd/real" 2>"$hd/no-files.err")
rc=$?
set -e
refused "no file to check"

echo
echo "Case: handed takes X.Y.Z-infra8591.N under the AWS provider's prefix, and that prefix nothing else"
# The six files aws-provider-publish names from pins.json's version, as aws-provider-build hands
# them over.
pd="$hd/provider"
mkdir -p "$pd"
provider_names=()
for target in "${handed_targets[@]}"; do
  provider_names+=("pulumi-resource-aws-v7.50.0-infra8591.1-$target.tar.gz")
done
provider_names+=(pulumi-resource-aws-v7.50.0-infra8591.1-source.tar.gz pulumi-resource-aws-v7.50.0-infra8591.1-build.json)
for name in "${provider_names[@]}"; do
  printf 'bytes of %s\n' "$name" > "$pd/$name"
done
handed_provider() {
  set +e
  out=$(cd "$hd" && "$release_push" handed "$1" "$2" "$pd" "${provider_names[@]}" 2>"$hd/provider.err")
  rc=$?
  set -e
  err=$(<"$hd/provider.err")
}
handed_provider envoy-infra-aws-v 7.50.0-infra8591.1
check "the provider's files and version: prints exactly its tag, saying nothing on stderr" \
  "$(is "$rc|$out|$err" "0|envoy-infra-aws-v7.50.0-infra8591.1|")"
for entry in "${provider_malformed[@]}"; do
  what=${entry%%=*} v=${entry#*=}
  handed_provider envoy-infra-aws-v "$v"
  refused "a provider version of $what"
  check "a provider version of $what: names it and the form" \
    "$(contains "$err" "version ${v//./\\.} is not X\.Y\.Z-infra8591\.N, each field a number without leading zeros and N above 0; refusing it$")"
done
handed_provider envoy-infra-v 7.50.0-infra8591.1
refused "the provider's version under envoy-infra-v"
check "the provider's version under envoy-infra-v: refused as not X.Y.Z" \
  "$(contains "$err" 'version 7\.50\.0-infra8591\.1 is not X\.Y\.Z, each field a number without leading zeros; refusing it$')"

echo
echo "Case: legion-targets prints the legion targets, one a line, and refuses one that is not <os>/<arch>"
# A copy of the script reads the list beside it, at ../go-release-targets.json, as the checkout's
# own copy does.
lt="$work/legion-targets"
mkdir -p "$lt/.github/scripts"
cp "$release_push" "$lt/.github/scripts/release-push.sh"
legion_targets_run() {
  printf '{\n  "legion": %s,\n  "envoy": ["amd64"]\n}\n' "$1" > "$lt/.github/go-release-targets.json"
  set +e
  out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
  rc=$?
  set -e
  err=$(<"$lt/err")
}
legion_targets_run '["linux/amd64", "darwin/arm64"]'
check "the real shape: exits 0, printing each target on a line of its own in the list's order" \
  "$(is "$rc|$out|$err" $'0|linux/amd64\ndarwin/arm64|')"
empty_list='::error file=.github/go-release-targets.json::release-push.sh legion-targets: .github/go-release-targets.json lists no legion target; refusing the list'
legion_targets_run '[]'
check "an empty list: exits 1 printing nothing, saying so" "$(is "$rc|$out|$err" "1||$empty_list")"
# Each entry is named as JSON, so an empty one, a padded one and one holding a newline are seen.
for entry in '""' '" darwin/arm64"' '"darwin/arm64 "' '"/arm64"' '"darwin/"' '"linux/amd64/v3"' \
  '"Linux/amd64"' '"linux/amd64\ndarwin/arm64"' '"darwin/arm64\n"' '1' 'null' '["darwin/arm64"]'; do
  legion_targets_run "[\"linux/amd64\", $entry]"
  check "the entry $entry: exits 1 printing nothing, naming it" \
    "$(is "$rc|$out|$err" "1||::error file=.github/go-release-targets.json::release-push.sh legion-targets: the legion target $entry is not <os>/<arch>, a name of lower-case letters and digits on each side of one /; refusing the list")"
done
legion_targets_run '"linux/amd64"'
check "a legion key that is no list: exits 1 printing nothing, saying it could not read it" \
  "$(is "$rc|$out|$(contains "$err" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of .*its legion key is no list')" '1||true')"
for form in 'not json' '{"envoy": ["amd64"]}'; do
  printf '%s\n' "$form" > "$lt/.github/go-release-targets.json"
  set +e
  out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
  rc=$?
  set -e
  check "a target list of $form: exits 1 printing nothing, saying it could not read it" \
    "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of ')" '1||true')"
done
rm "$lt/.github/go-release-targets.json"
set +e
out=$("$lt/.github/scripts/release-push.sh" legion-targets 2>"$lt/err")
rc=$?
set -e
check "no target list: exits 1 printing nothing, saying it could not read it" \
  "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error file=\.github/go-release-targets\.json::release-push\.sh legion-targets: could not read the legion targets of ')" '1||true')"
set +e
out=$("$lt/.github/scripts/release-push.sh" legion-targets extra 2>"$lt/err")
rc=$?
set -e
check "an argument: exits 1 printing nothing, with the usage" \
  "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error::release-push.sh legion-targets takes no argument; usage: release-push.sh legion-targets$')" '1||true')"
legion_targets_run '["linux/amd64", "darwin/arm64", "darwin/arm64"]'
check "a target listed twice: exits 1 printing nothing, naming it" \
  "$(is "$rc|$out|$err" '1||::error file=.github/go-release-targets.json::release-push.sh legion-targets: the legion target "darwin/arm64" is listed twice, and each target is built once; refusing the list')"
legion_targets_run '["darwin/arm64", "linux/arm64"]'
check "no linux/amd64: exits 1 printing nothing, saying the smoke test needs it" \
  "$(is "$rc|$out|$err" '1||::error file=.github/go-release-targets.json::release-push.sh legion-targets: .github/go-release-targets.json lists no linux/amd64 legion target, and the release smoke-tests the legion build of linux/amd64; refusing the list')"

echo
echo "Case: infra-targets prints the envoy-infra targets with the checks of legion-targets"
infra_targets_run() {
  printf '{\n  "envoy-infra": %s\n}\n' "$1" > "$lt/.github/envoy-infra-targets.json"
  set +e
  out=$("$lt/.github/scripts/release-push.sh" infra-targets 2>"$lt/err")
  rc=$?
  set -e
  err=$(<"$lt/err")
}
infra_refusal='::error file=.github/envoy-infra-targets.json::release-push.sh infra-targets:'
infra_targets_run '["linux/amd64", "darwin/arm64"]'
check "the real shape: exits 0, printing each target on a line of its own in the list's order" \
  "$(is "$rc|$out|$err" $'0|linux/amd64\ndarwin/arm64|')"
infra_targets_run '["darwin/arm64"]'
check "no linux/amd64: exits 1 printing nothing, saying the smoke test needs it" \
  "$(is "$rc|$out|$err" "1||$infra_refusal .github/envoy-infra-targets.json lists no linux/amd64 envoy-infra target, and the release smoke-tests the envoy-infra build of linux/amd64; refusing the list")"
printf '{"envoy-infra": ["linux/amd64"]}\n{"envoy-infra": ["darwin/arm64"]}\n' > "$lt/.github/envoy-infra-targets.json"
set +e
out=$("$lt/.github/scripts/release-push.sh" infra-targets 2>"$lt/err")
rc=$?
set -e
check "a file of two JSON documents: exits 1 printing nothing, saying so" \
  "$(is "$rc|$out|$(contains "$(<"$lt/err")" '^::error file=\.github/envoy-infra-targets\.json::release-push\.sh infra-targets: could not read the envoy-infra targets of .*it holds 2 JSON documents, not one')" '1||true')"

echo
echo "Case: gather-assets moves exactly the archives of each artifact, named by its target's index, into a new directory"
ga="$work/gather-assets"
gather_run() {
  local layout=$1 entry
  shift
  rm -rf "$ga" && mkdir -p "$ga"
  [ "$layout" = absent ] || mkdir "$ga/dl"
  for entry in $layout; do
    [ "$entry" != absent ] || continue
    if [[ $entry == */ ]]; then
      mkdir -p "$ga/dl/$entry"
      continue
    fi
    mkdir -p "$(dirname "$ga/dl/${entry%:empty}")"
    if [[ $entry == *:empty ]]; then
      : > "$ga/dl/${entry%:empty}"
    else
      printf '%s\n' "$entry" > "$ga/dl/$entry"
    fi
  done
  set +e
  out=$(cd "$ga" && "$release_push" gather-assets "$@" 2>&1)
  rc=$?
  set -e
  gathered=$(cd "$ga" && { [ ! -d out ] || find out -type f -o -type d -empty; } | LC_ALL=C sort | tr '\n' ' ')
  downloaded=$(cd "$ga" && { [ ! -d dl ] || find dl -type f; } | LC_ALL=C sort | tr '\n' ' ')
}
ga_args=(dl out a- 'x-{}.tgz' 'y-{}.tgz' -- linux/amd64 darwin/arm64)
ga_good='a-0/x-linux-amd64.tgz a-0/y-linux-amd64.tgz a-1/x-darwin-arm64.tgz a-1/y-darwin-arm64.tgz'
gather_run "$ga_good" "${ga_args[@]}"
check "each artifact holds its target's archives: exits 0, moving all four into out" \
  "$(is "$rc|$out|$gathered|$(<"$ga/out/x-darwin-arm64.tgz")" '0||out/x-darwin-arm64.tgz out/x-linux-amd64.tgz out/y-darwin-arm64.tgz out/y-linux-amd64.tgz |a-1/x-darwin-arm64.tgz')"
gather_run "$ga_good a-extra/x-linux-amd64.tgz" "${ga_args[@]}"
check "an artifact of another name, holding an archive of the same name: refused, naming it, nothing moved" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl holds artifacts the build does not upload: a-extra|")"
gather_run "a-0/x-linux-amd64.tgz a-0/y-linux-amd64.tgz" "${ga_args[@]}"
check "an artifact missing: refused, naming it" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl lacks the artifacts a-1|")"
gather_run absent "${ga_args[@]}"
check "nothing downloaded, so no dl: refused, naming every artifact" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl lacks the artifacts a-0 a-1|")"
gather_run "$ga_good a-0/z.tgz" "${ga_args[@]}"
check "a file the build does not make: refused, naming it" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl/a-0 holds what the build of linux/amd64 does not make: z.tgz|")"
gather_run "a-0/x-darwin-arm64.tgz a-0/y-darwin-arm64.tgz a-1/x-linux-amd64.tgz a-1/y-linux-amd64.tgz" "${ga_args[@]}"
check "each artifact holding another target's archives: refused" \
  "$(is "$rc|$(contains "$out" '^::error::release-push\.sh gather-assets: dl/a-0 lacks x-linux-amd64\.tgz y-linux-amd64\.tgz$')|$gathered" "1|true|")"
gather_run "a-0/x-linux-amd64.tgz a-0/y-linux-amd64.tgz a-1/x-darwin-arm64.tgz a-1/y-darwin-arm64.tgz:empty" "${ga_args[@]}"
check "an empty archive: refused, naming it" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl/a-1/y-darwin-arm64.tgz is empty|")"
gather_run "$ga_good" "${ga_args[@]}"
set +e
out=$(cd "$ga" && "$release_push" gather-assets "${ga_args[@]}" 2>&1)
rc=$?
set -e
check "a directory to gather into that is there already: refused" \
  "$(is "$rc|$out" "1|::error::release-push.sh gather-assets: out is there already; gather-assets makes it")"
ga_one=(dl out a- 'x-{}.tgz' 'y-{}.tgz' -- linux/amd64)
gather_run "x-linux-amd64.tgz y-linux-amd64.tgz" "${ga_one[@]}"
check "one target, its one artifact downloaded straight into dl, as download-artifact does for one match: exits 0, moving both" \
  "$(is "$rc|$out|$gathered" '0||out/x-linux-amd64.tgz out/y-linux-amd64.tgz ')"
gather_run "a-0/x-linux-amd64.tgz a-0/y-linux-amd64.tgz" "${ga_one[@]}"
check "one target, its artifact in a directory of its own: exits 0, moving both" \
  "$(is "$rc|$out|$gathered" '0||out/x-linux-amd64.tgz out/y-linux-amd64.tgz ')"
gather_run "x-linux-amd64.tgz y-linux-amd64.tgz z.tgz" "${ga_one[@]}"
check "one target, one artifact straight in dl with a file the build does not make: refused, naming it" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl holds what the build of linux/amd64 does not make: z.tgz|")"
gather_run "a-0/x-linux-amd64.tgz a-0/y-linux-amd64.tgz a-extra/x-linux-amd64.tgz" "${ga_one[@]}"
check "one target and an artifact of another name: refused, naming it" \
  "$(is "$rc|$out|$gathered" "1|::error::release-push.sh gather-assets: dl holds artifacts the build does not upload: a-extra|")"
ga_refusal='::error::release-push.sh gather-assets:'
ga_usage='usage: release-push.sh gather-assets <from> <to> <artifact-prefix> <file>... -- <target>...'
ga_kept='dl/a-0/x-linux-amd64.tgz dl/a-0/y-linux-amd64.tgz dl/a-1/x-darwin-arm64.tgz dl/a-1/y-darwin-arm64.tgz '
gather_run "$ga_good" dl out a- 'x-{}.tgz' linux/amd64
check "no -- before the targets: refused with the usage, nothing made or moved" \
  "$(is "$rc|$out|$gathered|$downloaded" "1|$ga_refusal $ga_usage||$ga_kept")"
gather_run "$ga_good" dl out
check "fewer than three arguments: refused with the usage, nothing made or moved" \
  "$(is "$rc|$out|$gathered|$downloaded" "1|$ga_refusal $ga_usage||$ga_kept")"
gather_run '' dl out a- 'x-{}.tgz' --
check "no target after --: refused, saying so, nothing made" \
  "$(is "$rc|$out|$gathered" "1|$ga_refusal no <target> follows --; $ga_usage|")"
gather_run 'a-0/' dl out a- -- linux/amd64
check "no file before --: refused, saying so, nothing made" \
  "$(is "$rc|$out|$gathered" "1|$ga_refusal no <file> comes before --; $ga_usage|")"

echo
echo "Case: no-credential names a reachable credential and never shows it"
nc="$work/nc"
setup "$nc"
mkdir "$nc/home"
no_credential() {
  set +e
  out=$(cd "$nc/a" && env -i PATH="$PATH" HOME="$nc/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    "$@" bash "$release_push" no-credential 2>&1)
  rc=$?
  set -e
}
lacks() { is "$(contains "$out" "$1")" false; }
clean='git config entries matching credential|insteadof|sshcommand|extraheader (names only):
  none
~/.ssh:
  absent
GIT_SSH_COMMAND: unset
SSH_AUTH_SOCK: unset
DEPLOY_KEY: unset
ACTIONS_ID_TOKEN_REQUEST_URL: unset
ACTIONS_ID_TOKEN_REQUEST_TOKEN: unset
no credential reachable'
no_credential
check "a clean job: exits 0" "$(is "$rc" 0)"
check "a clean job: prints none, absent, the five variables unset and no credential reachable" "$(is "$out" "$clean")"
no_credential GIT_SSH_COMMAND=ssh-marker-7f3a
check "GIT_SSH_COMMAND set: exits 1, naming it" \
  "$(is "$rc|$(contains "$out" '^GIT_SSH_COMMAND: set$')|$(contains "$out" '^::error::GIT_SSH_COMMAND is set$')" '1|true|true')"
check "GIT_SSH_COMMAND set: never shows the value" "$(lacks ssh-marker-7f3a)"
check "GIT_SSH_COMMAND set: does not call the job clean" "$(lacks 'no credential reachable')"
no_credential ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret-value-2b7d
check "the OIDC token set: exits 1, naming it" "$(is "$rc|$(contains "$out" '^ACTIONS_ID_TOKEN_REQUEST_TOKEN: set$')" '1|true')"
check "the OIDC token set: never shows the value" "$(lacks secret-value-2b7d)"
no_credential DEPLOY_KEY=keymarker-4e
check "DEPLOY_KEY set: exits 1, naming it" "$(is "$rc|$(contains "$out" '^DEPLOY_KEY: set$')" '1|true')"
check "DEPLOY_KEY set: never shows the value" "$(lacks keymarker-4e)"
mkdir "$nc/agent-bin"
printf '%s\n' '#!/bin/sh' '[ "$1" = -l ] || exit 64' 'printf "%s\n" "$FAKE_AGENT_OUT"' 'exit "$FAKE_AGENT_RC"' > "$nc/agent-bin/ssh-add"
chmod +x "$nc/agent-bin/ssh-add"
agent() { no_credential PATH="$nc/agent-bin:$PATH" SSH_AUTH_SOCK="$nc/agent.sock" FAKE_AGENT_RC="$1" FAKE_AGENT_OUT="$2"; }
agent 1 'The agent has no identities.'
check "SSH_AUTH_SOCK set to an agent that holds no identity: exits 0, saying so" \
  "$(is "$rc|$(contains "$out" '^SSH_AUTH_SOCK: set, and its agent holds no identity$')|$(contains "$out" '^no credential reachable$')" '0|true|true')"
agent 0 '256 SHA256:agentmarker-5c2 runner@host (ED25519)'
check "SSH_AUTH_SOCK set to an agent that holds a key: exits 1, naming the variable" \
  "$(is "$rc|$(contains "$out" '^::error::SSH_AUTH_SOCK is set, and ssh-add -l exited 0 without saying its agent holds no identity$')" '1|true')"
check "SSH_AUTH_SOCK set to an agent that holds a key: never shows the key" "$(lacks agentmarker-5c2)"
check "SSH_AUTH_SOCK set to an agent that holds a key: does not call the job clean" "$(lacks 'no credential reachable')"
agent 2 'Error connecting to agent: No such file or directory'
check "SSH_AUTH_SOCK set to no agent: exits 1, naming ssh-add's status" \
  "$(is "$rc|$(contains "$out" '^::error::SSH_AUTH_SOCK is set, and ssh-add -l exited 2 without')" '1|true')"
agent 1 'agent refused operation'
check "SSH_AUTH_SOCK set to an agent that refuses the listing: exits 1" \
  "$(is "$rc|$(contains "$out" '^::error::SSH_AUTH_SOCK is set, and ssh-add -l exited 1 without')" '1|true')"
git -C "$nc/a" config core.sshCommand 'ssh -i /secret/marker-9c1e'
no_credential
check "core.sshCommand in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*core\.sshcommand$')" '1|true')"
check "core.sshCommand in the clone: never shows the value" "$(lacks marker-9c1e)"
check "core.sshCommand in the clone: says git holds it" "$(contains "$out" '^::error::git holds credential or SSH configuration$')"
git -C "$nc/a" config --unset core.sshCommand
git -C "$nc/a" config url.git@github.com:.insteadOf https://github.com/
no_credential
check "url.*.insteadOf in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*url\.git@github\.com:\.insteadof$')" '1|true')"
git -C "$nc/a" config http.https://github.com/.extraheader 'AUTHORIZATION: basic dG9rZW4tbWFya2VyLTZkMQ=='
no_credential
check "http.*.extraheader beside it: exits 1, each entry on its own indented line" \
  "$(is "$rc|$(printf '%s\n' "$out" | grep -c '^  file:')|$(contains "$out" '^  file:.*http\.https://github\.com/\.extraheader$')" '1|2|true')"
check "http.*.extraheader beside it: never shows the header" "$(lacks dG9rZW4)"
git -C "$nc/a" config --unset url.git@github.com:.insteadOf
git -C "$nc/a" config --unset http.https://github.com/.extraheader
git -C "$nc/a" config credential.helper store
no_credential
check "credential.helper in the clone: exits 1, naming the entry" "$(is "$rc|$(contains "$out" '^  file:.*credential\.helper$')" '1|true')"
git -C "$nc/a" config --unset credential.helper
mkdir "$nc/home/.ssh"
printf 'not a key\n' > "$nc/home/.ssh/id_ed25519"
no_credential
check "id_ed25519 in ~/.ssh: exits 1, listing it and naming the directory" \
  "$(is "$rc|$(contains "$out" ' id_ed25519$')|$(contains "$out" '^::error::~/\.ssh holds entries other than known_hosts$')" '1|true|true')"
rm "$nc/home/.ssh/id_ed25519"
: > "$nc/home/.ssh/known_hosts"
no_credential
check "known_hosts alone in ~/.ssh: exits 0, clean" "$(is "$rc|$(contains "$out" '^no credential reachable$')" '0|true')"
# find's status is read: a stub find first on PATH prints nothing and exits 1, as find does over
# a directory it cannot read, and that is no ~/.ssh holding known_hosts alone.
mkdir -p "$work/find-fail-bin"
printf '#!/usr/bin/env bash\necho "find: the stub could not read the directory" >&2\nexit 1\n' > "$work/find-fail-bin/find"
chmod +x "$work/find-fail-bin/find"
no_credential PATH="$work/find-fail-bin:$PATH"
check "known_hosts alone, but find cannot list ~/.ssh: exits 1, naming find's exit code, never clean" \
  "$(is "$rc|$(contains "$out" '^::error::find exited 1 listing ~/\.ssh, so what it holds could not be read$')|$(lacks 'no credential reachable')" '1|true|true')"
rm -r "$nc/home/.ssh"
mkdir "$nc/elsewhere" && printf 'not a key\n' > "$nc/elsewhere/id_rsa" && ln -s "$nc/elsewhere" "$nc/home/.ssh"
no_credential
check "a symlinked .ssh directory holding a key: exits 1, following it" \
  "$(is "$rc|$(contains "$out" ' id_rsa$')|$(contains "$out" '^::error::~/\.ssh holds entries other than known_hosts$')" '1|true|true')"
rm "$nc/home/.ssh"
printf 'not a directory\n' > "$nc/home/.ssh"
no_credential
check "a regular file at .ssh: exits 1, refusing it" "$(is "$rc|$(contains "$out" '^::error::~/\.ssh is not a directory$')" '1|true')"
rm "$nc/home/.ssh"
printf 'not a config [\n' > "$nc/bad.gitconfig"
no_credential GIT_CONFIG_GLOBAL="$nc/bad.gitconfig"
check "an unreadable git configuration: exits 1, naming git config's exit code" \
  "$(is "$rc|$(contains "$out" '^::error::git config --get-regexp exited 128, so the git configuration could not be read$')" '1|true')"

changie_config() {
  cat > "$1/.changie.yaml" <<'CHANGIE'
changesDir: .changes
unreleasedDir: unreleased
changelogPath: CHANGELOG.md
versionExt: md
versionFormat: ''
kindFormat: '### {{.Kind}}'
changeFormat: '- {{.Body}}'
newlines:
  beforeKind: 1
  afterKind: 1
kinds:
  - label: Added
  - label: Changed
  - label: Fixed
CHANGIE
}
u=.changes/unreleased

# Malformed entries fail before Changie is called.
rt="$work/fold-refuse"
git init -q -b main "$rt"
identity "$rt"
for package in sub yml readme link two; do
  mkdir -p "$rt/packages/$package/$u"
  printf 'kind: Added\nbody: fine\n' > "$rt/packages/$package/$u/INFRA-1-fine.yaml"
done
mkdir -p "$rt/packages/sub/$u/sjawhar"
printf 'kind: Added\nbody: nested\n' > "$rt/packages/sub/$u/sjawhar/fix-thing.yaml"
printf 'kind: Added\nbody: yml\n' > "$rt/packages/yml/$u/INFRA-1-a.yml"
printf 'not a fragment\n' > "$rt/packages/readme/$u/README.md"
ln -s INFRA-1-fine.yaml "$rt/packages/link/$u/link.yaml"
printf 'kind: Added\nbody: yml\n' > "$rt/packages/two/$u/INFRA-1-a.yml"
printf 'not a fragment\n' > "$rt/packages/two/$u/README.md"
# packages/quiet holds a .changie.yaml and no fragment: a package with nothing to render.
# packages/plain holds a .changie.yaml and one fragment, which only a render reads.
mkdir -p "$rt/packages/quiet" "$rt/packages/plain/$u"
changie_config "$rt/packages/quiet"
changie_config "$rt/packages/plain"
printf 'kind: Added\nbody: plain\n' > "$rt/packages/plain/$u/INFRA-1-plain.yaml"
git -C "$rt" add -A
git -C "$rt" commit -q -m "feat: odd entries"
refuse_notes="$work/fold-refuse.md"
# A changie that fails if it is ever run, first on PATH for the refusals below: neither command
# reaches changie to make them, and fold-check looks for one before it reads anything, so the
# cases say the same thing whether or not the real changie is installed.
mkdir -p "$work/stub-bin"
cat > "$work/stub-bin/changie" <<'STUB'
#!/usr/bin/env bash
echo "the stub changie was run" >&2
exit 1
STUB
chmod +x "$work/stub-bin/changie"
refuse_run() {
  rm -f "$refuse_notes"
  set +e
  out=$(cd "$rt" && PATH="$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fold-refuse.err")
  rc=$?
  set -e
  err=$(<"$work/fold-refuse.err")
}
refused='at HEAD: each entry in a package.s \.changes/unreleased/ must be a regular file whose name ends in \.yaml'
for entry in sub/sjawhar yml/INFRA-1-a.yml readme/README.md link/link.yaml; do
  refuse_run fold-check "packages/${entry%%/*}"
  check "fold-check: packages/${entry%%/*}/$u/${entry#*/} is refused the same way" \
    "$(is "$rc|$(contains "$err" "^::error::release-push\.sh fold-check: packages/${entry%%/*}/$u/${entry#*/} $refused")" "1|true")"
done
refuse_run fold-check
check "fold-check: no package directory is refused" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh fold-check: no package directory given')" "1||true")"

refuse_run fold-check packages/quiet
check "fold-check: a package with a .changie.yaml and no fragment at HEAD exits 0, saying nothing" \
  "$(is "$rc|$out|$err" "0||")"
refuse_run fold-check packages/absent
check "fold-check: a directory holding no .changie.yaml at HEAD is refused, naming it" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: packages/absent at HEAD: each holds no \.changie\.yaml to render its fragments with, so it is no package')" "1|true")"
refuse_run fold-check packages/quiet packages/absent packages/missing
check "fold-check: a list with wrong lines names each in one error, and not the package beside them" \
  "$(is "$rc|$(grep -c '^::error::' <<<"$err")|$(contains "$err" '^::error::release-push\.sh fold-check: packages/absent packages/missing at HEAD: ')|$(contains "$err" 'packages/quiet')" "1|1|true|false")"

# A copy of the tree with no repository, as `git archive` makes: git lists nothing, and each
# command that reads HEAD's tree is refused rather than passing a tree it never read. fold-check
# reads the copy once without a fragment and once with one planted that changie would refuse.
nr="$work/fold-no-repo"
cp -R "$rt" "$nr"
rm -rf "$nr/.git"
no_repo_run() {
  rm -f "$refuse_notes"
  set +e
  out=$(cd "$nr" && GIT_CEILING_DIRECTORIES="$work" PATH="$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fold-no-repo.err")
  rc=$?
  set -e
  err=$(<"$work/fold-no-repo.err")
}
for planted in without with; do
  if [ "$planted" = with ]; then
    mkdir -p "$nr/packages/quiet/$u"
    printf 'kind: Fixd\nbody: a kind no configuration lists\n' > "$nr/packages/quiet/$u/INFRA-30-Fixd.yaml"
  fi
  no_repo_run fold-check packages/quiet
  check "fold-check, no repository, $planted a fragment: refused, naming the package it could not list" \
    "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: listing the fragments of packages/quiet at HEAD failed, so none of them was read$')" "1|true")"
done
no_repo_run fold-orphans packages/quiet
check "fold-orphans, no repository: refused, never an exit 0 over files it never read" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-orphans: listing the files HEAD holds under packages/ and plugins/ failed, so none of them was read$')" "1|true")"

# fold-check without changie: one refusal naming the tool, where rendering each fragment to find
# the refusals would report every one of them refused with `changie: command not found` inside
# the message. The command refuses before it runs anything, so an empty PATH costs it nothing;
# $BASH runs the script, which its `/usr/bin/env bash` could not find there.
mkdir -p "$work/no-tools"
set +e
out=$(cd "$rt" && env PATH="$work/no-tools" "$BASH" "$release_push" fold-check packages/sub 2>&1)
rc=$?
set -e
check "fold-check: with no changie on PATH it refuses once, naming the tool and how to install it" \
  "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" '^::error::release-push\.sh fold-check: changie is not on PATH,.*install-changie')" "1|1|true")"
check "fold-check: that refusal names no fragment" "$(is "$(contains "$out" 'INFRA-1-fine')" false)"

# A stub git, first on PATH, runs the real one, except that a command line matching the glob
# $GIT_FAIL fails as git does in a repository it cannot read; stub sort and mktemp fail when
# $TOOL_FAIL names them. Each read fold-check, fold-orphans, fold-notes and `version` make
# fails in turn and is refused by name, never read as an empty answer or a changie refusal;
# the same stubs failing nothing change nothing.
mkdir -p "$work/git-fail-bin" "$work/tool-fail-bin"
cat > "$work/git-fail-bin/git" <<'GIT'
#!/usr/bin/env bash
if [ -n "${GIT_FAIL:-}" ] && [[ $* == $GIT_FAIL ]]; then
  echo "fatal: the stub git failed: git $*" >&2
  exit 128
fi
exec "$REAL_GIT" "$@"
GIT
chmod +x "$work/git-fail-bin/git"
REAL_GIT=$(command -v git)
export REAL_GIT
for tool in sort mktemp; do
  printf '#!/usr/bin/env bash\nif [ "${TOOL_FAIL:-}" = %s ]; then echo "%s: the stub failed" >&2; exit 1; fi\nexec %q "$@"\n' \
    "$tool" "$tool" "$(command -v "$tool")" > "$work/tool-fail-bin/$tool"
  chmod +x "$work/tool-fail-bin/$tool"
done
fail_run() {
  local dir=$1 git_fail=$2 tool_fail=$3
  shift 3
  set +e
  out=$(cd "$dir" && GIT_FAIL=$git_fail TOOL_FAIL=$tool_fail \
    PATH="$work/git-fail-bin:$work/tool-fail-bin:$work/stub-bin:$PATH" "$release_push" "$@" 2>"$work/fail-run.err")
  rc=$?
  set -e
  err=$(<"$work/fail-run.err")
}
ran_changie() { contains "$err" 'the stub changie was run'; }
fail_run "$rt" 'show *' '' fold-check packages/plain
check "fold-check, git show failing in the render: refused as what failed, naming no fragment refused, changie not run" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: putting packages/plain.s \.changie\.yaml and fragments, as HEAD holds them, where changie renders them failed, so changie did not run$')|$(contains "$err" 'refuses')|$(ran_changie)" "1|true|false|false")"
fail_run "$rt" '' mktemp fold-check packages/plain
check "fold-check, mktemp failing in the render: refused as what failed, changie not run" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: making a directory to render in failed, so changie did not run$')|$(ran_changie)" "1|true|false")"
fail_run "$rt" '' '' fold-check packages/plain
check "fold-check through the stubs failing nothing: the render runs, and the stub changie's refusal names the fragment" \
  "$(is "$rc|$(ran_changie)|$(contains "$err" 'packages/plain/\.changes/unreleased/INFRA-1-plain\.yaml, where changie said: the stub changie was run')" "1|true|true")"
fail_run "$rt" '' sort fold-check packages/two
check "fold-check, sort failing over refused entries: refused naming the sort" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-check: sorting the entries of packages/two/\.changes/unreleased/ failed$')" "1|true")"
fail_run "$rt" '' sort fold-orphans packages/quiet
check "fold-orphans, sort failing over the unlisted files: refused naming the sort, never an exit 0" \
  "$(is "$rc|$(contains "$err" '^::error::release-push\.sh fold-orphans: sorting the files under packages/ and plugins/ failed$')" "1|true")"
fail_run "$rt" '' '' fold-orphans packages/quiet
check "fold-orphans through the stubs failing nothing: the unlisted files are refused, sorted, as without them" \
  "$(is "$rc|$(contains "$err" "^::error::release-push\.sh fold-orphans: packages/link/$u/INFRA-1-fine\.yaml .* at HEAD: each is under the \.changes/ of a package this command was not given")" "1|true")"
# Whether HEAD holds a package's .changie.yaml is a read too. The glob fails it under either name
# git gives it (a tree listing of the file, or a test of the object), and that failure is refused
# as what failed, never taken for a directory that is no package. A .changie.yaml whose blob git
# cannot read is still one HEAD's tree holds: the render refuses it by name, and nothing tells
# the reader to mend .github/changelog-packages.
config_read='@(ls-tree HEAD -- */.changie.yaml|cat-file -e HEAD:*/.changie.yaml)'
fail_run "$rt" "$config_read" '' fold-check packages/plain
check "cannot read whether HEAD holds the config: refused, never reported as no package" \
  "$(is "$rc|$(contains "$err" 'reading whether HEAD holds packages/plain/\.changie\.yaml failed')|$(contains "$err" 'no \.changie\.yaml')" "1|true|false")"
mb="$work/fold-missing-blob"
cp -R "$rt" "$mb"
blob=$(git -C "$mb" rev-parse HEAD:packages/plain/.changie.yaml)
rm "$mb/.git/objects/${blob:0:2}/${blob:2}"
fail_run "$mb" '' '' fold-check packages/plain
check "a config whose blob Git cannot read is refused before rendering" \
  "$(is "$rc|$(contains "$err" 'so changie did not run')|$(contains "$err" 'no \.changie\.yaml')|$(ran_changie)" "1|true|false|false")"

if command -v changie >/dev/null; then
  echo "Case: fold-check renders a package with the shipped Changie configuration"
  # The configurations above are this file's own, minimal ones; this one is the shipped file
  # itself, copied in beside fragments carrying the custom Issue field it requires, so a bad edit
  # to a real .changie.yaml fails here rather than in a release's build job; the harness's target
  # names that file in its data for this copy.
  sc="$work/fold-shipped-config"
  mkdir -p "$sc/packages/shipped/$u"
  git init -q -b main "$sc"
  identity "$sc"
  cp "$script_dir/../../packages/pi-legion/.changie.yaml" "$sc/packages/shipped/.changie.yaml"
  cat > "$sc/packages/shipped/$u/INFRA-20-Added-20260101-120000.yaml" <<'YAML'
kind: Added
body: a plain addition
time: 2026-01-01T12:00:00Z
custom:
  Issue: INFRA-20
YAML
  cat > "$sc/packages/shipped/$u/INFRA-21-Changed-20260101-130000.yaml" <<'YAML'
kind: Changed
body: |-
  a change whose entry runs
  onto a second line

  and a second paragraph
time: 2026-01-01T13:00:00Z
custom:
  Issue: INFRA-21
YAML
  mkdir -p "$sc/packages/quiet"
  cp "$sc/packages/shipped/.changie.yaml" "$sc/packages/quiet/.changie.yaml"
  git -C "$sc" add -A
  git -C "$sc" commit -qm 'feat: two valid changelog fragments'
  echo "Case: fold-check renders every fragment of a pull request's checkout and names what changie refuses"
  # The pull request's gate, over the same repository and the same shipped configuration: after
  # the merge nothing renders a fragment before the release that first ships it, so a fragment
  # changie refuses would fail that release's build job on every run until a fix merges.
  # check_run <package-dir>...: runs fold-check in that repository; leaves rc and out (combined).
  check_run() {
    set +e
    out=$(cd "$sc" && "$release_push" fold-check "$@" 2>&1)
    rc=$?
    set -e
  }
  check_run packages/shipped
  check "fold-check: a checkout whose every fragment renders exits 0, saying nothing" "$(is "$rc|$out" "0|")"
  check_run packages/shipped packages/quiet
  check "fold-check: a package with a .changie.yaml and no fragment, beside one whose fragments render, exits 0 saying nothing" "$(is "$rc|$out" "0|")"
  mkdir -p "$sc/plugins/shipped"
  cp -R "$sc/packages/shipped/." "$sc/plugins/shipped/"
  git -C "$sc" add -A
  git -C "$sc" commit -qm 'feat: a plugin package with the same two fragments'
  check_run plugins/shipped packages/shipped
  check "fold-check: a package under plugins/ renders as one under packages/ does, exiting 0 saying nothing" "$(is "$rc|$out" "0|")"
  cat > "$sc/plugins/shipped/$u/INFRA-24-Fixd-20260101-160000.yaml" <<'YAML'
kind: Fixd
body: a kind the configuration does not list
time: 2026-01-01T16:00:00Z
custom:
  Issue: INFRA-24
YAML
  git -C "$sc" add -A
  git -C "$sc" commit -qm 'feat: a plugin fragment changie refuses'
  check_run plugins/shipped
  check "fold-check: a refused fragment under plugins/ is named as one under packages/ is" \
    "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" "plugins/shipped/$u/INFRA-24-Fixd-20260101-160000\.yaml, where changie said: .*Fixd")" "1|1|true")"
  git -C "$sc" rm -rq plugins/shipped
  git -C "$sc" commit -qm 'chore: drop the plugin package'
  check_run packages/shipped=shipped-v
  check "fold-check: a tag prefix on the directory is refused: fold-check reads no release line" \
    "$(is "$rc|$(contains "$out" '^::error::release-push\.sh fold-check: package directory packages/shipped=shipped-v is not a relative path')" "1|true")"
  bad="$sc/packages/shipped/$u/INFRA-22-Fixd-20260101-140000.yaml"
  cat > "$bad" <<'YAML'
kind: Fixd
body: a kind the configuration does not list
time: 2026-01-01T14:00:00Z
custom:
  Issue: INFRA-22
YAML
  git -C "$sc" add -A
  GIT_COMMITTER_DATE=2026-01-03T12:00:00+00:00 git -C "$sc" commit -q -m "feat: a kind changie refuses"
  check_run packages/shipped
  check "fold-check: a kind the configuration does not list fails it, with one ::error:: naming that fragment and what changie said" \
    "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" "packages/shipped/$u/INFRA-22-Fixd-20260101-140000\.yaml, where changie said: .*Fixd")" "1|1|true")"
  check "fold-check: the error names no fragment changie renders" \
    "$(is "$(contains "$out" 'INFRA-20')|$(contains "$out" 'INFRA-21')" "false|false")"
  cat > "$sc/packages/shipped/$u/INFRA-23-Chnged-20260101-150000.yaml" <<'YAML'
kind: Chnged
body: another kind the configuration does not list
time: 2026-01-01T15:00:00Z
custom:
  Issue: INFRA-23
YAML
  git -C "$sc" add -A
  GIT_COMMITTER_DATE=2026-01-04T12:00:00+00:00 git -C "$sc" commit -q -m "feat: a second kind changie refuses"
  check_run packages/shipped
  check "fold-check names both refused fragments, and gives Changie's diagnostics" \
    "$(is "$rc|$(grep -c '^::error::' <<<"$out")|$(contains "$out" 'INFRA-22-Fixd')|$(contains "$out" 'INFRA-23-Chnged')" "1|1|true|true")"
fi
echo
echo "Case: fold-orphans refuses a fragment of a package it was not given"
# packages/envoy is released under envoy-v; packages/daemon, which has no .changie.yaml, is not.
ot="$work/fold-orphan"
git init -q -b main "$ot"
identity "$ot"
mkdir -p "$ot/packages/envoy/$u" "$ot/packages/daemon/$u"
printf 'kind: Added\nbody: an envoy entry\n' > "$ot/packages/envoy/$u/pr-1-envoy.yaml"
printf 'kind: Added\nbody: a daemon entry\n' > "$ot/packages/daemon/$u/pr-1-daemon.yaml"
git -C "$ot" add -A
GIT_COMMITTER_DATE=2026-07-01T12:00:00+00:00 git -C "$ot" commit -q -m "feat: two fragments"
git -C "$ot" tag envoy-v1.0.0
orphans_run() {
  set +e
  out=$(cd "$ot" && "$release_push" fold-orphans "$@" 2>"$work/fold-orphans.err")
  rc=$?
  set -e
  err=$(<"$work/fold-orphans.err")
}
orphans_run packages/envoy
before_orphans_checks=$FAIL
check "fold-orphans: the daemon's fragment is refused, with one error naming it and nothing on stdout" \
  "$(is "$rc|$out|$(grep -c "^::error::release-push\.sh fold-orphans: packages/daemon/$u/pr-1-daemon\.yaml at HEAD: " <<<"$err")" "1||1")"
check "fold-orphans: that refusal names the directories it was given and says what to do about the file" \
  "$(is "$(contains "$err" 'here packages/envoy,')|$(contains "$err" 'remove it, or give its package a \.changie\.yaml and a CHANGELOG\.md and add it to \.github/changelog-packages$')" "true|true")"
if [ "$FAIL" -gt "$before_orphans_checks" ]; then
  printf '    rc=%s\n    stdout=%q\n    stderr=%q\n' "$rc" "$out" "$err"
fi
git -C "$ot" rm -q "packages/daemon/$u/pr-1-daemon.yaml"
GIT_COMMITTER_DATE=2026-07-02T12:00:00+00:00 git -C "$ot" commit -q -m "chore: remove the daemon fragment"
orphans_run packages/envoy
check "fold-orphans: with the file removed in a commit, it exits 0 saying nothing" "$(is "$rc|$out|$err" "0||")"
mkdir -p "$ot/packages/daemon/$u"
printf 'kind: Added\nbody: uncommitted\n' > "$ot/packages/daemon/$u/pr-2-daemon.yaml"
orphans_run packages/envoy
check "fold-orphans: a file under .changes/ in the working tree alone is not refused" "$(is "$rc|$out|$err" "0||")"
rm -r "$ot/packages/daemon/.changes"
# Anywhere under .changes/, not only in unreleased/: no release reads anything of that package.
mkdir -p "$ot/packages/daemon/.changes"
printf 'A header\n' > "$ot/packages/daemon/.changes/header.tpl.md"
git -C "$ot" add -A
GIT_COMMITTER_DATE=2026-07-03T12:00:00+00:00 git -C "$ot" commit -q -m "chore: a daemon .changes file"
orphans_run packages/envoy
check "fold-orphans: a file under .changes/ outside unreleased/ is refused too" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh fold-orphans: packages/daemon/\.changes/header\.tpl\.md at HEAD: ")" "1||true")"
git -C "$ot" rm -rq packages/daemon/.changes
GIT_COMMITTER_DATE=2026-07-04T12:00:00+00:00 git -C "$ot" commit -q -m "chore: remove the daemon .changes file"
mkdir -p "$ot/plugins/pi-thing/$u"
printf 'kind: Added\nbody: a plugin entry\n' > "$ot/plugins/pi-thing/$u/pr-3-pi-thing.yaml"
git -C "$ot" add -A
GIT_COMMITTER_DATE=2026-07-05T12:00:00+00:00 git -C "$ot" commit -q -m "feat: a plugin fragment"
orphans_run packages/envoy
check "fold-orphans: a fragment of a plugin package under plugins/ it was not given is refused" \
  "$(is "$rc|$out|$(contains "$err" "^::error::release-push\.sh fold-orphans: plugins/pi-thing/$u/pr-3-pi-thing\.yaml at HEAD: ")" "1||true")"
orphans_run packages/envoy plugins/pi-thing
check "fold-orphans: given that plugin package's directory, it exits 0 saying nothing" "$(is "$rc|$out|$err" "0||")"
orphans_run packages/envoy plugins/other
check "fold-orphans: another plugins/ directory does not stand for it" \
  "$(is "$rc|$(contains "$err" "plugins/pi-thing/$u/pr-3-pi-thing\.yaml at HEAD: ")" "1|true")"
orphans_run
check "fold-orphans: no package directory is refused" \
  "$(is "$rc|$out|$(contains "$err" '^::error::release-push\.sh fold-orphans: no package directory given')" "1||true")"

summary "release-push.sh and release workflow publishers"
