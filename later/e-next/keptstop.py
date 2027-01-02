import json,glob,sys
d=sys.argv[1]
names=['handled-before-the-turn','kept-first','kept-second','after-it']
for f in glob.glob(d+'/**/*transcript.jsonl',recursive=True)[-1:]:
    print(f.split('/')[-1])
    for k,line in enumerate(open(f)):
        try: r=json.loads(line)
        except Exception: continue
        hit=[n for n in names if n in line]
        t=json.dumps(r.get('message',{}))[:0]
        a=r.get('attachment') or {}
        stop='[Request interrupted' in line
        if hit or stop or r.get('type') in('user','assistant'):
            print(k,r.get('timestamp'),r.get('type'),a.get('type',''),'held' if a.get('heldContent') else '','content' if a.get('content') else '',hit,'STOP' if stop else '')
recs=glob.glob(d+'/**/*records.jsonl',recursive=True)
for f in recs[-1:]:
    print(f.split('/')[-1])
    for line in open(f):
        r=json.loads(line); s=json.dumps(r)
        if r.get('kind')!='native-session': print(r.get('recordedAt'),r.get('kind'),s[200:420])
