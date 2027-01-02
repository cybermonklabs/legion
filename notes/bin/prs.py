import json,re,sys
raw=open('/legion/scratch/tmp/fd/prs2.json').read()
ps={}
for part in re.split(r'(?=\{"data":)',raw):
    if not part.strip(): continue
    try: o=json.JSONDecoder().raw_decode(part)[0]
    except Exception as e: print('bad',len(part),part[-200:]); continue
    r=o['data']['repository']['pullRequests']
    print(len(r['nodes']),r['totalCount'],o['data']['rateLimit'],o.get('errors'))if 0 else None
    for p in r['nodes']: ps[p['number']]=p
    total=r['totalCount']
ps=list(ps.values())
print(total,len(ps))
en=[p for p in ps if any(f['path'].startswith('packages/envoy') for f in p['files']['nodes']) or p['files']['pageInfo']['hasNextPage']]
print(len(en))
open('/legion/scratch/tmp/fd/envoy_prs.txt','w').write('\n'.join(f"{p['number']} {p['headRefOid']} {p['headRefName']}" for p in en)+'\n')
S='packages/envoy/internal/dispatch/store/'
fs=[S+w for w in ['row_security_classes.go','row_security_content.go','row_security_metadata.go','row_security_one_plan.go','row_security_relationships.go','table_classes.txt','retired_indexes.go','migration_lock_forms_test.go','migration_locks_test.go','row_keys_test.go','sqlfunctions_generated.go','row_security_materialize_test.go','row_security_generated_functions_test.go','README.md']]+['packages/envoy/scripts/dispatch-build-pins.txt','packages/envoy/scripts/newest-public-release.test.sh','packages/envoy/cmd/dispatch/twobuild_step_test.go','packages/dispatch/e2e/reset.ts']
for f in fs: print(f.split('/')[-1],[p['number'] for p in en if any(x['path']==f for x in p['files']['nodes'])])
