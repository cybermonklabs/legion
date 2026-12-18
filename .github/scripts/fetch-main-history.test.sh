#!/usr/bin/env bash
# Tests for `fetch-main-history.sh`, CI's entry point to release-push.sh's `history --main-tip
# legion-envoy-v`: in a checkout one commit deep, as actions/checkout leaves a run's tree, it
# fetches HEAD's and main's whole history and the release tags without their files; against an
# origin no fetch can reach, it makes three attempts, kills nothing, since no attempt ran out of
# time, and fails. release-push.test.sh tests the command's other paths: attempts that do run out
# of time, the kill and the lock files it deletes after each, and its refusals.
#
# The origin is a bare repository over file:// with main, two release tags and a tag of another
# name. pkill and pgrep are stand-ins on PATH that record their arguments: the command's own would
# kill every git process of the machine the harness runs on.
#
# Run from anywhere: .github/scripts/fetch-main-history.test.sh
# CI runs it as //.github/scripts:fetch_main_history_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs: no git variable of the
# environment and no configuration file of the machine or of the user.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/fetch-main-history.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work

git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

# The origin: 6 commits on main, the release tags legion-envoy-v1.0.0 and legion-envoy-v1.1.0, and
# a tag the fetch must leave out.
origin="$work/origin.git"
git_fixture init -q --bare -b main "$origin"
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
seed="$work/seed"
git_fixture init -q -b main "$seed"
for i in 1 2 3 4 5 6; do
  echo "$i" > "$seed/file"
  git_fixture -C "$seed" add file
  git_fixture -C "$seed" commit -q -m "commit $i"
  case $i in
    2) git_fixture -C "$seed" tag legion-envoy-v1.0.0 ;;
    4) git_fixture -C "$seed" tag legion-envoy-v1.1.0 ;;
    5) git_fixture -C "$seed" tag other-v1 ;;
  esac
done
git_fixture -C "$seed" push -q --tags "$origin" main

# The stand-ins: each records its arguments; pgrep finds no process.
stubs="$work/stubs"
mkdir -p "$stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\necho "%s $*" >> "%s/calls"\nexit 1\n' "$tool" "$stubs" > "$stubs/$tool"
  chmod +x "$stubs/$tool"
done

run() { # run DIRECTORY: the script from DIRECTORY, its output in $out and its status in $status
  status=0
  out=$(cd "$1" && PATH="$stubs:$PATH" "$script" 2>&1) || status=$?
}

# A checkout one commit deep at main's tip, as actions/checkout leaves it.
checkout="$work/checkout"
git_fixture clone -q --no-tags --depth=1 --single-branch --branch main "file://$origin" "$checkout"
check "the fixture checkout is shallow" "$(is "$(git -C "$checkout" rev-parse --is-shallow-repository)" true)"

run "$checkout"
check "a shallow checkout's fetch exits 0" "$(is "$status" 0)"
check "it prints the first attempt's counts: 6 commits, 2 release tags" \
  "$(contains "$out" '^attempt 1: 6 commits in the history of HEAD, 2 legion-envoy-v\* tags$')"
check "the checkout is whole after it" "$(is "$(git -C "$checkout" rev-parse --is-shallow-repository)" false)"
check "origin/main is fetched" "$(is "$(git -C "$checkout" rev-parse origin/main)" "$(git -C "$seed" rev-parse main)")"
check "a tag of another name is left out" "$(is "$(git -C "$checkout" tag --list 'other-*')" "")"
check "it kills nothing when the first attempt completes" "$(is "$([ -e "$stubs/calls" ] && echo yes || echo no)" no)"

# An origin no fetch reaches: each attempt fails at once, and nothing is killed, since no attempt
# ran out of time.
unreachable="$work/unreachable"
git_fixture clone -q --no-tags --depth=1 --single-branch --branch main "file://$origin" "$unreachable"
git -C "$unreachable" remote set-url origin "file://$work/no-such-origin.git"
run "$unreachable"
check "an unreachable origin fails the script" "$(is "$status" 1)"
check "it says each of three attempts failed" \
  "$(is "$(grep -c '^attempt [123]: fetching HEAD.s history and the legion-envoy-v\* tags failed' <<<"$out")" 3)"
check "it ends with the error annotation" \
  "$(contains "$out" "^::error::release-push.sh history: three attempts at fetching HEAD's history and the legion-envoy-v\\* tags failed")"
check "it kills nothing after a fetch that failed rather than ran out of time" \
  "$(is "$([ -e "$stubs/calls" ] && echo yes || echo no)" no)"

summary "the fetch of main's history and the release tags"
