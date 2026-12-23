#!/usr/bin/env bash
# Harness for bazel/ci-tools-excerpt.sh, ci_tools_excerpt's program (bazel/ci_tools_excerpt.bzl).
# PyYAML (the declared pyyaml tool puts it on PYTHONPATH) reads an excerpt and the manifest it came
# from, and an excerpt is right where its rows are the manifest's rows of those names, field for
# field, in the manifest's order, and it holds nothing else. The cases:
#   real        every row of this repository's .github/ci-tools.yaml excerpted alone, all of them
#               in one excerpt, and two rows with --registry, which adds the manifest's registry;
#   bytes       an excerpt of the real jj row keeps its bytes through an edit to another row, a
#               comment line added inside the row and after tools:, a blank line inside the row
#               and an edit to the registry line it does not copy; its bytes change with an edit to
#               the row's version and with a comment added after that value, which is the control
#               that the comparison can fail. Each edit is checked to have changed the manifest;
#   openers     rows opened by a comment, by a bare `  -` and by their first key, a quoted name, a
#               name and a value with a comment after them, and a nested value, an anchor, an alias
#               and a comment line in rows not named, which leave the named rows right;
#   row         a nested value, an anchor, an alias, a tag, a block scalar of each kind, a flow
#               sequence and mapping, a merge key and a line that is no `key: value`, each in a
#               named row, refused with its line; the next row of the same manifest, named alone,
#               is excerpted;
#   placement   lines under tools: indented one, two or three spaces or by a tab, a dash with no
#               space after it, and a first key indented past the dash, refused with their line
#               whichever row is named, since each hides where a row starts;
#   manifest    a missing row, a row named twice, a second tools: key, tools: with a value on its
#               line, and with --registry no registry line or two, each refused by name; the
#               manifest with no registry line is excerpted without --registry;
#   usage       too few arguments, an empty name, a name with a space and a name given twice.
#
# Run from anywhere, with a python3 that imports yaml: bash bazel/ci-tools-excerpt.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
excerpt=$script_dir/ci-tools-excerpt.sh
manifest=$repo_root/.github/ci-tools.yaml

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# run <name> [--registry] <manifest> <row>...: the program over that manifest, writing
# $work/<name>.yaml; its status in $status and its stderr in $err.
run() {
  local name=$1 flags=()
  shift
  if [ "$1" = --registry ]; then
    flags=(--registry)
    shift
  fi
  local source=$1
  shift
  status=0
  bash "$excerpt" "${flags[@]}" "$source" "$work/$name.yaml" "$@" 2> "$work/$name.stderr" || status=$?
  err=$(cat "$work/$name.stderr")
}

# same_rows <manifest> <excerpt> [--registry] <row>...: true where PyYAML reads the excerpt as the
# manifest's rows of those names, in the manifest's order, under tools:, and with --registry the
# manifest's registry beside them, and nothing else; on false, both readings go to stderr.
same_rows() {
  python3 -B - "$@" <<'PY'
import sys

import yaml

manifest_path, excerpt_path, *rest = sys.argv[1:]
registry = rest[:1] == ["--registry"]
names = set(rest[1:] if registry else rest)
with open(manifest_path, encoding="utf-8") as handle:
    manifest = yaml.safe_load(handle)
try:
    with open(excerpt_path, encoding="utf-8") as handle:
        excerpt = yaml.safe_load(handle)
except (OSError, yaml.YAMLError) as error:
    print(f"the excerpt {excerpt_path} cannot be read: {error}", file=sys.stderr)
    print("false")
    raise SystemExit(0)
want = {"tools": [row for row in manifest["tools"] if row.get("name") in names]}
if registry:
    want["registry"] = manifest["registry"]
if excerpt == want:
    print("true")
else:
    print(f"the excerpt reads as {excerpt!r}\nand the manifest's rows as {want!r}", file=sys.stderr)
    print("false")
PY
}

# same_bytes <file> <file>: true where the two files hold the same bytes.
same_bytes() { cmp -s -- "$1" "$2" && echo true || echo false; }

# line_of <file> <text>: the number of the first line of the file that is that text.
line_of() { LINE_TEXT=$2 awk '$0 == ENVIRON["LINE_TEXT"] { print NR; exit }' "$1"; }

