cp -r $S/omp/files/new/. .; run red test/agent-session-aside-delivery.test.ts "later asides to stop coming"
grep -aB2 -A34 '^error:' /work/tmp/red.log | head -90 | sed 's/^/CTL r /'
cp -r $S/omp/files/fix/. .; run green test/agent-session-aside-delivery.test.ts "later asides to stop coming"
grep -aE 'stop coming' /work/tmp/green.log | sed 's/^/CTL g /'; grep -aB2 -A34 '^error:' /work/tmp/green.log | head -90 | sed 's/^/CTL e /'
