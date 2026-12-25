#!/usr/bin/env bash
set -euo pipefail

stock=/usr/local/libexec/gh-real
launcher=/usr/local/bin/gh
sha=2609dda13fce07f7b8df72cb7932d2c105138bb6064d3d8b991b1cc218afbe9a
route=/etc/git-cache/routes.gitconfig
cache=https://git-cache.invalid
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GH_CONFIG_DIR="$work/gh" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=0
unset GH_REPO GH_HOST GH_PATH GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
unset GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN
export GH_TOKEN=offline-fixture
mkdir "$GH_CONFIG_DIR"

fail() { printf 'gh routing: %s\n' "$*" >&2; exit 1; }

expect_unknown_remote() {
  local output status=0
  output=$("$@" 2>&1) || status=$?
  [[ $status == 1 && ( $output == *'point to a known GitHub host'* ||
    $output == *'set the GH_HOST environment variable to specify which GitHub host to use'* ) ]] ||
    fail "expected stock gh to reject the cache remote (exit $status): $output"
}

expect_browse() {
  local url
  url=$(BROWSER='echo' "$@" browse)
  [[ ${url%/} == https://github.com/cli/cli ]] || fail "unexpected browse URL: $url"
}

expect_routed() {
  local remotes fetch push
  remotes=$(git remote -v)
  fetch="origin"$'\t'"$cache/$1.git (fetch)"
  push="origin"$'\t'"$cache/$1.git (push)"
  [[ $remotes == "$fetch"$'\n'"$push" || $remotes == "$fetch [blob:none]"$'\n'"$push" ]] ||
    fail "parent git did not list the cache for fetch and push: $remotes"
}

if printf '%s  %s\n' "$sha" "$stock" | sha256sum -c --status; then
  fail 'the stock executable passed the launcher checksum'
fi
printf '%s  %s\n' "$sha" "$launcher" | sha256sum -c
bash -n "$0"
sh -n "$launcher"

old_launcher=/opt/legion/bin/gh
[[ ! -e $old_launcher && ! -L $old_launcher ]] || fail "the old launcher still exists at $old_launcher"
[[ $(command -v gh) == "$launcher" ]] || fail "PATH does not resolve gh to $launcher"
legion=/opt/legion/bin/legion
"$legion" version
"$legion" git-credential --help
status=0
output=$("$legion" gh api rate_limit 2>&1) || status=$?
[[ $status == 2 && $output == *'unknown command "gh" for "legion"'* ]] ||
  fail "the worker binary did not reject the host-only gh command (exit $status): $output"

[[ ! -e $route ]] || fail "test would overwrite $route"
printf '[url "%s/"]\n\tinsteadOf = https://github.com/\n[http "%s/"]\n\tsslCAInfo = /etc/git-cache/ca.crt\n[credential "%s"]\n\thelper = /etc/git-cache/git-credential-gitcache\n\tuseHttpPath = true\n' "$cache" "$cache" "$cache" >"$route"
trap 'rm -f -- "$route"; rm -rf -- "$work"' EXIT

git init --quiet
git remote add origin https://github.com/cli/cli.git
# The launcher refuses a gh alias call (legion gh-gate), so these probes are local gh extensions,
# which gh runs as a child with its own environment and arguments, as it ran a shell alias.
export XDG_DATA_HOME="$work/data"
extension() {
  local dir="$XDG_DATA_HOME/gh/extensions/gh-$1"
  mkdir -p "$dir"
  printf '#!/bin/sh\n%s\n' "$2" >"$dir/gh-$1"
  chmod 0755 "$dir/gh-$1"
}
extension route-config 'git config --get fixture.before && git config --get fixture.after && git config --get-all include.path'

printf '[fixture]\n\tbefore = kept\n' >"$work/other.gitconfig"
export GIT_CONFIG_KEY_0=include.path GIT_CONFIG_VALUE_0="$work/other.gitconfig"
export GIT_CONFIG_KEY_1=include.path GIT_CONFIG_VALUE_1="$route"
export GIT_CONFIG_KEY_2=fixture.after GIT_CONFIG_VALUE_2="$route"
export GIT_CONFIG_KEY_3=include.path GIT_CONFIG_VALUE_3="$route"

GIT_CONFIG_COUNT=3 expect_routed cli/cli
GIT_CONFIG_COUNT=3 BROWSER='echo' expect_unknown_remote "$stock" browse
GIT_CONFIG_COUNT=4 GIT_CONFIG_VALUE_1=/dev/null BROWSER='echo' expect_unknown_remote "$stock" browse
GIT_CONFIG_COUNT=0 expect_browse "$stock"
if GIT_CONFIG_COUNT=0 "$stock" route-config; then
  fail 'clearing the count did not remove the unrelated settings'
fi

expect_browse "$launcher"
GIT_CONFIG_COUNT=1 expect_browse "$launcher"
GIT_CONFIG_COUNT=3 expect_browse "$launcher"
GIT_CONFIG_COUNT=4 expect_browse "$launcher"
export GIT_CONFIG_COUNT=4
expected=$(printf 'kept\n%s\n%s\n/dev/null\n/dev/null' "$route" "$work/other.gitconfig")
[[ $("$launcher" route-config) == "$expected" ]] || fail 'gh changed an unrelated pair or dropped an index'
# shellcheck disable=SC2016 # The extension reads the environment of gh's child.
extension caller-env 'printf "%s\n" "$count" "$i" "$key" "$value"'
caller_env=$'caller-count\ncaller-index\ncaller-key\ncaller-value'
[[ $(count=caller-count i=caller-index key=caller-key value=caller-value "$launcher" caller-env) == "$caller_env" ]] ||
  fail 'gh changed caller environment variables'
# shellcheck disable=SC2016 # The extension reads its own positional arguments.
extension caller-argv 'printf "%s\n" "$@"'
[[ $("$launcher" caller-argv first 'two words' last) == $'first\ntwo words\nlast' ]] ||
  fail 'gh changed caller argument boundaries'
joined=$work/gh-joined-args
# shellcheck disable=SC2016 # Change only the argument expansion in the final exec.
sed '/^exec /s/"\$@"$/"$*"/' "$launcher" >"$joined"
chmod +x "$joined"
joined_status=0
joined_output=$("$joined" caller-argv first 'two words' last 2>&1) || joined_status=$?
[[ $joined_status == 2 && $joined_output == *"is no command gh's own help lists"* ]] ||
  fail "the joined-arguments control did not reject the joined command: $joined_output"
expect_routed cli/cli
printf 'gh routing: stock and first-only controls failed discovery; wrapper preserved discovery, other pairs, and the parent route\n'
