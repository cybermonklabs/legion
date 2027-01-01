#!/usr/bin/env bash
# Fix18250R3, #18250 round 7, run 6 (Reviewer18250 round 5 Lows R5-1, R5-2, R5-3). In the pod, at the scratch
# commit that holds this file on the head 4d72420a (chain 314143fb -> 192efac6 R5-1 -> a10b5914 R5-2 -> 4d72420a R5-3):
#   PROBE  this file system keeps the executable bit (git init sets core.filemode=true);
#   C0     the package and the script test at the head;
#   F1     the fixture drops update-index --chmod=-x: at 314143fb (gap), at 192efac6 and at the head;
#   F2     $XDG_CONFIG_HOME/git/ignore holds *.sql: at 192efac6 (the fixture runs git with the process's environment)
#          and at a10b5914 (fixturegit.Isolated);
#   L1     $XDG_CONFIG_HOME/git/config that git cannot parse, at the head;
#   F3     the head with the R5-3 row given back its content and mode.
set -u
main() {
  local head T
  head=$(git rev-parse HEAD)
  T=${RUNNER_TEMP:-/tmp}/r6
  rm -rf "$T" && mkdir -p "$T/ignore/git" "$T/badcfg/git"
  printf '*.sql\n' >"$T/ignore/git/ignore"
  printf '[core\n' >"$T/badcfg/git/config"
  echo "S6 $head parent $(git rev-parse HEAD~1) at $(date -u +%FT%TZ)"
  git diff --quiet || { echo "UNKNOWN: dirty tree at start"; exit 9; }
  echo "git $(git --version)"; (cd packages/daemon && go version)
  (cd "$T" && GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q probe && echo "PROBE core.filemode=$(GIT_CONFIG_GLOBAL=/dev/null git -C probe config core.filemode)")
  (cd "$T" && echo "PROBE git reads XDG config: $(XDG_CONFIG_HOME=$T/badcfg git -C probe status --short 2>&1 | awk 'NR==1' | cut -c1-120)")

  gotest() { # label [VAR=value...]
    local label=$1 e pass fail; shift
    (cd packages/daemon && env "$@" CGO_ENABLED=1 go test -buildvcs=false -count=1 -v ./cmd/migration-rollback-check >"$T/go-$label.log" 2>&1)
    e=$?
    pass=$(awk '/^--- PASS/{n++} END{print n+0}' "$T/go-$label.log")
    fail=$(awk '/^--- FAIL/{n++} END{print n+0}' "$T/go-$label.log")
    echo "RESULT go $label exit=$e top_pass=$pass top_fail=$fail $(date -u +%FT%TZ)"
    awk '/\[build failed\]|\[setup failed\]|^TestMain|: undefined|declared and not used|cannot use|imported and not used/' "$T/go-$label.log" | cut -c1-300 | awk 'n++ < 10' | sed 's/^/  BUILD /'
    awk '/^ *--- FAIL/' "$T/go-$label.log" | awk 'n++ < 60' | sed 's/^/  GO /'
    awk '/^ +rollback_test.go:[0-9]+:/' "$T/go-$label.log" | cut -c1-600 | awk 'n++ < 8' | sed 's/^/  GOMSG /'
    awk '/^(error|fatal): /' "$T/go-$label.log" | sort | uniq -c | awk 'n++ < 8' | cut -c1-300 | sed 's/^/  GITERR /'
    awk '/rollback_test.go:[0-9]+:/{match($0,/rollback_test.go:[0-9]+/); print substr($0,RSTART,RLENGTH)}' "$T/go-$label.log" | sort | uniq -c | sed 's/^/  AT /'
    awk '/--- (PASS|FAIL): TestTheRecordsCheckFailsOnlyWhenAReleaseOfMainHasAStaleRecord\/.*mode/' "$T/go-$label.log" | cut -c1-200 | sed 's/^/  ROW /'
  }
  shtest() { # label
    local label=$1 e
    bash .github/scripts/release-check-daemon-rollback.test.sh >"$T/sh-$label.log" 2>&1
    e=$?
    echo "RESULT sh $label exit=$e"
    awk '/^FAIL |failures|every case passed|fatal:/' "$T/sh-$label.log" | cut -c1-300 | awk 'n++ < 14' | sed 's/^/  SH /'
  }
  plant() { # label file from to: exactly one occurrence, multi-line allowed
    local label=$1 file=$2 from=$3 to=$4 s rest n
    s=$(<"$file")
    rest=${s//"$from"/}
    n=$(( (${#s} - ${#rest}) / ${#from} ))
    [ "$n" = 1 ] || { echo "UNKNOWN: plant $label matches $n times in $file"; exit 9; }
    printf '%s\n' "${s/"$from"/"$to"}" >"$file"
    echo "PLANT $label:"; git diff -U0 -- "$file" | awk '/^[-+][^-+]/' | cut -c1-300 | sed 's/^/  /'
  }
  unplant() { git checkout -q -- "$1"; git diff --quiet || { echo "UNKNOWN: dirty after revert of $1"; exit 9; }; }
  at() { git checkout -q --detach "$1" && [ "$(git rev-parse HEAD)" = "$(git rev-parse "$1^{commit}")" ] || { echo "UNKNOWN: checkout $1"; exit 9; }; echo "--- at $(git rev-parse --short=8 HEAD)"; }

  local rt=packages/daemon/cmd/migration-rollback-check/rollback_test.go
  local f1from='			run("update-index", chmod, "--", name)'
  local f1to='			if file.executable {
				run("update-index", chmod, "--", name)
			}'
  local f3from='with mode 100755", recorded(fixtureFile{content: probeSQL, executable: true}),
			recorded(fixtureFile{removed: true}), []string{lacks, stale}},'
  local f3to='with mode 100755", recorded(fixtureFile{content: probeSQL, executable: true}),
			recorded(fixtureFile{content: probeSQL, executable: true, removed: true}), []string{lacks, stale}},'

  echo "=== C0 at the head"
  gotest C0
  shtest C0
  echo "=== L1: an unparsable XDG git config, at the head"
  gotest L1-head XDG_CONFIG_HOME="$T/badcfg"
  echo "=== F1: no --chmod=-x"
  plant F1-head "$rt" "$f1from" "$f1to"; gotest F1-head; unplant "$rt"
  at 192efac67a36; plant F1-A "$rt" "$f1from" "$f1to"; gotest F1-at-192efac6; unplant "$rt"
  at 314143fbd89b; plant F1-old "$rt" "$f1from" "$f1to"; gotest F1-gap-at-314143fb; unplant "$rt"
  echo "=== F2: XDG ignore *.sql"
  at 192efac67a36; gotest F2-at-192efac6 XDG_CONFIG_HOME="$T/ignore"
  at a10b59143c86; gotest F2-at-a10b5914 XDG_CONFIG_HOME="$T/ignore"
  echo "=== F3: the R5-3 row with its content and mode, at the head"
  at "$head"; plant F3 "$rt" "$f3from" "$f3to"; gotest F3-head; unplant "$rt"
  at "$head"
  echo "=== done $(date -u +%FT%TZ)"
}
main "$@"
exit 0
