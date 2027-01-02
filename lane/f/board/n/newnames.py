"""newnames.py <base> <new base>: names this change deleted, in the files that the new base changed."""
import subprocess,re,sys
W='/legion/scratch/tmp/i10462/c-board'; a,b=sys.argv[1:]
g=lambda *x: subprocess.run(['git','-C',W,*x],capture_output=True,text=True).stdout
names=[l for l in g('diff','--name-only','--diff-filter=AMR',a,b).split('\n') if l]
rx=re.compile(open('/legion/scratch/tmp/i10462/f/board/n/gone_re.txt').read().strip())
ls=g('ls-tree','-r','HEAD','--',*[]) if False else None
p=subprocess.Popen(['git','-C',W,'cat-file','--batch'],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
n=0
for f in names:
    p.stdin.write(f'HEAD:{f}\n'.encode()); p.stdin.flush()
    h=p.stdout.readline().decode().split()
    if h[-1]=='missing': continue
    s=p.stdout.read(int(h[2])+1); n+=1
    if b'\0' in s[:4000]: continue
    for i,l in enumerate(s.decode(errors='replace').split('\n'),1):
        m=rx.search(l)
        if m: print(f'{f}:{i}: [{m[0]}] {l.strip()[:150]}')
print(n,'files read',file=sys.stderr)
