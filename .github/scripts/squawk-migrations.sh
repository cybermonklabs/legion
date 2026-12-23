#!/usr/bin/env bash
set -uo pipefail

if [[ -z ${BASE:-} ]]; then
  echo "::error::squawk-migrations: BASE names no commit" >&2
  exit 2
fi
if ! root=$(git rev-parse --show-toplevel) || ! cd "$root"; then
  echo "::error::squawk-migrations: git could not find the repository root" >&2
  exit 2
fi
read -r -a squawk <<<"${SQUAWK:-squawk}"

added=$(mktemp) || exit 2
trap 'rm -f "$added"' EXIT
if ! git diff --name-only -z --no-renames --diff-filter=A "$BASE" HEAD -- ':(glob)packages/envoy/**/migrations/*.up.sql' >"$added"; then
  echo "::error::squawk-migrations: git could not list the migrations added since $BASE" >&2
  exit 2
fi
transactional=()
non_transactional=()
baselines=()
refused=()
while IFS= read -r -d '' file; do
  [[ /$file/ == */testdata/* ]] && continue
  if [[ $file == *[[:cntrl:]]* ]]; then
    refused+=("$file")
    continue
  fi
  first_line=$(head -n 1 -- "$file")
  if [[ ${first_line%$'\r'} == '-- pgmigrate:non-transactional' ]]; then
    non_transactional+=("$file")
  elif [[ ${first_line%$'\r'} == '-- pgmigrate:baseline' ]]; then
    baselines+=("$file")
  else
    transactional+=("$file")
  fi
done <"$added"

if ((${#refused[@]} > 0)); then
  printf "squawk-migrations: refusing an added migration whose name holds a control character, which no migration name needs and which Squawk's report would print raw: %q\n" "${refused[@]}"
  exit 1
fi

if ((${#baselines[@]} > 0)); then
  echo "squawk-migrations: skipping ${#baselines[@]} baseline(s), each a dump of the migrations it covers, not linted:$(printf ' %q' "${baselines[@]}")"
fi

if ((${#transactional[@]} + ${#non_transactional[@]} == 0)); then
  echo "squawk-migrations: the change adds no migration to lint under packages/envoy since $BASE"
  exit 0
fi

status=0
if ((${#transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#transactional[@]} transactional migration(s):$(printf ' %q' "${transactional[@]}")"
  "${squawk[@]}" --config .squawk.toml --assume-in-transaction "${transactional[@]}" || status=1
fi
if ((${#non_transactional[@]} > 0)); then
  echo "squawk-migrations: linting ${#non_transactional[@]} non-transactional migration(s):$(printf ' %q' "${non_transactional[@]}")"
  "${squawk[@]}" --config .squawk.toml --no-assume-in-transaction "${non_transactional[@]}" || status=1
fi
exit "$status"
