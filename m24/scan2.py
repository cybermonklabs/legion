import re,subprocess
exec(open('/legion/scratch/tmp/m24/scan.py').read().split("for who,gone,lines in")[0])
gone=removed(B,A); used={}
pat=re.compile(r'\b('+'|'.join(map(re.escape,sorted(gone)))+r')\b')
lines=added(B,X); files={f for f,_ in lines if f}; src={}
for f in files:
    try: src[f]=git('show',f'{R}:{f}')
    except subprocess.CalledProcessError: src[f]=''
for f,l in lines:
    if l in src.get(f,'') and not l.strip().startswith(('//','"')):
        code=re.sub(r'"(?:[^"\\]|\\.)*"','""',l)
        for n in pat.findall(code): used.setdefault(n,set()).add(f)
alldecl=None
for n,fs in sorted(used.items()):
    if n in ('Error','after','before','Build','Count'): continue
    print(n,sorted(x.split('/dispatch/')[-1] for x in fs)[:3])
