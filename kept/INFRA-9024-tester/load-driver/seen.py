# Usage: seen.py <record dir>... -- <observer's file>. Joins the record with what the observer saw.
import sys,collections,bisect
i=sys.argv.index('--'); dirs=sys.argv[1:i]; seen=[l.split() for l in open(sys.argv[i+1]).read().split('\n')[1:] if l and l[0]!='#']
seen=[tuple(map(int,x)) for x in seen if len(x)==8]
def t(d,n): return [l.split('\t') for l in open(d+'/'+n).read().split('\n')[1:-1]]
rets=collections.defaultdict(list); sent=[]; got={}; box={}
for d in dirs:
    for s,a,h,r in t(d,'returns.tsv'): rets[s].append((int(a),int(h) if h else None,int(r) if r else None))
    for s,n,a,m in t(d,'sent.tsv'): sent.append((s,int(a),m))
    for s,n,g,r,m,b in t(d,'messages.tsv'):
        k=(s,m); got.setdefault(k,int(g)); box.setdefault(k,int(b) if b else None)
for v in rets.values(): v.sort()
n=max(map(len,rets.values())); st=[min(v[k][0] for v in rets.values()) for k in range(n)]; en=[max(v[k][0] for v in rets.values()) for k in range(n)]
z=st[1]; S=lambda x:round((x-z)/1e9,2)
w=[(s,m) for s,a,m in sent if s in rets and st[0]<a<=en[1] and bisect.bisect_right(st,a)==1]
last=max(a for s,a,m in sent if s in rets and bisect.bisect_right(st,a)==1)
need=[box[k] for k in w if k in box]
print('control: messages that wait',len(w),'with a number in the mailbox stream',len(need),'numbers',min(need),'to',max(need))
full=next((x for x in seen if x[2]>=max(need)),None)
print('  seconds from the first session that comes back: last message in the log',S(last),'; all copies seen in the mailboxes at',S(full[1]),'; the sessions ask from 0 to',S(en[1]))
off=[x for x in seen if x[4]==0 and st[0]<x[0]<st[2]+5e9]
on_before=max((x for x in seen if x[4]==1 and x[1]<off[0][0]),key=lambda x:x[0]); on_after=min((x for x in seen if x[4]==1 and x[0]>off[-1][1]),key=lambda x:x[0])
print('  nobody answers the calls: seen from',S(off[0][0]),'to',S(off[-1][1]),'in',len(off),'looks; somebody still at',S(on_before[0]),', again at',S(on_after[0]),'; the next return begins at',S(st[2]))
print('  messages of any kind got while the sessions were back:',sum(st[1]<=g<st[2] for g in got.values()),'; of the waiting ones got before the next return:',sum(got[k]<st[2] for k in w if k in got))
names=sum(v[1][1] is None for v in rets.values()); print('  sessions that the return lines name as without their mail:',names,'of',len(rets))
# naming while the read service has let in a part
if len(dirs)==1:
    d=dirs[0]; M=open(d+'/messages.tsv','rb').read(); k4=st[3]; owed=collections.defaultdict(list)
    for s,a,m in sent:
        if s in rets: owed[s].append((a,m))
    firsts={s:v[3][0] for s,v in rets.items()}
    print('return at once, the two tables as they stood then: second; sessions without a line for each message; sessions that had really not got one; without a line because only the receipt was open; lacking and NOT shown')
    looks=[x for x in seen if x[0]>k4]; step=max(1,len(looks)//14)
    for x in looks[::step]:
        have=set()
        for l in M[:x[5]].split(b'\n')[1:-1]:
            c=l.split(b'\t'); have.add((c[0].decode(),c[4].decode()))
        named={s for s in rets if any((s,m) not in have for a,m in owed[s])}
        # the record is flushed at the test's own looks, so the truth is taken at the last line that stands in it
        ends=[int(c) for l in M[:x[5]].split(b'\n')[1:-1] for c in [l.split(b'\t')[3]] if c]
        at=max(ends) if ends else 0
        true={s for s in rets if any(got.get((s,m),1<<63)>at for a,m in owed[s])}
        print('  ',round((x[0]-k4)/1e9,1),len(named),len(true),len(named-true),len(true-named))
