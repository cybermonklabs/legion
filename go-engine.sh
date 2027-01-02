H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}; b64=$(cd $B/podjob && tar cz * | base64 -w0)
for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester engine controls" --cpus 8 --mem 16Gi --deadline 3600 --out $R/engine-$s.log --tail 3 --sh "mkdir -p /work/tmp/podjob && echo $b64 | base64 -d | tar xz -C /work/tmp/podjob && bash /work/tmp/podjob/engine.sh" > $R/engine-$s.submit 2>&1; x=$?; [ $x = 70 ] || break; done; echo "engine exit $x"
python3 -I - $R/engine-$s.log $R $s <<'P'
import re,sys
t=open(sys.argv[1],errors='replace').read()
for m in re.finditer(r'@@PART (\S+)\n(.*?)(?=@@PART |\Z)',t,re.S):
    if m[1]!='end': open(f'{sys.argv[2]}/{m[1]}-{sys.argv[3]}.log','w').write(m[2])
    b=m[2]; print('##',m[1],re.findall(r'@@EXIT \d+',b), 'dirty' if re.search(r'^ ?[M?]',b.split('@@EXIT')[-1],re.M) else '')
    print('\n'.join('  '+l.strip()[:230] for l in b.splitlines() if re.search(r'^PLANT|^--- |^(ok|FAIL)|FACT \d+ events|DIFFER|FACT (a hard|the (holders|succ|clean))|build failed|undefined|\.go:\d+:\d+:|says that it is whole',l))[:4000])
P
grep -aoE 'run 2027[0-9A-Za-z-]+' $R/engine-$s.submit | sort -u
