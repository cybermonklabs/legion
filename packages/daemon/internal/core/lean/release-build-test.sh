#!/usr/bin/env bash
set -euo pipefail
root=${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}/packages/daemon/internal/core/lean/.lake/build/lib/lean/Cores/Workflow
modules=(AgentWaitRules StartAgentExclusive StartAgentMove StartAgentRelease StartAgentReport StartAgentSettle StartAgentGroup HeldRelease MemberClausesKeep)
for module in "${modules[@]}"; do
  [[ -s "$root/$module.olean" ]] || { printf 'No compiled module for %s\n' "$module" >&2; exit 1; }
  printf 'Built Cores.Workflow.%s\n' "$module"
done
printf '%d guarded Lean modules built\n' "${#modules[@]}"
