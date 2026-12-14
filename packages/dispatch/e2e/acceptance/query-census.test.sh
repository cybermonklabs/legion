#!/usr/bin/env bash
# Run the whole census driver in small committed repositories, never against the CI checkout's
# clients or a real pull request's body. The source templates use .txt suffixes so the enclosing
# repository's Go and TypeScript inventories do not treat fixture clients as programs to build.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../../../.." && pwd)
fixtures=$script_dir/testdata/query-census
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Every git command, the driver's included, must read the fixture's repository and configuration.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=census-test GIT_AUTHOR_EMAIL=census-test@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL

git_fixture() {
  local directory=$1
  shift
  (cd "$directory" && git "$@")
}

run_case() {
  local name=$1 expected_status=$2 repository=$work/$1 output status commit expected
  echo "case: $name"
  mkdir -p "$repository"
  cp -R "$fixtures/repository/." "$repository/"
  mv "$repository/packages/dispatch/web/src/client.ts.txt" "$repository/packages/dispatch/web/src/client.ts"
  mv "$repository/packages/envoy-client/client.go.txt" "$repository/packages/envoy-client/client.go"
  if [ "$name" = repeated-scalar ]; then
    cp "$fixtures/repeated-scalar.ts.txt" "$repository/packages/dispatch/web/src/client.ts"
  elif [ "$name" = outside-packages ]; then
    mkdir -p "$repository/tools/client"
    mv "$repository/packages/envoy-client/client.go" "$repository/tools/client/client.go"
  fi
  mkdir -p "$repository/packages/dispatch/e2e/acceptance" "$repository/packages/contracts/scripts"
  cp "$script_dir/query-census.sh" "$script_dir/lib.sh" "$repository/packages/dispatch/e2e/acceptance/"
  cp "$repo_root/packages/contracts/scripts/openapi-files.ts" "$repository/packages/contracts/scripts/"
  cp "$fixtures/$name.md" "$repository/body.md"
  git_fixture "$repository" init --quiet --initial-branch=main
  git_fixture "$repository" add .
  git_fixture "$repository" commit --quiet -m "Census fixture: $name"
  commit=$(git_fixture "$repository" rev-parse HEAD)
  if output=$(CENSUS_BODY_FILE="$repository/body.md" bash "$repository/packages/dispatch/e2e/acceptance/query-census.sh" 2>&1); then
    status=0
  else
    status=$?
  fi
  printf '%s\n' "$output"
  check "$name: driver exits $expected_status" "$(is "$status" "$expected_status")"
  check "$name: all four searches find their fixture client" \
    "$(is "$(grep -Ec '^command [1-4] found 1 files$' <<<"$output" || true)" 4)"
  check "$name: no skipped check" "$(is "$(grep -c '^SKIP' <<<"$output" || true)" 0)"
  case "$name" in
    pass | outside-packages)
      expected="PASS: census at $commit: each of the 2 files the four commands found (command 1: 1, command 2: 1, command 3: 1, command 4: 1) is named by a row of the 2 rows of the table, and the 1 rows that send a key more than once send only keys the committed OpenAPI document declares lists on the routes they name (1 keys on routes)"
      ;;
    missing-client)
      expected='FAIL: census names packages/envoy-client/client.go: no row of the census table names it, and commands 3, 4 found it'
      ;;
    repeated-scalar)
      expected='FAIL: census row at body line 5 (Site: `packages/dispatch/web/src/client.ts`) sends only list keys more than once: it says it sends `limit` more than once to GET /api/v1/items, where the committed OpenAPI document declares limit one value (integer)'
      ;;
  esac
  if grep -Fxq "$expected" <<<"$output"; then
    check "$name: driver names the census result" true
  else
    check "$name: driver names the census result" false
  fi
  check "$name: expected number of failures" \
    "$(is "$(grep -c '^FAIL:' <<<"$output" || true)" "$expected_status")"
  check "$name: final verdict" \
    "$(is "${output##*$'\n'}" "$([ "$expected_status" = 0 ] && printf '%s' "$expected" || printf 'census checks failed: 1')")"
}

run_case pass 0
run_case outside-packages 0
run_case missing-client 1
run_case repeated-scalar 1
summary "query-census.sh: complete census, a client outside packages/, missing client and repeated scalar"
