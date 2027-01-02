cd /legion/scratch/tmp/own-sends/packages/envoy-client
L=src/native/lease.ts; J=test/native/role-orders/judge.ts
one() { # name file from to
  cp $2 /legion/scratch/tmp/ep.keep
  [ -n "$3" ] && python3 -I -c 'import sys;f,a,b=sys.argv[1:];s=open(f).read();assert s.count(a)==1,(a,s.count(a));open(f,"w").write(s.replace(a,b))' "$2" "$3" "$4"
  echo "== $1"; timeout 40 bun test src/__tests__/zz-probe.test.ts 2>&1 | grep "=>\|cannot" | cut -c1-260
  timeout 40 bun test src/__tests__/native-role-cases-waits.test.ts -t K25 2>&1 | grep -E "^\(fail|[0-9]+ (pass|fail)"
  cp /legion/scratch/tmp/ep.keep $2
}
one none $L "" ""
one "before word" $L " && call > word.after;
  if (!isOfWish" ";
  if (!isOfWish"
one "soft wish stays" $L '  if (word.kind === "want" && word.isForced) return softly(wish);
' ''
one "not replied" $L 'const isReplied = question !== undefined && call > question;' 'const isReplied = false;'
one "judge guard" $J '      if (this.endedAt !== undefined) return;
      const isResting = this.restsUntil' '      const isResting = this.restsUntil'
