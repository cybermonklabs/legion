set -u
top=$(git rev-parse --show-toplevel)
cd "$top/packages/envoy"
stamp=$(bash scripts/nats-server-stamp.sh)
total=0
fired=0
while IFS=$'\t' read -r name patch pkg sel msg tmo; do
  [ -z "$name" ] && continue
  total=$((total+1))
  if ! git -C "$top" apply "$top/fillctl/$patch"; then
    echo "CTL $name PATCH_FAILED SILENT"
    continue
  fi
  go test $stamp -tags testhooks "$pkg" -run "$sel" -count=1 -timeout "${tmo:-20m}" -v > "/tmp/ctl-$name.log" 2>&1
  ec=$?
  git -C "$top" apply -R "$top/fillctl/$patch" || echo "CTL $name REVERSE_FAILED"
  fails=$(grep -c -E '^[[:space:]]*--- FAIL' "/tmp/ctl-$name.log")
  passes=$(grep -c -E '^[[:space:]]*--- PASS' "/tmp/ctl-$name.log")
  if grep -qF -- "$msg" "/tmp/ctl-$name.log"; then m=1; else m=0; fi
  if [ "$ec" -ne 0 ] && [ "$fails" -gt 0 ] && [ "$m" -eq 1 ]; then
    fired=$((fired+1))
    v=FIRED
  else
    v=SILENT
  fi
  echo "CTL $name EXIT=$ec PASS=$passes FAIL=$fails MESSAGE=$m $v"
  grep -F -- "$msg" "/tmp/ctl-$name.log" | head -2 | cut -c1-400
  if [ "$v" = SILENT ]; then grep -E '^(FAIL|ok)[[:space:]]|\.go:[0-9]+:[0-9]+: ' "/tmp/ctl-$name.log" | head -5 | cut -c1-300; fi
done < "$top/fillctl/manifest.tsv"
echo "FILLCTL: $fired of $total fire as they must"
git -C "$top" status --porcelain | grep -v '^?? ' | head -5
echo FILLCTL_DONE
