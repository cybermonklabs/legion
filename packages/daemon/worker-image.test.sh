#!/usr/bin/env bash
# packages/daemon/worker-image.test.sh
#
# Tests worker-image.sh, which sets the four build arguments of //packages/daemon:worker_image and
# then runs the target's build. A stand-in `docker` first on PATH records its arguments, its working
# directory and the LEGION_REVISION, LEGION_CONTRACT_ORDER, PI_LEGION_VERSION and PI_ENVOY_VERSION
# it was given (the word `unset` for one it was not given), and exits with DOCKER_STATUS, so no
# image is built. The contract order comes from the real
# scripts/daemon-contract-order.sh, over the history of a scratch origin of this test's own. Its main
# adds entry B, then entry A, whose id is earlier. Its branch `change` adds entry C. So the merge
# order of `change` is B, A, C, which no order by id gives. Each case runs the script in a clone of
# that origin, at the branch, started from another directory:
#
#   1. in a whole clone, it exports LEGION_REVISION=<HEAD> and
#      LEGION_CONTRACT_ORDER=v1:<B>,<A>,<C>, the stamp of HEAD, and PI_LEGION_VERSION and
#      PI_ENVOY_VERSION each empty, since its environment holds neither, as worker-image.yaml's
#      build gets them outside a release; it prints all four, runs the command it is given,
#      unchanged, from the clone's root, and exits 0; with no WORKER_IMAGE_CACHE_DIGEST, it adds
#      no cache source and prints one line saying so;
#   2. the command's failure is its failure: the stand-in exits 4, and so does the script;
#   3. in a shallow clone, as actions/checkout leaves a leg's checkout, it fetches nothing: it exits
#      1 naming LEGION_CONTRACT_ORDER, passes on the order script's reason, and the clone stays
#      shallow;
#   4. once that clone holds HEAD's whole history, fetched as a leg's history step fetches it,
#      it sets the same stamp;
#   5. in a clone without refs/remotes/origin/main, the order script fails, and the script exits 1
#      naming LEGION_CONTRACT_ORDER;
#   6. where the order script prints no stamp, it exits 1 naming LEGION_CONTRACT_ORDER;
#   7. in a directory that is no checkout, it exits 1 naming LEGION_REVISION;
#   8. with no command, it exits 2;
#   9. where its environment holds the plugin pair a release resolved, it passes each on unchanged;
#  10. where WORKER_IMAGE_CACHE_DIGEST is a sha256 digest and GITHUB_REPOSITORY names the
#      repository, it appends --cache-from and ghcr.io/<GITHUB_REPOSITORY>/worker-image-cache at that
#      digest to the command, and prints it; a repository of another name gives that name's path;
#  11. where WORKER_IMAGE_CACHE_DIGEST is anything else, a tag among them, it runs the command
#      unchanged and prints one line naming the value;
#  12. where GITHUB_REPOSITORY is unset, or holds a character buildx's --cache-from list would read
#      (`,` `=` `@`), it runs the command unchanged and prints one line saying so;
#  13. the build imports a restored local BuildKit cache, with or without a registry cache,
#      and omits the local import when no restored index is present.
# In each failing case the command does not run.
#
# It prints a PASS: or FAIL: line per property and then `worker-image.test.sh: passed` or
# `worker-image.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/daemon/worker-image.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-image-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

# git reads no configuration of the machine or the user, every commit carries one fixed identity,
# and git looks for no repository above the scratch directory.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Image test' GIT_AUTHOR_EMAIL=image-test@example.invalid
export GIT_COMMITTER_NAME='Image test' GIT_COMMITTER_EMAIL=image-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"
unset LEGION_REVISION LEGION_CONTRACT_ORDER PI_LEGION_VERSION PI_ENVOY_VERSION \
  WORKER_IMAGE_CACHE_DIGEST GITHUB_REPOSITORY LEGION_WORKER_TAR_CACHE

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

