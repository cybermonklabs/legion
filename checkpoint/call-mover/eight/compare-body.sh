FOLDERS="@FOLDERS@"                  # test folders and library packages that the piece changes
TESTED="@TESTED@"                    # test folders whose whole tests run before and after
EXTRA=$(cut -d" " -f1 $TMPDIR/only.txt)  # other folders, of which only the tests in only.txt run: they reach a fixture that the piece changes
CONTROL="@CONTROL@"                  # the test folder in which the control has to be red
BARE="@BARE@"                        # test folders that also run whole without the recorder
A=packages/envoy/internal/dispatch/api; first=$(git rev-parse HEAD); Q="python3 -I $TMPDIR/requests.py"
started() { psql "$DISPATCH_TEST_DATABASE_URL" -qAtc 'select pg_postmaster_start_time()' 2>&1; }
listed() { # <tree> <folder> <pattern>: the tests that the built package itself names
  local f=$TMPDIR/listed-$1-$(echo $2 | tr / -); [ -f $f ] || (cd $TMPDIR/$1/packages/envoy && go test -tags testhooks -list . ./internal/dispatch/api/$2) 2> $f.log | grep '^Test' | sort > $f
  grep -E "${3:-.}" $f; }
vet() { step "vet [testhooks] $1" sh -c "cd packages/envoy && go vet -tags testhooks $(for f in $FOLDERS; do echo ./internal/dispatch/api/$f; done | sort -u | tr '\n' ' ')"; }
beside() { git worktree add -q --detach $TMPDIR/$1 $2 || exit 1; [ $1 = bare ] || cp $TMPDIR/recorder.go $TMPDIR/$1/$A/api_version_testhooks.go || exit 1; }
only_of() { awk -v f=$1 '$1 == f {print $2}' $TMPDIR/only.txt; }
run_folder() { # <tree> <folder> <name> <pattern>: the tests of the folder, their requests in $TMPDIR/out/<name>/requests.jsonl
  local out=$TMPDIR/out/$3 log=$TMPDIR/$(echo $3 | tr / -).log s before only=$4 planned at; before=$(started); at=$(date +%s); rm -rf $out; mkdir -p $out
  (cd $TMPDIR/$1/packages/envoy && TEST_UNDECLARED_OUTPUTS_DIR=$out go test -count=1 -v -tags testhooks -timeout 80m ${only:+-run "$only"} ./internal/dispatch/api/$2) > $log 2>&1; s=$?
  grep -E '^--- (PASS|FAIL|SKIP)' $log | awk '{sub(":","",$2); print $3, $2}' | sort > $out/tests; planned=$(listed $1 $2 "$only" | grep -c .)
  echo "$3: exit $s, ended $(grep -c . $out/tests) of $planned tests, passed $(grep -c ' PASS$' $out/tests), failed $(grep -c ' FAIL$' $out/tests), skipped $(grep -c ' SKIP$' $out/tests), requests $(cat $out/requests.jsonl 2>/dev/null | wc -l), $(( $(date +%s) - at )) s"
  grep ' FAIL$' $out/tests
  [ "$(started)" = "$before" ] || { fail=1; echo "$3: NOT RUN, PostgreSQL restarted"; }
  [ $(grep -c . $out/tests) = $planned ] && { [ $1 = bare ] || [ -s $out/requests.jsonl ]; } || { fail=1; echo "$3: fewer tests than planned, or no request: RED"; grep -vE 'level=|storetest: ' $log | cut -c1-300 | tail -30; }; }
whole() { # <before> <after>: each differing request whole, of the tests that do not only poll, as one packed block of the log
  $Q whole $1 -- $2 | xz -9e > $TMPDIR/whole.xz; echo "whole: $(wc -c < $TMPDIR/whole.xz) bytes"
  [ $(wc -c < $TMPDIR/whole.xz) -lt 1500000 ] || return 0; echo "GENERATED-BEGIN $folder"; base64 -w 4000 $TMPDIR/whole.xz; echo "GENERATED-END $folder"; }
compare() { python3 -I $TMPDIR/compare.py $1 $2 > $TMPDIR/compare.txt 2>&1; local s=$?; cut -c1-360 $TMPDIR/compare.txt | head -n ${3:-400}; return $s; }
pattern() { local names; names=$(paste -sd'|'); [ -z "$names" ] || echo "^($names)\$"; }
echo "PostgreSQL runs since $(started)"

[ ! -s $TMPDIR/earlier.patch ] || put earlier.patch @PARENT_TREE@ "the earlier pieces"
parent=$(git rev-parse HEAD)
[ -z "$FOLDERS" ] || vet "before"
beside was $parent; beside bare $parent
for folder in $TESTED $EXTRA; do
  echo "== $folder before the move"
  only=$(only_of $folder); [ -z "$only" ] || [ $(listed was $folder "$only" | grep -c .) = $(echo "$only" | tr '|' '\n' | grep -c .) ] || { fail=1; echo "a chosen test does not exist: RED"; }
  run_folder was $folder before/$folder "$only"
  names=$(grep ' FAIL$' $TMPDIR/out/before/$folder/tests | cut -d' ' -f1 | pattern)
  case " $BARE " in *" $folder "*) names=.;; esac
  if [ -n "$names" ]; then
    run_folder bare $folder bare/$folder "$names"
    if join $TMPDIR/out/before/$folder/tests $TMPDIR/out/bare/$folder/tests | awk '$2 != $3 {bad = 1; print} END {exit bad}'; then echo "$folder: each of these tests has the same result with the recorder and without it"; else fail=1; echo "$folder: the recorder changes a result: RED"; fi
  fi
