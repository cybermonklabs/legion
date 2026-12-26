#!/usr/bin/env bash
# What bazel/go/vet_tag_matrix.py decides, and what it refuses.
#
# Each case names the change to the scanner that makes it fail, and the suite runs itself again
# against each of those changes (LEGION_VET_TAG_MATRIX points at a copy): a case that passes
# under its own mutation is reported as a case that checks nothing, and the suite fails. So a
# green suite here is a suite that caught every reversion below.
#
# | Case | The change to the scanner that must fail it |
# | --- | --- |
# | sets | the cover adds no set past the first |
# | architecture | an architecture feature tag reads as off |
# | release | `go1.0` reads as on |
# | future | a release above the pin reads as on |
# | words | the refusal runs from the evaluation, not the words of the constraint |
# | header | the header read stops inside a `/* ... */` block |
# | plain | a tag no package declares is refused instead of read as off |
# | token-able | `//go:buildable` is read as a directive |
# | token-nospace | `//go:build<expression>`, with no space, is read as a directive |
# | token-space | `// go:build`, with a space after the slashes, is read as a directive |
# | token-block | a directive-looking line inside a `/* ... */` block is read as a directive |
# | token-decoy | a line that only looks like the directive hides the real one below it |
# | separators | the source is split on more than a line feed (`str.splitlines`) |
# | carriage | the source is read in Python's text mode, which turns a lone `\r` into a `\n` |
# | malformed | a non-UTF-8 byte is replaced (errors='replace') instead of refusing the file |
# | valid-plain | the header of an ordinary file is not read |
# | valid-mark | the byte-order mark is left in front of the directive |
# | valid-runes | a legal multi-byte rune makes the reading refuse the file |
set -euo pipefail
script_dir=$(cd "$(dirname "$0")" && pwd)
scanner=${LEGION_VET_TAG_MATRIX:-$script_dir/vet_tag_matrix.py}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
status=0
failed=""

want() { # <case>: whether this run checks it. A mutation pass runs its own case alone, so the
         # suite costs one case per mutation rather than all of them.
  [ -z "${LEGION_VET_TAG_MATRIX_CASE:-}" ] || [ "${LEGION_VET_TAG_MATRIX_CASE}" = "$1" ]
}

check() { # <case> <expected> <actual>
  want "$1" || return 0
  if [ "$2" = "$3" ]; then
    echo "ok: $1"
  else
    echo "FAIL: $1" >&2
    echo "  expected: $2" >&2
    echo "  actual:   $3" >&2
    failed="$failed $1"
    status=1
  fi
}

