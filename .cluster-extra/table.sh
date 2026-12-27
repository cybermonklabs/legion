# Runs in packages/envoy of a disposable checkout. One line for each control: its test, and where that failed.
server=internal/roleservice/server; rm -f $server/plain_cases_test.go
sha256sum $server/*_test.go
go test -count=1 ./$server/ 2>&1 | tail -3
while read -r name test; do
  (cd $EXTRA/$name && find . -type f) > /tmp/files
  while read -r f; do cp $f /tmp/$(basename $f).was; cp $EXTRA/$name/$f $f; done < /tmp/files
  go test -count=1 -timeout 25s -run "^$test\$" ./$server/ > /tmp/$name.out 2>&1; status=$?
  while read -r f; do cp /tmp/$(basename $f).was $f; done < /tmp/files
  line=$(grep -v 'rig_test.go' /tmp/$name.out | grep -m1 -oE '[a-z_]+_test\.go:[0-9]+')
  subtests=$(awk '/^    --- FAIL/ {sub("^[^/]*/", "", $3); print $3}' /tmp/$name.out | tr '\n' ' ')
  messages=$(grep -m1 -A3 'Messages:' /tmp/$name.out | head -1 | sed 's/^ *//' | tr '\t' ' ')
  echo "CONTROL $name | $test | exit $status | $line | $subtests| $messages"
  grep -m2 -E 'cannot use|undefined|declared and not used|imported and not used' /tmp/$name.out
done < $EXTRA/tests
echo "== after them"; go test -count=1 ./$server/ 2>&1 | tail -3
echo "== race"; go vet ./$server/ ./cmd/role-service/ && echo "vet clean"; go test -race -count=1 ./$server/ ./cmd/role-service/ 2>&1 | tail -4
