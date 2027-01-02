# usage: poll.sh <name>... ; the log so far of each job into <name>.pod, and each failed target with its cause
cd $TMPDIR/impl9
for n in "$@"; do p=$(grep -o 'attempt 1: pod [^ ]*' $n.client | cut -d' ' -f4); kubectl --context theorem-us-central1 -n builds --request-timeout=40s logs -c test $p > $n.pod 2>/dev/null; echo "$n $(grep -a -o '[0-9]* / [0-9]* tests[^;]*' $n.pod | tail -1)"; done
python3 -I - "$@" <<'PY'
import re,sys
for n in sys.argv[1:]:
    t=open(f'/legion/scratch/tmp/impl9/{n}.pod',errors='replace').read().replace(chr(22),'').split('\n'); target=None; last=[]
    for l in t:
        m=re.match(r'^(?:FAIL|TIMEOUT): (//\S+)',l)
        if m: target=m[1]; print('##',n,target); continue
        if l.startswith('INFO: From Testing'): target=re.sub(r'.*Testing (\S+?):?$',r'\1',l)
        if re.match(r'^\s*--- FAIL: ',l): print('  ',l.strip()[:200])
        elif re.search(r'took \S+ s; cap ',l) or re.match(r'^(panic: |fatal error|WARNING: DATA RACE)',l) or 'gave up waiting' in l: print('   >',l.strip()[:330])
PY
