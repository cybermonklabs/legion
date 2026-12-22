# The tester's tests of cybermonklabs/legion#7055 (INFRA-7393) at the checked-out head, in a build
# Job of legion-remote-test.sh (--sh). It runs at the repository root as uid 1000.
# Inputs (exported by the --sh line): T7393_BASE, the main commit the head merged (LEGION_BASE_SHA);
# T7393_EXTRA, more labels to test, space-separated; T7393_CPUS, the CPUs Bazel may use;
# T7393_MEM_MB, the memory Bazel hands its local actions (a test tagged resources:memory:7500 takes 7500).
# Each step prints a line that starts "T7393 "; the archive under /work/out keeps the evidence.
set -uo pipefail
repo=$PWD
out=/work/out
state=$(mktemp -d "$TMPDIR/t7393.XXXXXX")
export TMPDIR="$state/tmp" RUNNER_TEMP="$state/tmp" XDG_CACHE_HOME="$state/cache"
mkdir -p "$TMPDIR" "$state/bin" "$out"
say() { printf 'T7393 %s %s\n' "$(date -u +%H:%M:%SZ)" "$*" | tee -a "$out/steps.txt"; }
H=$(git rev-parse HEAD)
BASE=${T7393_BASE:-}
say "head $H base $BASE"

# 2. Bazel at the repository's pins (.github/ci-tools.yaml), as setup-bazel installs it.
source "$repo/.github/scripts/ci-tools.sh"
export CI_TOOLS_MANIFEST="$repo/.github/ci-tools.yaml"
case "$(uname -m)" in
x86_64) bazelisk_row=bazelisk bazel_row=bazel bazel_machine=x86_64 ;;
aarch64 | arm64) bazelisk_row=bazelisk-aarch64 bazel_row=bazel-aarch64 bazel_machine=arm64 ;;
*) exit 1 ;;
esac
version=$(ci_tools_field "$bazel_row" version)
test "$(tr -d '[:space:]' <.bazelversion)" = "$version" || { say "bazel pin differs from .bazelversion"; exit 3; }
bazel="$state/bin/bazel"
ci_tools_fetch "$bazelisk_row" "$bazel" && chmod +x "$bazel"
export BAZELISK_HOME="$state/bazelisk"
export BAZELISK_VERIFY_SHA256=$(ci_tools_digest "$bazel_row")
digest=$BAZELISK_VERIFY_SHA256
mkdir -p "$BAZELISK_HOME/downloads/sha256/$digest/bin" "$BAZELISK_HOME/downloads/metadata/bazelbuild"
ci_tools_fetch "$bazel_row" "$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel"
chmod +x "$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" >"$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$version-linux-$bazel_machine"
# CI's sandbox lines (.github/actions/setup-bazel/sandbox.bazelrc) name linux-sandbox, which a
# build Job's container does not register; they change how an action runs, not what it is.
startup=(--nosystem_rc --nohome_rc
  --output_user_root="$state/output" --host_jvm_args=-Xmx3g --host_jvm_args="-Djava.io.tmpdir=$TMPDIR")
cpus=${T7393_CPUS:-6}
common=(--config=ci --jobs="$cpus" --local_resources=cpu="$cpus" --local_resources=memory="${T7393_MEM_MB:-14000}"
  --repository_cache="$state/repository-cache" --disk_cache="$state/disk-cache")
say "bazel $version at the repository's pins"
# The build graph, as bazel/bazel_patterns.py's RuleGraph asks for it (ci-graph.sh's query).
flags=$(python3 -c 'import sys; sys.path.insert(0, "bazel"); import bazel_patterns as b; print(" ".join(b.RuleGraph.FLAGS))')
# shellcheck disable=SC2086
"$bazel" "${startup[@]}" query --keep_going //... --output=streamed_jsonproto $flags >"$out/graph.jsonl" 2>"$out/graph.err"
say "graph query: exit $? lines $(wc -l <"$out/graph.jsonl")"
tail -5 "$out/graph.err"
