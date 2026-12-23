#!/usr/bin/env bash
# Create one singly-parented mutant per checked rule, optionally pushing all refs.
set -euo pipefail
here=$(cd -- "$(dirname -- "$0")" && pwd)
cd "$(git -C "$here" rev-parse --show-toplevel)"
base=$(git rev-parse --verify "${1:-HEAD}^{commit}")
[[ $# -le 2 && ( $# -lt 2 || $2 == --push ) ]] || exit 2
refspecs=()
profile=models/engine/Engine/ActiveRules.lean
proof=models/engine/Control.lean
registry=models/engine/control-rules.tsv
scratch=$(mktemp -d)
trap 'unlink "$scratch/index"; rmdir "$scratch"' EXIT
rows=$(git show "$base:$registry")
[[ -n $rows ]] || exit 2
baseline=$(git show "$base:$profile")
[[ $baseline == *'def activeRules : Rules := {}'* ]] || exit 2
while IFS=$'\t' read -r rule field value prop; do
  [[ $rule =~ ^[a-zA-Z0-9.-]+$ && $field =~ ^[A-Za-z]+$ && $value =~ ^([.][[:alnum:]]+|true)$ &&
     $prop =~ ^[[:alnum:]]+$ ]] || exit 2
  selected="def activeRules : Rules := { $field := $value }"
  blob=$(printf '%s\n' "${baseline/'def activeRules : Rules := {}'/$selected}" | git hash-object -w --stdin)
  certificate=$(git hash-object -w --stdin <<LEAN
import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.$prop activeRules := ControlProofs.${prop}Counterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
LEAN
  )
  GIT_INDEX_FILE="$scratch/index" git read-tree "$base"
  GIT_INDEX_FILE="$scratch/index" git update-index --add --cacheinfo "100644,$blob,$profile" \
    --cacheinfo "100644,$certificate,$proof"
  tree=$(GIT_INDEX_FILE="$scratch/index" git write-tree)
  sha=$(git commit-tree "$tree" -p "$base" -m "control(engine): remove rule $rule")
  refspecs+=("$sha:refs/heads/infra-6532/engine-model-control/$rule")
  printf '%s=%s\n' "$rule" "$sha"
done <<<"$rows"
if [[ ${2:-} == --push ]]; then
  git push --atomic origin "${refspecs[@]}" >&2
fi
