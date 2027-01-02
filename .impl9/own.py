import re,sys
# own.py <job> [target part]: the failed leaf tests with the lines of the test files
n=sys.argv[1]; only=sys.argv[2] if len(sys.argv)>2 else ''
t=open(f'/legion/scratch/tmp/impl9/{n}.pod',errors='replace').read().replace(chr(22),'').split('\n'); target=''; own={}; cur=''
for l in t:
    m=re.match(r'^(?:FAIL|TIMEOUT): (//\S+)',l)
    if m: target=m[1]; own={}; print('##',target.split('dispatch/')[-1]) if only in target else None; continue
    m=re.match(r'^=== (?:RUN|CONT|NAME)\s+(\S*)',l)
    if m: cur=m[1]; continue
    if '_test.go:' in l and 'cloned from' not in l and 'storetest:' not in l: own.setdefault(cur,[]).append(l.strip()[:900])
    m=re.match(r'^\s*--- FAIL: (\S+)',l)
    if m and only in target:
        print('  ---',m[1])
        for x in own.get(m[1],[])[-6:]: print('      ',x)