matrix() { # <module dir> <declared tags, comma separated> -> the sets, one per line
  local dir=$1 tags=$2 files="" tagged="" out
  for file in "$dir"/*.go; do files="$files\"$file\","; done
  files=${files%,}
  local IFS=,
  for tag in $tags; do [ -z "$tag" ] || tagged="$tagged\"$tag\","; done
  unset IFS
  tagged=${tagged%,}
  printf '{"%s":{"tags":[%s],"files":[%s],"platforms":[["linux","amd64"],["linux","arm64"],["darwin","arm64"]],"release":27}}' \
    "$dir" "$tagged" "$files" > "$dir/request.json"
  if ! out=$(python3 "$scanner" "$dir/request.json" 2>"$dir/stderr"); then
    local last
    last=$(tail -n 1 "$dir/stderr")
    case "$last" in
      *"does not model"*) echo "REFUSED: names an undecidable built-in" ;;
      *) echo "REFUSED: $last" ;;
    esac
    return 0
  fi
  # the sets of the one module, one per line, an empty set printed as (none)
  printf '%s\n' "$out" | sed 's/^{[^[]*\[//; s/\]}$//; s/", *"/\n/g; s/"//g' |
    sed 's/^$/(none)/'
}

# sets: a file that needs a tag off, and one that needs it on while another is off, each want a
# set of their own.
one=$work/one
mkdir -p "$one"
printf '//go:build reviewtag\n\npackage x\n' > "$one/enabled.go"
printf '//go:build !smoke\n\npackage x\n' > "$one/alpha.go"
printf '//go:build smoke && !testhooks\n\npackage x\n' > "$one/beta.go"
check sets \
  "reviewtag,smoke,testhooks
reviewtag,testhooks
reviewtag,smoke" \
  "$(matrix "$one" reviewtag,smoke,testhooks)"

# architecture: Go's own feature tag is on at its default, so the Linux build of the file is real
# and wants the set that turns testhooks off.
two=$work/two
mkdir -p "$two"
printf '//go:build reviewtag\n\npackage x\n' > "$two/enabled.go"
printf '//go:build (amd64.v1 && smoke && !testhooks) || darwin\n\npackage x\n' > "$two/beta.go"
check architecture \
  "reviewtag,smoke,testhooks
reviewtag,smoke" \
  "$(matrix "$two" reviewtag,smoke,testhooks)"

# release: go1.0 is no release of the go command, so the file is built only with smoke off and
# asks for that set. Were go1.0 read as on, the first set would build it and it would ask for
# none.
three=$work/three
mkdir -p "$three"
printf '//go:build go1.0 || !smoke\n\npackage x\n' > "$three/old.go"
check release \
  "smoke
(none)" \
  "$(matrix "$three" smoke)"

# future: a release above the pin is off, so this file too asks for the set with smoke off, and
# the pinned release is on, so its file asks for none.
seven=$work/seven
mkdir -p "$seven"
printf '//go:build go1.99 || !smoke\n\npackage x\n' > "$seven/new.go"
printf '//go:build go1.27 && smoke\n\npackage x\n' > "$seven/pinned.go"
check future \
  "smoke
(none)" \
  "$(matrix "$seven" smoke)"

# words: the first term settles every platform the vets check, so no evaluation reaches the
# second; only a refusal read off the words of the constraint catches it.
four=$work/four
mkdir -p "$four"
printf '//go:build (amd64 || arm64) || goexperiment.regabiargs\n\npackage x\n' > "$four/short.go"
check words \
  "REFUSED: names an undecidable built-in" \
  "$(matrix "$four" smoke)"

# header: the directive sits after a licence block, where go/build still reads it.
six=$work/six
mkdir -p "$six"
printf '/*\nCopyright 2026 Theorem.\n\nLicensed under the Apache Licence, Version 2.0.\n*/\n\n//go:build (amd64 || arm64) || goexperiment.regabiargs\n\npackage x\n' > "$six/licensed.go"
check header \
  "REFUSED: names an undecidable built-in" \
  "$(matrix "$six" smoke)"

# plain: a name no package declares is a tag the vet does not pass, so the file asks for no set,
# and `go_build_tags.py --covers` is what names it. It is no refusal.
five=$work/five
mkdir -p "$five"
printf '//go:build undeclaredtag\n\npackage x\n' > "$five/hidden.go"
check plain \
  "(none)" \
  "$(matrix "$five" "")"

# The directive is the comment whose text is exactly `go:build` followed by a space or the end of
# the line. Each file below carries the same undecidable name, so the reading either refuses it or
# does not, and the cases say which is right.
payload='(amd64 || arm64) || goexperiment.regabiargs'

token() { # <case> <file text> <expected>
  want "$1" || return 0
  local dir=$work/$1
  mkdir -p "$dir"
  printf '%b' "$2" > "$dir/file.go"
  check "$1" "$3" "$(matrix "$dir" smoke)"
}

# token-able: a look-alike must not become the directive. Read as one, its text would be the
# expression `able`, a name no package declares, so the file would build nowhere and ask for no
# set; read as the comment it is, the real directive below it asks for the set with smoke off.
token token-able "//go:buildable\n//go:build !smoke\n\npackage x\n" "smoke
(none)"
token token-nospace "//go:build$payload\n\npackage x\n" "smoke"
token token-space "// go:build $payload\n\npackage x\n" "smoke"
token token-block "/*\n//go:build $payload\n*/\n\npackage x\n" "smoke"
token token-decoy "//go:buildable goexperiment.regabiargs\n//go:build $payload\n\npackage x\n" \
  "REFUSED: names an undecidable built-in"

# separators: a comment holding the characters Python ends a line at and Go does not — U+2028,
# U+2029, U+0085, a form feed and a vertical tab — is one comment line to the go command, so the
# directive below it is still in the header.
# carriage: a bare carriage return inside a comment, a `\r\n` ending and a lone `\r` at the end of
# the comment. The go command keeps a lone carriage return inside its line, so the directive below
# the comment is still in the header; a text-mode read would turn each into a line feed and end
# the header at the half that is no comment.
printf '// a comment with a bare \r carriage return and a \r at its end\r\n//go:build (amd64 || arm64) || goexperiment.regabiargs\r\n\r\npackage x\r\n' > "$work/carriage.go"
mkdir -p "$work/carriage" && mv "$work/carriage.go" "$work/carriage/file.go"
check carriage \
  "REFUSED: names an undecidable built-in" \
  "$(matrix "$work/carriage" smoke)"

token separators \
  "// a comment \u2028 with \u2029 the \u0085 separators \f and \v inside it\n//go:build $payload\n\npackage x\n" \
  "REFUSED: names an undecidable built-in"

# malformed: a non-UTF-8 byte before the directive. The go command refuses such a file, so the
# reading does too, naming the path; a replacing decode would read on and could change the header.
if want malformed; then
mkdir -p "$work/malformed"
printf '// a comment with \377 a bad byte\n//go:build !smoke\n\npackage x\n' > "$work/malformed/file.go"
out=$(matrix "$work/malformed" smoke)
case "$out" in
  REFUSED:*file.go\ is\ no\ UTF-8*) echo "ok: malformed" ;;
  *) echo "FAIL: malformed" >&2; echo "  actual: $out" >&2; failed="$failed malformed"; status=1 ;;
