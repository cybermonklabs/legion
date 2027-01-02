"""unpack.py <log> <empty folder>: the packed requests of a small run, a file for each folder and run."""
import sys,base64,lzma,io,tarfile
take=None; got={}
for l in open(sys.argv[1],errors='replace'):
    if l.startswith('GENERATED-BEGIN tests/'): take=l.split()[1].strip(); got[take]=[]
    elif l.startswith('GENERATED-END'): take=None
    elif take: got[take].append(l.strip())
for k,v in got.items():
    raw=lzma.decompress(base64.b64decode(''.join(v))); d=k.replace('/','-')
    if raw[:1]==b'[': open(f'{sys.argv[2]}/{d}.whole','wb').write(raw); continue
    for m in (t:=tarfile.open(fileobj=io.BytesIO(raw))):
        if m.isfile(): open(f"{sys.argv[2]}/{d}-{m.name.split('/')[-1]}",'wb').write(t.extractfile(m).read())
