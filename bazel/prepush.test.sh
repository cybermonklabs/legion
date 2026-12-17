#!/usr/bin/env bash
# Harness for bazel/prepush.sh over a scratch clone whose commits hold stand-ins of what the script
# runs out of the pushed commit (impacted.sh, targets.py, ci-tools.sh) and a stand-in bazel on PATH
# that answers ci-executed, the queries of what a pod cannot run, and `bazel test`, writing the build
# events a case gives it: every test passing is a pass (0) that counts the tests from a cache and
# leaves out the tests a pod cannot run, by reason; a failed test and a target whose analysis failed
# are a FAIL (1) that names them in the native failure record; a timed-out test, a test with no
# status, a selection that cannot be made and a lock another check holds are incomplete (3); the
# deadline stops `bazel test` with SIGINT and the verdict still comes inside it; a second push checks
# the new commit out in the same worktree; and a granted cache key starts bazel-remote through
# setup-bazel's remote-cache.sh and leaves the remote cache read-only, the last word of the rc file.
#
# Run from anywhere: bash bazel/prepush.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/prepush.sh
remote_cache=$repo_root/.github/actions/setup-bazel/remote-cache.sh

work=$(mktemp -d)
cleanup() {
  [ ! -s "$work/state-pid" ] || kill "$(cat "$work/state-pid")" 2>/dev/null || true
  pkill -f "$work/" 2>/dev/null || true
  rm -rf -- "$work"
}
trap cleanup EXIT
unset "${!GIT_@}" "${!PREPUSH_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
commit() {
  git -C "$1" add -A
  git -C "$1" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$2"
  git -C "$1" rev-parse HEAD
}

# The clone: main, then a change on it. Its commits hold the stand-ins the script runs from the
# pushed commit; each reads its answer from $FIXTURE.
clone=$work/clone
mkdir -p "$clone/.github/scripts/ci-targets"
cat > "$clone/.github/scripts/ci-tools.sh" << 'EOF'
ci_tools_field() { [ "$2" = version ] && echo 1.0.0; }
EOF
cat > "$clone/.github/scripts/ci-targets/impacted.sh" << 'EOF'
#!/usr/bin/env bash
[ -z "${FIXTURE_IMPACTED_FAILS:-}" ] || { echo "stand-in impacted.sh: failing as asked" >&2; exit 1; }
echo "impacted $1 state=$IMPACTED_STATE bazel=$BAZEL startup=$BAZEL_STARTUP_OPTIONS diff=$BAZEL_DIFF" >> "$FIXTURE/calls"
cp "$FIXTURE/impacted.txt" "$2"
EOF
cat > "$clone/.github/scripts/ci-targets/targets.py" << 'EOF'
#!/usr/bin/env python3
import pathlib, sys, os
args = sys.argv[1:]
out = pathlib.Path(args[args.index("--out") + 1])
assert args[args.index("--route") + 1] == "pull_request"
(out / "parts").mkdir(parents=True, exist_ok=True)
labels = pathlib.Path(os.environ["FIXTURE"], "selected.txt").read_text().split()
half = len(labels) // 2
(out / "parts" / "test-arm64-1.txt").write_text("".join(l + "\n" for l in labels[:half]))
(out / "parts" / "test-x86_64-1.txt").write_text("".join(l + "\n" for l in labels[half:]))
(out / "parts" / "test-browser-1.txt").write_text("")
print("select: stand-in", file=sys.stderr)
EOF
chmod +x "$clone/.github/scripts/ci-targets/impacted.sh" "$clone/.github/scripts/ci-targets/targets.py"
mkdir -p "$clone/.github/actions/setup-bazel"
cp "$remote_cache" "$clone/.github/actions/setup-bazel/remote-cache.sh"
echo one > "$clone/file.txt"
git -C "$clone" init -q -b main
main=$(commit "$clone" main)
git -C "$clone" update-ref refs/remotes/origin/main "$main"
echo two > "$clone/file.txt"
change=$(commit "$clone" change)
state=$(git -C "$clone" rev-parse --path-format=absolute --git-common-dir)/legion-prepush
# The pinned bazel-diff is in the state already, so no case fetches it.
mkdir -p "$state/bin"
printf '#!/bin/sh\nexit 0\n' > "$state/bin/bazel-diff-1.0.0"
chmod +x "$state/bin/bazel-diff-1.0.0"

