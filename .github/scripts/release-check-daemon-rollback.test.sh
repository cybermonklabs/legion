#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
# The check runs from a copy in a root of its own, which holds the PostgreSQL image entry that its docker branch reads.
script=$work/root/.github/scripts/release-check-daemon-rollback.sh
mkdir -p "${script%/*}" "$work/root/bazel/images"
cp -- "$here/release-check-daemon-rollback.sh" "$script"
image=ghcr.io/cybermonklabs/legion/ci@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
cat > "$work/root/bazel/images/images.MODULE.bazel" <<BZL
oci.pull(
    name = "ci_pgvector_textsearch",
    digest = "${image#*@}",
    image = "${image%@*}",
)
BZL
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export HOME=$work XDG_CONFIG_HOME=$work/.config
unset CHECKER_REFUSAL REPLAY_REFUSES GO_BUILD_FAILS DOCKER_RUN_FAILS DOCKER_RM_FAILS RM_FAILS WANT_DOCKER WANT_CALLS
export LEGION_TEST_PG_DSN=postgres://replay.invalid/unused
export CHECKER_CALLS=$work/checker-calls DOCKER_CALLS=$work/docker-calls REPLAY_DSN=$work/replay-dsn
mkdir -p "$work/bin" "$work/tmp" "$work/rm-fails"
# On PATH for one case at a time (RM_FAILS): an rm that removes nothing.
cat > "$work/rm-fails/rm" <<'SH'
#!/usr/bin/env bash
echo "rm stub: cannot remove $*" >&2
exit 1
SH
chmod +x "$work/rm-fails/rm"
# Records the docker commands that the check runs. DOCKER_RUN_FAILS and DOCKER_RM_FAILS make those commands fail.
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
case $1 in
  run)
    for word; do [[ $word != ghcr.io/* ]] || echo "run $word" >> "$DOCKER_CALLS"; done
    if [[ -n ${DOCKER_RUN_FAILS:-} ]]; then
      echo 'docker stub: the container did not start' >&2
      exit 125
    fi
    echo cid-test ;;
  exec) echo "exec $2" >> "$DOCKER_CALLS" ;;
  port) echo "port $2 $3" >> "$DOCKER_CALLS"; echo 127.0.0.1:55432 ;;
  rm)
    echo "$*" >> "$DOCKER_CALLS"
    if [[ -n ${DOCKER_RM_FAILS:-} ]]; then
      echo 'docker stub: the container was not removed' >&2
      exit 1
    fi ;;
  *) echo "docker stub: unexpected arguments: $*" >&2; exit 2 ;;
esac
SH
chmod +x "$work/bin/docker"
cat > "$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $# -ne 6 || $1 != -C || $3 != build || $4 != -o || $6 != ./packages/daemon/cmd/migration-rollback-check ]]; then
  echo "go stub: unexpected arguments: $*" >&2
  exit 2
fi
if [[ -n ${GO_BUILD_FAILS:-} ]]; then
  echo 'go stub: the build failed' >&2
  exit "$GO_BUILD_FAILS"
fi
cat > "$5" <<'CHECKER'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CHECKER_CALLS"
if [[ $1 == --records && -n $CHECKER_REFUSAL ]]; then
  echo "$CHECKER_REFUSAL" >&2
  exit 1
fi
if [[ $1 == --replay ]]; then
  printf '%s\n' "$LEGION_TEST_PG_DSN" > "$REPLAY_DSN"
  if [[ -n ${REPLAY_REFUSES:-} ]]; then
    echo 'Daemon rollback check: the previous release tests fail on the candidate-migrated schema' >&2
    exit "$REPLAY_REFUSES"
  fi
fi
CHECKER
chmod +x "$5"
SH
chmod +x "$work/bin/go"
export PATH=$work/bin:$PATH

repo=$work/repo
git init -q --template= "$repo"
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
echo 'the release before the new migration' > "$repo/README"
g add -A
g commit -q -m 'release before the new migration'
g tag legion-v1.0.0
migration=packages/daemon/internal/store/migrations/20990101000000_new.up.sql
mkdir -p "$repo/${migration%/*}"
echo 'create table new_table (id integer);' > "$repo/$migration"
g add -A
g commit -q -m 'a new migration'

refusal='the stub checker refuses the records'
failures=0
no_verdict='Daemon rollback check gave no verdict: '
# Runs the check of case $1 with the other arguments in the repository. Fails the case when the check leaves anything
# in its TMPDIR (unless RM_FAILS), or runs other docker commands than WANT_DOCKER, and then empties that TMPDIR.
run_check() {
  local name=$1 path=$PATH leftover
  shift
  [[ -z ${RM_FAILS:-} ]] || path=$work/rm-fails:$PATH
  status=0
  : > "$CHECKER_CALLS"
  : > "$DOCKER_CALLS"
  : > "$REPLAY_DSN"
  (cd "$repo" && PATH=$path TMPDIR=$work/tmp bash "$script" "$@") > "$work/output" 2>&1 || status=$?
  leftover=$(ls -A "$work/tmp")
  if [[ -n $leftover && -z ${RM_FAILS:-} ]]; then
    printf 'FAIL %s: the check left %s in its TMPDIR\n%s\n' "$name" "$leftover" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  rm -rf -- "$work/tmp" && mkdir "$work/tmp"
  if [[ $(<"$DOCKER_CALLS") != "${WANT_DOCKER:-}" ]]; then
    printf 'FAIL %s: docker ran\n%s\nwant\n%s\n' "$name" "$(<"$DOCKER_CALLS")" "${WANT_DOCKER:-}"
    failures=$((failures + 1))
  fi
}
expect() {
  local version=$2 reserved=${6:-}
  CHECKER_REFUSAL=${7:-} expect_args "$1" "$3" "$4" "$5" "$version" CANDIDATE "$reserved"
}
expect_args() {
  local name=$1 want_status=$2 want_output=$3 want_calls=$4 candidate arg args=()
  shift 4
  candidate=$(g rev-parse HEAD)
  for arg; do args+=("${arg//CANDIDATE/$candidate}"); done
  run_check "$name" "${args[@]}"
  local calls=${want_calls//CANDIDATE/$candidate}
  if [[ $status != "$want_status" ]]; then
    printf 'FAIL %s: the wrapper exited %s, want %s\n%s\n' "$name" "$status" "$want_status" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ -n $want_output ]] && ! grep -qF -- "$want_output" "$work/output"; then
    printf 'FAIL %s: the output lacks %q\n%s\n' "$name" "$want_output" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if grep -qF -- "$no_verdict" "$work/output"; then
    printf 'FAIL %s: the check gave a verdict, but the output says it gave none\n%s\n' "$name" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ $(<"$CHECKER_CALLS") != "$calls" ]]; then
    printf 'FAIL %s: the checker ran with\n%s\nwant\n%s\n' "$name" "$(<"$CHECKER_CALLS")" "$calls"
    failures=$((failures + 1))
  fi
}

expect 'a test image, a new migration' 1.0.0 0 '' $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
g tag legion-v1.1.0
expect 'a release of main, a new migration' 1.0.0 0 '' \
  $'--records --release refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.1.0
expect 'a release of main whose records step refuses, a new migration' 1.0.0 1 "$refusal" \
  '--records --release refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.1.0 "$refusal"

g commit -q --allow-empty -m 'no new migration'
expect 'a test image, no new migration' 1.1.0 0 'No new daemon migrations' '--records refs/tags/legion-v1.1.0 CANDIDATE'
expect 'a test image whose records step refuses, no new migration' 1.1.0 1 "$refusal" \
  '--records refs/tags/legion-v1.1.0 CANDIDATE' '' "$refusal"
g tag legion-v1.1.1
expect 'a release of main, no new migration' 1.1.0 0 'No new daemon migrations' \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.1
expect 'a release of main whose records step refuses, no new migration' 1.1.0 1 "$refusal" \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.1 "$refusal"

g switch -q --detach legion-v1.1.0
REPLAY_REFUSES=1 expect 'a new migration that the replay refuses' 1.0.0 1 'fail on the candidate-migrated schema' \
  $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
REPLAY_REFUSES=3 expect 'a replay that exits 3' 1.0.0 3 'fail on the candidate-migrated schema' \
  $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'

# With no LEGION_TEST_PG_DSN, the check starts PostgreSQL in docker for the replay and removes the container at exit.
docker_calls="run $image"$'\nexec cid-test\nport cid-test 5432/tcp\nrm -f cid-test'
LEGION_TEST_PG_DSN='' WANT_DOCKER=$docker_calls expect 'a new migration, replayed in a PostgreSQL container' 1.0.0 0 '' \
  $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
if [[ $(<"$REPLAY_DSN") != 'postgres://legion:legion@127.0.0.1:55432/legion?sslmode=disable' ]]; then
  printf 'FAIL a new migration, replayed in a PostgreSQL container: the replay used the database %s\n' "$(<"$REPLAY_DSN")"
  failures=$((failures + 1))
fi
LEGION_TEST_PG_DSN='' DOCKER_RM_FAILS=1 WANT_DOCKER=$docker_calls expect 'a pass whose container docker rm cannot remove' 1.0.0 0 '' \
  $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'

expect_args 'a static check of a pull request, a new migration' 0 '' \
  $'--records --release refs/tags/legion-v1.0.0 CANDIDATE\n--static refs/tags/legion-v1.0.0 CANDIDATE' --static 1.0.0 CANDIDATE
CHECKER_REFUSAL=$refusal expect_args 'a static check of a pull request whose records step refuses' 1 "$refusal" \
  '--records --release refs/tags/legion-v1.0.0 CANDIDATE' --static 1.0.0 CANDIDATE
previous_commit=$(g rev-parse legion-v1.0.0)
expect_args 'a previous-commit replay, a new migration' 0 '' \
  "--records $previous_commit CANDIDATE"$'\n'"--replay $previous_commit CANDIDATE" --previous-commit "$previous_commit" CANDIDATE

# The case fails unless the check exits with the status, prints exactly one no-verdict line that names the reason,
# prints exactly one annotation, which is the ::error:: no-verdict line with the reason, and runs the checker as
# WANT_CALLS says (by default, not at all). The count takes ::error, ::warning and ::notice followed by :: or a space
# (with or without parameters), after any spaces or tabs at the start of the line, and ##[error, ##[warning and
# ##[notice followed by ] or a space, anywhere in the line; each in any letter case. The Actions runner also trims
# other leading white space and needs a later :: or ]; the check prints neither form.
expect_no_verdict() {
  local name=$1 want_status=$2 reason=$3 lines errors calls
  shift 3
  run_check "$name" "$@"
  calls=${WANT_CALLS:-}
  calls=${calls//CANDIDATE/${2:-}}
  if [[ $status != "$want_status" ]]; then
    printf 'FAIL %s: the wrapper exited %s, want %s\n%s\n' "$name" "$status" "$want_status" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  lines=$(awk -v prefix="$no_verdict" 'index($0, prefix) == 1' "$work/output")
  errors=$(awk 'tolower($0) ~ /^[ \t]*::(error|warning|notice)(::| )|##\[(error|warning|notice)[] ]/' "$work/output")
  if [[ -z $lines || $lines == *$'\n'* || $lines != *"$reason"* ]]; then
    printf 'FAIL %s: the output lacks exactly one line that starts %q and names %q\n%s\n' \
      "$name" "$no_verdict" "$reason" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ -z $errors || $errors == *$'\n'* || $errors != "::error::$no_verdict"* || $errors != *"$reason"* ]]; then
    printf 'FAIL %s: the output does not have exactly one annotation, an ::error:: that says the check gave no verdict and names %q\n%s\n' \
      "$name" "$reason" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ $(<"$CHECKER_CALLS") != "$calls" ]]; then
    printf 'FAIL %s: the checker ran with\n%s\nwant\n%s\n' "$name" "$(<"$CHECKER_CALLS")" "$calls"
    failures=$((failures + 1))
  fi
}
# The line of the check's source that holds the text.
lineof() {
  grep -nF -- "$1" "$script" | cut -d: -f1
}
head=$(g rev-parse HEAD)
expect_no_verdict 'a missing previous version' 1 'previous published Legion version'
expect_no_verdict 'an empty previous version' 1 'previous published Legion version' '' "$head" ''
expect_no_verdict 'an empty candidate' 1 'candidate commit' 1.0.0 '' ''
expect_no_verdict 'a candidate that is not a full commit id' 1 '[[ $# -le 3 && $candidate =~' 1.0.0 main ''
expect_no_verdict 'a previous version that is not a version' 1 '[[ $version =~' 1.0 "$head" ''
expect_no_verdict 'a checkout that is not the candidate' 1 \
  'The daemon rollback check did not receive the selected image commit.' 1.0.0 "$(g rev-parse legion-v1.0.0)" ''
expect_no_verdict 'a reserved tag at another commit' 1 "Reserved daemon tag legion-v1.1.1 is not at $head." \
  1.0.0 "$head" legion-v1.1.1
expect_no_verdict 'an image commit without the previous release' 1 \
  "Image commit $head does not contain the published daemon release legion-v1.1.1" 1.1.1 "$head" ''
GO_BUILD_FAILS=1 expect_no_verdict 'a checker build that fails' 1 'go -C "$root" build -o' 1.0.0 "$head" ''
expect_no_verdict 'a reserved tag that does not exist' 128 \
  "line $(lineof 'tag_object=$(git show-ref') stopped with exit status 128: tag_object=\$(git show-ref" \
  1.0.0 "$head" legion-v9.9.9
LEGION_TEST_PG_DSN='' DOCKER_RUN_FAILS=1 WANT_DOCKER="run $image" WANT_CALLS='--records refs/tags/legion-v1.0.0 CANDIDATE' \
  expect_no_verdict 'a PostgreSQL container that does not start' 125 'container=$(docker run' 1.0.0 "$head" ''

# A failure in the check's own cleanup or output keeps the status.
RM_FAILS=1 expect 'a pass whose scratch directory rm cannot remove' 1.0.0 0 '' \
  $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
RM_FAILS=1 GO_BUILD_FAILS=7 expect_no_verdict 'a checker build that fails with status 7, and an rm that fails' 7 \
  'go -C "$root" build -o' 1.0.0 "$head" ''
status=0
(cd "$repo" && GO_BUILD_FAILS=7 TMPDIR=$work/tmp bash "$script" 1.0.0 "$head" '' >&-) 2> "$work/output" || status=$?
leftover=$(ls -A "$work/tmp")
rm -rf -- "$work/tmp" && mkdir "$work/tmp"
if [[ $status != 7 ]]; then
  printf 'FAIL a checker build that fails with status 7, with standard output closed: the wrapper exited %s, want 7\n%s\n' \
    "$status" "$(<"$work/output")"
  failures=$((failures + 1))
fi
if [[ -n $leftover ]]; then
  printf 'FAIL a checker build that fails with status 7, with standard output closed: the check left %s in its TMPDIR\n' \
    "$leftover"
  failures=$((failures + 1))
fi

if ((failures > 0)); then
  echo "$failures failures"
  exit 1
fi
echo 'release-check-daemon-rollback.test.sh: every case passed'