done

echo "== the move"
put piece.patch @PIECE_TREE@ "piece @N@"
piece=$(git rev-parse HEAD)
if [ -n "$FOLDERS" ]; then
  git diff --name-only $parent $piece | xargs -n1 dirname | sort | uniq -c
  changed=$(git diff --name-only $parent $piece | grep -c .); [ $changed -lt 30 ] || { fail=1; echo "$changed files: RED"; }
  git worktree add -q --detach $TMPDIR/tool $first && (cd $TMPDIR/tool && git apply $TMPDIR/tool.patch) || { echo "the tool's patch does not apply"; exit 1; }
  step "same-files.sh: the tool writes the folders as they were, and gives the piece" $TMPDIR/tool/tools/routecalls/same-files.sh $parent $piece $FOLDERS
  moved=$(grep -c '^moved ' $TMPDIR/step.log); echo "moved: $moved of @MOVED@"; [ $moved = @MOVED@ ] || fail=1
  git worktree remove --force $TMPDIR/tool
  unformatted=$(gofmt -l $(git diff --name-only $parent $piece | grep '\.go$')); echo "gofmt: [$unformatted]"; [ -z "$unformatted" ] || fail=1
  vet "after"
fi
beside now $piece
for folder in $TESTED $EXTRA; do
  echo "== $folder after the move"
  run_folder now $folder after/$folder "$(only_of $folder)"
  cmp <(listed was $folder) <(listed now $folder) || { fail=1; echo "other tests: RED"; }
  b=$TMPDIR/out/before/$folder; a=$TMPDIR/out/after/$folder
  names=$($Q differ $b $a)
  if [ -z "$names" ]; then compare $b/requests.jsonl $a/requests.jsonl && echo "$folder: the same requests apart from tests that poll, and the same result of each test"; continue; fi
  compare $b/requests.jsonl $a/requests.jsonl
  echo "== $folder before the move again, the tests that differ"
  if echo "$names" | grep -qxF .; then run_folder was $folder again/$folder "$(only_of $folder)"; else run_folder was $folder again/$folder "$(echo "$names" | pattern)"; fi
  grep "^$folder " $TMPDIR/reached.txt > $TMPDIR/reached-here.txt
  if $Q judge $b $a $TMPDIR/out/again/$folder $TMPDIR/reached-here.txt; then echo "$folder: no test differs that the move reaches"; else fail=1; echo "$folder: other requests or results: RED"; fi
  whole $b/requests.jsonl $a/requests.jsonl; whole $b/requests.jsonl $TMPDIR/out/again/$folder/requests.jsonl
done

control() { # <name> <what it has to show>: three tests that call the changed helper, against their requests before the move
  run_folder now $CONTROL $1/$CONTROL "$(echo "$names" | pattern)"
  compare $TMPDIR/picked.jsonl $TMPDIR/out/$1/$CONTROL/requests.jsonl 12
  if [ $? = 1 ] && grep -qE "$2" $TMPDIR/compare.txt; then echo "$1: the comparison is red, as it has to be"; else fail=1; echo "$1: the control does not prove the comparison: RED"; fi
  git -C $TMPDIR/now checkout -q -- $H; }
if [ -n "$CONTROL" ]; then
  H=$A/apitest/comments.go; names=$($Q callers $TMPDIR/now/$A/$CONTROL); echo "controls: " $names
  $Q pick $TMPDIR/out/before/$CONTROL/requests.jsonl $names > $TMPDIR/picked.jsonl
  sed -i '/^func CreateThreadComment(/,/^}/s/^	t\.Helper()$/	t.Helper()\n	if text, ok := input["body"].(string); ok { input["body"] = text + " " }/' $TMPDIR/now/$H
  control another-body '^  [1-9][0-9]* before, 0 after: POST'
  sed -i '/^func CreateThreadComment(/,/^}/s/^	if response.Code != http.StatusCreated {$/	if login == "" { SessionRequest(t, handler, http.MethodPost, "\/api\/v1\/issues\/"+issueKey+"\/comments", input) } else { DispatchRequest(t, handler, http.MethodPost, "\/api\/v1\/issues\/"+issueKey+"\/comments", input, login) }\n&/' $TMPDIR/now/$H
  control a-write-sent-twice '^  [1-9][0-9]* before, [1-9][0-9]* after: POST'
  # the server of the last tree answers one refusal with another code: the test that meets it has to differ
  picked=$($Q refused $TMPDIR/out/before/$CONTROL/requests.jsonl $TMPDIR/now/packages/envoy/internal/dispatch); names=${picked%% *}; code=${picked#* }; echo "control: $names is refused with $code"
  $Q pick $TMPDIR/out/before/$CONTROL/requests.jsonl $names > $TMPDIR/picked.jsonl
  (cd $TMPDIR/now && git grep -l "\"$code\"" -- packages/envoy/internal/dispatch | grep '\.go$' | grep -v '_test\.go$' | xargs sed -i "s/\"$code\"/\"${code}_X\"/g"; git diff --stat | tail -1)
  control another-refusal-code " before, 0 after: [A-Z]+ refused [0-9]+ $code: "
  git -C $TMPDIR/now checkout -q -- .; cp $TMPDIR/recorder.go $TMPDIR/now/$A/api_version_testhooks.go
fi
for tree in was bare now; do git worktree remove --force $TMPDIR/$tree; done
[ -z "$(git status --porcelain)" ] || { fail=1; echo "the tree changed: RED"; git status --short | head; }
echo "END, fail=$fail"
exit $fail
