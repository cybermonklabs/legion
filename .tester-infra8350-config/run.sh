#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
carry=${1:-} fault=${2:-} phase=${3:-}
if [[ ! $carry =~ ^[0-9a-f]{40}$ || ! $fault =~ ^[0-9a-f]{40}$ ]]; then
  echo 'run.sh: required arguments: repaired full carry SHA, full fault SHA, phase' >&2
  exit 64
fi
if [[ $carry == 52a719633be58224c744abe2fff02f1390024d0b ]]; then
  echo 'run.sh: refusing old H for replacement run' >&2
  exit 64
fi
case "$phase" in
  prepare|summary|extract-aliases-true-positive|extract-aliases-true-negative|extract-aliases-false-positive|extract-aliases-false-negative|cipher-positive|cipher-negative) ;;
  *) echo 'run.sh: unknown or missing phase' >&2; exit 64 ;;
esac
if [[ ${GITHUB_ACTIONS:-} != true || ${RUNNER_OS:-} != Linux || ${RUNNER_ARCH:-} != X64 || ${PROOF_ROUTE:-} != github-actions || ${PROOF_GATE:-} != record ]]; then
  echo 'run.sh: native proof requires approved native Linux x64 GitHub Actions route with PROOF_GATE=record' >&2
  exit 64
fi
export CARRY_SHA=$carry FAULT_SHA=$fault
export PROOF_ROOT=${PROOF_ROOT:?required proof work path} PROOF_OUT=${PROOF_OUT:?required evidence path} PROOF_INPUT=$here
mkdir -p "$PROOF_ROOT/bin" "$PROOF_OUT" "$PROOF_ROOT/home" "$PROOF_ROOT/tmp" || exit 3
export HOME=$PROOF_ROOT/home TMPDIR=$PROOF_ROOT/tmp
export NATIVE_BAZEL=$PROOF_ROOT/bin/native-bazel BAZELISK_HOME=$PROOF_ROOT/bazelisk
export PYTHONDONTWRITEBYTECODE=1 PROOF_CPUS=4
if [[ $phase == prepare ]]; then
  if [[ $(nproc) != 4 ]]; then echo 'run.sh: requires native four-CPU runner' >&2; exit 64; fi
  jvm=${PROOF_JVM:--Xmx3g} bazel_mem=${PROOF_BAZEL_MEM:-8192}
  sha256sum "$here"/* >"$PROOF_OUT/harness-sha256.txt"
  cp -a "$here" "$PROOF_OUT/harness"
  git -C "$here" rev-parse HEAD HEAD^ 'HEAD^{tree}' >"$PROOF_OUT/harness-commit.txt" 2>&1
  curl -fsSL -o "$NATIVE_BAZEL" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 3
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
fi
python3 -u "$here/proof.py" "$phase" > >(tee "$PROOF_OUT/$phase.stdout") 2> >(tee "$PROOF_OUT/$phase.stderr" >&2)
rc=$?
wait
printf 'PROOF_RUN_EXIT %s %s\n' "$phase" "$rc" >&2
exit "$rc"
