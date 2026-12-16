#!/usr/bin/env bash
# Tests for relock.sh. Its pins verb runs in a scratch tree that holds copies of relock.sh and
# scripts/check-pins-locks.sh at their repository paths, so relock finds the root and the gate as
# it does in a checkout. The first URL of each template is a file:// URL through an ARG, to a
# payload of this test's own, so curl reads no network; each template's second URL is on
# example.invalid, which resolves nowhere, so a relock that fetched more than the first URL fails.
#
# Run from anywhere: bash packages/daemon/docker/relock.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$script_dir/../../..
# shellcheck source=.github/scripts/test-lib.sh
source "$repository/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
root=$work/root
upstream=$work/upstream
docker=$root/packages/daemon/docker
lock=$docker/pins/fetch-a.lock
mkdir -p "$docker/pins" "$root/scripts" "$upstream"

echo 'case: the scripts under test are there'
present=true
for script in "$script_dir/relock.sh" "$repository/scripts/check-pins-locks.sh"; do
  [ -f "$script" ] || present=false
done
check 'relock.sh and scripts/check-pins-locks.sh exist' "$present"
if [ "$present" != true ]; then summary 'relock.sh'; fi
cp "$script_dir/relock.sh" "$docker/relock.sh"
cp "$repository/scripts/check-pins-locks.sh" "$root/scripts/check-pins-locks.sh"
chmod +x "$docker/relock.sh" "$root/scripts/check-pins-locks.sh"

# The payloads. X is the checksum of a-1.tar, which the ARG and the old row hold; Y is the
# checksum of a-2.tar, the file A_VERSION=2 names, which relock must fetch and write.
printf 'a-1 payload\n' >"$upstream/a-1.tar"
printf 'a-2 payload\n' >"$upstream/a-2.tar"
printf 'b payload\n' >"$upstream/b.tar"
X=$(sha256sum <"$upstream/a-1.tar" | cut -d' ' -f1)
Y=$(sha256sum <"$upstream/a-2.tar" | cut -d' ' -f1)
b256=$(sha256sum <"$upstream/b.tar" | cut -d' ' -f1)
b512=$(sha512sum <"$upstream/b.tar" | cut -d' ' -f1)
old512=$(printf 'old b payload\n' | sha512sum | cut -d' ' -f1)

# dockerfile <A_SHA256> <B_PACKAGE_SHA512> [<A_VERSION>]: writes the scratch tree's Dockerfile.
dockerfile() {
  printf '%s\n' 'FROM scratch' "ARG UPSTREAM=file://$upstream" "ARG A_VERSION=${3:-2}" \
    "ARG A_SHA256=$1" "ARG B_PACKAGE_SHA512=$2" >"$docker/worker.Dockerfile"
}
dockerfile "$X" "$old512"
# shellcheck disable=SC2016 # the ${...} are the lock's templates, for the gate to expand
printf '%s\n' '# pins-lock-v1' \
  '# fetch-a: this comment stays where it is.' \
  '# template a.tar A_SHA256 ${UPSTREAM}/a-${A_VERSION}.tar https://example.invalid/a-${A_VERSION}.tar' \
  '# template b.tgz B_PACKAGE_SHA512 ${UPSTREAM}/b.tar' \
  '' \
  "a.tar sha256:$X file://$upstream/a-1.tar https://example.invalid/a-1.tar" \
  "b.tgz sha256:$X,sha512:$old512 file://$upstream/b.tar" >"$lock"

# relock <argument>...: runs relock.sh from /, so it finds the root from its own path and not from
# the current directory. Sets status and output (stdout and stderr together).
relock() {
  set +e
  output=$(cd / && "$docker/relock.sh" "$@" 2>&1)
  status=$?
  set -e
}

# gate: runs the gate from the root, as a person does after relock.
gate() {
  set +e
  output=$(cd "$root" && scripts/check-pins-locks.sh packages/daemon/docker/worker.Dockerfile \
    packages/daemon/docker/pins/fetch-a.lock 2>&1)
  status=$?
  set -e
}

has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

