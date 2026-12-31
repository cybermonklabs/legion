#!/usr/bin/env bash
# Fix18250R3, #18250 round 4, run 1 (red first). In the pod, at the scratch commit that holds this file:
#   N3  a GIT_DIR in the environment the tests start with (go test and the wrapper's script test);
#   N5  core.fileMode=false in the records fixture's git (go test), here and at 11acc5cd;
#   N4  two wrapper faults under the rewritten script test.
set -u
main() {
  local head old T
  head=$(git rev-parse HEAD)
  old=11acc5cd015939d853dc0e57bbb4f66e955b07d8
  T=${RUNNER_TEMP:-/tmp}/r4
  rm -rf "$T" && mkdir -p "$T"
  echo "S1 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version)"; (cd packages/daemon && go version)

  gotest() { # label [VAR=value...]
    local label=$1 e pass fail; shift
    (cd packages/daemon && env "$@" CGO_ENABLED=1 go test -buildvcs=false -count=1 -v ./cmd/migration-rollback-check >"$T/go-$label.log" 2>&1)
    e=$?
    pass=$(awk '/^--- PASS/{n++} END{print n+0}' "$T/go-$label.log")
    fail=$(awk '/^--- FAIL/{n++} END{print n+0}' "$T/go-$label.log")
    echo "RESULT go $label exit=$e top_pass=$pass top_fail=$fail $(date -u +%FT%TZ)"
    awk '/\[build failed\]|\[setup failed\]|^#|: undefined|declared and not used|cannot use|^go: /' "$T/go-$label.log" | awk 'n++ < 10' | sed 's/^/  BUILD /'
    awk '/^ *--- FAIL/' "$T/go-$label.log" | awk 'n++ < 60' | sed 's/^/  GO /'
    awk '/^ +rollback_test.go:[0-9]+:/' "$T/go-$label.log" | cut -c1-400 | awk 'n++ < 12' | sed 's/^/  GOMSG /'
    awk '/^ +(fatal|error):/' "$T/go-$label.log" | cut -c1-300 | sort | uniq -c | awk 'n++ < 6' | sed 's/^/  GITMSG /'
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

  local rt=packages/daemon/cmd/migration-rollback-check/rollback_test.go
  local wr=.github/scripts/release-check-daemon-rollback.sh
  local p5from='"-c", "commit.gpgsign=false"}, args' p5to='"-c", "commit.gpgsign=false", "-c", "core.fileMode=false"}, args'
  local chk='"$scratch/checker" "${records[@]}" "$previous_ref" "$candidate"'

  echo "=== C0 control at S1"
  gotest C0
  shtest C0
  echo "=== N3 a GIT_DIR in the tests' environment, at S1 (no TestMain guard; script test unsets nothing)"
  gotest N3-leak GIT_DIR=/dev/null
  shtest N3-leak GIT_DIR=/dev/null
  echo "=== N5 core.fileMode=false in the fixture's git, at S1 (mode check, no update-index)"
  plant N5 "$rt" "$p5from" "$p5to"
  gotest N5-plant
  unplant "$rt"
  echo "=== N4 wrapper faults under the rewritten script test, at S1"
  plant Fa "$wr" "$chk" "$chk || true"
  shtest Fa
  unplant "$wr"
  plant Fb "$wr" "$chk" "$chk 2>/dev/null"
  shtest Fb
  unplant "$wr"
  echo "=== N5 gap: the same core.fileMode=false plant at 11acc5cd (no mode check)"
  git checkout -q --detach "$old" && [ "$(git rev-parse HEAD)" = "$old" ] || { echo "UNKNOWN: checkout $old"; exit 9; }
  plant N5-old "$rt" "$p5from" "$p5to"
  gotest N5-gap-at-11acc5cd
  unplant "$rt"
  git checkout -q --detach "$head"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
