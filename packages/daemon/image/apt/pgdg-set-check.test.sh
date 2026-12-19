#!/usr/bin/env bash
# Tests pgdg-set-check.sh, pgdg_set_test's check, over the fixtures of testdata/: rows, seven PGDG
# control stanzas; index.tsv, a set that holds them with two Debian packages; and status, that set
# installed over a base, which passes. The planted statuses fail naming the stanza:
# status-extra-pgdg holds a second postgresql-common at a PGDG build no row names, and
# status-debian-libpq5 holds Debian's libpq5 beside PGDG's. Written here from those: a status that
# lacks a row and an index that names a package the status lacks, each failing naming it; and the
# rows, status and index with libpq5 moved to another build, as a relock moves a row, which pass
# with the check unchanged.
#
# Usage: pgdg-set-check.test.sh, from the harness's root, where the package's files are.
set -uo pipefail

check_script=packages/daemon/image/apt/pgdg-set-check.sh
data=packages/daemon/image/apt/testdata
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/pgdg-set-check.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

# case <name> <want exit> <want text> <check argument>...: runs the check and checks its exit and
# that its output holds the text.
case_() {
  local name=$1 want=$2 text=$3 status=0 out
  shift 3
  out=$(bash "$check_script" "$@" 2>&1) || status=$?
  if [ "$status" != "$want" ]; then
    echo "FAIL: $name: exit $status, want $want: $out"
    failures=$((failures + 1))
  elif [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: the output does not hold '$text': $out"
    failures=$((failures + 1))
  else
    echo "ok: $name"
  fi
}

case_ "the set installed with each row at its control's version passes" 0 \
  "the status holds each of the 7 PGDG rows at its control's version" \
  "$data/status" "$data/index.tsv" "$data/rows"

case_ "a PGDG build no row names is refused, naming its stanza" 1 \
  "pgdg_set_test: the status holds postgresql-common 298.pgdg13+1, a PGDG build that is no row at its control's version" \
  "$data/status-extra-pgdg" "$data/index.tsv" "$data/rows"

case_ "a package with two stanzas is refused, naming both of its versions" 1 \
  "pgdg_set_test: the status holds 2 stanzas of libpq5: 17.6-0+deb13u1, 19.0-2.pgdg13+1" \
  "$data/status-debian-libpq5" "$data/index.tsv" "$data/rows"

awk 'BEGIN { RS = ""; ORS = "\n\n" } !/^Package: postgresql-18-pgvector\n/' "$data/status" > "$work/status-no-pgvector"
case_ "a row the status lacks is refused, naming it" 1 \
  "pgdg_set_test: the row postgresql-18-pgvector 1.0.0-1.pgdg13+1 is not installed in the status" \
  "$work/status-no-pgvector" "$data/index.tsv" "$data/rows"

{
  cat "$data/index.tsv"
  printf 'zlib1g\t1:1.3.dfsg+really1.3.1-1\texternal/trixie_zlib1g/data.tar.xz\texternal/trixie_zlib1g/control.tar.xz\n'
} > "$work/index-zlib1g.tsv"
case_ "a package of index.tsv the status lacks is refused, naming it" 1 \
  "pgdg_set_test: index.tsv's zlib1g 1:1.3.dfsg+really1.3.1-1 is not installed in the status" \
  "$data/status" "$work/index-zlib1g.tsv" "$data/rows"

for file in rows status index.tsv; do
  sed 's/19\.0-2\.pgdg13+1/18.7-1.pgdg13+2/' "$data/$file" > "$work/moved-$file"
done
case_ "a row a relock moved to another build passes with no other edit" 0 \
  "the status holds each of the 7 PGDG rows at its control's version" \
  "$work/moved-status" "$work/moved-index.tsv" "$work/moved-rows"

: > "$work/no-rows"
case_ "an empty file of row controls is refused" 1 "holds no row's control stanza" \
  "$data/status" "$data/index.tsv" "$work/no-rows"

case_ "a call with the wrong arguments is refused" 2 "usage: pgdg-set-check.sh" "$data/status"

[ "$failures" = 0 ] || { echo "pgdg-set-check.test.sh: $failures case(s) failed"; exit 1; }
echo "pgdg-set-check.test.sh: every case passed"
