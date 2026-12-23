#!/usr/bin/env bash
# One-off run, inside a build Job at a commit that holds the head plus .hctl/: each of the branch's
# e2e/__tests__ files (files.txt) once at the head, then each control (controls.tsv: name, file,
# test-name pattern) with only its patch applied. A control holds when its selection has a
# failure under the patch and none at the head. Results go to /work/out/hctl-results.tsv, and each
# run's output to /work/out/hctl-logs/.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root/packages/dispatch" || exit 3
out=/work/out; logs=$out/hctl-logs; mkdir -p "$logs"
results=$out/hctl-results.tsv
printf 'kind\tname\tfile\tpass\tfail\n' >"$results"
counts() {
  local pass fail
  pass=$(grep -a -E '^\s*[0-9]+ pass$' "$1" | tail -1 | tr -dc 0-9)
  fail=$(grep -a -E '^\s*[0-9]+ fail$' "$1" | tail -1 | tr -dc 0-9)
  echo "${pass:-0} ${fail:-0}"
}
r=0
while read -r file; do
  [[ -z $file ]] && continue
  log=$logs/head-$(basename "$file").log
  timeout 900 bun test --timeout 60000 "$file" >"$log" 2>&1
  read -r p f <<<"$(counts "$log")"
  printf 'head\t-\t%s\t%s\t%s\n' "$file" "$p" "$f" >>"$results"
  echo "HEAD $file: $p pass, $f fail"
  ((f == 0 && p > 0)) || r=1
done <"$root/.hctl/files.txt"
while IFS=$'\t' read -r name file pattern; do
  [[ -z $name ]] && continue
  git -C "$root" apply -p1 ".hctl/$name.patch" || { echo "CONTROL $name: patch does not apply"; r=1; continue; }
  log=$logs/control-$name.log
  if [[ -n $pattern ]]; then
    timeout 900 bun test --timeout 60000 "$file" -t "$pattern" >"$log" 2>&1
  else
    timeout 900 bun test --timeout 60000 "$file" >"$log" 2>&1
  fi
  git -C "$root" apply -R -p1 ".hctl/$name.patch" || { echo "control $name does not reverse" >&2; exit 3; }
  read -r p f <<<"$(counts "$log")"
  printf 'control\t%s\t%s\t%s\t%s\n' "$name" "$file" "$p" "$f" >>"$results"
  echo "CONTROL $name ($file${pattern:+ -t $pattern}): $p pass, $f fail; failing rows:"
  grep -a -E '^\(fail\) ' "$log" | cut -c1-220
  ((f > 0)) || r=1
done <"$root/.hctl/controls.tsv"
cat "$results"
exit $r
