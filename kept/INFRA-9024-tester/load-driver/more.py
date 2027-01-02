import sys,collections
d=sys.argv[1]+'/'
t=lambda n:[l.split('\t') for l in open(d+n).read().split('\n')[1:-1]]
rets=collections.defaultdict(list)
for s,a,h,r in t('returns.tsv'): rets[s].append((int(a),int(h) if h else None,int(r) if r else None))
for v in rets.values(): v.sort()
sent=collections.defaultdict(list)
for s,n,a,i in t('sent.tsv'): sent[s].append((int(a),i))
got={}
for s,n,g,r,i,*_ in t('messages.tsv'): got.setdefault((s,i),int(g))
st=[min(v[k][0] for v in rets.values()) for k in range(4)]
# live wave: share within 10 s
w=sorted(a for s in rets for a,_ in sent[s]); w0=w[0]
live=[got[(s,i)]-a for s in rets for a,i in sent[s] if a<w0+3e9]
print('first live wave: n',len(live),'within 10 s of the log:',sum(x<=10e9 for x in live),'within 20:',sum(x<=20e9 for x in live))
# sessions shown as having all at second x of return 4 while lacking
ev=[]
for s,v in rets.items():
    a,h,r=v[3]
    g=max(got[(s,i)] for at,i in sent[s] if st[2]+201e9<at<a)
    if h is not None and g>h+1e6: ev.append((h-st[3],g-st[3]))
print('return 4: shown as having all too early',len(ev),'first shown at s',round(min(e[0] for e in ev)/1e9,1),'last such message got at s',round(max(e[1] for e in ev)/1e9,1))
for x in (30,60,90,120,150): print('  at second',x,'shown as having all and lacking:',sum(h<=x*1e9<g for h,g in ev))
lk=sum(1 for s in rets for a,i in sent[s] if st[0]+201e9<a<st[1] and got[(s,i)]>=st[2])
print('messages lacking at the end of the control',lk,'; sessions named with an empty third column in return 2',sum(v[1][1] is None for v in rets.values()))
print('return 3: latest session whose mail was not there when it asked, s from the start of return 3',round(max(v[2][0] for v in rets.values() if v[2][2] is None)-st[2])/1e9)