row_a="a.tar sha256:$Y file://$upstream/a-2.tar https://example.invalid/a-2.tar"
row_b="b.tgz sha256:$b256,sha512:$b512 file://$upstream/b.tar"
remedy_a="packages/daemon/docker/pins/fetch-a.lock:6: a.tar: the lock holds sha256:$Y, and A_SHA256 is $X: set A_SHA256 to the checksum relock fetched"
remedy_b="packages/daemon/docker/pins/fetch-a.lock:7: b.tgz: the lock holds sha512:$b512, and B_PACKAGE_SHA512 is $old512: set B_PACKAGE_SHA512 to the checksum relock fetched"
# shellcheck disable=SC2016 # the ${...} are the lock's templates, kept as relock found them
expected_lock=$(printf '%s\n' '# pins-lock-v1' \
  '# fetch-a: this comment stays where it is.' \
  '# template a.tar A_SHA256 ${UPSTREAM}/a-${A_VERSION}.tar https://example.invalid/a-${A_VERSION}.tar' \
  '# template b.tgz B_PACKAGE_SHA512 ${UPSTREAM}/b.tar' \
  '' "$row_a" "$row_b")

echo 'case: relock_pins_writes_the_fetched_checksum'
relock pins fetch-a
check 'exits 0' "$(is "$status" 0)"
check 'keeps the header, the comment and the templates, and writes each row in template order' \
  "$(is "$(<"$lock")" "$expected_lock")"
check 'writes the checksum of the bytes it fetched, with every expanded URL' "$(has_line "$(<"$lock")" "$row_a")"
check 'writes sha256 and sha512 for an ARG that ends in _SHA512' "$(has_line "$(<"$lock")" "$row_b")"
check 'never copies the ARG'"'"'s value into the lock' "$(is "$(contains "$(<"$lock")" "$X")" false)"
check 'prints the rows it wrote' "$(has_line "$output" "  $row_a")"
check 'prints a line saying to set A_SHA256 to the fetched checksum' "$(has_line "$output" "$remedy_a")"
check 'prints a line saying to set B_PACKAGE_SHA512 to the fetched checksum' "$(has_line "$output" "$remedy_b")"

echo 'case: the gate then fails, naming each ARG and the remedy'
gate
check 'exits 1' "$(is "$status" 1)"
check 'names A_SHA256 and the remedy' "$(has_line "$output" "$remedy_a")"
check 'names B_PACKAGE_SHA512 and the remedy' "$(has_line "$output" "$remedy_b")"

echo 'case: with each ARG set to the checksum relock fetched, the gate passes'
dockerfile "$Y" "$b512"
gate
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$output" 'pins locks: 1 locks, 2 files, each held to its ARG')"

echo 'case: a second relock of an unchanged upstream writes the same lock'
relock pins fetch-a
check 'exits 0' "$(is "$status" 0)"
check 'leaves the lock as it was' "$(is "$(<"$lock")" "$expected_lock")"
check 'prints the gate'"'"'s summary, no remedy' "$(has_line "$output" 'pins locks: 1 locks, 2 files, each held to its ARG')"

echo 'case: a first URL that serves nothing fails, and the lock stays as it was'
dockerfile "$Y" "$b512" 3
relock pins fetch-a
check 'exits non-zero' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'leaves the lock as it was' "$(is "$(<"$lock")" "$expected_lock")"
dockerfile "$Y" "$b512"

echo 'case: an unknown verb is a usage error naming the verbs'
relock fetch fetch-a
check 'exits 2' "$(is "$status" 2)"
check 'names the verb it does not know' "$(contains "$output" 'unknown verb fetch')"
check 'names the pins verb' "$(contains "$output" 'pins <context>')"
relock
check 'no verb exits 2' "$(is "$status" 2)"

echo 'case: an unknown context is a usage error naming the lock it looked for'
relock pins nope
check 'exits 2' "$(is "$status" 2)"
check 'names the lock it looked for' "$(contains "$output" 'no pins lock packages/daemon/docker/pins/nope.lock')"
check 'names the pins verb' "$(contains "$output" 'pins <context>')"
relock pins ../pins/fetch-a
check 'a context that is a path exits 2' "$(is "$status" 2)"
relock pins
check 'pins without a context exits 2' "$(is "$status" 2)"

# -- apt (Part A Task 3): the verb's usage errors, which need neither docker nor the network.

echo 'case: relock apt names its verb in the usage'
relock
check 'names the apt verb' "$(contains "$output" 'apt <stem>')"

