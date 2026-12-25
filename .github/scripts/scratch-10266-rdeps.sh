#!/usr/bin/env bash
# Scratch only, never merged: list the test rules that the files this tree changes against <base>
# reach in Bazel's graph: rdeps of each changed file that is a target, and of every target in each
# package whose BUILD file loads a changed .bzl or is itself a changed BUILD file.
# usage: scratch-10266-rdeps.sh <base> <head>
set -uo pipefail
base=${1:?usage: scratch-10266-rdeps.sh <base> <head>}
head=${2:?usage: scratch-10266-rdeps.sh <base> <head>}

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$(mktemp -d)
ci_tools_fetch bazel "$bin/bazel" || exit 3
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH

git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --filter=blob:none origin "$base" || exit 3
out=$(mktemp -d)
git diff --name-only --no-renames "$base" "$head" > "$out/files"
echo "rdeps: $(wc -l < "$out/files") files change against $base:"
sed 's/^/rdeps:   /' "$out/files"
files=() builds=()
while IFS= read -r file; do
  if [ ! -e "$file" ]; then
    echo "rdeps: $file is deleted at HEAD"
    continue
  fi
  dir=$(dirname "$file")
  while [ "$dir" != . ] && [ ! -e "$dir/BUILD.bazel" ] && [ ! -e "$dir/BUILD" ]; do
    dir=$(dirname "$dir")
  done
  if [ "$dir" = . ]; then label="//:$file"; else label="//$dir:${file#"$dir/"}"; fi
  case $file in
    *.bzl | BUILD.bazel | */BUILD.bazel | BUILD | */BUILD) builds+=("$file") ;;
    *) files+=("$label") ;;
  esac
done < "$out/files"
parts=()
[ "${#files[@]}" -eq 0 ] || parts+=("rdeps(//..., set(${files[*]}))")
if [ "${#builds[@]}" -gt 0 ]; then
  joined=$(IFS=,; echo "${builds[*]}")
  parts+=("rdeps(//..., siblings(rbuildfiles(${joined//,/, })))")
fi
joined=$(IFS='|'; echo "${parts[*]}")
query="kind('_test rule', ${joined//|/ + })"
echo "rdeps: query: $query"
status=0
bazel query --keep_going --universe_scope=//... --order_output=no --output=label "$query" > "$out/tests" 2> "$out/query.err" || status=$?
grep -E '^(ERROR|WARNING)' "$out/query.err" | sed 's/^/rdeps: query said: /'
echo "rdeps: bazel query exited $status; $(wc -l < "$out/tests") test rules:"
sed 's/^/rdeps: test: /' "$out/tests"
bazel shutdown > /dev/null 2>&1
