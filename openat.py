# Per run: stops with a mail call open when the server went or sent within 2.5 s after it, and the waits named in refusals.
import json,glob,re,sys
for run in sys.argv[1:]:
    R=O=0; named=[]; calls=0
    for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/**/server-stops-rounds.jsonl',recursive=True)):
        d=f.rsplit('/',1)[0]
        if not glob.glob(d+'/native-answers.jsonl'): continue
        A=[json.loads(z) for z in open(d+'/native-answers.jsonl')]; ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}; seen=set()
        Q={q['round']:q for q in map(json.loads,open(d+'/server-stops-order.jsonl'))}
        for o in map(json.loads,open(f)):
            if o['round'] in seen or o['round'] not in Q: continue
            seen.add(o['round']); R+=1
            q=Q[o['round']]; isMail='mail-stops' in f; src=q['copies'] if isMail and q['copies'] else q['entries']; stop=o.get('signalledAt') or src[max(0,o['writtenBefore']-1)]['at']
            C=[a for a in A if a['what']=='call-mail' and stop-9000<=a['at']<=stop+2500 and (a['at']>=stop-50 or a.get('id') not in ans or ans[a['id']]['at']>=stop)]
            O+=bool(C)
        for a in A:
            if a['what']=='call-mail':
                calls+=1; z=ans.get(a.get('id'))
                if z and 'refusal' in z['said'] and z['waits']: named.append(round(max(z['waits'])/1000,1))
    print(run,'stops',R,'with a mail call open at the stop or sent within 2.5 s',O,'| mail calls',calls,'| refusals named',sorted(named))
