#!/usr/bin/env bash
# bazel/images/build-offline.test.sh
#
# Tests build-offline.sh, the Dockerfile build of the image targets that build in a requires-docker
# test's Docker. A stand-in `docker` first on PATH answers `image inspect` for the tags HELD lists,
# and for `buildx build` records its arguments and, for each local named context, how many links
# the tree it names holds, then exits with BUILD_STATUS; no image is built. Each case runs the
# script from a scratch tree holding a Dockerfile:
#
#   1. each FROM of ghcr.io/cybermonklabs/legion/ci by digest is read from the loaded tag ending in
#      that digest's first eight hex, passed as --build-context <reference>=docker-image://<tag>,
#      while a FROM of a stage or of scratch is passed nothing; docker runs `buildx build --load
#      --provenance=false --tag <tag>`, those contexts, then the script's arguments in order;
#   2. a named context written ${TEST_SRCDIR}/${NAME} reaches docker with both values, and a tree of
#      links reaches it as a copy of real files, while a tree of real files reaches it as itself;
#   3. a FROM by digest no loaded tag ends in, 4. a FROM of another image, 5. a loaded tag this
#      Docker does not hold, and 6. a context naming an unset variable each exit 1 naming the
#      cause, and docker builds nothing;
#   7. docker's failure is the script's;
#   8. without --tag and its value it exits 2.
#
# It prints a PASS: or FAIL: line per property and then `build-offline.test.sh: passed` or
# `build-offline.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: bazel/images/build-offline.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
script="$root/bazel/images/build-offline.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/build-offline-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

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

registry=ghcr.io/cybermonklabs/legion/ci
go_digest=sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb
run_digest=sha256:fa6cbf442dd04a1a498fd5f9f9b2f2f3e407d399c00689c82baf039ace2128e8
go_tag=$registry:golang-1.27.3-alpine-d200d2dd
run_tag=$registry:debian-trixie-git-fa6cbf44
# A tag of another digest whose name holds the eight hex elsewhere, which no FROM may match.
decoy_tag=$registry:d200d2dd-decoy-0a1b2c3d

mkdir -p "$work/bin"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
if [ "$1 $2" = "image inspect" ]; then
  grep -Fxq -- "$3" <<<"$HELD"
  exit
fi
[ "$1 $2" = "buildx build" ] || exit 64
printf '%s\n' "$@" >"$DOCKER_LOG"
previous=
for word in "$@"; do
  if [ "$previous" = --build-context ]; then
    source=${word#*=}
    case $source in
      *://*) ;;
      *) printf '%s links=%s\n' "${word%%=*}" "$(find "$source" -type l | wc -l)" >>"$DOCKER_LOG.contexts" ;;
    esac
  fi
  previous=$word
done
exit "${BUILD_STATUS:-0}"
EOF
chmod +x "$work/bin/docker"

# tree <name> <Dockerfile text>: a directory holding the Dockerfile at docker/app.Dockerfile.
tree() {
  local dir="$work/$1"
  mkdir -p "$dir/docker"
  printf '%s\n' "$2" >"$dir/docker/app.Dockerfile"
  echo "$dir"
}

# run <case> <tree> [<VAR=value>...] -- [<argument>...]: the script from the tree's root.
run() {
  local case=$1 dir=$2
  shift 2
  local -a env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  rm -f "$work/$case".*
  set +e
  (cd "$dir" && env PATH="$work/bin:$PATH" TEST_TMPDIR="$work" DOCKER_LOG="$work/$case.log" \
    HELD="$go_tag"$'\n'"$run_tag"$'\n'"$decoy_tag" \
    LEGION_BUILD_BASE_TAGS="$decoy_tag $go_tag $run_tag" "${env[@]}" \
    bash "$script" "$@") >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
  log=$(cat "$work/$case.log" 2>/dev/null || true)
  contexts=$(cat "$work/$case.log.contexts" 2>/dev/null || true)
}

stages="FROM scratch AS modules
FROM $registry@$go_digest AS build
RUN --mount=type=bind,from=modules,target=/modules go build ./...
FROM build AS again
FROM --platform=linux/amd64 $registry@$run_digest
COPY --from=again /out /out"

