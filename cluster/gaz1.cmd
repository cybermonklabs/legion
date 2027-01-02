s=0
git diff --name-only --diff-filter=d 1312523ae3 -- '*.go' > /work/out/changed.txt 2>/dev/null || git ls-tree -r --name-only HEAD packages/daemon | grep '\.go$' > /work/out/changed.txt
wc -l < /work/out/changed.txt
$BZ run --noshow_progress //:gazelle > /work/out/gazelle.log 2>&1 || { s=1; tail -15 /work/out/gazelle.log; }
git status --short | head -30
git diff > /work/out/gazelle.patch
for d in internal/daemon internal/api; do :; done
(cd packages/daemon && go test ./internal/daemon -run 'State|Fixture' -update -count=1 -timeout 15m > /work/out/fix-daemon.log 2>&1; echo "fixtures daemon $?"; go test ./internal/api -update -count=1 -timeout 15m > /work/out/fix-api.log 2>&1; echo "fixtures api $?")
grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test.go:[0-9]+: ' /work/out/fix-daemon.log /work/out/fix-api.log | cut -c1-260 | head -30
git add -A >/dev/null 2>&1; git diff --cached --stat | tail -20; git diff --cached > /work/out/all.patch; git reset -q
go run ./tools/uncomment -check $(cat /work/out/changed.txt) > /work/out/uncomment.log 2>&1; echo "uncomment $?"; head -40 /work/out/uncomment.log | cut -c1-200
exit $s
