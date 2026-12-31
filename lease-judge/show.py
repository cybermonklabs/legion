import re,sys
t=open(sys.argv[1],errors='replace').read(); most=int(sys.argv[2]); lines=int(sys.argv[3])
b=[x for x in re.split(r'\n(?=\s*late_orders_test.go:\d+: )',t) if re.search(r' orders, such as',x)]
n={}
for x in b:
    m=re.search(r'go:\d+: (.*?), in (\d+) of',x); n.setdefault(m[1],[]).append((len(x),int(m[2]),x))
for k,v in sorted(n.items(),key=lambda kv:-sum(a[1] for a in kv[1])):
    print('#####',sum(a[1] for a in v),k)
    for _,_,x in sorted(v)[:most]:
        L=[l.strip() for l in x.split('\n')[1:] if '---' not in l and l.strip() not in ('FAIL','PASS')]
        for l in L[:lines]:
            l=re.sub(r'\{"protocol":1,"result":"(\w+)"(.*)\}',lambda m:m[1]+(' '+e[1] if (e:=re.search(r'"holder_epoch":(\d+)',m[2])) else '')+(' OTHER' if 'fdad' in m[2] else ' MINE' if 'fe01' in m[2] else ' THIRD' if 'bbb0' in m[2] else ' FOURTH' if 'ccc0' in m[2] else ''),l)
            print('  ',l[:150])
        if len(L)>lines: print('   ...',len(L))
if not b: print('nothing found'); print(t[-400:])
