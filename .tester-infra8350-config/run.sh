#!/usr/bin/env bash
# INFRA-8350 tester: c-gazelle-configuration fixture part at CARRY_SHA, and its negative control
# with legion-carry built from FAULT_SHA. Run by legion-remote-test --sh with --artifacts /work/out,
# or by .github/workflows/tester-infra8350-config.yaml with PROOF_ROOT, PROOF_OUT and the
# GitHub settings (PROOF_ROUTE=github-actions, PROOF_GATE=record) in its environment.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
export CARRY_SHA=${1:?carry sha} FAULT_SHA=${2:?fault sha}
# uid 1000 cannot write /work itself: the proof lives under the route's TMPDIR (/work/tmp), and the
# evidence under /work/out, which the route makes for --artifacts.
export PROOF_ROOT=${PROOF_ROOT:-${TMPDIR:-/work/tmp}/proof} PROOF_OUT=${PROOF_OUT:-/work/out/proof} PROOF_INPUT=$here
mkdir -p "$PROOF_ROOT/bin" "$PROOF_OUT" "$PROOF_ROOT/home" "$PROOF_ROOT/tmp" || exit 3
export HOME=$PROOF_ROOT/home TMPDIR=$PROOF_ROOT/tmp
export NATIVE_BAZEL=$PROOF_ROOT/bin/native-bazel BAZELISK_HOME=$PROOF_ROOT/bazelisk
# Four parallel Bazel and Go jobs: the node shows 31 GiB of memory for a 48Gi limit.
export PYTHONDONTWRITEBYTECODE=1 PROOF_CPUS=${PROOF_CPUS:-4}
jvm=${PROOF_JVM:--Xmx4g} bazel_mem=${PROOF_BAZEL_MEM:-16384}
sha256sum "$here"/* >"$PROOF_OUT/harness-sha256.txt"
cp -a "$here" "$PROOF_OUT/harness"
git -C "$here" rev-parse HEAD HEAD^ HEAD^{tree} >"$PROOF_OUT/harness-commit.txt" 2>&1
{
	echo "date: $(date -u +%FT%TZ)"
	echo "nproc: $(nproc)"
	echo "taskset: $(taskset -cp $$ 2>&1)"
	echo "cpu.max: $(cat /sys/fs/cgroup/cpu.max 2>&1)"
	echo "memory.max: $(cat /sys/fs/cgroup/memory.max 2>&1)"
	echo "GOMAXPROCS=${GOMAXPROCS:-} PROOF_CPUS=$PROOF_CPUS"
	echo "PROOF_POD_NAME=${PROOF_POD_NAME:-} PROOF_JOB_NAME=${PROOF_JOB_NAME:-} PROOF_IMAGE=${PROOF_IMAGE:-}"
	uname -a
	go version
	echo "PATH=$PATH"
	for t in bazel bazelisk gazelle buildozer buildifier git go bun python3; do echo "$t: $(command -v "$t" || echo absent)"; done
	df -h /work "$PROOF_ROOT" /
	free -g
} >"$PROOF_OUT/host.txt" 2>&1
cat "$PROOF_OUT/host.txt"
curl -fsSL --retry 3 -o "$NATIVE_BAZEL" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 3
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $NATIVE_BAZEL" | sha256sum --check --strict || exit 3
chmod 755 "$NATIVE_BAZEL"
cat >"$HOME/.bazelrc" <<EOF
startup --output_user_root=$PROOF_ROOT/bazel-output
startup --host_jvm_args=$jvm
common --repository_cache=$PROOF_ROOT/bazel-repository-cache
common --disk_cache=$PROOF_ROOT/bazel-disk-cache
build --jobs=$PROOF_CPUS
build --local_resources=cpu=$PROOF_CPUS
build --local_resources=memory=$bazel_mem
EOF
cp "$HOME/.bazelrc" "$PROOF_OUT/home-bazelrc.txt"
python3 -u "$here/proof.py" 2>&1 | tee "$PROOF_OUT/proof.log"
rc=${PIPESTATUS[0]}
{ du -sx -B1 "$PROOF_ROOT"; df -B1 "$PROOF_ROOT"; } >"$PROOF_OUT/disk-end.txt" 2>&1
echo "PROOF_RUN_EXIT $rc"
exit "$rc"
