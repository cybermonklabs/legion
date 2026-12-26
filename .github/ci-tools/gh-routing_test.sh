#!/usr/bin/env bash
# Run in a disposable image container with /etc/git-cache writable and empty.
# With a repository, pull request number, and head SHA, also exercise a live fetch.
set -euo pipefail

stock=/usr/local/libexec/gh-real
route=/etc/git-cache/routes.gitconfig
cache=https://git-cache.invalid
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GH_CONFIG_DIR="$work/gh" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=0
unset GH_REPO GH_HOST GH_PATH GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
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

[[ ! -e $route ]] || fail "test would overwrite $route"
printf '[url "%s/"]\n\tinsteadOf = https://github.com/\n' "$cache" >"$route"
trap 'rm -f -- "$route"; rm -rf -- "$work"' EXIT

if (($# == 0)); then
  unset GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN
  export GH_TOKEN=offline-fixture
  git init --quiet
  git remote add origin https://github.com/cli/cli.git
  "$stock" alias set route-config --shell \
    'git config --get fixture.before && git config --get fixture.after && git config --get-all include.path'

  printf '[fixture]\n\tbefore = kept\n' >"$work/other.gitconfig"
  export GIT_CONFIG_KEY_0=include.path GIT_CONFIG_VALUE_0="$work/other.gitconfig"
  export GIT_CONFIG_KEY_1=include.path GIT_CONFIG_VALUE_1="$route"
  # The value alone is not a match. This setting also checks the index after a match.
  export GIT_CONFIG_KEY_2=fixture.after GIT_CONFIG_VALUE_2="$route"
  export GIT_CONFIG_KEY_3=include.path GIT_CONFIG_VALUE_3="$route"

  GIT_CONFIG_COUNT=3 expect_routed cli/cli
  GIT_CONFIG_COUNT=3 BROWSER='echo' expect_unknown_remote "$stock" browse
  GIT_CONFIG_COUNT=4 GIT_CONFIG_VALUE_1=/dev/null BROWSER='echo' expect_unknown_remote "$stock" browse
  GIT_CONFIG_COUNT=0 expect_browse "$stock"
  if GIT_CONFIG_COUNT=0 "$stock" route-config; then
    fail 'clearing the count did not remove the unrelated settings'
  fi

  expect_browse gh # no count, even though the pairs are set
  GIT_CONFIG_COUNT=1 expect_browse gh # an unrelated include alone
  GIT_CONFIG_COUNT=3 expect_browse gh
  GIT_CONFIG_COUNT=4 expect_browse gh
  export GIT_CONFIG_COUNT=4
  expected=$(printf 'kept\n%s\n%s\n/dev/null\n/dev/null' "$route" "$work/other.gitconfig")
  [[ $(gh route-config) == "$expected" ]] || fail 'gh changed an unrelated pair or dropped an index'
  # shellcheck disable=SC2016 # The alias reads the environment of gh's child.
  "$stock" alias set caller-env --shell 'printf "%s\n" "$count" "$i" "$key" "$value"'
  caller_env=$'caller-count\ncaller-index\ncaller-key\ncaller-value'
  [[ $(count=caller-count i=caller-index key=caller-key value=caller-value gh caller-env) == "$caller_env" ]] ||
    fail 'gh changed caller environment variables'
  # shellcheck disable=SC2016 # The alias reads its own positional arguments.
  "$stock" alias set caller-argv --shell 'printf "%s\n" "$@"'
  [[ $(gh caller-argv first 'two words' last) == $'first\ntwo words\nlast' ]] ||
    fail 'gh changed caller argument boundaries'
  joined=$work/gh-joined-args
  # shellcheck disable=SC2016 # Change only the argument expansion in the final exec.
  sed '/^exec /s/"\$@"$/"$*"/' "$(command -v gh)" >"$joined"
  chmod +x "$joined"
  joined_status=0
  joined_output=$("$joined" caller-argv first 'two words' last 2>&1) || joined_status=$?
  [[ $joined_status == 1 && $joined_output == *'unknown command "caller-argv first two words last"'* ]] ||
    fail "the joined-arguments control did not reject the joined command: $joined_output"
  expect_routed cli/cli
  printf 'gh routing: stock and first-only controls failed discovery; wrapper preserved discovery, other pairs, and the parent route\n'
  exit
fi

[[ $# == 3 && $1 =~ ^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$ && $2 =~ ^[1-9][0-9]*$ && $3 =~ ^[a-f0-9]{40}$ ]] ||
  fail 'usage: gh-routing_test.sh [OWNER/REPO PR_NUMBER HEAD_SHA]'
: "${GH_TOKEN:?Set GH_TOKEN to the GitHub Actions token}"
repo=$1 pr=$2 sha=$3
git init --quiet
git remote add origin "https://github.com/$repo.git"
# Public GitHub clones do not challenge for credentials. Use the same
# URL-scoped header as actions/checkout there. Private clones use gh's helper.
if [[ ${PUBLIC_GH_FIXTURE:-0} == 1 ]]; then
  {
    printf '[http "https://github.com/"]\n\textraHeader = Authorization: Basic '
    printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0
    printf '\n'
  } >>.git/config
fi
git config remote.origin.promisor true
git config remote.origin.partialclonefilter blob:none
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=include.path GIT_CONFIG_VALUE_0="$route"
expect_routed "$repo"
expect_unknown_remote "$stock" pr checkout "$pr" --detach
GIT_CONFIG_COUNT=0 "$stock" pr checkout "$pr" --detach
[[ $(git rev-parse HEAD) == "$sha" ]] || fail 'stock control checked out the wrong commit'

git symbolic-ref HEAD refs/heads/checkout-fixture
GIT_TRACE="$work/git.trace" GIT_TRACE_CURL="$work/curl.trace" GIT_TRACE_CURL_NO_DATA=1 GIT_TRACE_REDACT=1 \
  gh pr checkout "$pr" --detach
[[ $(git rev-parse HEAD) == "$sha" ]] || fail 'wrapped gh checked out the wrong commit'
grep -Fq "https://github.com/$repo.git" "$work/git.trace" || fail 'git did not fetch from github.com'
grep -Eiq '=> Send header: authorization: Basic <redacted>' "$work/curl.trace" ||
  fail 'no authenticated GitHub fetch in the Git transport trace'
expect_routed "$repo"
printf 'gh routing: stock checkout needed the route removed; wrapped checkout fetched %s from github.com with the job token\n' "$sha"
