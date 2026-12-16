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
