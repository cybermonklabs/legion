cd packages/envoy
echo "@@@ vet"; for tags in "" testhooks; do go vet -tags "$tags" ./internal/dispatch/docs/ ./internal/dispatch/docs/editcompare ./internal/dispatch/... 2>&1 | grep -v '^#' | sort -u | head -60; done
echo "@@@ callers"; go test -count=1 -tags testhooks ./internal/dispatch/docs -run '^TestAnEdit(IsAnsweredByTheEditorsCode|WithoutAnAnswerChangesNothing)$' -v 2>&1 | cut -c1-900 | tail -90
echo "@@@ docs"; go test -count=1 -tags testhooks ./internal/dispatch/docs > /tmp/docs.txt 2>&1; grep -a '^--- FAIL\|^    --- FAIL\|^ok\|^FAIL\|^panic' /tmp/docs.txt | head -60; grep -a -A6 -- '--- FAIL' /tmp/docs.txt | cut -c1-700 | head -150
