#!/usr/bin/env bash
# usage: faults-run.sh <manifest>
# Each manifest line: name<TAB>label<TAB>test<TAB>patch (patch "-" for a clean run).
# Runs each line in order on the clean tree with its patch applied, keeps each test.log as
# /work/faultrun/<name>.test.log, records the exit code and first failing line, and goes back to
# the clean tree after each line.
set -uo pipefail
manifest=$1
out=${RUNNER_TEMP:-/tmp}/faultrun
mkdir -p "$out"
bindir=${RUNNER_TEMP:-/tmp}/faultrun-bin
mkdir -p "$bindir"
if ! command -v bazel >/dev/null 2>&1; then
  source .github/scripts/ci-tools.sh
  ci_tools_fetch bazel "$bindir/bazel"
  chmod 755 "$bindir/bazel"
  export PATH=$bindir:$PATH
fi
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > "$out/bun-install.log" 2>&1 || echo "faultrun: bun install exited $?"
head=$(git rev-parse HEAD)
summary=$out/summary.tsv
printf 'name\tlabel\ttest\tpatch\texit\tseconds\tfirst_failing_line\n' > "$summary"
while IFS=$'\t' read -r name label test patch; do
  [[ -z $name || $name == \#* ]] && continue
  git checkout -q -- . && git clean -fdq packages
  if [[ $patch != - ]]; then
    if ! git apply "$patch"; then
      printf '%s\t%s\t%s\t%s\tapply-failed\t0\t-\n' "$name" "$label" "$test" "$patch" >> "$summary"
      echo "faultrun: $name: git apply $patch failed"
      continue
    fi
  fi
  started=$(date +%s)
  echo "faultrun: $name: $label $test $patch begins at $(date -u +%FT%TZ)"
  bazel test --config=ci --spawn_strategy=processwrapper-sandbox --nocache_test_results "--build_metadata=COMMIT_SHA=$head" \
    "$label" "--test_arg=-test.run=^${test}\$" --test_arg=-test.v=test2json --test_output=errors > "$out/$name.bazel.log" 2>&1
  rc=$?
  ended=$(date +%s)
  target=${label#//}
  log="bazel-testlogs/${target/://}/test.log"
  if [[ -f $log ]]; then cp "$log" "$out/$name.test.log"; else echo "faultrun: $name: no $log" > "$out/$name.test.log"; fi
  first=$(grep -m1 -E '^\s+[A-Za-z0-9_]+_test\.go:[0-9]+: ' "$out/$name.test.log" | sed -E 's/^\s+//' | cut -c1-600 | tr '\t' ' ')
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$label" "$test" "$patch" "$rc" "$((ended - started))" "${first:--}" >> "$summary"
  echo "faultrun: $name: exit $rc after $((ended - started)) s: ${first:--}"
  echo "faultrun: $name: test.log begins"
  cat "$out/$name.test.log"
  echo "faultrun: $name: test.log ends"
  if [[ $rc -ne 0 && $rc -ne 3 ]]; then echo "faultrun: $name: bazel log tail"; tail -n 60 "$out/$name.bazel.log"; fi
  git checkout -q -- . && git clean -fdq packages
done < "$manifest"
bazel shutdown > /dev/null 2>&1 || true
cat "$summary"
