#!/usr/bin/env bash
# shellcheck disable=SC2016 # each probe's text is the container shell's to expand, not this one's
# The probe runner's own control (run.sh beside it). Each case runs the runner as a container test
# of the worker image runs it, over probes and files this harness writes, in containers of the
# testdata image, which with-tools.sh has loaded under the tag PROBE_IMAGE gives
# (testdata/BUILD.bazel):
#    1. a probe that exits 1 fails the test;
#    2. a passing probe passes;
#    3. a probe that prints `id -u` prints 0 when its user is 0:0, and 1000 otherwise;
#    4. a passthrough variable set in the runner's environment reaches the probe, and one the list
#       does not name does not, nor does a listed one the environment does not set; a fixed
#       variable does;
#    5. an expected failure: a probe failing with the line passes, a passing probe fails, a probe
#       failing with another line fails, and a probe before it that fails fails the test;
#    6. a file and a directory that reach the runner as links are read in the container with their
#       bytes;
#    7. testdata's two pairs of runner targets, each run as it is: both probes targets pass, the
#       refusal target whose list names MARKER passes, and the one whose list is empty fails;
#    8. the copy in: a probe run as 1000:1000 reads each file the runner copied under /probe, a file
#       and a directory only their owner could read among them, and finds no other file there;
#    9. the copy out: a probe that writes a tree into the output directory and then fails leaves
#       that tree in $TEST_UNDECLARED_OUTPUTS_DIR/<name>/, while a file written beside that
#       directory, or elsewhere in the container, is not copied out; a passing probe that writes
#       nothing there leaves $TEST_UNDECLARED_OUTPUTS_DIR empty;
#   10. the entrypoint: the testdata image's own entrypoint fails a command it is given, a passing
#       probe passes in it, and the server the target names, busybox's httpd at a port of its own,
#       answers the probe.
# Each case also holds the runner to removing every container it made. A TERM while a probe runs
# removes that probe's container too, and the image is still loaded once every case has run.
#
# CI runs it as //packages/daemon/image/probes:probe_runner_test, on the test Docker.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/../../../../.github/scripts/test-lib.sh"
runner=$here/run.sh
image=${PROBE_IMAGE:?the target gives the testdata image its loader loaded in PROBE_IMAGE}
work=${TEST_TMPDIR:?Bazel gives a test its TEST_TMPDIR}/cases
mkdir -p "$work/probes" "$work/fixtures"
limits=(--cpus 0.5 --memory 64m)

# probe <file> <line>...: writes the probe <file>, those lines, and prints its path.
probe() {
  local file=$work/probes/$1
  shift
  printf '%s\n' "$@" > "$file"
  printf '%s' "$file"
}

# run <case> [<env argument>...] -- <command> [<argument>...]: the command, run by env with those
# arguments and with a TEST_TMPDIR and a TEST_UNDECLARED_OUTPUTS_DIR of the case's own, from this
# harness's working directory, the root of its runfiles copy; its stdout, stderr and exit status
# in $work/<case>.out, .err and .status, and its output in this log.
run() {
  local name=$1 status=0 variables=()
  shift
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  mkdir -p "$work/$name/tmp" "$work/$name/outputs"
  env "${variables[@]}" TEST_TMPDIR="$work/$name/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$work/$name/outputs" \
    "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
  sed "s/^/    $name stdout: /" "$work/$name.out"
  sed "s/^/    $name stderr: /" "$work/$name.err"
}
status() { cat "$work/$1.status"; }
out() { cat "$work/$1.out"; }
err() { cat "$work/$1.err"; }

# removed <case>: true where the runner named at least one container it made, and none of them is
# left in the Docker.
removed() {
  local names name
  names=$(sed -n 's/^run\.sh: .* in container \(legion-probe-[0-9a-f]*-[0-9]*\)$/\1/p' "$work/$1.err")
  if [ -z "$names" ]; then
    echo false
    return
  fi
  for name in $names; do
    if docker container inspect "$name" > /dev/null 2>&1; then
      echo false
      return
    fi
  done
  echo true
}