mkdir -p "$work/bin"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$DOCKER_LOG"
printf 'dir=%s\nLEGION_REVISION=%s\nLEGION_CONTRACT_ORDER=%s\nPI_LEGION_VERSION=%s\nPI_ENVOY_VERSION=%s\n' \
  "$PWD" "${LEGION_REVISION-unset}" "${LEGION_CONTRACT_ORDER-unset}" \
  "${PI_LEGION_VERSION-unset}" "${PI_ENVOY_VERSION-unset}" >"$DOCKER_ENV"
exit "${DOCKER_STATUS:-0}"
EOF
chmod +x "$work/bin/docker"

# The origin: the two scripts at their repository paths, main's two entries, and the branch's one.
readonly api=packages/daemon/internal/api
readonly B=20261102000000 A=20261101000000 C=20261103000000
origin="$work/origin"
git init -q -b main "$origin"
mkdir -p "$origin/packages/daemon" "$origin/scripts" "$origin/$api"
cp "$root/packages/daemon/worker-image.sh" "$origin/packages/daemon/worker-image.sh"
cp "$root/scripts/daemon-contract-order.sh" "$origin/scripts/daemon-contract-order.sh"
git -C "$origin" add -A
git -C "$origin" commit -q -m 'the scripts'
entry() { # <message> <file>
  printf 'package api\n' >"$origin/$api/$2"
  git -C "$origin" add "$api/$2"
  git -C "$origin" commit -q -m "$1"
}
entry 'main adds B' "contract_${B}_bee.go"
entry 'main adds A' "contract_${A}_ay.go"
git -C "$origin" checkout -q -b change
entry 'change adds C' "contract_${C}_sea.go"
git -C "$origin" checkout -q main
change=$(git -C "$origin" rev-parse change)
stamp="v1:$B,$A,$C"
# clone <name> [shallow]: a clone of the origin at the branch change, with main as
# refs/remotes/origin/main, as a CI leg's checkout holds the change base there. A shallow one holds
# the branch's commit and main's alone, one commit deep each, as actions/checkout leaves a checkout
# and the leg's fetch of the change base adds the base.
clone() {
  local dir="$work/$1"
  if [ "${2:-}" = shallow ]; then
    git clone -q --depth 1 --branch change "file://$origin" "$dir"
    git -C "$dir" fetch -q --depth 1 origin main:refs/remotes/origin/main
  else
    git clone -q --branch change "file://$origin" "$dir"
  fi
  echo "$dir"
}

# run <case> <dir> [<VAR=value>...] -- [<command>...]: the directory's script, from $work.
run() {
  local case=$1 dir=$2
  shift 2
  local -a env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  rm -f "$work/$case.log" "$work/$case.env"
  set +e
  (cd "$work" && env PATH="$work/bin:$PATH" DOCKER_LOG="$work/$case.log" DOCKER_ENV="$work/$case.env" "${env[@]}" \
    bash "$dir/packages/daemon/worker-image.sh" "$@") >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
}
ran() { [ -e "$work/$1.log" ] && echo true || echo false; }
given() { sed -n "s/^$2=//p" "$work/$1.env" 2>/dev/null; }
# gave <case> <line>: true when the stand-in recorded exactly that line, so `NAME=` is an empty
# value it was given, not one it was not given (`NAME=unset`) or a missing record.
gave() { grep -qxF -- "$2" "$work/$1.env" 2>/dev/null && echo true || echo false; }
# printed <case> <line>: true when the script's output holds exactly that line.
printed() { grep -qxF -- "$2" "$work/$1.out" && echo true || echo false; }

build=(docker buildx build --build-arg LEGION_REVISION --build-arg LEGION_CONTRACT_ORDER
  --build-arg PI_LEGION_VERSION --build-arg PI_ENVOY_VERSION .)

