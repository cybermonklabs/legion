mkdir -p /work/out /tmp/bin; exec > >(tee /work/out/all.log) 2>&1
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/out/install.log 2>&1 || tail -20 /work/out/install.log
scripts/fetch-ci-tool.sh bazelisk /tmp/bin/bazel
run() { EDITS_WITH=v8 EDITS_COUNT=$1 EDITS_SEED=$2 /tmp/bin/bazel --output_user_root=/work/bazel --host_jvm_args=-Xmx2g run --jobs=6 //packages/envoy/internal/dispatch/docs/editcompare:edits_v8; }
echo "== ten"; run 10 31 > /work/out/v8-10.log 2>&1; echo "exit $?"; tail -40 /work/out/v8-10.log | cut -c1-1500
echo "== fifty"; run 50 32 > /work/out/v8-50.log 2>&1; echo "exit $?"; tail -25 /work/out/v8-50.log | cut -c1-1500
echo "== without settings"; /tmp/bin/bazel --output_user_root=/work/bazel run //packages/envoy/internal/dispatch/docs/editcompare:edits_v8 2>&1 | tail -6 | cut -c1-600
echo "== done"
