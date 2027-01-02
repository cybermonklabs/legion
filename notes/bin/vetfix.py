"""usage: vetfix.py <git dir> <commit> <main it holds> <out dir>; moves busyBesideDrops to the untagged file, and names every other use of a tagged name in my untagged files"""
import re,subprocess,sys
G,C,M,W=sys.argv[1:]; S='packages/envoy/internal/dispatch/store/'
run=lambda *a: subprocess.run(['git','--git-dir='+G,*a],check=True,capture_output=True).stdout.decode(errors='replace')
a,b=S+'migration_lock_forms_generator_test.go',S+'migration_lock_forms_test.go'; ta,tb=run('show',f'{C}:{a}'),run('show',f'{C}:{b}')
m=re.search(r'func \(l lockTrace\) busyBesideDrops\(.*?\n}\n\n',ta,re.S); f=m.group(0); ta=ta.replace(f,'')
at=re.search(r'func \(l lockTrace\) several\(.*?\n}\n\n',tb,re.S); assert at,'no several'
tb=tb[:at.end()]+f+tb[at.end():]
open(W+'/a.go','w').write(ta); open(W+'/b.go','w').write(tb); open(W+'/edits.tsv','w').write(f'{a}\t{W}/a.go\n{b}\t{W}/b.go\n')
files=[l for l in run('ls-tree','--name-only',C,S).split() if l.endswith('.go')]
tagged,plain={},{}
DECL=re.compile(r'^(?:func (?:\([^)]*\) )?|var |const |type |\t)([A-Za-z_]\w*)(?=[ \[(=]| +=)',re.M)
src={p:(ta if p==a else tb if p==b else run('show',f'{C}:{p}')) for p in files}
for p,t in src.items():
    d=tagged if re.search(r'^//go:build .*testhooks',t[:400],re.M) else plain
    for n in DECL.findall('\n'.join(l for l in t.split('\n') if l.startswith(('func ','var ','const ','type ')))): d.setdefault(n,p)
only={n:p for n,p in tagged.items() if n not in plain}
mine=run('diff','--name-only',M,C,'--',S).split()
for p in mine:
    if p in src and src[p] and plain is not None and not re.search(r'^//go:build .*testhooks',src[p][:400],re.M):
        for i,l in enumerate(src[p].split('\n'),1):
            if l.strip().startswith('//'): continue
            for w in set(re.findall(r'\b[A-Za-z_]\w*\b',re.sub(r'"[^"]*"|`[^`]*`','',l))):
                if w in only and len(w)>3: print('USES TAGGED',p.rsplit('/',1)[1],i,w,'from',only[w].rsplit('/',1)[1],'|',l.strip()[:110])
print(len(only),'names exist only with the tag')
