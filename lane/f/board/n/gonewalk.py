import os,re,sys
W='/legion/scratch/tmp/i10462/c-board/'; rx=re.compile(open('/legion/scratch/tmp/i10462/f/board/n/gone_re.txt').read().strip()); n=0
for root in sys.argv[1:]:
    for r,ds,fs in os.walk(W+root):
        ds[:]=[d for d in ds if d not in('node_modules','.git','dist')]
        for f in fs:
            p=os.path.join(r,f)
            if os.path.islink(p) or os.path.getsize(p)>3_000_000: continue
            s=open(p,'rb').read()
            if b'\0' in s[:2000]: continue
            n+=1; s=s.decode(errors='replace')
            if not rx.search(s): continue
            for i,l in enumerate(s.split('\n'),1):
                m=rx.search(l)
                if m: print(f'{p[len(W):]}:{i}: [{m[0]}] {l.strip()[:160]}',flush=True)
print(n,'files')
