import json,sys,re
e=sys.argv[1]
a=sum(1 for z in open(f'{e}/before-base-2-transcript.jsonl') if z.strip())
t=[json.loads(z) for z in open(f'{e}/final-transcript.jsonl') if z.strip()]
blob=open(f'{e}/before-base-2-records.jsonl').read()
import glob
marks=set(re.findall(r'hr-cut ([0-9a-f-]{36})',open(f'{e}/final-transcript.jsonl').read()+blob))
print('marks',marks)
for m in marks:
    for i,o in enumerate(t):
        s=json.dumps(o)
        if m in s:
            k=s.index(m); print(i,'after' if i>=a else 'before',o.get('type'),(o.get('attachment') or {}).get('type'),(o.get('attachment') or {}).get('hookName'),'::',s[max(0,k-620):k+120]); print()