echo 'case: an unknown apt stem is a usage error naming the request it looked for'
relock apt nope
check 'exits 2' "$(is "$status" 2)"
check 'names the request it looked for' "$(contains "$output" 'no apt request packages/daemon/docker/apt/nope.request')"
relock apt ../apt/tools
check 'a stem that is a path exits 2' "$(is "$status" 2)"
check 'says it is no stem' "$(contains "$output" 'is no apt stem')"
relock apt
check 'apt without a stem exits 2' "$(is "$status" 2)"

# ------------------------------------------------- bun, npm, corepack, playwright (Part A Task 7)
# The package-install verbs run proxy-record and proxy-replay in docker. Here stand-ins on PATH take
# their place: `docker` logs each call, copies a fixture capture to each --out of a recording and
# lists the files a recording's /w holds, and a replay (--network none) exits STUB_REPLAY_STATUS;
# `go` builds nothing, and `curl` serves a fixture Node archive whose sha256 the Dockerfile's
# NODE_SHA256 holds. So the cases check what relock.sh itself decides: the inputs it copies, the
# order of recording and replay, the lock and the responses/ it writes, and its usage errors.
stubs=$work/stubs
captures=$work/captures
mkdir -p "$stubs" "$captures/registry/responses" "$work/node/node-v0.0.1-linux-x64/bin"
cat >"$stubs/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$STUB_CALLS"
network= out= work=
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  case ${args[i]} in
    --network) network=${args[i + 1]} ;;
    -v)
      IFS=: read -r host mount _ <<<"${args[i + 1]}"
      case $mount in /out) out=$host ;; /w) work=$host ;; esac
      ;;
  esac
done
if [ "$network" = none ]; then
  if [ "${STUB_REPLAY_STATUS:-0}" != 0 ]; then
    echo 'proxy-replay: unrecorded request GET /stale/-/stale-1.0.0.tgz' >&2
    exit "$STUB_REPLAY_STATUS"
  fi
  exit 0
