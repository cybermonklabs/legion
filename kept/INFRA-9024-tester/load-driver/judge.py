import sys,json,collections,datetime,bisect
d=sys.argv[1]+'/'; each=[2,2,1,2]
def table(n):
    L=open(d+n).read().split('\n'); assert L[-1]==''; return [l.split('\t') for l in L[1:-1]]
I=lambda s:int(s) if s else None
T=lambda ns:datetime.datetime.fromtimestamp(ns/1e9,datetime.timezone.utc).strftime('%H:%M:%S')
def q(v,name):
    v=sorted(v)
    if not v: return name+': none'
    p=lambda x:v[int(x*(len(v)-1))]/1e9
    return f'{name}: {len(v)}, half {p(.5):.2f} s, 99 of 100 {p(.99):.2f} s, last {p(1):.2f} s'
sent=[(s,int(n),int(a),i) for s,n,a,i in table('sent.tsv')]
msgs=[(s,int(n),int(g),I(r),i) for s,n,g,r,i,*_ in table('messages.tsv')]
rets=[(s,int(a),I(h),I(r)) for s,a,h,r in table('returns.tsv')]
late=[(int(a),int(l)) for a,l in table('late.tsv')]
words=table('words.tsv')
per=collections.defaultdict(list)
for r in rets: per[r[0]].append(r)
for v in per.values(): v.sort(key=lambda r:r[1])
n=max(len(v) for v in per.values())
print('sessions in returns',len(per),'returns per session',collections.Counter(len(v) for v in per.values()))
print('sent',len(sent),'messages',len(msgs),'per session sent',collections.Counter(collections.Counter(s for s,*_ in sent).values()))
phase=[[v[k] for v in per.values() if len(v)>k] for k in range(n)]
starts=[min(r[1] for r in p) for p in phase]; ends=[max(r[1] for r in p) for p in phase]
for k in range(n): print(f'return {k+1}: first asks {T(starts[k])}, last {(ends[k]-starts[k])/1e9:.1f} s later')
got=collections.defaultdict(list)
for m in msgs: got[(m[0],m[4])].append(m)
ids=collections.Counter(i for *_,i in sent); assert max(ids.values())==1
bysess=collections.defaultdict(list)
for s in sent: bysess[s[0]].append(s)
def phaseof(a): return bisect.bisect_right(starts,a)
waves=collections.defaultdict(list)
for s in sent:
    if s[0].startswith('ends-'): continue
    waves[phaseof(s[2])].append(s)
for w,ss in sorted(waves.items()):
    have=[s for s in ss if got.get((s[0],s[3]))]; rc=[s for s in have if any(m[3] for m in got[(s[0],s[3])])]
    seqbad=[s for s in have if any(m[1]!=s[1] for m in got[(s[0],s[3])])]
    print(f'mail sent before return {w+1}: {len(ss)}; in the record {len(have)}, lacking {len(ss)-len(have)}, with a receipt {len(rc)}, other number {len(seqbad)}')
    first={(s[0],s[3]):min(m[2] for m in got[(s[0],s[3])]) for s in have}
    nxt=starts[w] if w<n else 1<<63
    live=[first[(s[0],s[3])]-s[2] for s in have if first[(s[0],s[3])]<nxt]
    print('    got before that return:',q(live,'from the log to the host'),'; got after it began:',sum(t>=nxt for t in first.values()))
for k in range(n):
    p=phase[k]; print(f'return {k+1}:',len(p),'sessions;',q([r[2]-r[1] for r in p if r[2]],'all mail'),';',q([r[3]-r[1] for r in p if r[3]],'last receipt'),'; without all their mail',sum(r[2] is None for r in p),'; with mail and no receipt',sum(r[2] is not None and r[3] is None for r in p))
    end=starts[k+1] if k+1<n else 1<<63
    print('    lines of the record got in it',sum(starts[k]<=m[2]<end for m in msgs))
twice=bad=0; ex=[]
for (s,i),ms in got.items():
    if len(ms)<2: continue
    twice+=1; ms.sort(key=lambda m:m[2]); asked=[r[1] for r in per[s]]
    for a,b in zip(ms,ms[1:]):
        if a[3] is not None or not any(a[2]<t<=b[2] for t in asked): bad+=1; ex.append((a,b))
print('messages that stand there twice',twice,'; of these against the rule',bad,ex[:3])
lack={s[0] for s in sent if not s[0].startswith('ends-') and not got.get((s[0],s[3]))}
named={v[-1][0] for v in per.values() if v[-1][2] is None}
print('sessions that lack mail at the end',len(lack),'; named by the last return',len(named),'; the same',lack==named,'; only lacking',sorted(lack-named)[:5],'; only named',sorted(named-lack)[:5])
ss={(s[0],s[3]) for s in sent}; other=collections.Counter(m[0].split('-')[0] for m in msgs if (m[0],m[4]) not in ss)
print('lines of mail that send did not write, by kind of session',dict(other))
print('receipt before got',sum(m[3] is not None and m[3]<m[2] for m in msgs),'; got before sent by more than 1 s',sum(1 for s in sent for m in got.get((s[0],s[3]),[]) if m[2]<s[2]-1e9))
print('words',dict(collections.Counter(w[2] for w in words)))
bounds=[late[0][0]]+starts+[late[-1][0]]
for a,b,nm in zip(bounds,bounds[1:],['before the first return']+[f'from return {k+1}' for k in range(n)]):
    l=[x for t,x in late if a<=t<b]; 
    if l: print(f'late, {nm}: most {max(l)/1e6:.0f} ms, seconds over 100 ms: {sum(x>1e8 for x in l)} of {len(l)}')
m=json.load(open(d+'machine.json')); mk=m.pop('marks'); print('machine',m)
ts=[(datetime.datetime.fromisoformat(x['at'].replace('Z','+00:00')).timestamp()*1e9,x['container'],x['node']) for x in mk]
for a,b,nm in zip(bounds,bounds[1:],['before the first return']+[f'from return {k+1}' for k in range(n)]):
    r=[(c2-c1)/((t2-t1)/1e9) for (t1,c1,_),(t2,c2,_) in zip(ts,ts[1:]) if a<=t2<b and t2>t1]
    if r: print(f'cores of the container, {nm}: mean {sum(r)/len(r):.1f}, most {max(r):.1f}')
    r=[(c2-c1)/((t2-t1)/1e9) for (t1,_,c1),(t2,_,c2) in zip(ts,ts[1:]) if a<=t2<b and t2>t1]
    if r: print(f'cores of the whole machine, {nm}: mean {sum(r)/len(r):.1f}, most {max(r):.1f}')
c=[json.loads(l) for l in open(d+'clocks.jsonl')]; print('clock readings',len(c),c[0])
