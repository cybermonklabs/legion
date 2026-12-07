#!/usr/bin/env bash
# check:census of the root mise.toml (dispatch://INFRA-8352/spec, R3 and Decision 5): every
# tracked path has a class, the attribute quality-class of the root .gitattributes, and the class
# values that .gitattributes declares are the list of class values. It refuses, naming each:
#
#   * a tracked path whose quality-class Git resolves to no value, as
#     `git ls-files -z | git check-attr -z --stdin quality-class` gives it, Git's own resolver of
#     each path's effective value: `unspecified` (no line sets it, or `!quality-class`), `unset`
#     (`-quality-class`), `set` (a bare `quality-class`) or an empty value (`quality-class=`);
#   * a tracked .gitattributes other than the root one, since the census reads the root alone;
#   * a line of the root .gitattributes that leaves the class with no value: a field after the
#     first that is `quality-class` once its leading `-` and `!` are taken off, or that is
#     `quality-class=`;
#   * a declared value (a `quality-class=<value>` field after the first on a line that is no
#     comment, whether or not a later line overrides it) that the list of class values lacks,
#     with each line that declares it, and a listed value that no line declares.
#
# The list of class values has one source. Where the root ARCHITECTURE.md has a heading, of any
# level, whose text is exactly `File classes`, it is the first cell of each body row of the first
# table under that heading, before the next heading, each cell one class value written as one code
# span (dispatch://INFRA-8361/spec, its R1). A heading with no table, a table with no body row and
# a first cell of any other form are refused. Until that heading exists, the list is the declared
# set of .gitattributes at MISE_AFFECTED_BASE, the change's base, or at HEAD where that is unset or
# empty, so a change can neither add nor remove a class value until the table merges.
#
# It fetches nothing (the spec's R2): with GIT_NO_LAZY_FETCH=1, Git refuses to fetch an object
# that a partial clone lacks, so a base commit the clone lacks, and a base whose .gitattributes
# blob is not in the clone, fail as a missing preparation, the second with git's own message
# naming the object. Those, a declared set with no value (a census of no class reads nothing) and
# a `git check-attr` that answers for another count of paths than `git ls-files` lists exit 2, as
# UNKNOWN: the census cannot show what it read. Every other refusal exits 1, once all are printed.
#
# Run from anywhere: .github/scripts/check-census.sh, or `mise run check:census`.
# CI runs it in ci.yaml's lint job as that task, and its tests (check-census.test.sh) in ci.yaml's
# test job.
set -euo pipefail

cd "$(dirname "$0")/../.."
export GIT_NO_LAZY_FETCH=1

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

status=0
refuse() { # refuse <exit status> <message>: prints the message, and keeps the highest status
  echo "check-census: $2"
  [ "$1" -le "$status" ] || status=$1
}

# Each tracked path's effective value, as records of three NUL-terminated fields: the path, the
# attribute and its value.
git ls-files -z > "$work/paths"
git check-attr -z --stdin quality-class < "$work/paths" > "$work/attributes"
tracked=0
while IFS= read -r -d '' path && IFS= read -r -d '' _attribute && IFS= read -r -d '' value; do
  tracked=$((tracked + 1))
  case $value in
    unspecified | unset | set) refuse 1 "$path: its quality-class is $value; give it a value on a line of the root .gitattributes" ;;
    '') refuse 1 "$path: its quality-class is an empty value; give it a class value on a line of the root .gitattributes" ;;
  esac
done < "$work/attributes"
listed=$(($(tr -cd '\0' < "$work/paths" | wc -c)))
if [ "$tracked" -ne "$listed" ]; then
  refuse 2 "UNKNOWN: git check-attr answered for $tracked of the $listed tracked paths"
fi

git ls-files -z ':(glob)**/.gitattributes' > "$work/nested"
while IFS= read -r -d '' nested; do
  [ "$nested" = .gitattributes ] && continue
  refuse 1 "$nested: a tracked .gitattributes outside the root; the census reads the root .gitattributes alone, so move its lines there"
done < "$work/nested"

# fields <file>: for each line of a .gitattributes text whose first field is no comment and that
# holds two fields or more, one record per field after the first that names quality-class:
# `value<TAB><line><TAB><value>` for a `quality-class=<value>` with a value, and
# `token<TAB><line><TAB><field>` for one that leaves the class with no value.
fields() {
  awk '{ sub(/\r$/, "") }
    $1 !~ /^#/ && NF >= 2 {
      for (i = 2; i <= NF; i++) {
        t = $i
        if (index(t, "quality-class=") == 1 && length(t) > 14) { print "value\t" NR "\t" substr(t, 15); continue }
        if (t == "quality-class=") { print "token\t" NR "\t" t; continue }
        sub(/^[-!]+/, "", t)
        if (t == "quality-class") print "token\t" NR "\t" $i
      }
    }' "$1"
}

fields .gitattributes > "$work/declared-fields"
while IFS=$'\t' read -r kind line field; do
  [ "$kind" = token ] && refuse 1 ".gitattributes line $line: $field leaves quality-class with no value; set it to a class value"
done < "$work/declared-fields"
awk -F '\t' '$1 == "value" { print $3 "\t" $2 }' "$work/declared-fields" > "$work/declared"

