#!/usr/bin/env bash
# deb_index's action (bazel/image/dpkg.bzl): writes <out>, index.tsv, one line a package of the set,
# sorted by name: its name, version, data tar and control tar, tab-separated, the tars by their
# paths from the execution root. <manifest> holds one line a key of deb_index's two dicts:
# `data` or `control`, the key's value, its label and its path. A value pairs a data tar with its
# control tar, and is either `<name> <version>`, which the control's Package and Version must be,
# or `row:<label>`, a row whose name and version are its control's own. It fails, naming the
# labels and the values, when a value is one dict's alone or two keys' of one dict, when a
# control's Package and Version are not its value, when a control's Architecture is neither
# <architecture> nor all, and when two packages share a name.
#
# Usage: deb-index.sh <bsdtar> <architecture> <manifest> <out>
set -euo pipefail

bsdtar=$1 architecture=$2 manifest=$3 out=$4
work=$(mktemp -d "${TMPDIR:-/tmp}/deb-index.XXXXXX")
trap 'rm -rf "$work"' EXIT

# The data and control of each value, one line each: value, data label, data path, control label,
# control path. A value one dict alone holds, or two keys of one dict hold, is a problem.
awk -F '\t' -v problems="$work/problems" -v pairs="$work/pairs" '
  {
    if (($1, $2) in label) {
      printf "deb_index: %s and %s are both %s tars keyed \"%s\"\n", label[$1, $2], $3, $1, $2 > problems
    }
    label[$1, $2] = $3
    path[$1, $2] = $4
    values[$2] = 1
  }
  END {
    for (value in values) {
      if (!(("data", value) in label)) {
        printf "deb_index: %s is a control keyed \"%s\", and no data tar is\n", label["control", value], value > problems
      } else if (!(("control", value) in label)) {
        printf "deb_index: %s is a data tar keyed \"%s\", and no control is\n", label["data", value], value > problems
      } else {
        printf "%s\t%s\t%s\t%s\t%s\n", value, label["data", value], path["data", value], label["control", value], path["control", value] > pairs
      }
    }
  }
' "$manifest"
if [ -s "$work/problems" ]; then
  sort "$work/problems" >&2
  exit 1
fi

: > "$work/problems"
: > "$work/rows"
while IFS=$'\t' read -r value data_label data control_label control; do
  member=$("$bsdtar" -tf "$control" | awk '/^(\.\/)?control$/ { print; exit }')
  if [ -z "$member" ]; then
    echo "deb_index: $control_label holds no control file" >> "$work/problems"
    continue
  fi
  read -r package version arch < <("$bsdtar" -xOf "$control" "$member" | awk '
    /^Package:/ { package = $2 }
    /^Version:/ { version = $2 }
    /^Architecture:/ { arch = $2 }
    END { print package, version, arch }
  ')
  if [[ $value == row:* ]]; then
    if [ -z "$package" ] || [ -z "$version" ]; then
      echo "deb_index: $control_label, the control of ${value#row:}, names no Package and Version" >> "$work/problems"
      continue
    fi
  elif [ "$value" != "$package $version" ]; then
    echo "deb_index: $control_label is keyed \"$value\", and its control says Package $package, Version $version" >> "$work/problems"
    continue
  fi
  if [ "$arch" != "$architecture" ] && [ "$arch" != all ]; then
    echo "deb_index: $control_label is $package $version for $arch, in a set for $architecture" >> "$work/problems"
    continue
  fi
  printf '%s\t%s\t%s\t%s\t%s\n' "$package" "$version" "$data" "$control" "$control_label" >> "$work/rows"
done < "$work/pairs"

LC_ALL=C sort -t $'\t' -k1,1 -k2,2 "$work/rows" > "$work/sorted"
awk -F '\t' '
  $1 == last { printf "deb_index: %s and %s are both the package %s\n", previous, $5, $1 }
  { last = $1; previous = $5 }
' "$work/sorted" >> "$work/problems"
if [ -s "$work/problems" ]; then
  sort "$work/problems" >&2
  exit 1
fi
cut -f 1-4 "$work/sorted" > "$out"