echo "case 1: a whole clone sets the commit and its contract order"
dir=$(clone whole)
run whole "$dir" -- "${build[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "the command runs with its arguments unchanged" \
  "$(is "$(cat "$work/whole.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
  "docker got $(tr '\n' ' ' <"$work/whole.log" 2>/dev/null)"
check "LEGION_REVISION is HEAD" "$(is "$(given whole LEGION_REVISION)" "$change")" "got $(given whole LEGION_REVISION)"
check "LEGION_CONTRACT_ORDER is HEAD's stamp in main's merge order, v1:B,A,C" \
  "$(is "$(given whole LEGION_CONTRACT_ORDER)" "$stamp")" "got $(given whole LEGION_CONTRACT_ORDER)"
check "the command runs from the clone's root, though the script was started elsewhere" \
  "$(is "$(given whole dir)" "$(cd "$dir" && pwd)")" "got $(given whole dir)"
check "it prints both values" \
  "$(is "$(holds "$out" "LEGION_REVISION=$change") $(holds "$out" "LEGION_CONTRACT_ORDER=$stamp")" "true true")" "stdout $out"
check "PI_LEGION_VERSION and PI_ENVOY_VERSION are each given, empty" \
  "$(is "$(gave whole PI_LEGION_VERSION=) $(gave whole PI_ENVOY_VERSION=)" "true true")" \
  "docker got $(grep '^PI_' "$work/whole.env" 2>/dev/null | tr '\n' ' ')"
check "it prints both plugin versions, empty" \
  "$(is "$(printed whole 'worker-image.sh: PI_LEGION_VERSION=') $(printed whole 'worker-image.sh: PI_ENVOY_VERSION=')" "true true")" \
  "stdout $out"
check "it prints that no registry cache is read, and why" \
  "$(printed whole "worker-image.sh: no registry cache: WORKER_IMAGE_CACHE_DIGEST is empty (a CI leg sets it from the digest main's worker-image.yaml build saved)")" \
  "stdout $out"

echo "case 2: the command's failure is the script's"
run failing "$dir" DOCKER_STATUS=4 -- "${build[@]}"
check "exits 4, the command's status" "$(is "$status" 4)" "exit $status, stderr $err"

echo "case 3: a shallow clone, which the script does not fetch into"
dir=$(clone shallow shallow)
check "the clone starts shallow" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)" "not shallow"
run shallow "$dir" -- "${build[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status, stdout $out"
check "names LEGION_CONTRACT_ORDER and the order script" \
  "$(holds "$err" "LEGION_CONTRACT_ORDER cannot be set: scripts/daemon-contract-order.sh --stamp $change failed")" "stderr $err"
check "passes on the order script's reason: the clone is shallow" "$(holds "$err" "it is shallow there")" "stderr $err"
check "the clone stays shallow" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)" "no longer shallow"
check "the command does not run" "$(is "$(ran shallow)" false)" "docker ran"

echo "case 4: the same clone, after a leg's history step fetched HEAD's whole history"
git -C "$dir" fetch -q --no-tags --filter=blob:none --unshallow origin "$change"
run fetched "$dir" -- "${build[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "LEGION_CONTRACT_ORDER is the same stamp" "$(is "$(given fetched LEGION_CONTRACT_ORDER)" "$stamp")" \
  "got $(given fetched LEGION_CONTRACT_ORDER), stderr $err"
check "LEGION_REVISION is HEAD" "$(is "$(given fetched LEGION_REVISION)" "$change")" "got $(given fetched LEGION_REVISION)"

echo "case 5: a clone without refs/remotes/origin/main"
dir=$(clone mainless)
git -C "$dir" update-ref -d refs/remotes/origin/main
run mainless "$dir" -- "${build[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names LEGION_CONTRACT_ORDER and the order script" \
  "$(holds "$err" "LEGION_CONTRACT_ORDER cannot be set: scripts/daemon-contract-order.sh --stamp $change failed")" "stderr $err"
check "passes on the order script's reason" "$(holds "$err" "refs/remotes/origin/main names no commit")" "stderr $err"
check "the command does not run" "$(is "$(ran mainless)" false)" "docker ran"

