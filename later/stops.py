import sys,json,glob,re
for f in sorted(glob.glob(sys.argv[1]+'/tester-*/*.log')):
    job=f.split('/')[-2]
    for l in open(f,errors='replace'):
        if l.startswith('native-moved-to-legacy') or l.startswith('native-on-the-relay-before'): print(job,l[:420].strip())
        if l.startswith('native-stop-verdict '):
            x=json.loads(l.split(' ',1)[1]); s=x['stopped']
            print('##',job,x['how'],'named' if x['isNamed'] else 'NOT named',s.get('outcome'),'first',x['first'],'late',x['late'])
            for k in ('before','after','atTheEnd'):
                y=x[k]; print('   ',k,'rows',y['rows'],'asked',y['asked'],'quoted',y['quoted'],[(a['attempt'],a['delivery'],a['state'],a['error'],'acc' if a['isAccepted'] else '-','WD' if a['isWithdrawn'] else '-') for a in y['attempts']],'replies',[r[:200] for r in y['replies']])
