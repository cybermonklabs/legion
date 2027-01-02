import re
J='/legion/scratch/tmp/i10462/f/board/n/j20302/packages__envoy__internal__dispatch__api__tests__delivery__delivery_live_hub_test.go.'
def fns(p):
    s=open(p).read(); out={}
    for m in re.finditer(r'((?:^//[^\n]*\n)*)^func (\w+)\(.*?^}\n',s,re.M|re.S): out[m[2]]=m[0]
    return out
o,b,t=(fns(J+x) for x in('ours','base','main'))
for k in sorted(set(o)|set(b)|set(t)):
    f=lambda d:'-' if k not in d else ('same' if k in b and d[k]==b[k] else 'changed')
    print(f'{k:75} ours={f(o):8} main={f(t):8} base={"yes" if k in b else "-"}')