echo "case 6: an order script that prints no stamp"
dir=$(clone silent)
printf '#!/usr/bin/env bash\nexit 0\n' >"$dir/scripts/daemon-contract-order.sh"
run silent "$dir" -- "${build[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names LEGION_CONTRACT_ORDER and the missing stamp" \
  "$(holds "$err" "LEGION_CONTRACT_ORDER cannot be set: scripts/daemon-contract-order.sh --stamp $change printed no stamp")" "stderr $err"
check "the command does not run" "$(is "$(ran silent)" false)" "docker ran"

echo "case 7: a directory that is no checkout"
dir="$work/plain"
mkdir -p "$dir/packages/daemon" "$dir/scripts"
cp "$root/packages/daemon/worker-image.sh" "$dir/packages/daemon/worker-image.sh"
cp "$root/scripts/daemon-contract-order.sh" "$dir/scripts/daemon-contract-order.sh"
run plain "$dir" -- "${build[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names LEGION_REVISION and the missing HEAD commit" \
  "$(holds "$err" "LEGION_REVISION cannot be set: $(cd "$dir" && pwd) has no HEAD commit")" "stderr $err"
check "the command does not run" "$(is "$(ran plain)" false)" "docker ran"

echo "case 8: no command"
run bare "$work/whole" --
check "exits 2" "$(is "$status" 2)" "exit $status"
check "prints its usage" "$(holds "$err" "usage: worker-image.sh")" "stderr $err"

echo "case 9: an environment that holds the plugin pair a release resolved"
run pair "$work/whole" PI_LEGION_VERSION=0.4.0 PI_ENVOY_VERSION=0.5.0 -- "${build[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "PI_LEGION_VERSION is the run's 0.4.0" "$(is "$(given pair PI_LEGION_VERSION)" 0.4.0)" \
  "got $(given pair PI_LEGION_VERSION)"
check "PI_ENVOY_VERSION is the run's 0.5.0" "$(is "$(given pair PI_ENVOY_VERSION)" 0.5.0)" \
  "got $(given pair PI_ENVOY_VERSION)"
check "it prints both plugin versions" \
  "$(is "$(printed pair 'worker-image.sh: PI_LEGION_VERSION=0.4.0') $(printed pair 'worker-image.sh: PI_ENVOY_VERSION=0.5.0')" "true true")" \
  "stdout $out"
check "LEGION_REVISION and LEGION_CONTRACT_ORDER are still HEAD and its stamp" \
  "$(is "$(given pair LEGION_REVISION) $(given pair LEGION_CONTRACT_ORDER)" "$change $stamp")" \
  "got $(given pair LEGION_REVISION) $(given pair LEGION_CONTRACT_ORDER)"

echo "case 10: a cache digest, which the build reads by digest"
digest=sha256:$(printf 'a%.0s' $(seq 64))
run cached "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$digest" GITHUB_REPOSITORY=cybermonklabs/legion -- "${build[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "the command runs with --cache-from and the registry cache at that digest appended" \
  "$(is "$(cat "$work/cached.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}" --cache-from \
    "type=registry,ref=ghcr.io/cybermonklabs/legion/worker-image-cache@$digest")")" \
  "docker got $(tr '\n' ' ' <"$work/cached.log" 2>/dev/null)"
check "it prints the reference it reads" \
  "$(printed cached "worker-image.sh: registry cache ghcr.io/cybermonklabs/legion/worker-image-cache@$digest, the digest WORKER_IMAGE_CACHE_DIGEST names")" \
  "stdout $out"
run moved "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$digest" GITHUB_REPOSITORY=new-owner/new-name -- "${build[@]}"
check "a repository of another name reads that name's cache repository" \
  "$(is "$(tail -n 1 "$work/moved.log" 2>/dev/null)" "type=registry,ref=ghcr.io/new-owner/new-name/worker-image-cache@$digest")" \
  "docker got $(tr '\n' ' ' <"$work/moved.log" 2>/dev/null)"