echo "case: real: every row of the manifest, alone and together, reads as the manifest's own"
mapfile -t rows < <(python3 -B -c '
import sys

import yaml

with open(sys.argv[1], encoding="utf-8") as handle:
    for row in yaml.safe_load(handle)["tools"]:
        print(row["name"])
' "$manifest")
# An instrument that enumerated nothing has not passed: the manifest holds over a hundred rows.
check "the control: PyYAML reads more than 50 rows from $manifest (it read ${#rows[@]})" "$(is "$((${#rows[@]} > 50))" 1)"
run all "$manifest" "${rows[@]}"
check "all rows together: exits 0" "$(is "$status" 0)"
check "all rows together: prints nothing on stderr" "$(is "$err" "")"
check "all rows together: the manifest's rows, field for field, in its order" "$(same_rows "$manifest" "$work/all.yaml" "${rows[@]}")"
mkdir "$work/alone"
failed_alone=
for row in "${rows[@]}"; do
  if ! bash "$excerpt" "$manifest" "$work/alone/$row.yaml" "$row" 2>> "$work/alone.stderr"; then
    failed_alone+=" $row"
  fi
done
check "each row alone: every excerpt exits 0 (failed:${failed_alone:- none})" "$(is "$failed_alone" "")"
mismatched=$(python3 -B - "$manifest" "$work/alone" <<'PY'
import sys
from pathlib import Path

import yaml

manifest = yaml.safe_load(Path(sys.argv[1]).read_text(encoding="utf-8"))
for row in manifest["tools"]:
    try:
        excerpt = yaml.safe_load((Path(sys.argv[2]) / f"{row['name']}.yaml").read_text(encoding="utf-8"))
    except (OSError, yaml.YAMLError):
        excerpt = None
    if excerpt != {"tools": [row]}:
        print(row["name"])
PY
) || mismatched="the comparison itself failed"
check "each row alone: the manifest's row, field for field (mismatched: ${mismatched:-none})" "$(is "$mismatched" "")"
run registry --registry "$manifest" quint apalache
check "with --registry: exits 0" "$(is "$status" 0)"
check "with --registry: the manifest's registry and rows, and nothing else" "$(same_rows "$manifest" "$work/registry.yaml" --registry quint apalache)"
check "without --registry: no registry line" "$(is "$(grep -c '^registry:' "$work/alone/quint.yaml" || true)" 0)"

echo "case: bytes: an edit outside the named row's lines keeps the excerpt's bytes"
other=
for row in "${rows[@]}"; do
  if [ "$row" != jj ]; then
    other=$row
    break
  fi
done
run bytes "$manifest" jj
check "the excerpt of jj: exits 0" "$(is "$status" 0)"
# changed <name> <file>: the excerpt of jj from that manifest at $work/<name>.yaml, after a check
# that the edit changed the manifest, so a case whose edit missed its line fails rather than pass.
changed() {
  check "$1: the edit changed the manifest" "$(cmp -s -- "$manifest" "$2" && echo false || echo true)"
  run "$1" "$2" jj
  check "$1: exits 0" "$(is "$status" 0)"
}
awk -v row="$other" '
  $0 == "  - name: " row || $0 == "    name: " row { mark = 1 }
  mark && /^    version:/ { $0 = "    version: 0.0.0-edited"; mark = 0 }
  { print }' "$manifest" > "$work/other-row.manifest"
changed other-row "$work/other-row.manifest"
check "another row's version ($other): the same bytes" "$(same_bytes "$work/bytes.yaml" "$work/other-row.yaml")"
awk '
  { print }
  $0 == "tools:" { print "  # an added comment line" }
  $0 == "  - name: jj" || $0 == "    name: jj" { print "    # an added comment line inside the row" }' "$manifest" > "$work/comments.manifest"
changed comments "$work/comments.manifest"
check "comment lines inside the row and after tools:: the same bytes" "$(same_bytes "$work/bytes.yaml" "$work/comments.yaml")"
awk '
  { print }
  $0 == "  - name: jj" || $0 == "    name: jj" { print "" }' "$manifest" > "$work/blank.manifest"
changed blank "$work/blank.manifest"
check "a blank line inside the row: the same bytes" "$(same_bytes "$work/bytes.yaml" "$work/blank.yaml")"
awk '/^registry:/ { $0 = "registry: example.invalid/edited" } { print }' "$manifest" > "$work/registry-edit.manifest"
changed registry-edit "$work/registry-edit.manifest"
check "the registry line, without --registry: the same bytes" "$(same_bytes "$work/bytes.yaml" "$work/registry-edit.yaml")"
awk '
  $0 == "  - name: jj" || $0 == "    name: jj" { mark = 1 }
  mark && /^    version:/ { $0 = "    version: 0.0.0-edited"; mark = 0 }
  { print }' "$manifest" > "$work/row.manifest"
changed row "$work/row.manifest"
check "the control: the row's own version changes the bytes" "$(is "$(same_bytes "$work/bytes.yaml" "$work/row.yaml")" false)"
awk '
  $0 == "  - name: jj" || $0 == "    name: jj" { mark = 1 }
  mark && /^    version:/ { $0 = $0 " # a comment after the value"; mark = 0 }
  { print }' "$manifest" > "$work/trailing.manifest"
changed trailing "$work/trailing.manifest"
check "a comment after the row's value: copied, so the bytes change" "$(is "$(same_bytes "$work/bytes.yaml" "$work/trailing.yaml")" false)"
check "a comment after the row's value: the excerpt still reads as the row" "$(same_rows "$work/trailing.manifest" "$work/trailing.yaml" jj)"

echo "case: openers: each way a row starts, and rows not named that this copy could not take"
cat > "$work/openers.manifest" <<'YAML'
registry: example.invalid/legion/ci
tools:
  - # The first row opens with a comment.
    name: first
    version: 1.0.0
  -
    name: bare
    version: 2.0.0
    digest: "abc"
  - name: "quoted"
    version: 3.0.0
  - name: commented # a comment after the name
    version: 4.0.0 # a comment after the value
  - name: nested-elsewhere
    list:
      - x
  - name: anchored-elsewhere
    version: &v 5.0.0
  - name: alias-elsewhere
    version: *v
    # a comment line indented as a key
  - name: last
    version: 6.0.0
no_second_source:
  - url: https://example.invalid/x
YAML
run openers "$work/openers.manifest" first bare quoted commented last
check "exits 0" "$(is "$status" 0)"
check "the rows, field for field, each its own" "$(same_rows "$work/openers.manifest" "$work/openers.yaml" first bare quoted commented last)"
run bare "$work/openers.manifest" bare
check "the bare dash's row alone: the row, not merged into the row above it" "$(same_rows "$work/openers.manifest" "$work/bare.yaml" bare)"
run first "$work/openers.manifest" first
check "the row above it alone: the row, without the bare dash's keys" "$(same_rows "$work/openers.manifest" "$work/first.yaml" first)"

# The manifest the row and placement cases insert a line into, after row a's version line.
base() {
  printf '%s\n' 'registry: example.invalid/legion/ci' 'tools:' '  - name: anchored' '    version: &v 0.1.0' \
    '  - name: a' '    version: 1.0.0' "$@" '  - name: b' '    version: 2.0.0'
}
base > "$work/base.manifest"
run base "$work/base.manifest" b
check "the control: the base manifest without an inserted line excerpts b" "$(is "$status/$(cat "$work/base.yaml")" "0/tools:
  - name: b
    version: 2.0.0")"

echo "case: row: what a named row may not hold, refused with its line"
# refused_in_row <label> <offending line> <line>...: the lines inserted into row a, which names the
# offending one; a refused, b excerpted. The refusal's stderr stays in $refused_err, since the run of
# b replaces $err.
refused_in_row() {
  local label=$1 offending=$2 line
  shift 2
  base "$@" > "$work/$label.manifest"
  line=$(line_of "$work/$label.manifest" "$offending")
  run "$label" "$work/$label.manifest" a
  refused_err=$err
  check "$label: exits 1" "$(is "$status" 1)"
  check "$label: names the row and the line ($line)" "$(contains "$err" "ci-tools-excerpt: $work/$label.manifest:$line: the row a holds")"
  run "$label-other" "$work/$label.manifest" b
  check "$label: the next row alone is excerpted" "$(is "$status/$(cat "$work/$label-other.yaml")" "0/tools:
  - name: b
    version: 2.0.0")"
}
refused_in_row nested '      - x' '    list:' '      - x'
check "nested: says it is a nested value" "$(contains "$refused_err" "a nested value")"
refused_in_row anchor '    digest: &d abc' '    digest: &d abc'
check "anchor: says YAML reads it as more than its text" "$(contains "$refused_err" "more than its text")"
refused_in_row alias '    digest: *v' '    digest: *v'
refused_in_row tag '    digest: !!str abc' '    digest: !!str abc'
refused_in_row literal '    notes: |' '    notes: |' '      text'
refused_in_row folded '    notes: >' '    notes: >' '      text'
refused_in_row sequence '    list: [x, y]' '    list: [x, y]'
refused_in_row mapping '    map: {k: v}' '    map: {k: v}'
refused_in_row merge '    <<: *v' '    <<: *v'
check "merge: says it is no key: value" "$(contains "$refused_err" 'no `key: value`')"
refused_in_row text '    just text' '    just text'

echo "case: placement: a line that hides where a row starts, refused whichever row is named"
# refused_anywhere <label> <line>: that line inserted into row a; b, which does not hold it, is
# refused naming its line.
refused_anywhere() {
  local label=$1 line
  base "$2" > "$work/$label.manifest"
  line=$(line_of "$work/$label.manifest" "$2")
  run "$label" "$work/$label.manifest" b
  check "$label: exits 1" "$(is "$status" 1)"
  check "$label: names the line ($line)" "$(contains "$err" "ci-tools-excerpt: $work/$label.manifest:$line: a ")"
}
refused_anywhere one-space ' key: x'
refused_anywhere two-spaces '  key: x'
refused_anywhere three-spaces '   key: x'
refused_anywhere tab $'\tkey: x'
refused_anywhere dash-no-space '  -key: x'
refused_anywhere dash-wide '  -  name: c'
check "dash-wide: says the first key is indented past the dash" "$(contains "$err" "indented past the dash")"

echo "case: manifest: rows, tools: and registry: lines a copy cannot take"
run missing "$work/base.manifest" a nosuch
check "a missing row: exits 1" "$(is "$status" 1)"
check "a missing row: names it" "$(contains "$err" "holds 0 rows named nosuch, and this copy takes exactly one")"
{ base; printf '%s\n' '  - name: a' '    version: 9.9.9'; } > "$work/twice.manifest"
run twice "$work/twice.manifest" a
check "a row named twice: exits 1" "$(is "$status" 1)"
check "a row named twice: names it" "$(contains "$err" "holds 2 rows named a, and this copy takes exactly one")"
run twice-other "$work/twice.manifest" b
check "a row named twice: another row alone is excerpted" "$(is "$status" 0)"
{ base; printf '%s\n' 'tools:' '  - name: c' '    version: 3.0.0'; } > "$work/second-tools.manifest"
run second-tools "$work/second-tools.manifest" b
check "a second tools: key: exits 1" "$(is "$status" 1)"
check "a second tools: key: names its line" "$(contains "$err" "second-tools.manifest:9: a second tools: key")"
printf '%s\n' 'registry: example.invalid/legion/ci' 'tools: []' > "$work/tools-value.manifest"
run tools-value "$work/tools-value.manifest" a
check "tools: with a value: exits 1" "$(is "$status" 1)"
check "tools: with a value: names its line" "$(contains "$err" "tools-value.manifest:2: tools: holds a value on its own line")"
base | grep -v '^registry:' > "$work/no-registry.manifest"
run no-registry --registry "$work/no-registry.manifest" b
check "--registry with no registry line: exits 1" "$(is "$status" 1)"
check "--registry with no registry line: says so" "$(contains "$err" "holds 0 top-level registry: lines, and this copy takes exactly one")"
run no-registry-plain "$work/no-registry.manifest" b
check "the control: without --registry, that manifest is excerpted" "$(is "$status" 0)"
{ printf '%s\n' 'registry: example.invalid/other'; base; } > "$work/two-registries.manifest"
run two-registries --registry "$work/two-registries.manifest" b
check "--registry with two registry lines: exits 1" "$(is "$status" 1)"
check "--registry with two registry lines: says so" "$(contains "$err" "holds 2 top-level registry: lines, and this copy takes exactly one")"

echo "case: usage: arguments the program refuses"
run few "$work/base.manifest"
check "no row: exits 2" "$(is "$status" 2)"
run empty "$work/base.manifest" ''
check "an empty name: exits 2" "$(is "$status" 2)"
run spaced "$work/base.manifest" 'a b'
check "a name with a space: exits 2" "$(is "$status" 2)"
run doubled "$work/base.manifest" a a
check "a name given twice: exits 2" "$(is "$status" 2)"
check "a name given twice: names it" "$(contains "$err" "the row a is named twice")"

summary "ci-tools-excerpt.sh"