esac
fi

# valid-plain: an ordinary UTF-8 file still reads its directive.
mkdir -p "$work/valid-plain"
printf '//go:build !smoke\n\npackage x\n' > "$work/valid-plain/file.go"
check valid-plain "smoke
(none)" "$(matrix "$work/valid-plain" smoke)"

# valid-mark: a file that opens with a byte-order mark still reads its directive, as go/build
# drops the mark before the header.
mkdir -p "$work/valid-mark"
printf '\357\273\277//go:build !smoke\n\npackage x\n' > "$work/valid-mark/file.go"
check valid-mark "smoke
(none)" "$(matrix "$work/valid-mark" smoke)"

# valid-runes: legal multi-byte runes in a comment are no reason to refuse a file.
mkdir -p "$work/valid-runes"
printf '// h\303\251llo w\303\266rld \342\234\223\n//go:build !smoke\n\npackage x\n' > "$work/valid-runes/file.go"
check valid-runes "smoke
(none)" "$(matrix "$work/valid-runes" smoke)"

[ -z "${LEGION_VET_TAG_MATRIX:-}" ] || { echo "cases that failed:$failed"; exit "$status"; }
[ "$status" -eq 0 ] || exit "$status"

# Each case against the change that must fail it. The suite runs again over a copy of the scanner
# with that change applied, and requires the case to be among the failures.
# Each case against the change that must fail it. One run writes every mutant, and the suite runs
# again over each of them with that case alone (LEGION_VET_TAG_MATRIX, LEGION_VET_TAG_MATRIX_CASE),
# so a case that survives the change it checks is a case that checks nothing.
python3 - "$script_dir/vet_tag_matrix.py" "$work" <<'PY'
import sys
from pathlib import Path
source, work = sys.argv[1:3]
text = Path(source).read_text()
MUTATIONS = {
    'sets': 'text.replace("                    sets.append(first - off)", "                    pass  # no set past the first")',
    'architecture': 'text.replace("\\"amd64\\": {\\"v1\\": True,", "\\"amd64\\": {\\"v1\\": False,")',
    'release': 'text.replace("return 1 <= int(rest) <= release", "return int(rest) <= release")',
    'words': 'text.replace("        refuse_undecidable(tree, first)\\n", "")',
    'future': 'text.replace("return 1 <= int(rest) <= release", "return 1 <= int(rest)")',
    'header': 'text.replace("in_block, rest = True, rest[2:].strip()", "rest = \\"\\"")',
    'token-able': 'text.replace("    if rest and rest[0] not in (\\" \\", \\"\\\\t\\"):\\n        return None\\n", "")',
    'token-nospace': 'text.replace("    if rest and rest[0] not in (\\" \\", \\"\\\\t\\"):\\n        return None\\n", "")',
    'token-decoy': 'text.replace("    if rest and rest[0] not in (\\" \\", \\"\\\\t\\"):\\n        return None\\n", "")',
    'token-space': 'text.replace("    if not line.startswith(_DIRECTIVE):\\n        return None\\n    rest = line[len(_DIRECTIVE):]", "    line = \\"//\\" + line[2:].strip() if line.startswith(\\"//\\") else line\\n    if not line.startswith(_DIRECTIVE):\\n        return None\\n    rest = line[len(_DIRECTIVE):]")',
    'token-block': 'text.replace("        if not in_block:\\n            if line.startswith(\\"//\\"):\\n                out.append(line)", "        if True:\\n            if line.startswith(\\"//\\"):\\n                out.append(line)")',
    'separators': 'text.replace("    return [line[:-1] if line.endswith(\\"\\\\r\\") else line for line in text.split(\\"\\\\n\\")]", "    return text.splitlines()")',
    'carriage': 'text.replace("        text = path.read_bytes().decode(\\"utf-8\\")", "        text = path.read_text()")',
    'valid-plain': 'text.replace("    for line in header_lines(source(path)):", "    for line in []:")',
    'valid-mark': 'text.replace("    return text[1:] if text.startswith(\\"\\\\ufeff\\") else text", "    return text")',
    'valid-runes': 'text.replace("        text = path.read_bytes().decode(\\"utf-8\\")", "        text = path.read_bytes().decode(\\"ascii\\")")',
    'malformed': 'text.replace("        text = path.read_bytes().decode(\\"utf-8\\")", "        text = path.read_bytes().decode(\\"utf-8\\", errors=\\"replace\\")")',
    'plain': 'text.replace("    if \\".\\" not in name:\\n        return True", "    if \\".\\" not in name:\\n        return name in tags")',
}
for case, edit in MUTATIONS.items():
    changed = eval(edit, {"text": text})
    if changed == text:
        raise SystemExit("the mutation of case " + case + " changed nothing")
    Path(work + "/mutant-" + case + ".py").write_text(changed)
Path(work + "/mutants.txt").write_text("\n".join(MUTATIONS) + "\n")
PY

while read -r case; do
  out=$(LEGION_VET_TAG_MATRIX="$work/mutant-$case.py" LEGION_VET_TAG_MATRIX_CASE="$case" \
    bash "$script_dir/$(basename "$0")" 2>&1) || true
  if printf '%s' "$out" | grep -q "^cases that failed:.* $case\\b"; then
    echo "ok: case $case fails when the scanner is reverted"
  else
    echo "FAIL: case $case passes a scanner without the behaviour it checks" >&2
    printf '%s\n' "$out" | sed 's/^/    /' >&2
    status=1
  fi
done < "$work/mutants.txt"

exit "$status"
