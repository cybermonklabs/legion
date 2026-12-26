#!/usr/bin/env bash
set -u
workspace=/legion/scratch/tmp/r4.lcFE/ws
logs=/legion/scratch/tmp/r4.lcFE/plan-v9/checks
mkdir -p "$logs"
cd "$workspace"
status=0
(
  cd packages/pi-envoy
  bun test src/skills-guard.test.ts
) >"$logs/skills-guard.log" 2>&1
rc=$?
printf 'skills-guard\t%s\n' "$rc" | tee "$logs/exits.tsv"
if [ "$rc" -ne 0 ]; then status=1; fi
for target in //packages/pi-envoy:pack //packages/pi-shared:bun_test //packages/claude-envoy:bun_test_artifacts; do
  case "$target" in
    //packages/pi-envoy:pack) name=pi-envoy-pack ;;
    //packages/pi-shared:bun_test) name=pi-shared-bun-test ;;
    //packages/claude-envoy:bun_test_artifacts) name=claude-envoy-artifacts ;;
  esac
  bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test \
    --config=ci --sandbox_default_allow_network --test_timeout=900 \
    --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 \
    "$target" >"$logs/$name.log" 2>&1
  rc=$?
  printf '%s\t%s\n' "$target" "$rc" | tee -a "$logs/exits.tsv"
  if [ "$rc" -ne 0 ]; then status=1; fi
done
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown >"$logs/shutdown.log" 2>&1
rc=$?
printf 'bazel-shutdown\t%s\n' "$rc" | tee -a "$logs/exits.tsv"
if [ "$rc" -ne 0 ]; then status=1; fi
exit "$status"