echo "case 11: a value that is no digest, a tag among them"
for value in main "ghcr.io/cybermonklabs/legion/worker-image-cache:main" "sha256:$(printf 'a%.0s' $(seq 63))"; do
  run tagged "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$value" -- "${build[@]}"
  check "exits 0 for '$value'" "$(is "$status" 0)" "exit $status, stderr $err"
  check "the command runs unchanged for '$value'" \
    "$(is "$(cat "$work/tagged.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
    "docker got $(tr '\n' ' ' <"$work/tagged.log" 2>/dev/null)"
  check "it prints one line naming '$value'" \
    "$(printed tagged "worker-image.sh: no registry cache: WORKER_IMAGE_CACHE_DIGEST is '$value', not sha256:<64 hex digits>")" \
    "stdout $out"
done
# Two digests on two lines: the anchors hold the whole value, so neither line passes alone.
run twolines "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$digest"$'\n'"$digest" GITHUB_REPOSITORY=cybermonklabs/legion -- "${build[@]}"
check "two digests on two lines: the command runs unchanged" \
  "$(is "$(cat "$work/twolines.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
  "docker got $(tr '\n' ' ' <"$work/twolines.log" 2>/dev/null)"

echo "case 12: a digest with no GITHUB_REPOSITORY"
run norepo "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$digest" -- "${build[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "the command runs unchanged" \
  "$(is "$(cat "$work/norepo.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
  "docker got $(tr '\n' ' ' <"$work/norepo.log" 2>/dev/null)"
check "it prints one line saying why" \
  "$(printed norepo "worker-image.sh: no registry cache: GITHUB_REPOSITORY is '', not <owner>/<name>")" \
  "stdout $out"
run csvrepo "$work/whole" WORKER_IMAGE_CACHE_DIGEST="$digest" GITHUB_REPOSITORY='o/n@sha256:x,k=v' -- "${build[@]}"
check "a repository name holding @ , = : the command runs unchanged" \
  "$(is "$(cat "$work/csvrepo.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
  "docker got $(tr '\n' ' ' <"$work/csvrepo.log" 2>/dev/null)"
check "it prints one line naming that value" \
  "$(printed csvrepo "worker-image.sh: no registry cache: GITHUB_REPOSITORY is 'o/n@sha256:x,k=v', not <owner>/<name>")" \
  "stdout $out"

echo "case 13: restore only a local BuildKit cache that is present"
mkdir -p "$work/tar cache"
printf '{"schemaVersion":2,"manifests":[]}\n' >"$work/tar cache/index.json"
run warm "$work/whole" "LEGION_WORKER_TAR_CACHE=$work/tar cache" -- "${build[@]}"
check "the build imports the local cache and keeps its build arguments and context" \
  "$(is "$(cat "$work/warm.log" 2>/dev/null)" "$(printf '%s\n' buildx build --cache-from \
    "type=local,src=$work/tar cache" "${build[@]:3}")")" "docker got $(cat "$work/warm.log" 2>/dev/null)"
run both "$work/whole" "LEGION_WORKER_TAR_CACHE=$work/tar cache" \
  WORKER_IMAGE_CACHE_DIGEST="$digest" GITHUB_REPOSITORY=cybermonklabs/legion -- "${build[@]}"
check "the build imports both caches when both are present" \
  "$(is "$(cat "$work/both.log" 2>/dev/null)" "$(printf '%s\n' buildx build --cache-from \
    "type=local,src=$work/tar cache" "${build[@]:3}" --cache-from \
    "type=registry,ref=ghcr.io/cybermonklabs/legion/worker-image-cache@$digest")")" \
  "docker got $(cat "$work/both.log" 2>/dev/null)"
run missing "$work/whole" "LEGION_WORKER_TAR_CACHE=$work/missing" -- "${build[@]}"
check "the build still runs without an import on a cache miss" \
  "$(is "$(cat "$work/missing.log" 2>/dev/null)" "$(printf '%s\n' "${build[@]:1}")")" \
  "docker got $(cat "$work/missing.log" 2>/dev/null)"

if [ "$failed" -eq 0 ]; then
  echo "worker-image.test.sh: passed"
else
  echo "worker-image.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