echo "case 1: a probe that exits 1 fails the test"
exits_1=$(probe exits-1.sh 'echo "exits-1.sh: failing as asked" >&2' 'exit 1')
run fail -- "$runner" "${limits[@]}" "$exits_1"
check "the runner exits 1" "$(is "$(status fail)" 1)"
check "it names the probe that failed" "$(contains "$(err fail)" '^run\.sh: 1 of 1 probes failed: exits-1\.sh$')"
check "it removes the probe's container" "$(removed fail)"

echo "case 2: a passing probe passes"
passes=$(probe passes.sh 'echo passes.sh ran')
run pass -- "$runner" "${limits[@]}" "$passes"
check "the runner exits 0" "$(is "$(status pass)" 0)"
check "the probe's stdout is the runner's" "$(is "$(out pass)" "passes.sh ran")"
check "it removes the probe's container" "$(removed pass)"

echo "case 3: a probe's user is the one the target gives it, else 1000:1000"
root_id=$(probe root-id.sh 'echo "$(id -u):$(id -g)"')
default_id=$(probe default-id.sh 'echo "$(id -u):$(id -g)"')
run user -- "$runner" "${limits[@]}" --user root-id.sh=0:0 "$root_id" "$default_id"
check "the runner exits 0" "$(is "$(status user)" 0)"
check "the probe given 0:0 runs as 0:0, and the other as 1000:1000" "$(is "$(out user)" $'0:0\n1000:1000')"
check "it removes both containers" "$(removed user)"

echo "case 4: a passthrough variable reaches the probe, and no other variable of the runner's does"
environment=$(probe environment.sh 'echo "PASSED=${PASSED-unset} UNLISTED=${UNLISTED-unset} ABSENT=${ABSENT-unset} FIXED=${FIXED-unset}"')
run environment -u ABSENT PASSED=reached UNLISTED=leaked -- \
  "$runner" "${limits[@]}" --passthrough PASSED --passthrough ABSENT --env FIXED=given "$environment"
check "the runner exits 0" "$(is "$(status environment)" 0)"
check "PASSED reaches the probe, UNLISTED and the unset ABSENT do not, and FIXED does" \
  "$(is "$(out environment)" "PASSED=reached UNLISTED=unset ABSENT=unset FIXED=given")"
check "it removes the probe's container" "$(removed environment)"

echo "case 5: an expected failure"
line="refuses.sh: the line the target expects"
refuses=$(probe refuses.sh "echo '$line' >&2" 'exit 3')
refuses_otherwise=$(probe refuses-otherwise.sh "echo 'refuses-otherwise.sh: another line' >&2" 'exit 3')
run expected-line -- "$runner" "${limits[@]}" --expect "$line" "$refuses"
check "a last probe that fails with the line passes the test" "$(is "$(status expected-line)" 0)"
run expected-pass -- "$runner" "${limits[@]}" --expect "$line" "$passes"
check "a last probe that passes fails the test" "$(is "$(status expected-pass)" 1)"
check "the runner says the last probe passed" "$(contains "$(err expected-pass)" 'the last probe, passes\.sh, passed, and it was to fail')"
run expected-other -- "$runner" "${limits[@]}" --expect "$line" "$refuses_otherwise"
check "a last probe that fails with another line fails the test" "$(is "$(status expected-other)" 1)"
check "the runner says the line was missing" "$(contains "$(err expected-other)" 'the last probe, refuses-otherwise\.sh, failed without the line')"
run expected-before -- "$runner" "${limits[@]}" --expect "$line" "$exits_1" "$refuses"
check "a probe before the last that fails fails the test" "$(is "$(status expected-before)" 1)"
check "the runner names it" "$(contains "$(err expected-before)" 'a probe before the last failed: exits-1\.sh$')"
for name in expected-line expected-pass expected-other expected-before; do
  check "$name: it removes each container it made" "$(removed "$name")"