# The stand-in bazel: the wrapper's startup options, then a command. `test` writes $FIXTURE/bep.json
# to the build-events file, sleeps $FIXTURE_TEST_SLEEP, and exits $FIXTURE_TEST_STATUS.
bin=$work/bin
mkdir -p "$bin"
cat > "$bin/bazel" << 'EOF'
#!/usr/bin/env bash
echo "bazel $*" >> "$FIXTURE/calls"
while [ "${1#--}" != "$1" ]; do shift; done
command=$1
shift
case $command in
  run) echo '{"Files":["x"],"Data":[],"Tools":[]}' ;;
  query)
    # The one query of the selected tests' attributes, answered from the fixture's XML; it must
    # name every selected test.
    for arg; do case $arg in --query_file=*) query=$(cat "${arg#--query_file=}") ;; esac; done
    for label in $(cat "$FIXTURE/selected.txt"); do
      case $query in *"\"$label\""*) ;; *) echo "stand-in bazel: the query names no $label" >&2; exit 2 ;; esac
    done
    cat "$FIXTURE/query.xml"
    ;;
  test)
    for arg; do
      case $arg in
        --build_event_json_file=*) cp "$FIXTURE/bep.json" "${arg#--build_event_json_file=}" ;;
        --target_pattern_file=*) cp "${arg#--target_pattern_file=}" "$FIXTURE/ran.txt" ;;
      esac
    done
    sleeper=
    trap 'kill $sleeper 2>/dev/null; echo interrupted >> "$FIXTURE/calls"; exit 8' INT
    if [ -n "${FIXTURE_TEST_SLEEP:-}" ]; then sleep "$FIXTURE_TEST_SLEEP" & sleeper=$!; wait $sleeper; fi
    exit "${FIXTURE_TEST_STATUS:-0}"
    ;;
