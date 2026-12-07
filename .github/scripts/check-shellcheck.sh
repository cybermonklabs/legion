#!/usr/bin/env bash
# check:shellcheck of the root mise.toml (dispatch://INFRA-8352/spec, R3 and Decision 11):
# ShellCheck at error severity over the shell-class files of the change, with the ShellCheck that
# mise.toml pins on the PATH that mise gives the task. It only selects files and passes
# ShellCheck's own exit status through: it reads no diagnostic, and ShellCheck prints its own.
#
# The files are those of the `shell` class, `git ls-files ':(attr:quality-class=shell)'`, and a
# class with no tracked file is refused as UNKNOWN. With MISE_AFFECTED_BASE set and not empty (the
# change's base, which sets `mise run --affected-base` too), they are the shell-class files that
# `git diff --name-only --no-renames --diff-filter=d <base> HEAD` names, and the whole class where
# that diff holds .gitattributes, mise.toml, mise.lock or .github/workflows/ci-job-lint.yaml, each
# of which can change what the class holds or how ShellCheck runs; a change to this script is held
# by its harness. A base this clone lacks is refused, since the task fetches nothing
# (GIT_NO_LAZY_FETCH=1; the spec's R2). With no base, or an empty one (the lint job's on a
# dispatched or scheduled run), they are the whole class.
#
# It runs one `shellcheck --norc --severity=error --format=gcc -- <file>` for each file, in
# `git ls-files` order, as many at once as the machine has CPUs (getconf _NPROCESSORS_ONLN).
# Measured with ShellCheck 0.11.0 on 4 CPUs in that order, the whole class took 137 s at 4 at once
# with a peak of 2.58 GiB; the largest file, check-ci-filters.test.sh, peaks at 2.30 GiB alone.
# Largest first would start the four largest files together, whose own peaks add to 4.38 GiB
# (dispatch://INFRA-8352/comment/4fa6d71a-7dff-4ce8-82d8-16e9177412aa). ShellCheck 0.11.0 refuses
# GHC's heap limits, so nothing caps one process.
#
# It exits with the highest status any ShellCheck process returned: 0, 1 for findings, and 2 to 4
# for ShellCheck's own errors (2 for a file it cannot read), naming the file of each status above
# 1, and it prints how many files ShellCheck read. A file whose status went unrecorded counts as 2,
# named. It exits 2 too, before ShellCheck runs, for an empty class and a base the clone lacks.
#
# Run from anywhere: .github/scripts/check-shellcheck.sh, or `mise run check:shellcheck`.
# CI runs it in ci.yaml's lint job as that task, and its tests (check-shellcheck.test.sh) in
# ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."
export GIT_NO_LAZY_FETCH=1
# --norc keeps a .shellcheckrc from changing what is read; SHELLCHECK_OPTS would do the same from
# the environment, so a contributor's run reads what CI's reads.
unset SHELLCHECK_OPTS

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

shell_class=':(attr:quality-class=shell)'
git ls-files -z -- "$shell_class" > "$work/class"
if [ ! -s "$work/class" ]; then
  echo "check-shellcheck: UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing"
  exit 2
fi

base=${MISE_AFFECTED_BASE:-}
if [ -z "$base" ]; then
  scope="the whole shell class, since MISE_AFFECTED_BASE names no base"
  cp "$work/class" "$work/files"
else
  if ! git cat-file -e "$base^{commit}" 2> /dev/null; then
    echo "check-shellcheck: the base $base (MISE_AFFECTED_BASE) is not a commit in this clone, and this task fetches nothing: fetch it before the task runs"
    exit 2
  fi
  git diff -z --name-only --no-renames --diff-filter=d "$base" HEAD > "$work/diff"
  sweep=""
  while IFS= read -r -d '' changed; do
    case $changed in
      .gitattributes | mise.toml | mise.lock | .github/workflows/ci-job-lint.yaml)
        sweep=$changed
        break
        ;;
    esac
  done < "$work/diff"
  if [ -n "$sweep" ]; then
    scope="the whole shell class, since the change from $base edits $sweep"
    cp "$work/class" "$work/files"
  else
    scope="the shell-class files that the change from $base adds or edits"
    git diff -z --name-only --no-renames --diff-filter=d "$base" HEAD -- "$shell_class" > "$work/files"
  fi
fi

count=$(($(tr -cd '\0' < "$work/files" | wc -c)))
echo "check-shellcheck: ShellCheck reads $count file(s): $scope"
if [ "$count" -eq 0 ]; then
  echo "check-shellcheck: ShellCheck read 0 files"
  exit 0
fi

# xargs takes each file with its place in the list, and each process writes ShellCheck's status
# to a file named by that place, since xargs keeps no status of its own but whether one failed.
i=0
while IFS= read -r -d '' file; do
  i=$((i + 1))
  printf '%s\0%s\0' "$i" "$file"
done < "$work/files" > "$work/queue"
mkdir "$work/status"
# shellcheck disable=SC2016 # the shell xargs starts expands these, once for each file
STATUS_DIR="$work/status" xargs -0 -n 2 -P "$(getconf _NPROCESSORS_ONLN)" \
  sh -c 'shellcheck --norc --severity=error --format=gcc -- "$2"; echo "$?" > "$STATUS_DIR/$1"' sh < "$work/queue" ||
  echo "check-shellcheck: xargs exited $?; each file whose status it left unrecorded is named below"

highest=0
i=0
while IFS= read -r -d '' file; do
  i=$((i + 1))
  status=""
  if [ -s "$work/status/$i" ]; then
    read -r status < "$work/status/$i"
  fi
  if [ -z "$status" ]; then
    echo "check-shellcheck: no ShellCheck status was recorded for $file, which counts as 2"
    status=2
  elif [ "$status" -gt 1 ]; then
    echo "check-shellcheck: ShellCheck exited $status on $file"
  fi
  [ "$status" -le "$highest" ] || highest=$status
done < "$work/files"
echo "check-shellcheck: ShellCheck read $count file(s), and the highest status it exited with is $highest"
exit "$highest"
