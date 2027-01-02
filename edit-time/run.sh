#!/usr/bin/env bash
# run.sh <dir>: the timed edits beside a page that types a letter each 150 ms, then the tests that every text is stored and that the next edit loads only newer rows.
set -uo pipefail
mkdir -p /work/out; here=$1
python3 -I "$here/typing.py" "$PWD" || exit 7
bash packages/envoy/scripts/edit-time.sh 8481C table,blocks 3 change; typing=$?
cat /work/out/typed.txt
git checkout -q -- packages/envoy/internal/dispatch/api/tests/documents
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 20m -run '^(TestAnEditTakesOnlyTheRowsWrittenSinceItsLoad|TestAKeptDocumentTakesOnlyTheRowsOfAnotherServer|TestAPageAndAnAgentEditAKeptDocument|TestACommentAndTwoEditsOfAKeptDocumentAreAllStored)$' ./internal/dispatch/api/tests/documents >/work/out/stored-api.log 2>&1; api=$?
go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 20m -run '^TestAnEditBesideATypingPageKeepsItsCopyAndReadsOnlyTheTypedBlock$' ./internal/dispatch/docs >/work/out/stored-docs.log 2>&1; docs=$?
grep -hE '^\s*--- |^(ok|FAIL|panic)|^#|no tests to run' /work/out/stored-*.log | cut -c1-200
echo "PARTS typing=$typing stored-api=$api stored-docs=$docs"
[[ $typing == 0 && $api == 0 && $docs == 0 ]]
