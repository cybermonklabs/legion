set -euo pipefail
[[ $(uname -m) == x86_64 ]]
[[ $(git rev-parse HEAD) == "$CANDIDATE" ]]
case $PART in
  go) changed=bazel/casecap/check.go ;;
  ts) changed=packages/dispatch/e2e/release-smoke.test.ts ;;
  *) exit 64 ;;
esac
out=/work/bun-timeout-helper-inventory-v2-$PART
mkdir -p "$out"
main=$MAIN_REF
git fetch --no-tags origin "$main"
git switch --detach "$main"
git -c user.name='Inventory timing' -c user.email='inventory@example.invalid' merge --no-edit --no-ff "$CANDIDATE"
base=$(git rev-parse HEAD)
git merge-base --is-ancestor "$main" "$base"
git merge-base --is-ancestor "$CANDIDATE" "$base"
printf '\n' >> "$changed"
[[ $(git diff --name-only --no-renames "$base" --) == "$changed" ]]
printf 'part=%s\ncandidate=%s\nmain=%s\ncomparison_base=%s\nchanged=%s\n' "$PART" "$CANDIDATE" "$main" "$base" "$changed" | tee "$out/identity.log"
bin=$(mktemp -d "${TMPDIR:-/tmp}/inventory-bazel.XXXXXXXX")
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
export PATH="$bin:$PATH" BAZEL="$bin/bazel"
start=$(date +%s%N)
status=0
env -u GITHUB_ACTIONS -u CI_COMPARISON_KIND LEGION_BASE_SHA="$base" \
  timeout --kill-after=10s 360 bazel/test-inventory.sh --rules "$out/rules.jsonl" > "$out/inventory.log" 2>&1 || status=$?
end=$(date +%s%N)
printf 'part=%s exit=%s wall_ms=%s\n' "$PART" "$status" "$(((end - start) / 1000000))" | tee "$out/result.log"
cat "$out/inventory.log"
case $PART in
  go) grep -F "Bun timeout ratchet: no launch inputs or registration sources changed from $base" "$out/inventory.log" ;;
  ts) grep -E 'Bun timeout ratchet: compared [1-9][0-9]* commands and [1-9][0-9]* registration sources the change reaches' "$out/inventory.log" ;;
esac
exit "$status"
