import sys,re,collections
sys.argv=[sys.argv[0]]+sys.argv[1:]
exec(open('/legion/scratch/tmp/rv2/n17989/probe/ends.py').read().split("n,o=load")[0])
n,o=load(sys.argv[1]),load(sys.argv[2])
c=collections.defaultdict(list)
for k in n:
    m=re.match(r'L (.*), (ordinary|proven) close, (.*), read (\[.*\]), listing after each=(\w+)$',k)
    if not m: continue
    a,b=end(n[k]),end(o.get(k,'-'))
    f=lambda s:'RUNS' if s.startswith('SLOT') else s.split(' ',2)[2]
    c[(m[3],m[1]+'/'+m[2],f(a),f(b))].append(m[4]+('L' if m[5]=='true' else ''))
for k in sorted(c): print('*' if k[2]!=k[3] else ' ',k[0],'|',k[1],'| new',k[2],'| old',k[3],'|',len(c[k]),' '.join(c[k][:8]))
