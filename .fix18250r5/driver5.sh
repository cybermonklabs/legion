#!/usr/bin/env bash
# Fix18250R3, #18250 round 5, run 5 (red for Reviewer18250 round 4 L3). In the pod, at the scratch commit that
# holds this file on 314143fb:
#   C0   the package and the script test at 314143fb;
#   PEEL commit() in main.go resolves REF, not REF^{commit}: at 314143fb (the annotated-tag case must fail),
#        and at 4c699237 (no test sends a tag object, so every test passes: the gap).
set -u
main() {
  local head old T
  head=$(git rev-parse HEAD)
  old=4c6992376b429e9be77fa5a526999041bfdc2303
  T=${RUNNER_TEMP:-/tmp}/r5
  rm -rf "$T" && mkdir -p "$T"
  echo "S5 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version)"; (cd packages/daemon && go version)

  gotest() { # label [VAR=value...]
    local label=$1 e pass fail; shift
    (cd packages/daemon && env "$@" CGO_ENABLED=1 go test -buildvcs=false -count=1 -v ./cmd/migration-rollback-check >"$T/go-$label.log" 2>&1)
    e=$?
    pass=$(awk '/^--- PASS/{n++} END{print n+0}' "$T/go-$label.log")
    fail=$(awk '/^--- FAIL/{n++} END{print n+0}' "$T/go-$label.log")
    echo "RESULT go $label exit=$e top_pass=$pass top_fail=$fail $(date -u +%FT%TZ)"
    awk '/\[build failed\]|\[setup failed\]|^TestMain|: undefined|declared and not used|cannot use/' "$T/go-$label.log" | cut -c1-300 | awk 'n++ < 10' | sed 's/^/  BUILD /'
    awk '/^ *--- FAIL/' "$T/go-$label.log" | awk 'n++ < 40' | sed 's/^/  GO /'
    awk '/^ +rollback_test.go:[0-9]+:/' "$T/go-$label.log" | cut -c1-700 | awk 'n++ < 12' | sed 's/^/  GOMSG /'
    awk '/--- (PASS|FAIL): TestTheRecordsCommandTakes/' "$T/go-$label.log" | cut -c1-200 | sed 's/^/  ROW /'
  }
  shtest() { # label [VAR=value...]
    local label=$1 e; shift
    env "$@" bash .github/scripts/release-check-daemon-rollback.test.sh >"$T/sh-$label.log" 2>&1
    e=$?
    echo "RESULT sh $label exit=$e"
    awk '/^FAIL |failures|every case passed|fatal:/' "$T/sh-$label.log" | cut -c1-300 | awk 'n++ < 14' | sed 's/^/  SH /'
  }
  plant() { # label file fixed-string replacement
    local label=$1 file=$2 from=$3 to=$4 n s
    n=$(grep -c -F -- "$from" "$file")
    [ "$n" = 1 ] || { echo "UNKNOWN: plant $label matches $n lines in $file"; exit 9; }
    s=$(<"$file")
    printf '%s\n' "${s/"$from"/"$to"}" >"$file"
    echo "PLANT $label:"; git diff -U0 -- "$file" | awk '/^[-+][^-+]/' | cut -c1-300 | sed 's/^/  /'
  }
  unplant() { git checkout -q -- "$1"; git diff --quiet || { echo "UNKNOWN: dirty after revert of $1"; exit 9; }; }

  local mg=packages/daemon/cmd/migration-rollback-check/main.go
  local pfrom='"--end-of-options", ref+"^{commit}")' pto='"--end-of-options", ref)'

  echo "=== C0 at S5"
  gotest C0
  shtest C0
  echo "=== PEEL at S5: commit() does not peel to the commit"
  plant PEEL "$mg" "$pfrom" "$pto"
  gotest PEEL
  unplant "$mg"
  echo "=== PEEL gap at 4c699237"
  git checkout -q --detach "$old" && [ "$(git rev-parse HEAD)" = "$old" ] || { echo "UNKNOWN: checkout $old"; exit 9; }
  plant PEEL-old "$mg" "$pfrom" "$pto"
  gotest PEEL-gap-at-4c699237
  unplant "$mg"
  git checkout -q --detach "$head"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