echo "case 1: each FROM by digest is read from its loaded tag"
dir=$(tree mapped "$stages")
args=(--file docker/app.Dockerfile --build-arg GOPROXY=off .)
run mapped "$dir" -- --tag app:test "${args[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "docker runs buildx build --load --provenance=false --tag, both bases' contexts, then the arguments" \
  "$(is "$log" "$(printf '%s\n' buildx build --load --provenance=false --tag app:test \
    --build-context "$registry@$go_digest=docker-image://$go_tag" \
    --build-context "$registry@$run_digest=docker-image://$run_tag" "${args[@]}")")" \
  "docker got $(tr '\n' ' ' <<<"$log")"
check "says it read two bases from loaded tags" "$(holds "$out" "built app:test from docker/app.Dockerfile, with 2 base image(s) read from loaded tags")" "stdout $out"

echo "case 2: a named context from the runfiles"
mkdir -p "$work/runfiles/mods" "$work/real/mods" "$work/runfiles/plain"
printf 'module zip\n' >"$work/real/mods/a.zip"
ln -s "$work/real/mods/a.zip" "$work/runfiles/mods/a.zip"
printf 'real\n' >"$work/runfiles/plain/b.zip"
dir=$(tree contexts "$stages")
run contexts "$dir" TEST_SRCDIR="$work/runfiles" TREE=mods -- --tag app:test \
  --build-context 'modules=${TEST_SRCDIR}/${TREE}' '--build-context=plain=${TEST_SRCDIR}/plain' \
  --file docker/app.Dockerfile .
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "a tree of links reaches docker as a tree of real files" "$(holds "$contexts" "modules links=0")" "contexts $contexts"
check "and not as the runfiles tree itself" \
  "$(is "$(grep -Fxc -- "modules=$work/runfiles/mods" <<<"$log" || true)" 0)" "docker got $(tr '\n' ' ' <<<"$log")"
check "a tree of real files reaches docker as itself" "$(holds "$log" "plain=$work/runfiles/plain")" \
  "docker got $(tr '\n' ' ' <<<"$log")"

echo "case 3: a FROM by digest no loaded tag ends in"
dir=$(tree unloaded "FROM $registry@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
run unloaded "$dir" -- --tag app:test --file docker/app.Dockerfile .
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the line and the eight hex" \
  "$(holds "$err" "docker/app.Dockerfile:1: FROM $registry@sha256:0123456789abcdef")" "stderr $err"
check "and the missing tag ending" "$(holds "$err" "ending in -01234567")" "stderr $err"
check "docker builds nothing" "$(is "$log" "")" "docker got $log"

echo "case 4: a FROM of another image"
dir=$(tree foreign "FROM debian:trixie-slim")
run foreign "$dir" -- --tag app:test --file docker/app.Dockerfile .
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the line" "$(holds "$err" "docker/app.Dockerfile:1: FROM debian:trixie-slim names an image this build cannot read")" "stderr $err"
check "docker builds nothing" "$(is "$log" "")" "docker got $log"

echo "case 5: a loaded tag this Docker does not hold"
dir=$(tree unheld "FROM $registry@$run_digest")
run unheld "$dir" HELD="$go_tag" -- --tag app:test --file docker/app.Dockerfile .
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the tag" "$(holds "$err" "$run_tag, which this Docker does not hold")" "stderr $err"
check "docker builds nothing" "$(is "$log" "")" "docker got $log"

echo "case 6: a named context naming an unset variable"
dir=$(tree unset "$stages")
run unset "$dir" TEST_SRCDIR="$work/runfiles" -- --tag app:test --build-context 'modules=${TEST_SRCDIR}/${NOT_SET_ANYWHERE}' \
  --file docker/app.Dockerfile .
check "exits 1" "$(is "$status" 1)" "exit $status"
check "and stops there, naming no later cause" "$(is "$(holds "$err" "no file or directory")" false)" "stderr $err"
check "names the variable" "$(holds "$err" "names \${NOT_SET_ANYWHERE}, which this test's environment does not set")" "stderr $err"
check "docker builds nothing" "$(is "$log" "")" "docker got $log"

echo "case 7: docker's failure"
dir=$(tree failing "$stages")
run failing "$dir" BUILD_STATUS=3 -- --tag app:test --file docker/app.Dockerfile .
check "exits with docker's status" "$(is "$status" 3)" "exit $status"

echo "case 8: no tag"
run usage "$dir" -- --file docker/app.Dockerfile .
check "exits 2" "$(is "$status" 2)" "exit $status"
check "docker builds nothing" "$(is "$log" "")" "docker got $log"

total=$((passed + failed))
if [ "$failed" -ne 0 ]; then
  echo "build-offline.test.sh: failed ($failed of $total)"
  exit 1
fi
echo "build-offline.test.sh: passed"
