D=/legion/scratch/tmp/t9024/plan360/endings; cd $D/olds
for v in ${1:-856d466f d13c99f9 4bb1f62b 55e728e1 19397a65}; do (cd $D/olds/$v/packages/envoy/nativeclient; timeout 120 $D/olds/$v.test -test.run 'TestTheKnownOrders' > $D/olds/$v.orders 2>&1); grep -c '^ORDER' $D/olds/$v.orders | sed "s/^/$v orders: /"; grep -m3 '^panic\|^--- FAIL\|_test.go:' $D/olds/$v.orders; done
python3 - <<'P'
import re,collections
D='/legion/scratch/tmp/t9024/plan360/endings/olds/'; T=collections.OrderedDict(); V=['856d466f','d13c99f9','4bb1f62b','55e728e1','19397a65']
for v in V:
    try: t=open(D+v+'.orders').read()
    except Exception: continue
    for n,w in re.findall(r'^ORDER (.*?) \| (.*)$',t,re.M): T.setdefault(n,{})[v]=w
K={}
for n,r in T.items():
    c=[]
    for v in V:
        w=r.get(v,'?'); 
        if w and w!='?': K.setdefault(w,len(K)+1)
        c.append(str(K[w]) if w and w!='?' else ('-' if w=='' else '?'))
    print('%-62s %s'%(n[:62],'  '.join('%3s'%x for x in c)))
for w,i in K.items(): print(i,w)
P
