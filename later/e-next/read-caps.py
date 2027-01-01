import json,glob,sys,re,collections
for run in sys.argv[1:]:
    d=glob.glob(f'run-{run}/tester-dies-with-a-message')[0]; e=glob.glob(d+'/evidence/*')[0]
    print('=====',run,sorted(x.split('/')[-1] for x in glob.glob(e+'/*'))[:30])
    f=e+'/relay.jsonl'; kinds=collections.Counter(); first=None
    for l in open(f,errors='replace'):
        try:o=json.loads(l)
        except Exception: continue
        k=(o.get('kind') or o.get('type') or '')+'|'+str(o.get('subject') or o.get('topic') or '')[:40]
        k=re.sub(r'[0-9a-f]{8}-[0-9a-f-]{27}','<id>',k); kinds[k]+=1
    print(kinds.most_common(12))
    s=glob.glob(e+'/claude/handled/*/the-second*/')[0]
    print(sorted((x[len(s):]) for x in glob.glob(s+'**/*',recursive=True))[:60])
