#!/usr/bin/env bash
# The sleep rule of the TypeScript tests: Biome's plugin .github/biome/no-test-sleep.grit over the
# whole tree, with the Biome that bun.lock pins and the tree's own configurations, which run it on
# each *.test.ts, *.test.tsx and *.e2e.ts file outside packages/dispatch/e2e and
# packages/dispatch/web/src that the Bun list (.github/biome/bun-sleep-allowlist.json) does not
# name. Biome prints the file and the line of each real-clock sleep it reports. Then, whatever
# Biome found, check-biome-sleeps.ts checks the policy that keeps the rule in force: the list, its
# fixed boundary and its base, the configurations, the canaries and the suppressions.
# .github/ci-notes/ci-job-lint.md#the-sleep-rule-of-the-typescript-tests lists each check.
#
# The whole-tree check (check-biome-tree.sh) skips the plugin; this check runs only the plugin
# (--only=plugin), so neither pays for the other's rules.
#
# Exits 1 when Biome reports a sleep or the policy is broken, each named. Exits 2 when this check
# cannot tell what Biome read or cannot read the policy, or when Biome itself fails. A run that read
# nothing is never reported clean.
#
# Run from anywhere, after `bun install`: .github/scripts/check-biome-sleeps.sh. Run so, the policy
# has no base, and holds the list to its fixed boundary alone. The test target
# //.github/scripts:check_biome_sleeps, which CI runs in a leg of a test job of ci.yaml, runs it in
# the sandbox over the files it declares, with the list at the change base
# (check-biome-sleeps-ci.sh): LEGION_BASE_SHA=<commit> bazel test //.github/scripts:check_biome_sleeps
set -euo pipefail

cd "$(dirname "$0")/../.."

biome=node_modules/.bin/biome
if [ ! -x "$biome" ]; then
  echo "check-biome-sleeps: $biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi
if ! command -v bun > /dev/null; then
  echo "check-biome-sleeps: bun is not on PATH, so the sleep policy cannot be read" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

set +e
"$biome" lint . --only=plugin --colors=off --max-diagnostics=none 2>&1 | tee "$log"
biome_status=${PIPESTATUS[0]}
bun .github/scripts/check-biome-sleeps.ts
policy_status=$?
set -e

# Biome's summary line, `Checked <n> file(s) in <time>.`, is the record that the run read the tree.
read_status=0
if ! checked=$(grep -oE '^Checked [0-9]+ files? in ' "$log"); then
  echo "check-biome-sleeps: Biome printed no summary line, so this check cannot tell what it read" >&2
  read_status=2
elif [[ "$checked" =~ ^Checked\ 0\  ]]; then
  echo "check-biome-sleeps: Biome checked no file, so this check has nothing to call clean" >&2
  read_status=2
fi

# Biome exits 1 for the diagnostics it reports, each a sleep, and with another status when it fails.
# Any policy status other than 0 and 1 reads as 2, whether the policy set it or Bun failed to run it.
# The worst of the three wins, 2 before 1.
case $biome_status in
  0 | 1) ;;
  *) biome_status=2 ;;
esac
case $policy_status in
  0 | 1) ;;
  *) policy_status=2 ;;
esac
status=$read_status
for each in "$biome_status" "$policy_status"; do
  if [ "$each" -gt "$status" ]; then
    status=$each
  fi
done
if [ "$biome_status" -eq 1 ]; then
  echo "check-biome-sleeps: Biome reported a real-clock sleep in a test file the Bun list does not name; wait for the fact or move the time on a fake clock (docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)"
fi
exit "$status"
