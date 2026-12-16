#!/usr/bin/env bash
# The test of rules_distroless-closure-packages.patch (//bazel/patches:rules_distroless_closure_test):
# the packages.bzl the patch writes for the fixture set closure_fixture, which names curl alone
# (MODULE.bazel). Its arguments are two for each entry of that file's PACKAGES["amd64"]:
# `<name>=<version>` and the rlocationpath of the entry's control tar. It fails when
# - an entry's name or version is not its control's Package and Version;
# - a Pre-Depends or Depends of any entry is met by no entry's name or Provides (one alternative of
#   a `|` suffices; the resolver ignores the base, so the closure holds every dependency);
# - curl, the set's one name, or libc6, which curl's closure needs and the set does not name, is
#   no entry.
# It then runs the dependency check once more on the entries less libc6, which is what a patch
# that wrote only the set's own names would give, and fails unless that run fails naming libc6.
# The host's tar reads each control tar, as it reads the .deb's members (xz-compressed in trixie).
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}}
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/closure.XXXXXX")
failed=0
fail() {
  echo "FAIL: $*"
  failed=1
}

[ "$#" -gt 0 ] || { echo "FAIL: no entry: packages.bzl's PACKAGES[\"amd64\"] reached the test empty"; exit 1; }
[ $(($# % 2)) -eq 0 ] || { echo "FAIL: $# arguments: each entry is two, <name>=<version> and its control tar"; exit 1; }

# fields <control>: the Package, Version, Provides, Pre-Depends and Depends of one control stanza,
# each "<field><TAB><value>", a continuation line joined to its field.
fields() {
  awk '
    function emit() { if (key != "") print key "\t" value }
    /^[^ \t]/ {
      emit()
      key = $0; sub(/:.*/, "", key)
      value = $0; sub(/^[^:]*:[ \t]*/, "", value); sub(/[ \t]+$/, "", value)
      next
    }
    /^[ \t]/ { line = $0; sub(/^[ \t]+/, "", line); value = value " " line }
    END { emit() }
  ' "$1" | awk -F '\t' '$1 == "Package" || $1 == "Version" || $1 == "Provides" || $1 == "Pre-Depends" || $1 == "Depends"'
}

# relations: one line for each field of each entry, "<entry><TAB><field><TAB><value>".
: > "$work/relations.tsv"
entries=0
while [ "$#" -gt 0 ]; do
  entry=$1 tar=$runfiles/$2
  shift 2
  name=${entry%%=*} version=${entry#*=}
  entries=$((entries + 1))
  control=$work/control.$entries
  if ! tar -xOf "$tar" ./control > "$control" 2> /dev/null && ! tar -xOf "$tar" control > "$control"; then
    fail "$entry: its control tar $tar holds no control file"
    continue
  fi
  fields "$control" > "$control.fields"
  got_name=$(awk -F '\t' '$1 == "Package" {print $2}' "$control.fields")
  got_version=$(awk -F '\t' '$1 == "Version" {print $2}' "$control.fields")
  [ "$got_name" = "$name" ] || fail "$entry: its control tar $tar is of the package '$got_name'"
  [ "$got_version" = "$version" ] || fail "$entry: its control tar $tar is of version '$got_version'"
  awk -F '\t' -v entry="$entry" '{print entry "\t" $0}' "$control.fields" >> "$work/relations.tsv"
done
echo "$entries entries read"

# check_dependencies <relations>: each Pre-Depends and Depends clause of each entry, met by an
# entry's name or by a name an entry provides; one FAIL line for each clause met by none.
check_dependencies() {
  awk -F '\t' '
    function bare(s) {
      gsub(/\([^)]*\)/, "", s); gsub(/\[[^]]*\]/, "", s); gsub(/<[^>]*>/, "", s)
      sub(/:.*/, "", s); gsub(/[ \t]/, "", s)
      return s
    }
    NR == FNR {
      if ($2 == "Package") have[$3] = 1
      else if ($2 == "Provides") { n = split($3, provided, ","); for (i = 1; i <= n; i++) have[bare(provided[i])] = 1 }
      next
    }
    $2 == "Pre-Depends" || $2 == "Depends" {
      n = split($3, clause, ",")
      for (i = 1; i <= n; i++) {
        m = split(clause[i], alternative, "|"); met = 0
        for (j = 1; j <= m; j++) if (bare(alternative[j]) in have) met = 1
        if (!met) {
          text = clause[i]; gsub(/^[ \t]+|[ \t]+$/, "", text)
          printf "FAIL: %s: %s %s, which no entry'"'"'s name or Provides meets\n", $1, $2, text
          unmet = 1
        }
      }
    }
    END { exit unmet }
  ' "$1" "$1"
}

check_dependencies "$work/relations.tsv" || failed=1
for root in curl libc6; do
  awk -F '\t' -v root="$root" '$2 == "Package" && $3 == root {found = 1} END {exit !found}' "$work/relations.tsv" \
    || fail "$root is no entry of packages.bzl"
done

# The control run: the entries less libc6, as a patch that wrote only the set's names would leave
# them, must fail on a clause that names libc6.
awk -F '\t' '$1 !~ /^libc6=/' "$work/relations.tsv" > "$work/without-libc6.tsv"
# A FAIL line of a clause with libc6 as one alternative: `libc6 (>= 2.34)`, `libc6:any`, `x | libc6`.
names_libc6='Depends (.* )?libc6([ :,]|$)'
if check_dependencies "$work/without-libc6.tsv" > "$work/without-libc6.out"; then
  fail "the entries less libc6 passed the dependency check, so it cannot see a missing dependency"
elif ! grep -qE "$names_libc6" "$work/without-libc6.out"; then
  fail "the entries less libc6 failed the dependency check without naming libc6:"
  cat "$work/without-libc6.out"
else
  echo "control: the entries less libc6 fail the dependency check, $(grep -cE "$names_libc6" "$work/without-libc6.out") clauses naming libc6:"
  grep -E "$names_libc6" "$work/without-libc6.out" | sed 's/^/  /'
fi

if [ "$failed" -ne 0 ]; then
  echo "rules_distroless_closure_test failed"
  exit 1
fi
echo "PASS: $entries entries of closure_fixture, each its control's name and version, every dependency met"