done

echo "case 6: a file and a directory given as links go in with their bytes"
printf 'the bytes of a linked file\n' > "$work/fixtures/linked.txt"
ln -s "$work/fixtures/linked.txt" "$work/fixtures/link.txt"
mkdir -p "$work/fixtures/linked-tree"
printf 'inside a linked directory\n' > "$work/fixtures/linked-tree/inner.txt"
ln -s "$work/fixtures/linked-tree" "$work/fixtures/tree-link"
links=$(probe links.sh \
  'for path in /probe/files/link.txt /probe/files/tree /probe/files/tree/inner.txt; do' \
  '  if [ -L "$path" ]; then echo "links.sh: $path is a link" >&2; exit 1; fi' \
  'done' \
  'cat /probe/files/link.txt /probe/files/tree/inner.txt')
run links -- "$runner" "${limits[@]}" --file link.txt="$work/fixtures/link.txt" --file tree="$work/fixtures/tree-link" "$links"
check "the runner exits 0" "$(is "$(status links)" 0)"
check "the probe reads each link's bytes" "$(is "$(out links)" $'the bytes of a linked file\ninside a linked directory')"
check "it removes the probe's container" "$(removed links)"

echo "case 7: testdata's two pairs of runner targets, each over one passthrough list"
for listing in listed unlisted; do
  for role in probes refusal; do
    run "marker-$listing-$role" -- "./packages/daemon/image/probes/testdata/marker_${listing}_$role"
  done
done
check "the listed pair's probes target passes" "$(is "$(status marker-listed-probes)" 0)"
check "the listed pair's refusal target passes" "$(is "$(status marker-listed-refusal)" 0)"
check "its probe saw MARKER, carried by the list alone" "$(contains "$(err marker-listed-refusal)" '^marker\.sh: MARKER reached the probe$')"
check "the unlisted pair's probes target passes" "$(is "$(status marker-unlisted-probes)" 0)"
check "the unlisted pair's refusal target fails" "$(is "$(status marker-unlisted-refusal)" 1)"
check "the runner says its probe passed" "$(contains "$(err marker-unlisted-refusal)" 'the last probe, marker\.sh, passed, and it was to fail')"
for name in marker-listed-probes marker-listed-refusal marker-unlisted-probes marker-unlisted-refusal; do
  check "$name: it removes the probe's container" "$(removed "$name")"
done

echo "case 8: the copy in"
printf 'declared\n' > "$work/fixtures/declared.txt"
mkdir -p "$work/fixtures/private"
printf 'nested\n' > "$work/fixtures/private/nested.txt"
printf 'undeclared\n' > "$work/fixtures/undeclared.txt"
chmod 0600 "$work/fixtures/declared.txt" "$work/fixtures/private/nested.txt"
chmod 0700 "$work/fixtures/private"
copy_in=$(probe copy-in.sh \
  'find /probe -type f | sort' \
  'for path in $(find /probe -type f); do cat "$path" > /dev/null || exit 1; done')
run copy-in -- "$runner" "${limits[@]}" --file declared.txt="$work/fixtures/declared.txt" --file private="$work/fixtures/private" "$copy_in"
check "the probe, as 1000:1000, reads every file under /probe" "$(is "$(status copy-in)" 0)"
check "the files under /probe are the probe, the launcher and the declared files alone" \
  "$(is "$(out copy-in)" $'/probe/copy-in.sh\n/probe/files/declared.txt\n/probe/files/private/nested.txt\n/probe/run-probe.sh')"
check "it removes the probe's container" "$(removed copy-in)"

echo "case 9: the copy out"
writes_beside=$(probe writes-beside.sh \
  'echo beside > /probe/outputs/beside.txt' \
  'echo elsewhere > /probe/elsewhere.txt')
writes_tree=$(probe writes-tree.sh \
  'mkdir -p /probe/outputs/tree/sub' \
  'echo top > /probe/outputs/tree/top.txt' \
  'echo deep > /probe/outputs/tree/sub/deep.txt' \
  'echo outside > /tmp/outside.txt' \
  'exit 1')
