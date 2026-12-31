# kinds.py LOG WORDS N [LINES]: the N shortest traces whose finding holds WORDS, short.
import re,sys
t=open(sys.argv[1],errors='replace').read(); want=sys.argv[2]; n=int(sys.argv[3]); most=int(sys.argv[4]) if len(sys.argv)>4 else 60
def short(x):
    m=re.match(r'(.*?(?:is served|is answered): )(\{.*)',x)
    if not m: return x[:110]
    j=m[2]; r=re.search(r'"result":"(\w+)"',j); s=re.search(r'905(\w{4})"',j); e=re.search(r'"(?:holder_epoch|epoch)":(\d+)',j); w=re.search(r'"reason":"(\w+)"',j); h=' handed back' if '"handed_back":true' in j else ''
    who={'fe01':'MINE'}.get(s[1],s[1]) if s else ''
    return m[1]+' '.join(y for y in (r and r[1],who,e and e[1],w and w[1]) if y)+h
b=[x.split('\n') for x in re.split(r'late_orders_test.go:\d+: ',t)[1:]]
b=[(x[0],[short(y.strip()) for y in x[1:] if re.match(r'\s+\d+\.\d\d ',y)]) for x in b if want in x[0]]
b.sort(key=lambda x:len(x[1]))
for head,L in b[:n]:
    print('####',head[:150]); print('\n'.join(L if len(L)<=most else L[:most*2//3]+['  ...']+L[-(most//3):]))
