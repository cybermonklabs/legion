import json,sys,re,glob,os
for r in sys.argv[1:]:
    for p in sorted(glob.glob(f'run-{r}/*claude*/evidence/*/claude/**/*transcript.jsonl',recursive=True)+glob.glob(f'run-{r}/*cc-*/evidence/*/claude/**/*transcript.jsonl',recursive=True)):
        first=None; lost=[]; begun=None
        for l in open(p,errors='replace'):
            try: x=json.loads(l)
            except Exception: continue
            at=x.get('timestamp')
            if at and not first: first=at
            if x.get('type')=='user' and not begun: begun=at
            if at and re.search(r'list was lost|since 20[0-9T:Z-]+ or earlier may be missing',l): lost.append((at,x.get('type'),'list' if 'list was lost' in l else 'mail'))
        print(r,p.split('/')[1][:34],os.path.basename(p)[:34],'first',first and first[11:23],'user',begun and begun[11:23],[(a[11:23],c) for a,b,c in lost][:3])