run copy-out -- "$runner" "${limits[@]}" --output tree --user writes-beside.sh=0:0 "$writes_beside" "$writes_tree"
outputs=$work/copy-out/outputs
check "the probe that failed fails the test" "$(is "$(status copy-out)" 1)"
check "the outputs hold the tree the failing probe wrote, and nothing else" \
  "$(is "$(cd "$outputs" && find . -mindepth 1 | sort)" $'./tree\n./tree/sub\n./tree/sub/deep.txt\n./tree/top.txt')"
check "each file has the bytes the probe wrote" \
  "$(is "$(cat "$outputs/tree/top.txt" "$outputs/tree/sub/deep.txt" 2> /dev/null)" $'top\ndeep')"
check "it removes both containers" "$(removed copy-out)"
run copy-out-nothing -- "$runner" "${limits[@]}" --output tree "$passes"
check "a passing probe that writes no output passes" "$(is "$(status copy-out-nothing)" 0)"
check "it leaves the outputs empty" "$(is "$(cd "$work/copy-out-nothing/outputs" && find . -mindepth 1)" "")"
check "it removes the probe's container" "$(removed copy-out-nothing)"

echo "case 10: the image's entrypoint, and a server the target names"
# The same command with the entrypoint replaced passes, so the entrypoint alone fails the first.
own_status=0 replaced_status=0
docker run --rm --pull=never --network=none "${limits[@]}" "$image" /bin/sh -c 'exit 0' > /dev/null 2>&1 || own_status=$?
docker run --rm --pull=never --network=none "${limits[@]}" --entrypoint /bin/sh "$image" -c 'exit 0' > /dev/null 2>&1 || replaced_status=$?
check "the image's own entrypoint fails a command it is given" "$([ "$own_status" != 0 ] && echo true || echo false)"
check "that command passes with the entrypoint replaced" "$(is "$replaced_status" 0)"
mkdir -p "$work/fixtures/site"
printf 'served by the server the target names\n' > "$work/fixtures/site/index.html"
fetches=$(probe fetches.sh \
  'echo "port $PROBE_SERVER_SITE"' \
  'wget -q -O - "http://127.0.0.1:$PROBE_SERVER_SITE/index.html"')
run entrypoint -- "$runner" "${limits[@]}" --server site="$work/fixtures/site" \
  --server-command "site=8080=httpd -f -p 127.0.0.1:8080 -h /probe/servers/site" "$fetches"
check "the probe passes in place of the entrypoint" "$(is "$(status entrypoint)" 0)"
check "the server answers at the port the target gives it" \
  "$(is "$(out entrypoint)" $'port 8080\nserved by the server the target names')"
check "it removes the probe's container" "$(removed entrypoint)"

echo "case: a TERM while a probe runs"
sleeps=$(probe sleeps.sh 'echo sleeps.sh started' 'sleep 120')
mkdir -p "$work/term/tmp" "$work/term/outputs"
TEST_TMPDIR=$work/term/tmp TEST_UNDECLARED_OUTPUTS_DIR=$work/term/outputs \
  "$runner" "${limits[@]}" "$sleeps" > "$work/term.out" 2> "$work/term.err" &
pid=$!
for _ in $(seq 600); do
  ! grep -q '^sleeps\.sh started$' "$work/term.out" || break
  sleep 0.1
done
check "the probe is running" "$(contains "$(out term)" '^sleeps\.sh started$')"
kill -TERM "$pid"
term_status=0
wait "$pid" || term_status=$?
sed "s/^/    term stderr: /" "$work/term.err"
check "the runner exits 143" "$(is "$term_status" 143)"
check "it removes the running probe's container" "$(removed term)"

check "the image is still loaded" "$(docker image inspect "$image" > /dev/null 2>&1 && echo true || echo false)"

summary "the probe runner"
