#!/usr/bin/env bash
# squawk-migrations lints each migration a change adds under a migrations directory of
# packages/envoy. The repository root's .squawk.toml holds its configuration.
# It skips migrations the base already holds. The edited-migrations check separately checks
# their identities and requires -- replaces: lines for edits (internal/pgmigrate's Reconcile).
#
# The files it lints are the `<version>_<name>.up.sql` files that `git diff -z --diff-filter=A
# <base> HEAD` lists under `packages/envoy/**/migrations/`, read NUL-delimited so that git quotes
# no name (a non-ASCII one among them). It lints no `.down.sql`, a rollback script an operator runs
# by hand and no runner applies (internal/pgmigrate/set.go), and nothing under a `testdata`
# directory, which holds fixtures the go tool ignores and no runner applies. It prints each name
# it lints shell-quoted (printf %q) on the line that announces the call; a name read NUL-delimited
# can hold a newline, Squawk's own report prints each name raw, and a log line that starts with `::`
# is a GitHub workflow command, so when an added migration's name holds a control character, which
# no migration name needs, it calls Squawk on no file of the change and prints that name
# shell-quoted on a line that refuses it.
#
# It runs from the repository root that git names, whatever directory it is called from, since a
# pathspec is read from the working directory and .squawk.toml is the root's.
#
# The runner reads `-- pgmigrate:non-transactional` on the first line, with LF or CRLF endings.
# Such a file runs outside a transaction (pgmigrate.ExecNonTransactional) and is linted with
# --no-assume-in-transaction. Every other file runs inside one transaction the runner opens
# (pgmigrate.Exec) and is linted with --assume-in-transaction.
#
# A file whose first line is `-- pgmigrate:baseline`, with LF or CRLF endings, is a baseline
# (internal/pgmigrate/baseline.go). It is not linted, and one line names each baseline the change
# adds: it is pg_dump's text of what the files it covers built, each of which was linted when it
# was added, and it runs only on a database whose version table records nothing, where no lock it
# takes waits for a reader and no table it changes holds a row.
#
# Usage, in the checkout: BASE=<commit> .github/scripts/squawk-migrations.sh
#   BASE     the commit the change lands onto, as the edited-migrations check takes it
#            (.github/scripts/edited-migrations-base.sh).
#   SQUAWK   the Squawk command, split on spaces (default `squawk`). CI runs the image of
#            .github/ci-images.yaml's squawk row through `docker run`, with no network and the
#            checkout mounted read-only at /data.
# Exit 0: no added migration, or no finding. Exit 1: the change is at fault: a finding, with
# Squawk's own report, which names each rule, or an added migration whose name holds a control
# character. Exit 2: the script could not run (no BASE, no repository, or git could not list the
# change).
#
# .github/scripts/squawk-migrations.test.sh is its test.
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
