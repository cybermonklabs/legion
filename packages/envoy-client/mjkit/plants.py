import json,subprocess,sys,pathlib,shutil
D=pathlib.Path(sys.argv[1]); words=sys.argv[2:]
REST="1 to 5"
WANT={0:"1b",1:"1a",2:"1a",3:"4b,5b",4:"1a",5:"1a",6:"3c",7:"3d",8:"3d",9:"3b",10:"4b,5b",11:"4a",12:"4a",13:"4b,4a",14:"5b,5c,1a,"+REST,15:"5b,5c,1a,"+REST,16:"1a",17:"1a",18:"1a,4c",19:"1a"}
clean=D/'clean'; bad=D/'planted'
def fresh(t):
    shutil.rmtree(t,ignore_errors=True); subprocess.run(['bash',str(D/'mkcopy.sh'),str(t)],check=True)
fresh(clean)
for i,p in enumerate(json.loads((D/'plants.json').read_text())):
    if words and not any(w == str(i) or (len(w)>3 and w in p['build']) for w in words): continue
    fresh(bad)
    at=bad/p.get('at','src/native/mailbox.ts'); src=at.read_text()
    if src.count(p['from'])!=1: print(f"{i} SITE {p['build']}",flush=True); continue
    at.write_text(src.replace(p['from'],p['to']))
    found=False
    for want,draws in [(WANT.get(i,'any'),['1,20000,12','100000,40000,24','200000,80000,60']),(WANT.get(i,'any'),['400000,200000,60']),('any',['1,20000,12','100000,40000,24','200000,80000,60'])]:
        r=subprocess.run(['bun',str(D/'cause.ts'),str(D),'planted','clean',want,*draws],capture_output=True,text=True)
        print(f"{i} {p['build']} [{want}]: {r.stdout.strip() or 'ERROR '+r.stderr[-300:]}{' TIMEOUT' if r.returncode==124 else ''}",flush=True)
        if 'FOUND' in r.stdout: break
