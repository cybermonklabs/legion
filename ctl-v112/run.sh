set -u
base=$1; shift
for m in "$@"; do
  git checkout -q -- packages
  kind=${m%%.*}
  if [ "$kind" != "$m" ] || [ "$m" = anchor ]; then :; fi
  case $m in none-*) kind=${m#none-};; *) git apply ctl-v112/$m.patch || { echo "CTL $m did not apply"; continue; };; esac
  if [ "$kind" = anchor ]; then
    re='^TestTheReferencesReadsAnswerAsTheMergeBaseWithoutTheRowsTheReaderMayNotRead$'
    go -C packages/envoy test ./internal/dispatch/api -run '^TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead$' -count=1 -timeout 20m -v > /tmp/part1.log 2>&1
    echo "CTL $m part 1 exit=$?"
    grep -hE '\.go:[0-9]+:' /tmp/part1.log | grep -vE 'storetest|changes normalized' | sed -E 's/^ */CTLSUB /' | cut -c1-260 | sort | uniq -c | sort -rn | head -4
  else
    re="^TestUnversionedParentsAreTheMergeBasesWithoutTheRowsTheReaderMayNotRead\$/^$kind\$"
  fi
  (cd packages/envoy && BASELINE_SHA=$base go test -tags basebuild -count=1 -timeout 30m -run "$re" -v ./cmd/dispatch) > /tmp/ctl.log 2>&1
  echo "CTL $m base=${base:0:10} exit=$? $(grep -hE '^ *--- (PASS|FAIL)' /tmp/ctl.log | sed -E 's/^ *//' | cut -c1-90 | tr '\n' ' ')"
  grep -hE '\.go:[0-9]+:' /tmp/ctl.log | grep -vE 'storetest|sent the parent|the subject stands on|at the head on the seed, as|lists Y|answer at the head|is this working copy|serves |the older build' | sed -E 's/^ */CTLSUB /' | cut -c1-330 | sed -E 's/as (alice|bob).*(gives|answers|:)/as \1 … \2/' | sort | uniq -c | sort -rn | head -6
done
git checkout -q -- packages
