#!/usr/bin/env bash
# Breaks one rule of each rule package, one after another, and runs tests that take recorded or drawn blocks.
set -uo pipefail
mkdir -p /work/res
export GOFLAGS=-buildvcs=false
cd internal/dispatch/pmdoc
broken() { # <package of the plan> <file> <old> <new> <tests>
  cp "$2" "$TMPDIR/kept.go"
  FILE=$2 OLD=$3 NEW=$4 bun -e '
const {FILE, OLD, NEW} = process.env, {readFileSync, writeFileSync} = require("fs"), parts = readFileSync(FILE, "utf8").split(OLD);
if (parts.length !== 2) throw new Error(`${FILE} holds it ${parts.length - 1} times`);
writeFileSync(FILE, parts.join(NEW))' || exit 9
  echo "== $1: $2: \`$3\` becomes \`$4\`"
  go test -vet=off -tags testhooks -count=1 -run "$5" . 2>&1 | grep -E '^(--- FAIL|ok|FAIL)|build failed|^\./' | sort -u | head -12
  cp "$TMPDIR/kept.go" "$2"
}
echo "== nothing broken"
go test -vet=off -tags testhooks -count=1 -run '^(TestMultiblockRange|TestAnUpload(Gives|Keeps)|TestCheckBlockPointers|TestASnippetCut)' . 2>&1 | tail -3
broken docplaces multiblock.go 'if r.To <= from || r.From >= to {' 'if r.To < from || r.From > to {' '^TestMultiblockRange'
broken blockmatch carry_block_ids.go 'return attrsEqualButBlockID(withoutHeadingID(next.Attrs), withoutHeadingID(live.Attrs))' 'return true' '^TestAnUpload(Gives|Keeps)'
broken typedblocks pointers.go 'if !pointer.Admits(target) {' 'if false {' '^TestCheckBlockPointers'
broken excerpt fragment.go 'removals := cutLeftovers(runs, remaining)' 'removals := cutLeftovers(nil, nil)' '^TestASnippetCut'
if [ -f recordedblocks/testdata/recorded.json ]; then
  echo "== one attribute changed in recorded.json"
  cp recordedblocks/testdata/recorded.json "$TMPDIR/kept.json"
  bun -e '
const {readFileSync, writeFileSync} = require("fs"), path = "recordedblocks/testdata/recorded.json", file = readFileSync(path, "utf8");
if (!file.includes(`"kind":"note"`)) throw new Error("no kind");
writeFileSync(path, file.replace(`"kind":"note"`, `"kind":"tip"`))' || exit 9
  go test -vet=off -tags testhooks -count=1 -run '^TestTheRecordedBlocksAreTheReadersBlocks$' . 2>&1 | cut -c1-600 | head -12
  cp "$TMPDIR/kept.json" recordedblocks/testdata/recorded.json
  echo "== no blocks recorded"
  echo '[]' > recordedblocks/testdata/recorded.json
  go test -vet=off -tags testhooks -count=1 -run '^TestMultiblockRangeIsTheTextblocksTheEditorReads$' . 2>&1 | cut -c1-600 | head -8
  cp "$TMPDIR/kept.json" recordedblocks/testdata/recorded.json
fi
