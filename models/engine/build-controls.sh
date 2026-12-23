#!/usr/bin/env bash
# Runs inside the model build Job; the source ref and each mutation are pinned.
set -euo pipefail
base=${1:?expected the model commit}
repo=https://github.com/cybermonklabs/legion.git
prefix=refs/heads/infra-6532/engine-model-control
scratch=$(mktemp -d)
git -C "$scratch" init --quiet
git -C "$scratch" remote add origin "$repo"
git -C "$scratch" config remote.origin.promisor true
git -C "$scratch" config remote.origin.partialclonefilter blob:none
git -C "$scratch" sparse-checkout set models/engine
refs=()
declare -A known=()
while IFS='=' read -r rule sha; do
  [[ -n $rule ]] || continue
  [[ $rule =~ ^[a-zA-Z0-9.-]+$ && $sha =~ ^[0-9a-f]{40}$ && ! ${known[$rule]+duplicate} ]] || exit 2
  refs+=("$prefix/$rule:refs/control/$rule")
  known[$rule]=$sha
done <<<"$ENGINE_CONTROLS"
(( ${#refs[@]} > 0 )) || exit 2
expected=0
while IFS=$'\t' read -r rule _; do
  [[ ${known[$rule]+present} ]] || { printf 'Missing control %s\n' "$rule" >&2; exit 2; }
  expected=$((expected + 1))
done < control-rules.tsv
(( expected == ${#refs[@]} )) || { printf 'Unexpected control refs\n' >&2; exit 2; }
git -C "$scratch" fetch --no-tags --depth=2 --filter=blob:none origin "${refs[@]}"
failed=0
while IFS='=' read -r rule sha; do
  [[ -n $rule ]] || continue
  # Compare against the named ref as well as the supplied object, then check the parent.
  if [[ $(git -C "$scratch" rev-parse --verify "refs/control/$rule") != "$sha" ]] ||
     [[ $(git -C "$scratch" show -s --format=%P "$sha") != "$base" ]] ||
     ! git -C "$scratch" switch --quiet --detach "$sha"; then
    printf 'CONTROL %s %s checkout-failed\n' "$rule" "$sha"
    failed=1
    continue
  fi
  if (cd "$scratch/models/engine" && lake build && lake env lean -DwarningAsError=true Control.lean); then
    printf 'CONTROL %s %s builds Engine.V7.RuleRunner.Control.counterexample\n' "$rule" "$sha"
  else
    printf 'CONTROL %s %s failed\n' "$rule" "$sha"
    failed=1
  fi
done <<<"$ENGINE_CONTROLS"
exit "$failed"
