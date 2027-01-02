import json,subprocess,datetime,sys
h=int(sys.argv[1]); rx=sys.argv[2]
since=(datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(hours=h)).strftime('%Y-%m-%dT%H:%M:%SZ')
f=f'timestamp>="{since}" AND jsonPayload.route=~"{rx}"'
r=subprocess.run(['gcloud','logging','read',f,'--project','theorem-agent-infra','--bucket=dispatch-requests','--location=global','--view=dispatch-requests','--format=json','--limit=3000'],capture_output=True,text=True,timeout=280)
if r.returncode: print(r.stderr[:600]); sys.exit(1)
L=json.loads(r.stdout); print('since',since,len(L))
for e in sorted(L,key=lambda e:e['timestamp']):
    p=e['jsonPayload']; print(e['timestamp'][:19],p['method'],p.get('path'),p.get('status'),p.get('caller'),p.get('caller_kind'),p.get('user_agent'),p.get('address'),p.get('host'),p.get('bytes'),p.get('credential'))
