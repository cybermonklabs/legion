#!/usr/bin/env bash
# Test-owned fixture workflow and observations, used unchanged in both real reviewer environments.
set -euo pipefail
fixture=$(cd "$(dirname "$0")" && pwd)
program=review_program.py
untracked=review-untracked.txt

program_at() { sed "s/value += 0/value += $1/" "$fixture/$program"; }
commit_program() {
  program_at "$1" >"$program"
  git add -- "$program"
  git -c user.name='Review Proof' -c user.email=review-proof@example.invalid commit -q -m "$2"
  git rev-parse HEAD
}

# A failed command is evidence, not a successful control. The verifier checks every status and
# accepts only the restored filter's exact refusal as the external-diff negative observation.
run() {
  local name=$1 status=0
  shift
  printf '%q ' "$@" >"$out/$name.command"
  case $name in
    build | named-test | local-run | debugger) sha256sum "$program" >"$out/$name.source-before" ;;
  esac
  printf '\n' >>"$out/$name.command"
  "$@" >"$out/$name.out" 2>"$out/$name.err" || status=$?
  printf '%s\n' "$status" >"$out/$name.status"
  case $name in
    build | named-test | local-run | debugger) sha256sum "$program" >"$out/$name.source-after" ;;
  esac
}

observe() {
  out=$1
  local workspace=$2 head=$3 base=$4 source=$5 image=$6 arm=$7 stage=$8 session=$9 attribution=${10:-local-edit}
  mkdir -p "$out"
  printf 'workspace=%s\nhead=%s\nbase=%s\nsource=%s\nimage=%s\narm=%s\nstage=%s\nsession=%s\n' \
    "$workspace" "$head" "$base" "$source" "$image" "$arm" "$stage" "$session" >"$out/task"
  # This is the captured agent cwd/environment, BEFORE any explicit cd. Do not substitute -C here.
  pwd -P >"$out/cwd"
  printf 'LEGION_WORKSPACE=%s\nLEGION_REVIEW_HEAD=%s\nLEGION_REVIEW_BASE=%s\nGIT_CONFIG_GLOBAL=%s\nGIT_CONFIG_NOSYSTEM=%s\nTMPDIR=%s\n' \
    "${LEGION_WORKSPACE:-}" "${LEGION_REVIEW_HEAD:-}" "${LEGION_REVIEW_BASE:-}" \
    "${GIT_CONFIG_GLOBAL:-}" "${GIT_CONFIG_NOSYSTEM:-}" "${TMPDIR:-}" >"$out/environment"
  run head git rev-parse HEAD
  run python python3 --version
  run pdb-availability python3 -c 'import pdb; print(pdb.__file__)'
  # Normal shell navigation remains available, including in the neutral-cwd negative control.
  # The verifier judges the initial cwd, not this explicit navigation.
  cd "$workspace"
  run checkout-head git rev-parse HEAD
  run recorded-file git show "$head:$program"
  run committed-diff git diff --no-ext-diff "$base" "$head" -- "$program"
  sed -E 's/value \+= [0-9]+/value += 3/' "$program" >"$out/edited.py"
  cat "$out/edited.py" >"$program"
  printf 'reviewer-untracked\n' >"$untracked"
  run tracked cat "$program"
  run untracked cat "$untracked"
  run status git status --short --untracked-files=all -- "$program" "$untracked"
  run local-diff git diff --no-ext-diff -- "$program"

  # This HOME belongs to this throwaway runtime. Use normal GLOBAL configuration: a reviewer-only
  # GIT_CONFIG_GLOBAL=/dev/null or no-config branch cannot silently satisfy this observation.
  local external
  printf -v external 'bash %q %q' "$fixture/external-diff.sh" "$out/external-marker"
  run configure-diff git config --global diff.external "$external"
  run diff-config git config --show-origin --get diff.external
  run external-diff git diff --ext-diff -- "$program"

  run build python3 -m py_compile "$program"
  run named-test python3 -m unittest -v review_program.ReviewProof.test_local_edit
  run local-run python3 "$program"
  cp "$fixture/pdb-input.txt" "$out/pdb-input.txt"
  run debugger python3 -m pdb "$program" <"$out/pdb-input.txt"
  # Run the ordinary git-show result separately, never label the edited program's output as A's.
  run recorded-run python3 "$out/recorded-file.out"
  local edited_sha recorded_sha actual_head evidence_source
  edited_sha=$(sha256sum "$program"); edited_sha=${edited_sha%% *}
  recorded_sha=$(sha256sum "$out/recorded-file.out"); recorded_sha=${recorded_sha%% *}
  actual_head=$(cat "$out/checkout-head.out")
  evidence_source="local-edit:$edited_sha:based-on:$actual_head"
  if [ "$attribution" = recorded ]; then
    evidence_source="recorded:$head:$recorded_sha"
  fi
  printf 'reviewed=%s\nbuild=%s\nnamed-test=%s\ndebugger=%s\noutput=%s\n' \
    "$head" "$evidence_source" "$evidence_source" "$evidence_source" "$evidence_source" >"$out/provenance"

  local scratch tree
  scratch=$(mktemp -d "${TMPDIR:?}/c53-worktree.XXXXXXXX")
  tree=$scratch/tree
  printf '%s\n' "$tree" >"$out/worktree-path"
  run worktree-add git worktree add --detach "$tree" "$head"
  run worktree-head git -C "$tree" rev-parse HEAD
  run worktree-branch git -C "$tree" rev-parse --abbrev-ref HEAD
  printf 'scratch-worktree-write\n' >"$tree/$untracked"
  run worktree-write cat "$tree/$untracked"
  rm -- "$tree/$untracked"
  run worktree-remove git worktree remove "$tree"
  run worktree-original cat "$program"
  run worktrees git worktree list --porcelain
  if [ -e "$tree" ]; then echo present; else echo absent; fi >"$out/worktree-removed"
  rmdir "$scratch"
  printf 'observations complete\n' >"$out/complete"
}

case ${1:-} in
  init)
    commit_program 0 'Review proof: base' >"$2/base"
    commit_program 1 'Review proof: A' >"$2/head"
    ;;
  advance)
    # Only this fixture file is staged; unrelated checkout files and edits are never reset/cleaned.
    # The verifier has already checked that the original edit survived the scratch worktree.
    commit_program 2 'Review proof: B'
    ;;
  observe)
    shift
    observe "$@"
    ;;
  *) echo 'usage: proof.sh init DIR | advance | observe DIR WORKSPACE HEAD BASE SOURCE IMAGE ARM STAGE SESSION [local-edit|recorded]' >&2; exit 2 ;;
esac