esac
EOF
chmod +x "$bin/bazel"
# The tools the script and the stand-ins run, each the first on PATH, or in the system's own
# directories, that is no version manager's shim (a shim needs the caller's whole environment,
# which the script's run here does not have); mise names the binary behind its own shim.
for t in bash git jq python3 flock timeout awk sed sort comm paste tr wc head tail cat cp cut uniq mkdir mktemp rm mv chmod date grep env sleep nproc nohup id; do
  for p in $(type -aP "$t") "/usr/bin/$t" "/bin/$t" "$(mise which "$t" 2>/dev/null || true)"; do
    case $p in '' | */shims/*) continue ;; esac
    [ -x "$p" ] || continue
    ln -sf "$p" "$bin/$t"
    break
  done
  [ -e "$bin/$t" ] || { echo "prepush.test.sh: no $t on PATH" >&2; exit 1; }
done

fixture=$work/fixture
# reset: a fresh fixture: five tests selected, of which one is a browser test that is also external,
# one external, and one that inherits a variable a CI leg prepares.
reset() {
  rm -rf "$fixture"
  mkdir -p "$fixture"
  printf '//a:one_test\n//a:two_test\n//a:web_test\n//a:db_test\n//a:image_test\n' > "$fixture/selected.txt"
  cat > "$fixture/query.xml" << 'EOF'
<?xml version="1.1" encoding="UTF-8" standalone="no"?>
<query version="2">
  <rule class="go_test" location="a/BUILD.bazel:1:1" name="//a:one_test"><list name="tags"><string value="x86_64"/></list></rule>
  <rule class="go_test" location="a/BUILD.bazel:2:1" name="//a:two_test"/>
  <rule class="sh_test" location="a/BUILD.bazel:3:1" name="//a:web_test"><list name="tags"><string value="external"/><string value="browser"/></list></rule>
  <rule class="go_test" location="a/BUILD.bazel:4:1" name="//a:db_test"><list name="tags"><string value="external"/></list></rule>
  <rule class="go_test" location="a/BUILD.bazel:5:1" name="//a:image_test"><list name="env_inherit"><string value="ENVOY_SMOKE_IMAGE"/></list></rule>
</query>
EOF
  printf '//b:x_test\n' > "$fixture/impacted.txt"
  unset FIXTURE_TEST_STATUS FIXTURE_TEST_SLEEP FIXTURE_IMPACTED_FAILS
}
# bep <label>=<overall status>[:cached]...: the build events of a test run.
bep() {
  local spec label rest status cached
  for spec; do
    label=${spec%%=*} rest=${spec#*=} status=${rest%%:*} cached=false
    [ "$rest" = "$status" ] || cached=true
    if [ "$status" = ANALYSIS_FAILURE ]; then
      printf '{"id":{"targetConfigured":{"label":"%s"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}\n' "$label"
      continue
    fi
    printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"%s","cachedLocally":%s}}\n' "$label" "$status" "$cached"
    printf '{"id":{"testSummary":{"label":"%s"}},"testSummary":{"overallStatus":"%s"}}\n' "$label" "$status"
  done > "$fixture/bep.json"
  printf '{"id":{},"buildMetrics":{"actionSummary":{"actionsExecuted":"3"},"timingMetrics":{"cpuTimeInMs":"2000"},"memoryMetrics":{"peakPostGcHeapSize":"104857600"}}}\n' >> "$fixture/bep.json"
}
# run <commit> [env...]: the script on that commit from the clone, as the push step runs it.
run() {
  local sha=$1
  shift
  local scratch
  scratch=$(mktemp -d "$work/scratch.XXXXXX")
  status=0
  (cd "$clone" && env -i PATH="$bin" HOME="$work/home" FIXTURE="$fixture" PREPUSH_SCRATCH_PARENT="$scratch" \
    PREPUSH_FAILURE_MARKER="$scratch/native-failures" "$@" bash "$tool" "$sha" refs/remotes/origin/main) \
    > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
  # The script's own lines, so a failed check shows what it said.
  grep -E '^prepush\.sh:' "$work/stderr" | sed 's/^/    | /' || true
  marker=$(cat "$scratch/native-failures" 2>/dev/null || true)
}

echo "=== every test passes"
reset
bep //a:one_test=PASSED //a:two_test=PASSED:cached
run "$change"
check "exits 0" "$(is "$status" 0)"
check "runs the selection less the tests a pod cannot run" "$(is "$(cat "$fixture/ran.txt")" "$(printf '//a:one_test\n//a:two_test')")"
check "counts what it left out, each test under its first reason" "$(contains "$err" 'left out: browser=1 external=1 leg-variable=1)')"
check "counts the passes and the one from a cache" "$(contains "$err" '2 passed (1 of them from a cache), 0 failed, 0 did not end')"
check "runs bazel test --config=ci --keep_going with the pod's memory after the config" "$(contains "$(cat "$fixture/calls")" 'test --config=ci --keep_going --local_resources=memory=')"
startup="--output_user_root=$state/bazel --bazelrc=$state/bazelrc --max_idle_secs=600"
check "every Bazel command of its own takes the state's startup options" \
  "$(is "$(grep '^bazel ' "$fixture/calls" | grep -vc -- "^bazel $startup ")" 0)"
check "and it ran three: ci-executed, the tags query, the tests" "$(is "$(grep -c '^bazel ' "$fixture/calls")" 3)"
check "hands impacted.sh the merge base, its state, Bazel and the same startup options" \
  "$(contains "$(cat "$fixture/calls")" "impacted $main state=$state/impacted-bazel-diff-1.0.0 bazel=$bin/bazel startup=$startup diff=$state/bin/bazel-diff-1.0.0")"
check "writes no stand-in program for bazel" "$( [ ! -e "$state/bin/bazel" ] && echo true || echo false)"
check "checks the commit out in the state's worktree" "$(is "$(git -C "$state/head" rev-parse HEAD)" "$change")"
check "the rc file allows the network to actions, which gVisor needs" "$(contains "$(cat "$state/bazelrc")" '^build --sandbox_default_allow_network$')"
check "no remote cache without agent-secrets" "$(contains "$err" 'remote cache none (no agent-secrets)')"
check "writes no native failure" "$(is "$marker" '')"

echo "=== a second push checks its commit out in the same worktree"
reset
bep //a:one_test=PASSED //a:two_test=PASSED
echo three > "$clone/file.txt"
next=$(commit "$clone" next)
run "$next"
check "exits 0" "$(is "$status" 0)"
check "the worktree holds the new commit" "$(is "$(git -C "$state/head" rev-parse HEAD)" "$next")"
check "the clone has one worktree beside its own" "$(is "$(git -C "$clone" worktree list --porcelain | grep -c '^worktree ')" 2)"

echo "=== only a test that ran and failed refuses the push"
reset
bep //a:one_test=FAILED //a:two_test=ANALYSIS_FAILURE
FIXTURE_TEST_STATUS=3 run "$change"
check "exits 1" "$(is "$status" 1)"
check "names the test that ran and failed, and no other" "$(contains "$err" 'FAIL: //a:one_test$')"
check "writes it alone to the native failure record" "$(is "$marker" '//a:one_test')"
reset
bep //a:one_test=FAILED_TO_BUILD //a:two_test=ANALYSIS_FAILURE
FIXTURE_TEST_STATUS=1 run "$change"
check "a test that did not build, or whose analysis failed, is incomplete (3)" "$(is "$status" 3)"
check "and writes no native failure" "$(is "$marker" '')"

echo "=== a timed-out test and a test with no status are incomplete"
reset
bep //a:one_test=TIMEOUT //a:two_test=PASSED
FIXTURE_TEST_STATUS=3 run "$change"
check "a timeout exits 3" "$(is "$status" 3)"
check "and says one test did not end" "$(contains "$err" 'incomplete after [0-9]* s (setup [0-9]*, checkout .*): 1 of the 2 tests did not end')"
reset
bep //a:one_test=PASSED
FIXTURE_TEST_STATUS=8 run "$change"
check "a test with no summary exits 3" "$(is "$status" 3)"

echo "=== the deadline stops bazel test with SIGINT and the verdict comes inside it"
reset
bep //a:one_test=PASSED
start=$(date +%s)
run "$change" FIXTURE_TEST_SLEEP=120 PREPUSH_SECONDS=45
took=$(($(date +%s) - start))
check "exits 3" "$(is "$status" 3)"
check "bazel test got SIGINT" "$(contains "$(cat "$fixture/calls")" '^interrupted$')"
check "within the budget ($took s)" "$([ "$took" -le 47 ] && echo true || echo false)"

echo "=== a selection that cannot be made is incomplete"
reset
run "$change" FIXTURE_IMPACTED_FAILS=1
check "exits 3" "$(is "$status" 3)"
check "names impacted.sh" "$(contains "$err" 'incomplete after [0-9]* s (setup [0-9]*, checkout [0-9]*, tools [0-9]*): impacted.sh exited 1')"
check "runs no test" "$( { [ ! -e "$fixture/calls" ] || ! grep -q ' test ' "$fixture/calls"; } && echo true || echo false)"

echo "=== another check holds the lock"
reset
flock -o "$state/lock" sleep 60 &
holder=$!
sleep 0.5
start=$(date +%s)
run "$change"
kill "$holder" 2>/dev/null || true
check "exits 3" "$(is "$status" 3)"
check "says the lock is held" "$(contains "$err" "another push's check holds")"

echo "=== a granted cache key: bazel-remote through remote-cache.sh, and the cache read-only"
reset
bep //a:one_test=PASSED //a:two_test=PASSED
cat > "$state/bin/bazel-remote-2.6.4" << 'EOF'
#!/usr/bin/env python3
import os, socket, sys, time
args = dict(a.split("=", 1) for a in sys.argv[1:] if a.startswith("--") and "=" in a)
open(os.environ["FIXTURE"] + "/bazel-remote.args", "w").write(" ".join(sys.argv[1:]) + "\n")
open(os.environ["FIXTURE"] + "/bazel-remote.env", "w").write(os.environ.get("BAZEL_REMOTE_S3_ACCESS_KEY_ID", "") + "\n")
socks = []
for key in ("--grpc_address", "--http_address"):
    host, port = args[key].rsplit(":", 1)
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind((host, int(port))); s.listen(); socks.append(s)
time.sleep(60)
EOF
chmod +x "$state/bin/bazel-remote-2.6.4"
# The commit's ci-tools.sh pins bazel-remote at 2.6.4 and bazel-diff at 1.0.0.
cat > "$clone/.github/scripts/ci-tools.sh" << 'EOF'
ci_tools_field() { [ "$2" = version ] || return 1; case $1 in bazel-remote) echo 2.6.4 ;; *) echo 1.0.0 ;; esac; }
EOF
withcache=$(commit "$clone" "pin bazel-remote")
cat > "$bin/agent-secrets" << 'EOF'
#!/usr/bin/env bash
[ "$1" = LEGION_CACHE_R2_READ ] || exit 2
while [ "$1" != -- ]; do shift; done
shift
LEGION_CACHE_R2_READ='{"endpoint":"https://r2.example.invalid","bucket":"b","access_key_id":"read-key","secret_access_key":"s"}' exec "$@"
EOF
chmod +x "$bin/agent-secrets"
run "$withcache"
check "exits 0" "$(is "$status" 0)"
check "the remote cache is CI's, read-only" "$(contains "$err" 'remote cache r2-read-only')"
check "bazel-remote got the read key from its environment, not its arguments" \
  "$(is "$(cat "$fixture/bazel-remote.env")-$(grep -c read-key "$fixture/bazel-remote.args")" read-key-0)"
check "bazel-remote's directory is held to 4 GiB" "$(contains "$(cat "$fixture/bazel-remote.args")" '--max_size=4 ')"
check "the rc file names the cache" "$(contains "$(cat "$state/bazelrc")" '^common --remote_cache=grpc://127.0.0.1:19092$')"
check "and its last line uploads nothing, after remote-cache.sh's read-write line" \
  "$(is "$(tail -n 1 "$state/bazelrc")" 'common --noremote_upload_local_results')"
rm -f "$bin/agent-secrets"
pkill -f "$state/bin/bazel-remote-2.6.4" 2>/dev/null || true

summary "bazel/prepush.sh"
