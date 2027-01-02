FOLDERS="@FOLDERS@"   # folders that the piece changes
TESTED="@TESTED@"     # test folders whose tests run
A=packages/envoy/internal/dispatch/api; first=$(git rev-parse HEAD)
started() { psql "$DISPATCH_TEST_DATABASE_URL" -qAtc 'select pg_postmaster_start_time()' 2>&1; }
results() { grep -E '^--- (PASS|FAIL|SKIP)' $1 | awk '{sub(":","",$2); print $3, $2}' | sort; }
echo "PostgreSQL runs since $(started)"
git worktree add -q --detach $TMPDIR/tool $first && (cd $TMPDIR/tool && git apply $TMPDIR/tool.patch) || { echo "the tool's patch does not apply: RED"; exit 1; }
[ ! -s $TMPDIR/earlier.patch ] || put earlier.patch @PARENT_TREE@ "piece 1"
parent=$(git rev-parse HEAD); put piece.patch @PIECE_TREE@ "piece @N@"; piece=$(git rev-parse HEAD)
git diff --name-only $parent $piece | xargs -n1 dirname | sort | uniq -c
changed=$(git diff --name-only $parent $piece | grep -c .); [ $changed = @FILES@ ] || { fail=1; echo "$changed files, not @FILES@: RED"; }
other=$(git diff --name-only $parent $piece | grep -v '\.go$'); [ -z "$other" ] || { fail=1; echo "files that are no Go: $other: RED"; }
unformatted=$(gofmt -l $(git diff --name-only $parent $piece)); echo "gofmt: [$unformatted]"; [ -z "$unformatted" ] || fail=1
step "same-files.sh: the tool writes the folders of the commit before, and gives the piece" $TMPDIR/tool/tools/routecalls/same-files.sh $parent $piece $FOLDERS
moved=$(grep -c '^moved ' $TMPDIR/step.log); echo "moved: $moved of @MOVED@"; [ $moved = @MOVED@ ] || { fail=1; echo "RED"; }
step "the piece holds nothing more for the tool" $TMPDIR/tool/tools/routecalls/same-files.sh $piece $piece $FOLDERS
echo "moved on the piece itself: $(grep -c '^moved ' $TMPDIR/step.log)"; ! grep -q '^moved ' $TMPDIR/step.log || { fail=1; echo "RED"; }
git worktree remove --force $TMPDIR/tool
step "vet [testhooks]" sh -c "cd packages/envoy && go vet -tags testhooks $(for f in $FOLDERS; do echo ./internal/dispatch/api/$f; done | sort -u | tr '\n' ' ')"
git worktree add -q --detach $TMPDIR/was $parent
for folder in $TESTED; do
  name=$(echo $folder | tr / -); log=$TMPDIR/$name.log; at=$(date +%s); before=$(started)
  planned=$(cd packages/envoy && go test -tags testhooks -list . ./internal/dispatch/api/$folder 2>> $TMPDIR/list.log | grep -c '^Test')
  (cd packages/envoy && go test -count=1 -v -tags testhooks -timeout 80m ./internal/dispatch/api/$folder) > $log 2>&1; s=$?
  results $log > $TMPDIR/$name.tests
  echo "$folder: exit $s, ended $(grep -c . $TMPDIR/$name.tests) of $planned tests, passed $(grep -c ' PASS$' $TMPDIR/$name.tests), failed $(grep -c ' FAIL$' $TMPDIR/$name.tests), skipped $(grep -c ' SKIP$' $TMPDIR/$name.tests), $(( $(date +%s) - at )) s"
  [ "$(started)" = "$before" ] || { fail=1; echo "$folder: PostgreSQL restarted: RED"; }
  [ $planned -gt 0 ] && [ $(grep -c . $TMPDIR/$name.tests) = $planned ] || { fail=1; echo "$folder: not every test ended: RED"; grep -vE 'level=|storetest: ' $log | cut -c1-300 | tail -40; }
  names=$(grep ' FAIL$' $TMPDIR/$name.tests | cut -d' ' -f1); [ -n "$names" ] || continue
  for tree in now was now was; do  # each failed test twice more on the piece and twice on the commit before
    dir=.; [ $tree = now ] || dir=$TMPDIR/was
    (cd $dir/packages/envoy && go test -count=1 -v -tags testhooks -timeout 40m -run "^($(echo "$names" | paste -sd'|'))\$" ./internal/dispatch/api/$folder) > $TMPDIR/again.log 2>&1
    results $TMPDIR/again.log | sed "s/^/$tree /" >> $TMPDIR/$name.again
    [ $tree = now ] && cp $TMPDIR/again.log $TMPDIR/$name.failed.log; done
  for t in $names; do
    now=$(grep "^now $t " $TMPDIR/$name.again | cut -d' ' -f3 | paste -sd' '); was=$(grep "^was $t " $TMPDIR/$name.again | cut -d' ' -f3 | paste -sd' ')
    echo "failed: $t; again on the piece: $now; on the commit before: $was"
    case "$was" in *FAIL*) ;; *) case "$now" in "PASS PASS") echo "  it passes alone on both commits";; esac; fail=1; echo "  it does not fail on the commit before: RED"
      awk -v t="$t" '$0 ~ "^=== (RUN|CONT|NAME) +"t"($|/)" {p=1; next} /^=== / {p=0} p' $log | grep -vE 'level=|storetest: ' | cut -c1-400 | head -40;; esac; done
done
git worktree remove --force $TMPDIR/was
[ -z "$(git status --porcelain)" ] || { fail=1; echo "the tree changed: RED"; git status --short | head; }
echo "END, fail=$fail"
exit $fail
