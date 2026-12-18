#!/usr/bin/env bash
# Tests rules_distroless-closure-packages.patch through the packages.bzl it writes for
# @closure_fixture (MODULE.bazel): curl from the trixie snapshot, for each CPU the snapshot's
# sources list names. Without the patch the hub writes no packages.bzl, so //bazel/patches's BUILD
# cannot load it and this test cannot build.
#
# The first argument is the control stanzas of every entry of packages.bzl, which the BUILD's
# genrule takes out of each entry's control tar, each after a line `=== <cpu> <name> <version>`
# that the entry gives; the others are the CPUs the sources list names. The check fails when an
# entry's name or version is not its control's Package and Version, when a Pre-Depends or Depends
# of an entry is met by no entry of its CPU, by name or by Provides (one alternative suffices: the
# resolver ignores any base, so the set is whole), or when a CPU has no libc6, which curl's closure
# needs and the set does not name. It then checks the list once more with libc6 left out, as a
# patch that wrote only the set's own names would write it, and requires that check to fail naming
# libc6.
set -uo pipefail

stanzas=${1:?usage: rules-distroless-closure.test.sh <stanzas> <cpu>...}
shift
[ "$#" -gt 0 ] || { echo "usage: rules-distroless-closure.test.sh <stanzas> <cpu>..." >&2; exit 2; }
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/closure.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

# check <stanzas> <cpu>...: prints each problem, and exits 1 when there is one.
check() {
  local file=$1
  shift
  awk -v cpus="$*" '
    function flush(   n, i, items, item) {
      if (entry == "") return
      if (fields["Package"] != name || fields["Version"] != version)
        problem(entry ": its control says Package " fields["Package"] ", Version " fields["Version"])
      provided[cpu, fields["Package"]] = 1
      n = split(fields["Provides"], items, ",")
      for (i = 1; i <= n; i++) {
        item = bare(items[i])
        if (item != "") provided[cpu, item] = 1
      }
      n = split(fields["Pre-Depends"] "," fields["Depends"], items, ",")
      for (i = 1; i <= n; i++)
        if (items[i] ~ /[^ \t]/) clauses[++clause_count] = cpu SUBSEP entry SUBSEP items[i]
      delete fields
      entry = ""
    }
    # A relation, without its version, its CPU qualifier or its restrictions: its package name.
    function bare(relation) {
      gsub(/\([^)]*\)|\[[^]]*\]|<[^>]*>/, "", relation)
      gsub(/[ \t\n]/, "", relation)
      sub(/:.*/, "", relation)
      return relation
    }
    function problem(text) { print text; problems++ }
    /^=== / { flush(); cpu = $2; name = $3; version = $4; entry = cpu " " name "=" version; seen[cpu] = 1; key = ""; next }
    /^[ \t]/ { if (key != "") fields[key] = fields[key] "\n" $0; next }
    /^[^ \t:]+:/ { key = $0; sub(/:.*/, "", key); value = $0; sub(/^[^:]*:[ \t]*/, "", value); fields[key] = value; next }
    END {
      flush()
      for (i = 1; i <= clause_count; i++) {
        split(clauses[i], parts, SUBSEP)
        n = split(parts[3], alternatives, "|")
        met = 0
        for (j = 1; j <= n; j++) if ((parts[1], bare(alternatives[j])) in provided) met = 1
        if (!met) {
          clause = parts[3]
          gsub(/^[ \t\n]+|[ \t\n]+$/, "", clause)
          problem(parts[2] ": its dependency " clause " is met by no entry of " parts[1])
        }
      }
      n = split(cpus, wanted, " ")
      for (i = 1; i <= n; i++) {
        if (!(wanted[i] in seen)) problem(wanted[i] ": packages.bzl holds no entry for this CPU")
        else if (!((wanted[i], "libc6") in provided)) problem(wanted[i] ": no entry is libc6, which curl needs and the set does not name")
      }
      exit problems > 0
    }
  ' "$file"
}

if out=$(check "$stanzas" "$@"); then
  echo "ok: every entry is its control's package, and the entries of each CPU meet each other's dependencies"
else
  echo "FAIL: the closure packages.bzl writes is not whole:"
  echo "$out"
  failures=$((failures + 1))
fi

# The same list without libc6: what a hub that wrote only the set's own names would hand out.
awk '/^=== / { skip = ($3 == "libc6") } !skip' "$stanzas" > "$work/without-libc6"
if out=$(check "$work/without-libc6" "$@"); then
  echo "FAIL: the check passed a list with no libc6"
  failures=$((failures + 1))
elif [[ $out != *"no entry is libc6"* || $out != *"libc6"*"is met by no entry"* ]]; then
  echo "FAIL: the check of a list with no libc6 failed without naming libc6 as missing and unmet:"
  echo "$out"
  failures=$((failures + 1))
else
  echo "ok: the list with no libc6 fails naming it"
fi

[ "$failures" = 0 ] || { echo "rules-distroless-closure.test.sh: $failures case(s) failed"; exit 1; }
echo "rules-distroless-closure.test.sh: every case passed"
