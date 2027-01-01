#!/usr/bin/env bash
# Fix18250R3, #18250 round 5, run 4 (green after the L1 and L2 fixes). In the pod, at the scratch commit that
# holds this file, on the new head:
#   L1  a git config under XDG_CONFIG_HOME that git cannot parse;
#   L2  the two new rows and the full mode check, with and without core.fileMode=false.
set -u
main() {
  local head T
  head=$(git rev-parse HEAD)
  T=${RUNNER_TEMP:-/tmp}/r5
  rm -rf "$T" && mkdir -p "$T"
  echo "S4 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version)"; (cd packages/daemon && go version)

  summarize() { # label logfile exit
    local label=$1 log=$2 e=$3 pass fail
    pass=$(awk '/^--- PASS/{n++} END{print n+0}' "$log")
    fail=$(awk '/^--- FAIL/{n++} END{print n+0}' "$log")
    echo "RESULT go $label exit=$e top_pass=$pass top_fail=$fail $(date -u +%FT%TZ)"
    awk '/\[build failed\]|\[setup failed\]|^TestMain|: undefined|declared and not used|cannot use/' "$log" | cut -c1-300 | awk 'n++ < 10' | sed 's/^/  BUILD /'
    awk '/^ *--- FAIL/' "$log" | awk 'n++ < 40' | sed 's/^/  GO /'
    awk '/^ +rollback_test.go:[0-9]+:/' "$log" | cut -c1-500 | awk 'n++ < 12' | sed 's/^/  GOMSG /'
    awk '/(fatal|error):/' "$log" | cut -c1-300 | sort | uniq -c | awk 'n++ < 8' | sed 's/^/  GITMSG /'
    awk '/--- (PASS|FAIL): .*(mode_100755|mode_100644|RecordsCommandTakes)/' "$log" | cut -c1-200 | sed 's/^/  ROW /'
  }
  gotest() { # label [VAR=value...]
    local label=$1 e; shift
    (cd packages/daemon && env "$@" CGO_ENABLED=1 go test -buildvcs=false -count=1 -v ./cmd/migration-rollback-check >"$T/go-$label.log" 2>&1)
    e=$?
    summarize "$label" "$T/go-$label.log" "$e"
  }
  gobuild() {
    (cd packages/daemon && CGO_ENABLED=1 go test -buildvcs=false -c -o "$T/rc.test" ./cmd/migration-rollback-check >"$T/build.log" 2>&1) ||
      { echo "UNKNOWN: go test -c failed"; awk 'n++ < 20' "$T/build.log"; exit 9; }
  }
  gobin() { # label [VAR=value...]
    local label=$1 e; shift
    (cd packages/daemon/cmd/migration-rollback-check && env "$@" "$T/rc.test" -test.count=1 -test.v >"$T/go-$label.log" 2>&1)
    e=$?
    summarize "$label" "$T/go-$label.log" "$e"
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
  local p5from='"-c", "commit.gpgsign=false"}, args' p5to='"-c", "commit.gpgsign=false", "-c", "core.fileMode=false"}, args'

  echo "=== L1 at the new head: a git config under XDG_CONFIG_HOME that git cannot parse"
  mkdir -p "$T/xdg/git"
  printf '[core\n' >"$T/xdg/git/config"
  local probe
  probe=$(cd "$T" && env -u GIT_CONFIG_GLOBAL -u GIT_CONFIG_NOSYSTEM XDG_CONFIG_HOME="$T/xdg" git config --list 2>&1 >/dev/null; echo "exit=$?")
  echo "PROBE live (no GIT_CONFIG_GLOBAL): $probe" | tr '\n' ' '; echo
  gobuild
  gobin L1-control
  gobin L1-fault XDG_CONFIG_HOME="$T/xdg"

  echo "=== L2 at the new head: the two new rows and the full mode check"
  gotest L2-C
  shtest L2-C
  plant L2 "$rt" "$p5from" "$p5to"
  gotest L2-plant
  unplant "$rt"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
