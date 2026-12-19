#!/usr/bin/env bash
# pgdg_set_test's check (packages/daemon/image/apt/BUILD.bazel). No resolver reads PGDG: each
# PostgreSQL package is a row of packages/daemon/image/image.MODULE.bazel, which apt_set takes beside
# @worker_apt's resolved set. So the image's PGDG packages are exactly the rows, each at the version
# its own control gives, and no version is written here or in BUILD, so a relock that moves a row
# edits neither. It reads the dpkg status :dpkg_db writes, :apt_set's index.tsv and the rows' control
# stanzas, and fails, naming each, on:
# - a stanza of the status whose Version carries PGDG's `pgdg` mark and which is no row at its
#   control's version, as a relock that admitted a PGDG build the rows do not name would write;
# - a row that is not installed in the status at its control's version;
# - a package with two stanzas in the status, such as Debian's libpq5 beside PGDG's;
# - a package of index.tsv that is not installed in the status at its version.
# Whether the set installs together is :postinst_parity_test's question, which installs it with apt.
#
# Usage: pgdg-set-check.sh <status> <index.tsv> <row controls>, the controls one stanza each,
#        separated by blank lines.
set -euo pipefail

if [ "$#" != 3 ]; then
  echo "usage: pgdg-set-check.sh <status> <index.tsv> <row controls>" >&2
  exit 2
fi
status=$1 index=$2 rows=$3
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/pgdg-set-check.XXXXXX")
trap 'rm -rf "$work"' EXIT

# stanzas <file>: each stanza of a control or status file as `<Package>\t<Version>\t<Status>`.
stanzas() {
  awk 'BEGIN { RS = "" } {
    package = version = status = ""
    n = split($0, lines, "\n")
    for (i = 1; i <= n; i++) {
      if (lines[i] ~ /^Package:/) { package = lines[i]; sub(/^Package:[ \t]*/, "", package) }
      if (lines[i] ~ /^Version:/) { version = lines[i]; sub(/^Version:[ \t]*/, "", version) }
      if (lines[i] ~ /^Status:/) { status = lines[i]; sub(/^Status:[ \t]*/, "", status) }
    }
    print package "\t" version "\t" status
  }' "$1"
}
stanzas "$rows" > "$work/rows"
stanzas "$status" > "$work/status"

if [ ! -s "$work/rows" ]; then
  echo "pgdg_set_test: $rows holds no row's control stanza" >&2
  exit 1
fi
awk -F '\t' -v rows="$work/rows" -v status="$work/status" '
  BEGIN {
    while ((getline line < rows) > 0) {
      split(line, f, "\t")
      if (f[1] == "" || f[2] == "") {
        print "pgdg_set_test: a row control names no Package and Version: \"" line "\""
        continue
      }
      row[f[1] "\t" f[2]] = 1
    }
    while ((getline line < status) > 0) {
      split(line, f, "\t")
      count[f[1]]++
      versions[f[1]] = versions[f[1]] (count[f[1]] > 1 ? ", " : "") f[2]
      if (f[3] == "install ok installed") installed[f[1] "\t" f[2]] = 1
      if (f[2] ~ /pgdg/ && !((f[1] "\t" f[2]) in row))
        print "pgdg_set_test: the status holds " f[1] " " f[2] ", a PGDG build that is no row at its control'\''s version"
    }
    for (name in count)
      if (count[name] > 1) print "pgdg_set_test: the status holds " count[name] " stanzas of " name ": " versions[name]
    for (key in row)
      if (!(key in installed)) {
        split(key, f, "\t")
        print "pgdg_set_test: the row " f[1] " " f[2] " is not installed in the status"
      }
  }
  !(($1 "\t" $2) in installed) { print "pgdg_set_test: index.tsv'\''s " $1 " " $2 " is not installed in the status" }
' "$index" > "$work/problems"

if [ -s "$work/problems" ]; then
  LC_ALL=C sort "$work/problems" >&2
  exit 1
fi
echo "pgdg_set_test: the status holds each of the $(wc -l < "$work/rows") PGDG rows at its control's version, no other PGDG build, one stanza a package, and every package of index.tsv"
