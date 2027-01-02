H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}${2:+-$2}; b64=$(cd $B/joined && tar cz *.go plant.py r5.sh | base64 -w0)
for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester r5 controls" --cpus 8 --mem 16Gi --shm 2Gi --work-disk 48Gi --deadline 3600 --out $R/r5-$s.log --tail 3 --sh "mkdir -p /work/tmp/joined && echo $b64 | base64 -d | tar xz -C /work/tmp/joined && R5='$2' bash /work/tmp/joined/r5.sh" > $R/r5-$s.submit 2>&1; x=$?; [ $x = 70 ] || break; done; echo "r5 exit $x"
python3 -I - $R/r5-$s.log <<'P'
import re,sys
t=open(sys.argv[1],errors='replace').read()
for m in re.finditer(r'^CONTROL (\S+) (.*?)$(.*?)(?=^DIFF |^CONTROL |^CONTROLS )',t,re.S|re.M):
    print('CONTROL',m[1],m[2][:110]); [print('   ',l.strip()[:220]) for l in [l for l in m[3].splitlines() if 'testnats:' not in l and ('RED' in l or '--- FAIL' in l or re.search(r'_test.go:\d+:',l) and 'FACT' not in l)][:9]]
print(re.findall(r'^CONTROLS NOT CAUGHT.*',t,re.M))
P
grep -aoE 'run 2027[0-9A-Za-z-]+' $R/r5-$s.submit | sort -u
