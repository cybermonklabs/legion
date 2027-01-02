import re,runpy
SOLVE=dict(runpy.run_path('/legion/scratch/tmp/i10462/f/board/n/livejoin.py')['SOLVE'])
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
probe=SOLVE['packages/dispatch/e2e/delivery-live-probe.ts']
SOLVE['packages/dispatch/e2e/delivery-live-probe.ts']=lambda t,m: probe(t,m) if '<<<<<<< ' in t else t
def issues(t,m):
    t=H.sub(lambda x:x[2],t)
    if 'the Legion board, ' in t: assert t.count('the Legion board, ')==1; t=t.replace('the Legion board, ','')
    return t
def answers(t,m):
    t=H.sub(lambda x:x[2],t)
    t=''.join(l for l in t.splitlines(True) if '/legion/observations"' not in l and '/legion/board"' not in l)
    import json; json.loads(t); return t
SOLVE['packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json']=issues
SOLVE['packages/envoy/internal/dispatch/api/testdata/caller_answers/legion.json']=answers
