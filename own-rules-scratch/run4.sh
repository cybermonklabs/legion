#!/usr/bin/env bash
# Records the texts of the tests, then runs every test on the recorded file, and then the red runs.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p /work/res
export GOFLAGS=-buildvcs=false
cd packages/envoy
pkg=internal/dispatch/pmdoc
go vet -tags testhooks ./$pkg/... 2>&1 | grep -v downloading | head -60 > /work/res/vet.txt
go vet ./$pkg/ 2>&1 | grep -v downloading | head -60 > /work/res/vet-plain.txt
run() { # <name> <flags>...
  local name=$1; shift
  go test -vet=off -count=1 -timeout 45m -json "$@" ./$pkg > /work/res/$name.json 2> /work/res/$name.err
  echo "$name exit $?"
}
if [ -f "$here/capture.go" ]; then
  cp $pkg/recorded_blocks_test.go /work/res/final.go.txt
  cp "$here/capture.go" $pkg/recorded_blocks_test.go
  CAPTURE=/work/res/capture.jsonl run capture -tags testhooks
  CAPTURE=/work/res/capture.jsonl run capture-plain
  cp /work/res/final.go.txt $pkg/recorded_blocks_test.go
  bun -e '
const {readFileSync, writeFileSync} = require("fs"), path = "internal/dispatch/pmdoc/recordedblocks/testdata/recorded.json";
const texts = new Set(JSON.parse(readFileSync(path, "utf8")).map((text) => text.markdown));
for (const line of readFileSync("/work/res/capture.jsonl", "utf8").split("\n")) if (line) texts.add(JSON.parse(line).markdown);
writeFileSync(path, JSON.stringify([...texts].map((markdown) => ({markdown}))));' || exit 9
fi
[ -f "$here/texts.json" ] && cp "$here/texts.json" $pkg/recordedblocks/testdata/recorded.json
go test -vet=off -tags testhooks -count=1 -run '^TestTheRecordedBlocksAreTheReadersBlocks$' ./$pkg -update-recorded
echo "update exit $?"
cp $pkg/recordedblocks/testdata/recorded.json /work/res/recorded.json
ls -la /work/res/recorded.json
run hooks -tags testhooks
run plain
bash "$here/broken.sh" > /work/res/broken.txt 2>&1
cat /work/res/broken.txt
gzip -f /work/res/*.json /work/res/*.jsonl
ls -la /work/res
