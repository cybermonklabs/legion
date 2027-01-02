W="settles each background result"; T=test/agent-session-queued-flood.test.ts
grep -n '"test' package.json packages/coding-agent/package.json | cut -c1-200 | sed 's/^/CTL pkg /'; cat bunfig.toml packages/coding-agent/bunfig.toml 2>/dev/null | grep -v '^#' | sed 's/^/CTL bunfig /'
say "load $(nproc) $(cut -d' ' -f1-3 /proc/loadavg)"
one() { (cd packages/coding-agent && timeout -k 5 600 bun test -t "$W" $T > /work/tmp/f.log 2>&1); local r=$?; say "$1 $2 exit $r $(grep -aE '^\((pass|fail)\)' /work/tmp/f.log | sed -E 's/.*(refused[^[]*)\[([0-9.]+ms)\]/\1 \2/; s/^\((pass|fail)\).*/\1/' | tr '\n' ';') $(grep -ac 'timed out' /work/tmp/f.log)"; }
for i in 1 2 3 4 5 6 7 8 9 10; do
  git checkout -q -- packages/coding-agent/src; one base $i
  cp -r $S/omp/files/fix/. .; one change $i
done
for w in base change; do git checkout -q -- packages/coding-agent/src; [ $w = change ] && cp -r $S/omp/files/fix/. .; run $w-whole $T; grep -aE '^\((pass|fail)\)' /work/tmp/$w-whole.log | grep 'settles each' | sed 's/^/CTL w /' ; done