# The class table: one record per line, `heading<TAB><line>` for the first `File classes`
# heading, then `value<TAB><line><TAB><value>` or `bad<TAB><line><TAB><cell>` for each body row of
# the first table under it, or `notable<TAB><heading line>` or `nobody<TAB><table line>`. A heading
# is an ATX heading outside a fenced code block; a table is a line that holds `|` followed by a
# delimiter row, and its body runs to the next blank line or heading, as GitHub's tables do.
table() {
  awk '
    function indent(s) { return match(s, /[^ ]/) }
    function heading(s,   i) {
      i = indent(s)
      if (i == 0 || i > 4) return "\001"
      s = substr(s, i)
      if (substr(s, 1, 1) != "#") return "\001"
      match(s, /^#+/)
      if (RLENGTH > 6) return "\001"
      s = substr(s, RLENGTH + 1)
      if (s != "" && s !~ /^[ \t]/) return "\001"
      gsub(/^[ \t]+|[ \t]+$/, "", s)
      if (s ~ /^#+$/) return ""
      sub(/[ \t]+#+$/, "", s)
      return s
    }
    function fence(s,   i) {
      i = indent(s)
      if (i == 0 || i > 4) return 0
      s = substr(s, i)
      return s ~ /^```/ || s ~ /^~~~/
    }
    { sub(/\r$/, "") }
    fence($0) { infence = !infence; prev = ""; if (state == 2) exit; next }
    infence { next }
    state == 0 { if (heading($0) == "File classes") { print "heading\t" NR; state = 1; start = NR } ; next }
    state == 1 && heading($0) != "\001" { exit }
    state == 1 && prev ~ /\|/ && $0 ~ /-/ && $0 ~ /^[ \t]*\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/ { state = 2; tableline = NR - 1; prev = ""; next }
    state == 1 { prev = $0; next }
    state == 2 && ($0 ~ /^[ \t]*$/ || heading($0) != "\001") { exit }
    state == 2 {
      rows++
      cell = $0
      sub(/^[ \t]+/, "", cell)
      if (substr(cell, 1, 1) == "|") cell = substr(cell, 2)
      if (index(cell, "|") > 0) cell = substr(cell, 1, index(cell, "|") - 1)
      gsub(/^[ \t]+|[ \t]+$/, "", cell)
      if (cell ~ /^`[^` \t]+`$/) print "value\t" NR "\t" substr(cell, 2, length(cell) - 2)
      else print "bad\t" NR "\t" cell
    }
    END {
      if (state == 1) print "notable\t" start
      if (state == 2 && rows == 0) print "nobody\t" tableline
    }' "$1"
}

: > "$work/table"
if [ -f ARCHITECTURE.md ]; then
  table ARCHITECTURE.md > "$work/table"
fi
: > "$work/list"
if IFS=$'\t' read -r _kind heading_line < "$work/table"; then
  source_name="the class table of ARCHITECTURE.md (its File classes heading, line $heading_line)"
  whole=true
  while IFS=$'\t' read -r kind line cell; do
    case $kind in
      value) printf '%s\n' "$cell" >> "$work/list" ;;
      bad) whole=false; refuse 1 "ARCHITECTURE.md line $line: the first cell of this row of the File classes table is not one class value written as one code span: $cell" ;;
      notable) whole=false; refuse 1 "ARCHITECTURE.md line $line: the File classes heading has no table under it before the next heading" ;;
      nobody) whole=false; refuse 1 "ARCHITECTURE.md line $line: the File classes table has no body row" ;;
    esac
  done < "$work/table"
  # A table not read whole is no list to compare with: each value it misses would read as a
  # declared value that the list lacks.
  if [ "$whole" = false ]; then
    echo "check-census: the class table is not read whole, so the declared set is not compared with it"
    source_name=""
  fi
else
  at=${MISE_AFFECTED_BASE:-}
  if [ -n "$at" ]; then
    source_name="the declared set of .gitattributes at the base $at"
  else
    at=HEAD
    source_name="the declared set of .gitattributes at HEAD (MISE_AFFECTED_BASE is unset or empty)"
  fi
  missing="This task fetches nothing (GIT_NO_LAZY_FETCH=1), so this is a missing preparation: bring the base commit and the blob of its .gitattributes into the clone before the task runs"
  if ! git cat-file -e "$at^{commit}" 2> /dev/null; then
    refuse 2 "the list of class values is $source_name, and the commit $at is not in this clone. $missing"
    source_name=""
  elif git show "$at:.gitattributes" > "$work/base-attributes" 2> "$work/base-error"; then
    fields "$work/base-attributes" | awk -F '\t' '$1 == "value" { print $3 }' > "$work/list"
  else
    refuse 2 "the list of class values is $source_name, and git cannot read $at:.gitattributes: $(cat "$work/base-error"). $missing"
    source_name=""
  fi
fi

if [ ! -s "$work/declared" ]; then
  refuse 2 "UNKNOWN: the root .gitattributes declares no class value, so the census reads no class"
elif [ -n "$source_name" ]; then
  # Each declared value the list lacks, with its line, and each listed value no line declares.
  awk -F '\t' '
    FILENAME == ARGV[1] { if (!($1 in listed)) order[++n] = $1; listed[$1] = 1; next }
    { declared[$1] = 1; if (!($1 in listed)) print "lacks\t" $2 "\t" $1 }
    END { for (i = 1; i <= n; i++) if (!(order[i] in declared)) print "unlisted\t" order[i] }
  ' "$work/list" "$work/declared" > "$work/compared"
  while IFS=$'\t' read -r kind first second; do
    case $kind in
      lacks) refuse 1 ".gitattributes line $first: it declares the class value $second, which $source_name lacks" ;;
      unlisted) refuse 1 "$source_name holds the class value $first, which no line of .gitattributes declares" ;;
    esac
  done < "$work/compared"
fi

if [ "$status" -eq 0 ]; then
  echo "check-census: $tracked tracked paths each have a class value, and .gitattributes declares the $(sort -u "$work/list" | wc -l | tr -d ' ') class values of $source_name"
fi
exit "$status"
