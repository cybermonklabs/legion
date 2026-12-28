#!/usr/bin/env bash
set -euo pipefail

scratch=/work/.tmp/cap-dispatch.HLROZbl7
release=$scratch/rules_go-v0.65.0.zip
action_memory=$scratch/main-inputs/patches/rules_go-action-memory.patch
sources=$scratch/sources

printf '%s  %s\n' d4a6e93dc63944172bc3b915a11bfa8d7391c9f1fdc11d7e43724f497617f0e5 "$release" | sha256sum -c -
cmp "$action_memory" "$scratch/parallel-inputs/patches/rules_go-action-memory.patch"
cmp "$action_memory" "$scratch/dispatch-inputs/patches/rules_go-action-memory.patch"

action_memory_base() {
  local dir=$1
  git -C "$dir" init -q
  git -C "$dir" add -A
  git -C "$dir" apply --index --check -p1 "$action_memory"
  git -C "$dir" apply --index -p1 "$action_memory"
  git -C "$dir" -c user.name='Patch generator' -c user.email=generator@example.invalid \
    -c core.hooksPath=/dev/null -c commit.gpgSign=false commit -qm 'rules_go v0.65.0 after action-memory'
}

mkdir "$sources"
for variant in main parallel red generate repeat apply-check; do
  dir=$sources/$variant
  mkdir "$dir"
  unzip -q "$release" -d "$dir"
  action_memory_base "$dir"
  printf '%s prerequisite tree: ' "$variant"
  git -C "$dir" rev-parse 'HEAD^{tree}'
done

for variant in main parallel red generate repeat; do
  input=$variant
  case "$variant" in red|generate|repeat) input=dispatch ;; esac
  dir=$sources/$variant
  patch=$scratch/$input-inputs/patches/rules_go-case-cap.patch
  git -C "$dir" apply --index --check -p1 "$patch"
  git -C "$dir" apply --index -p1 "$patch"
  printf '%s patched source tree: ' "$variant"
  git -C "$dir" write-tree
done

git -C "$sources/main" diff --cached > "$scratch/main-regenerated.patch"
cmp "$scratch/main-inputs/patches/rules_go-case-cap.patch" "$scratch/main-regenerated.patch"
printf 'Current main staged source diff matches the checked-in patch byte for byte.\n'
