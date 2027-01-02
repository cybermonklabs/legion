import re,sys
t=open(sys.argv[1]).read()
parts=re.split(r'^=== RUN-SET (\S+)\n',t,flags=re.M)[1:]
def d(x):
    m=re.match(r'(?:(\d+)m)?([\d.]+)(ms|s)$',x); 
    return (int(m[1] or 0)*60+float(m[2])*(0.001 if m[3]=='ms' else 1))
def slow(b,pre):
    m=re.search(re.escape(pre)+r': slowest: (.*)',b)
    if not m: return '-'
    v=[(d(y.rsplit(' ',1)[1]),y) for y in m[1].split('; ') if y.strip()]
    return max(v)[1]
for n,b in zip(parts[::2],parts[1::2]):
    rc=re.search(r'^RUN-SET \S+ exit=(\d+)',b,re.M)
    took=re.findall(r'statements ran","migration":"(202701010520\d\d)\S*","took":"(\S+?)"',b)
    gave=re.findall(r'gave up waiting for a lock.*?"migration":"(202701010520\d\d)',b)
    print(n,'exit',rc and rc[1],'| main:',slow(b,'while the migrations of main alone ran'),'| this:',slow(b,'while the migrations ran'),'| both:',slow(b,'with both builds serving'),'| took',' '.join(f'{k[-3:]}={v}' for k,v in took),'| gave up',gave,
      '| changed',len(re.findall(r'each of 20 writes changed a value',b)),'| alike',re.findall(r'(\d+) comparisons .* read alike',b),'| alone',re.findall(r'alone reads (\d+ of (?:the )?\d+ \w+)',b))
    for l in re.findall(r'.*(?:refused|over 3 s|500 |FAIL|failed).*',b): print('    ',l.strip()[:300])
