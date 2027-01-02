import sys,collections,bisect
d=sys.argv[1]+'/'
t=lambda n:[l.split('\t') for l in open(d+n).read().split('\n')[1:-1]]
rets=collections.defaultdict(list)
for s,a,h,r in t('returns.tsv'): rets[s].append((int(a),int(h) if h else None,int(r) if r else None))
for v in rets.values(): v.sort()
sent=collections.defaultdict(list)
for s,n,a,i in t('sent.tsv'): sent[s].append((int(a),i))
got=collections.defaultdict(list)
for s,n,g,r,i,*_ in t('messages.tsv'): got[(s,i)].append((int(g),int(r) if r else None))
n=max(map(len,rets.values())); st=[min(v[k][0] for v in rets.values()) for k in range(n)]
z=st[0]
allsent=sorted(a for s in rets for a,_ in sent[s])
waves=[]
for a in allsent:
    if not waves or a-waves[-1][1]>2e9: waves.append([a,a,0])
    waves[-1][1]=a; waves[-1][2]+=1
print('waves of send, seconds from the first return:',[(round((a-z)/1e9,1),round((b-z)/1e9,1),c) for a,b,c in waves])
print('returns begin at',[round((x-z)/1e9,1) for x in st])
def q(v):
    v=sorted(v); p=lambda x:round(v[int(x*(len(v)-1))]/1e9,2); return f'n {len(v)} half {p(.5)} 90% {p(.9)} 99% {p(.99)} last {p(1)}' if v else 'none'
for k in range(n):
    end=lambda s:rets[s][k+1][0] if k+1<n else 1<<63
    tr=[];rc=[];lack=0;early=[];silent=0
    for s,v in rets.items():
        asked,h,r=v[k]; w=[i for a,i in sent[s] if a<asked and min(g for g,_ in got[(s,i)])>=asked]
        if not w: continue
        g=[min(x for x in got[(s,i)]) for i in w]
        if max(x for x,_ in g)>=end(s): lack+=1; silent+= h is not None; continue
        tr.append(max(x for x,_ in g)-asked); rc.append(max(y for _,y in g)-asked)
        if h is not None and max(x for x,_ in g)>h+1e6: early.append(max(x for x,_ in g)-h)
    print(f'return {k+1}: waiting mail got before the next leave by {len(tr)}, not by {lack} (of these shown as having all: {silent})')
    print('   true time to the last waiting message:',q(tr)); print('   true time to its receipt:',q(rc)); print('   returns.tsv said all too early for',len(early),'by',q(early))
k=2
b=collections.defaultdict(lambda:[0,0])
for s,v in rets.items():
    asked,h,r=v[k]; j=int((asked-st[k])/5e9); b[j][0]+=1; b[j][1]+= r is not None
print('return 3, by 5 s of its start: sessions, and those whose mail was there at once:',[(j*5,*b[j]) for j in sorted(b)][:16])
w=[(got[(s,i)][0][0]) for s in rets for a,i in sent[s] if st[1]-60e9<a<st[1]]
import statistics
live=[(a,min(g for g,_ in got[(s,i)])) for s in rets for a,i in sent[s] if a<st[0] and min(g for g,_ in got[(s,i)])<st[0]]
print('live waves: log to host',q([g-a for a,g in live]))