fi
if [ -n "$work" ]; then (cd "$work" && find . -type f | LC_ALL=C sort) >"$STUB_INPUTS"; fi
for ((i = 0; i < ${#args[@]}; i++)); do
  if [ "${args[i]}" = --out ]; then
    capture=${args[i + 1]#/out/}
    mkdir -p "$out/$capture"
    cp -R "$STUB_CAPTURES/$capture/." "$out/$capture/"
  fi
done
STUB
printf '%s\n' '#!/bin/sh' 'exit 0' >"$stubs/go"
# shellcheck disable=SC2016 # the stand-in's own script, whose $ the stand-in's shell expands
printf '%s\n' '#!/bin/sh' 'while [ "$#" -gt 1 ]; do [ "$1" = -o ] && out=$2; shift; done' \
  'cp "$STUB_NODE" "$out"' >"$stubs/curl"
chmod +x "$stubs/docker" "$stubs/go" "$stubs/curl"
printf '#!/bin/sh\n' >"$work/node/node-v0.0.1-linux-x64/bin/node"
tar -cJf "$work/node.tar.xz" -C "$work/node" node-v0.0.1-linux-x64
node_sha=$(sha256sum <"$work/node.tar.xz" | cut -d' ' -f1)
printf 'test bundle\n' >"$work/ca.crt"

# The fixture capture: one row at a version-fixed path, fetched again by the rule, and one metadata
# answer whose body the record commits.
printf '{"name":"pnpm"}\n' >"$captures/registry/responses/meta"
meta=$(sha256sum <"$captures/registry/responses/meta" | cut -d' ' -f1)
mv "$captures/registry/responses/meta" "$captures/registry/responses/$meta"
tarball=$(printf 'tarball\n' | sha256sum | cut -d' ' -f1)
printf '%s\n' '{' '  "responses": [' '    {' '      "content_type": "application/octet-stream",' \
  '      "file": "",' '      "path": "/pnpm/-/pnpm-1.0.0.tgz",' "      \"sha256\": \"$tarball\"," \
  '      "status": 200' '    },' '    {' '      "content_type": "application/json",' \
  "      \"file\": \"responses/$meta\"," '      "path": "/pnpm/1.0.0",' "      \"sha256\": \"$meta\"," \
  '      "status": 200' '    }' '  ],' '  "upstream": "https://registry.npmjs.org"' '}' \
  >"$captures/registry/record.json"

mkdir -p "$docker/codegraph" "$root/patches"
printf '{}\n' >"$docker/codegraph/package.json"
printf 'lock\n' >"$docker/codegraph/bun.lock"
printf 'patch\n' >"$root/patches/a.patch"
# js_dockerfile <NODE_SHA256>: the scratch tree's Dockerfile for these verbs. No verb reads the
# COPYs of another stage, of another WORKDIR or after the install, nor the comment that names it.
js_dockerfile() {
  # shellcheck disable=SC2016,SC1003 # Dockerfile lines: a literal backquote and a continuation
  printf '%s\n' 'ARG NODE_VERSION=0.0.1' "ARG NODE_SHA256=$1" \
    "FROM ghcr.io/example/ci@sha256:$X AS bun" 'WORKDIR /opt/codegraph-cli' 'COPY patches bun-stage' \
    'FROM bun AS plugin-deps' 'WORKDIR /repo' 'COPY patches other-workdir' 'WORKDIR /opt/codegraph-cli' \
    '# a comment: `bun install --frozen-lockfile` here is no instruction' \
    'COPY packages/daemon/docker/codegraph/package.json packages/daemon/docker/codegraph/bun.lock ./' \
    'COPY patches patches' 'RUN --network=none \' '    bun install --frozen-lockfile --ignore-scripts' \
    'COPY patches /elsewhere' "FROM ghcr.io/example/ci@sha256:$Y AS runtime-base" >"$docker/worker.Dockerfile"
}
js_dockerfile "$node_sha"

# js_relock <argument>...: relock with the stand-ins, each call logged to $work/calls.
js_relock() {
  : >"$work/calls"
  : >"$work/inputs"
  PATH=$stubs:$PATH STUB_CALLS=$work/calls STUB_INPUTS=$work/inputs STUB_CAPTURES=$captures \
    STUB_NODE=$work/node.tar.xz SSL_CERT_FILE=$work/ca.crt relock "$@"
}

echo 'case: relock_bun_codegraph_records_then_replays_and_writes_the_lock'
js_relock bun codegraph
check 'exits 0' "$(is "$status" 0)"
check 'writes the record as packages/daemon/docker/bun/codegraph.lock.json' \
  "$(is "$(cat "$docker/bun/codegraph.lock.json" 2>/dev/null)" "$(<"$captures/registry/record.json")")"
check 'copies the committed body beside the lock' "$([ -f "$docker/bun/responses/$meta" ] && echo true || echo false)"
check 'the install reads what the stage COPYs under its WORKDIR before the install, by COPY'"'"'s rules' \
  "$(is "$(<"$work/inputs")" "$(printf '%s\n' ./bun.lock ./package.json ./patches/a.patch)")"
check 'records in the bun stage'"'"'s base, from the registry alone' \
  "$(is "$(sed -n 1p "$work/calls" | grep -c -- "--network bridge .*ghcr.io/example/ci@sha256:$X /b/proxy-record --upstream https://registry.npmjs.org --env BUN_CONFIG_REGISTRY --out /out/registry -- bun install --frozen-lockfile --ignore-scripts")" 1)"
check 'then replays the record with no network' \
  "$(is "$(sed -n 2p "$work/calls" | grep -c -- '--network none .*/b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env BUN_CONFIG_REGISTRY -- bun install')" 1)"
check 'prints what it wrote' "$(contains "$output" 'relock: wrote packages/daemon/docker/bun/codegraph.lock.json: 2 responses from https://registry.npmjs.org, 1 of them committed under responses/')"

echo 'case: a replay that asks for an unrecorded path fails the relock and leaves the lock as it was'
printf 'old lock\n' >"$docker/bun/codegraph.lock.json"
STUB_REPLAY_STATUS=1 js_relock bun codegraph
check 'exits non-zero' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'names the unrecorded request' "$(contains "$output" 'unrecorded request GET /stale/-/stale-1.0.0.tgz')"
check 'leaves the lock as it was' "$(is "$(<"$docker/bun/codegraph.lock.json")" 'old lock')"

echo 'case: relock_corepack_keeps_only_the_bodies_a_lock_of_its_directory_names'
mkdir -p "$docker/corepack/responses"
printf 'stale\n' >"$docker/corepack/responses/0000"
printf 'kept\n' >"$docker/corepack/responses/1111"
printf '%s\n' '{' '  "responses": [' '    {' '      "file": "responses/1111",' '    }' '  ]' '}' >"$docker/corepack/other.lock.json"
js_relock corepack
check 'exits 0' "$(is "$status" 0)"
check 'writes packages/daemon/docker/corepack/proxy.lock.json' \
  "$(is "$(cat "$docker/corepack/proxy.lock.json" 2>/dev/null)" "$(<"$captures/registry/record.json")")"
check 'commits the body the record names' "$(is "$(cat "$docker/corepack/responses/$meta" 2>/dev/null)" '{"name":"pnpm"}')"
check 'removes a body no lock names' "$([ -e "$docker/corepack/responses/0000" ] && echo false || echo true)"
check 'keeps a body another lock of the directory names' "$([ -f "$docker/corepack/responses/1111" ] && echo true || echo false)"
check 'records and replays in the runtime-base stage'"'"'s base, through COREPACK_NPM_REGISTRY' \
  "$(is "$(grep -c -- "ghcr.io/example/ci@sha256:$Y /b/proxy-re[a-z]* .*--env COREPACK_NPM_REGISTRY" "$work/calls")" 2)"
check 'mounts the Node the Dockerfile pins, checked against NODE_SHA256' "$(is "$(grep -c -- '/node:/opt/node:ro' "$work/calls")" 2)"

echo 'case: a Node archive that is not the pinned one fails before any recording'
js_dockerfile "$X"
js_relock corepack
check 'exits non-zero' "$([ "$status" -ne 0 ] && echo true || echo false)"
check 'runs no container' "$(is "$(wc -l <"$work/calls")" 0)"

echo 'case: the package-install verbs refuse other names'
relock bun nope
check 'bun nope exits 2' "$(is "$status" 2)"
check 'names the bun verb' "$(contains "$output" 'relock.sh bun <workspace|omp-plugins|codegraph>')"
relock npm
check 'npm without a name exits 2' "$(is "$status" 2)"
relock npm workspace
check 'npm workspace exits 2' "$(is "$status" 2)"
relock corepack extra
check 'corepack with a name exits 2' "$(is "$status" 2)"
relock playwright extra
check 'playwright with a name exits 2' "$(is "$status" 2)"

# ------------------------------------------------------------------------------------------ gomod
# The gomod verb runs its download in docker. A stand-in docker on PATH writes down its arguments
# and writes the record proxy-record would write, $DOCKER_RECORD, into the directory mounted at /out.
standins=$work/bin
mkdir -p "$standins"
cat >"$standins/docker" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$DOCKER_ARGS"
for arg; do case $arg in *:/out) out=${arg%:/out} ;; esac; done
mkdir -p "$out/record"
cp "$DOCKER_RECORD" "$out/record/record.json"
SH
chmod +x "$standins/docker"
# go_record <path> <file>: a record of one row, path <path> with file <file>, as proxy-record writes it.
go_record() {
  printf '{\n  "responses": [\n    {\n      "content_type": "application/json",\n      "file": "%s",\n      "path": "%s",\n      "sha256": "%064d",\n      "status": 200\n    }\n  ],\n  "upstream": "https://proxy.golang.org"\n}\n' "$2" "$1" 1
}
go_record /example.org/m/@v/v1.0.0.info '' >"$work/good.json"
go_record /example.org/m/@v/list "responses/$(printf '%064d' 1)" >"$work/list.json"
go_base=ghcr.io/example/ci@sha256:$(printf '%064d' 7)
# relock_gomod <record> <set>: relock.sh gomod <set> from /, with the stand-in docker writing <record>.
relock_gomod() {
  set +e
  output=$(cd / && PATH="$standins:$PATH" DOCKER_ARGS="$work/docker-args" DOCKER_RECORD="$1" \
    "$docker/relock.sh" gomod "$2" 2>&1)
  status=$?
  set -e
}

echo 'case: gomod refuses a Dockerfile with no go-base stage on a digest'
relock_gomod "$work/good.json" workspace
check 'exits 1' "$(is "$status" 1)"
check 'names the go-base FROM it looked for' "$(contains "$output" 'FROM <image>@sha256:<digest> AS go-base')"
check 'writes no lock' "$([ ! -e "$docker/gomod/workspace.lock.json" ] && echo true || echo false)"

printf 'FROM %s AS go-base\n' "$go_base" >>"$docker/worker.Dockerfile"
echo 'case: gomod workspace writes the record as the lock, from the go-base image'
relock_gomod "$work/good.json" workspace
check 'exits 0' "$(is "$status" 0)"
check 'writes the record to packages/daemon/docker/gomod/workspace.lock.json' \
  "$(cmp -s "$work/good.json" "$docker/gomod/workspace.lock.json" && echo true || echo false)"
check 'says how many rows it wrote' "$(has_line "$output" 'relock: wrote packages/daemon/docker/gomod/workspace.lock.json: 1 rows')"
check 'runs the go-base FROM image' "$(has_line "$(<"$work/docker-args")" "$go_base")"
check 'runs as this user' "$(has_line "$(<"$work/docker-args")" "$(id -u):$(id -g)")"
check 'mounts the checkout read-only' "$(has_line "$(<"$work/docker-args")" "$(cd "$root" && pwd):/repo:ro")"
check 'names the set last' "$(is "$(tail -n 1 "$work/docker-args")" workspace)"

echo 'case: gomod gopls and go-licenses write their own locks'
relock_gomod "$work/good.json" gopls
check 'gopls exits 0' "$(is "$status" 0)"
check 'gopls writes packages/daemon/docker/gopls/proxy.lock.json' \
  "$(cmp -s "$work/good.json" "$docker/gopls/proxy.lock.json" && echo true || echo false)"
relock_gomod "$work/good.json" go-licenses
check 'go-licenses exits 0' "$(is "$status" 0)"
check 'go-licenses writes scripts/go-licenses/proxy.lock.json' \
  "$(cmp -s "$work/good.json" "$root/scripts/go-licenses/proxy.lock.json" && echo true || echo false)"
check 'the download runs for go-licenses' "$(is "$(tail -n 1 "$work/docker-args")" go-licenses)"

echo 'case: gomod refuses a record with an answer no go.sum binds, and keeps the lock'
relock_gomod "$work/list.json" workspace
check 'exits 1' "$(is "$status" 1)"
check 'names the unbound path' "$(contains "$output" '/example.org/m/@v/list')"
check 'says a go.sum or go.work.sum lacks a checksum' "$(contains "$output" 'a go.sum or go.work.sum lacks a checksum this download needs')"
check 'leaves the lock as it was' "$(cmp -s "$work/good.json" "$docker/gomod/workspace.lock.json" && echo true || echo false)"

echo 'case: gomod usage errors'
relock_gomod "$work/good.json" nope
check 'an unknown set exits 2' "$(is "$status" 2)"
check 'names the sets' "$(contains "$output" 'nope is no Go module set: workspace, gopls or go-licenses')"
relock gomod
check 'no set exits 2' "$(is "$status" 2)"

# ---------------------------------------------------------------------------------------- notices
# The notices verb runs tools/notices-lock with go. A stand-in go on PATH writes down its arguments.
cat >"$standins/go" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$PWD" "$@" >"$GO_ARGS"
SH
chmod +x "$standins/go"
printf 'v24.22.1\n' >"$work/node-version"

echo 'case: notices runs tools/notices-lock in the root, on the version file the caller named'
set +e
output=$(cd "$work" && PATH="$standins:$PATH" GO_ARGS="$work/go-args" "$docker/relock.sh" notices node-version 2>&1)
status=$?
set -e
check 'exits 0' "$(is "$status" 0)"
real_root=$(cd "$root" && pwd)
check 'runs go run ./tools/notices-lock in the root, with the root, the version file from the caller'"'"'s directory and the lock' \
  "$(is "$(<"$work/go-args")" "$(printf '%s\n' "$real_root" run ./tools/notices-lock "$real_root" "$work/node-version" packages/daemon/docker/notices.lock)")"

echo 'case: notices usage errors'
relock notices
check 'no file exits 2' "$(is "$status" 2)"
relock notices /nonexistent/node-version
check 'a missing file exits 2' "$(is "$status" 2)"
check 'names the missing file' "$(contains "$output" 'no file /nonexistent/node-version')"

# -- wheels: the capture step of `relock.sh wheels`, azure-cli/wheel-lock.py. The verb itself runs
# pip under docker, which no test here does; wheel-lock.py runs over wheels of this test's own and
# an index of file:// JSON answers, so it reads no network.
wheel_lock=$script_dir/azure-cli/wheel-lock.py
wheels_work=$work/wheels
mkdir -p "$wheels_work/dir" "$wheels_work/index/alpha/1.0" "$wheels_work/index/beta/2.0"
printf 'alpha wheel\n' >"$wheels_work/dir/alpha-1.0-py3-none-any.whl"
printf 'beta wheel\n' >"$wheels_work/dir/beta-2.0-py3-none-any.whl"
alpha=$(sha256sum <"$wheels_work/dir/alpha-1.0-py3-none-any.whl" | cut -d' ' -f1)
beta=$(sha256sum <"$wheels_work/dir/beta-2.0-py3-none-any.whl" | cut -d' ' -f1)
other=$(printf 'the sdist\n' | sha256sum | cut -d' ' -f1)
printf '%s\n' '# a header comment' \
  'alpha==1.0 \' "    --hash=sha256:$other \\" "    --hash=sha256:$alpha" '    # via beta' \
  "beta==2.0 --hash=sha256:$beta" >"$wheels_work/requirements.txt"
# index <name> <version> <sha256> <filename>: writes that release's JSON answer.
index() {
  printf '{"urls": [{"filename": "%s", "url": "https://files.example.invalid/%s", "digests": {"sha256": "%s"}}]}\n' \
    "$4" "$4" "$3" >"$wheels_work/index/$1/$2/json"
}
index alpha 1.0 "$alpha" alpha-1.0-py3-none-any.whl
index beta 2.0 "$beta" beta-2.0-py3-none-any.whl

# wheel_lock: runs wheel-lock.py over the case's files. Sets status, output (stdout) and errors.
wheel_lock() {
  status=0
  output=$(python3 "$wheel_lock" "$wheels_work/requirements.txt" "$wheels_work/dir" \
    --index "file://$wheels_work/index" 2>"$wheels_work/stderr") || status=$?
  errors=$(<"$wheels_work/stderr")
}

echo 'case: wheel_lock_writes_one_row_per_requirement'
wheel_lock
check 'exits 0' "$(is "$status" 0)"
check 'writes the header and a row of sha256, URL and file for each wheel, by file name' "$(is "$output" "$(printf '%s\n' \
  '# wheels-lock: one wheel for each requirement of requirements.txt beside this file, which' \
  '# packages/daemon/docker/relock.sh wheels writes. Rows: sha256, url and file, tab-separated.' \
  "$(printf '%s\t%s\t%s' "$alpha" https://files.example.invalid/alpha-1.0-py3-none-any.whl alpha-1.0-py3-none-any.whl)" \
  "$(printf '%s\t%s\t%s' "$beta" https://files.example.invalid/beta-2.0-py3-none-any.whl beta-2.0-py3-none-any.whl)")")"
check 'prints no failure' "$(is "$errors" '')"

echo 'case: wheel_lock_refuses_a_requirement_with_no_wheel, and a wheel no requirement allows'
mv "$wheels_work/dir/beta-2.0-py3-none-any.whl" "$wheels_work/beta.whl"
printf 'gamma wheel\n' >"$wheels_work/dir/gamma-3.0-py3-none-any.whl"
gamma=$(sha256sum <"$wheels_work/dir/gamma-3.0-py3-none-any.whl" | cut -d' ' -f1)
wheel_lock
check 'exits 1' "$(is "$status" 1)"
check 'names the requirement with no wheel' "$(has_line "$errors" \
  "wheel-lock: beta==2.0: no wheel in $wheels_work/dir has a sha256 its hashes allow")"
check 'names the wheel no requirement allows' "$(has_line "$errors" \
  "wheel-lock: gamma-3.0-py3-none-any.whl: no requirement of $wheels_work/requirements.txt allows its sha256, $gamma")"
check 'prints no lock' "$(is "$output" '')"
rm "$wheels_work/dir/gamma-3.0-py3-none-any.whl"
mv "$wheels_work/beta.whl" "$wheels_work/dir/beta-2.0-py3-none-any.whl"

echo 'case: wheel_lock_refuses_a_wheel_the_index_lists_under_no_url'
index beta 2.0 "$other" beta-2.0-py3-none-any.whl
wheel_lock
check 'exits 1' "$(is "$status" 1)"
check 'names the requirement, the index answer and the sha256' "$(has_line "$errors" \
  "wheel-lock: beta==2.0: file://$wheels_work/index/beta/2.0/json lists no file with the sha256 of beta-2.0-py3-none-any.whl, $beta")"
check 'prints no lock' "$(is "$output" '')"

summary 'relock.sh: the pins verb, its rewrite and its usage errors; wheel-lock.py'
