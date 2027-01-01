#!/usr/bin/env bash
# Fix18250R3, #18250 round 5, run 3 (red first for Reviewer18250 round 4 L1 and L2). In the pod, at the
# scratch commit that holds this file (T2s, the L2 test part on 6ffc4e3d, plus this file):
#   L1  a broken git config under XDG_CONFIG_HOME, at 6ffc4e3d: only the records command's child copy reads it;
#   L2  the two new rows and the full mode check at T2s, with and without core.fileMode=false.
set -u
main() {
  local head h T
  head=$(git rev-parse HEAD)
  h=6ffc4e3dcbc43200654a105e163ad1f3ac0ff9cd
  T=${RUNNER_TEMP:-/tmp}/r5
  rm -rf "$T" && mkdir -p "$T"
  echo "S3 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version)"; (cd packages/daemon && go version)
  env | awk -F= '$1 ~ /^(GIT_|XDG_|HOME$)/ {print "  ENV " $1 "=" $2}'

  summarize() { # label logfile exit
    local label=$1 log=$2 e=$3 pass fail
    pass=$(awk '/^--- PASS/{n++} END{print n+0}' "$log")
    fail=$(awk '/^--- FAIL/{n++} END{print n+0}' "$log")
    echo "RESULT go $label exit=$e top_pass=$pass top_fail=$fail $(date -u +%FT%TZ)"
    awk '/\[build failed\]|\[setup failed\]|^TestMain|: undefined|declared and not used|cannot use/' "$log" | cut -c1-300 | awk 'n++ < 10' | sed 's/^/  BUILD /'
    awk '/^ *--- FAIL/' "$log" | awk 'n++ < 40' | sed 's/^/  GO /'
    awk '/^ +rollback_test.go:[0-9]+:/' "$log" | cut -c1-500 | awk 'n++ < 12' | sed 's/^/  GOMSG /'
    awk '/(fatal|error):/' "$log" | cut -c1-300 | sort | uniq -c | awk 'n++ < 8' | sed 's/^/  GITMSG /'
  }
  gotest() { # label [VAR=value...]
    local label=$1 e; shift
    (cd packages/daemon && env "$@" CGO_ENABLED=1 go test -buildvcs=false -count=1 -v ./cmd/migration-rollback-check >"$T/go-$label.log" 2>&1)
    e=$?
    summarize "$label" "$T/go-$label.log" "$e"
  }
  gobuild() { # build the package's test binary at this checkout
    (cd packages/daemon && CGO_ENABLED=1 go test -buildvcs=false -c -o "$T/rc.test" ./cmd/migration-rollback-check >"$T/build.log" 2>&1) ||
      { echo "UNKNOWN: go test -c failed"; awk 'n++ < 20' "$T/build.log"; exit 9; }
  }
  gobin() { # label [VAR=value...]: the built binary, in the package directory, as go test runs it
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

  echo "=== L1 at 6ffc4e3d: a git config under XDG_CONFIG_HOME that git cannot parse"
  git checkout -q --detach "$h" && [ "$(git rev-parse HEAD)" = "$h" ] || { echo "UNKNOWN: checkout $h"; exit 9; }
  mkdir -p "$T/xdg/git"
  printf '[core\n' >"$T/xdg/git/config"
  local probe
  probe=$(cd "$T" && env -u GIT_CONFIG_GLOBAL -u GIT_CONFIG_NOSYSTEM XDG_CONFIG_HOME="$T/xdg" git config --list 2>&1 >/dev/null; echo "exit=$?")
  echo "PROBE live (no GIT_CONFIG_GLOBAL): $probe" | tr '\n' ' '; echo
  probe=$(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 XDG_CONFIG_HOME="$T/xdg" git config --list >/dev/null 2>&1; echo "exit=$?")
  echo "PROBE isolated (GIT_CONFIG_GLOBAL=/dev/null): $probe"
  gobuild
  gobin L1-control
  gobin L1-fault XDG_CONFIG_HOME="$T/xdg"
  git checkout -q --detach "$head" && [ "$(git rev-parse HEAD)" = "$head" ] || { echo "UNKNOWN: checkout $head"; exit 9; }

  echo "=== L2 at T2s $(git rev-parse HEAD~1): the two new rows and the full mode check, no fixture fix"
  gotest L2-C
  shtest L2-C
  plant L2 "$rt" "$p5from" "$p5to"
  gotest L2-plant
  unplant "$rt"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
