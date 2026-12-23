#!/usr/bin/env bash
# Runs inside the model build Job; the source ref and each mutation are pinned.
set -euo pipefail
base=${1:?expected the model commit}
repo=https://github.com/cybermonklabs/legion.git
prefix=${ENGINE_CONTROL_PREFIX:-refs/heads/infra-6532/engine-model-control}
[[ $prefix == refs/heads/* ]] && git check-ref-format "$prefix" || exit 2
refs=()
declare -A known=() registered=() selected=()
default_rows=()
while IFS=$'\t' read -r rule _; do
  [[ $rule =~ ^[a-zA-Z0-9.-]+$ && ! ${registered[$rule]+duplicate} ]] || exit 2
  default_rows+=("$rule")
  printf -v number '%02d' "${#default_rows[@]}"
  registered[$rule]=$number
  registered[$number]=$number
done < control-rules.tsv
(( ${#default_rows[@]} )) || { printf 'No registered control rows\n' >&2; exit 2; }

rows=("${default_rows[@]}")
if [[ -n ${ENGINE_CONTROL_ROWS:-} ]]; then
  [[ $ENGINE_CONTROL_ROWS =~ ^[a-zA-Z0-9.-]+(,[a-zA-Z0-9.-]+)*$ ]] || {
    printf 'Invalid control row filter: %s\n' "$ENGINE_CONTROL_ROWS" >&2
    exit 2
  }
  IFS=, read -r -a terms <<<"$ENGINE_CONTROL_ROWS"
  rows=()
  for term in "${terms[@]}"; do
    if [[ $term =~ ^([0-9]{2})-([0-9]{2})$ ]]; then
      first=$((10#${BASH_REMATCH[1]}))
      last=$((10#${BASH_REMATCH[2]}))
      (( first <= last )) || { printf 'Empty control row range: %s\n' "$term" >&2; exit 2; }
      for ((row=first; row<=last; row++)); do
        printf -v number '%02d' "$row"
        rows+=("$number")
      done
    else
      rows+=("$term")
    fi
  done
fi
while IFS='=' read -r rule sha; do
  [[ -n $rule ]] || continue
  [[ $rule =~ ^[a-zA-Z0-9.-]+$ && $sha =~ ^[0-9a-f]{40}$ && ! ${known[$rule]+duplicate} ]] || exit 2
  refs+=("$prefix/$rule:refs/control/$rule")
  known[$rule]=$sha
done <<<"$ENGINE_CONTROLS"
for rule in "${rows[@]}"; do
  number=${registered[$rule]:-}
  [[ -n $number ]] || { printf 'Unknown control row %s\n' "$rule" >&2; exit 2; }
  [[ ! ${selected[$number]+duplicate} ]] || { printf 'Duplicate control row %s\n' "$rule" >&2; exit 2; }
  selected[$number]=1
  [[ ${known[$rule]+present} ]] || { printf 'Missing control %s\n' "$rule" >&2; exit 2; }
done
(( ${#rows[@]} && ${#rows[@]} == ${#refs[@]} )) || { printf 'Unexpected control refs\n' >&2; exit 2; }
printf 'Checking control rows %s under %s against %s\n' "${rows[*]}" "$prefix" "$base"
scratch=$(mktemp -d)
git -C "$scratch" init --quiet
git -C "$scratch" remote add origin "$repo"
git -C "$scratch" config remote.origin.promisor true
git -C "$scratch" config remote.origin.partialclonefilter blob:none
git -C "$scratch" sparse-checkout set models/engine
if ! git -C "$scratch" fetch --no-tags --depth=2 --filter=blob:none origin "${refs[@]}"; then
  printf 'Could not fetch selected controls below %s\n' "$prefix" >&2
  exit 1
fi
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
