#!/bin/bash
cd packages/envoy
t() {
  if git diff --quiet -- . ; then echo "== $1: THE CODE WAS NOT CHANGED"; return; fi
  go test -tags testhooks -timeout 300s ./$2 -run "$3" > /tmp/c.out 2>&1
  echo "== $1: exit $?"; grep -E '^\s*--- FAIL|^FAIL|^[a-z].*\.go:[0-9]+:|_test.go:[0-9]+: ' /tmp/c.out | grep -v storetest | cut -c1-300 | head -12
  git checkout -q -- .
}
m() { perl -0pi -e "$1" "$2"; }
m 's/failed != nil \{\n\t\t\treturn nil, fmt\.Errorf\("eval: place/failed != nil \&\& ctx == nil {\n\t\t\treturn nil, fmt.Errorf("eval: place/' going/eval/grade.go; t 'a grade without an answer is a grade' going/eval 'TestASuggestionStandsOnTheBlock'
