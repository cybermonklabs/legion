import re,subprocess,sys
routes='''GET /api/v2/issues/{key}
GET /api/v2/issues
GET /api/v2/issues/{key}/events
GET /api/v2/issues/{key}/artifacts
POST /api/v2/issues/{key}/artifacts
PATCH /api/v2/issues/{key}
DELETE /api/v2/issues/{key}/claim
PUT /api/v2/issues/{key}/role-holder-session-set
GET /api/v2/issues/{key}/runs
PUT /api/v2/issues/{key}/steps/{id}
PUT /api/v2/issues/{key}/steps/{id}/rating
PUT /api/v2/issues/{key}/steps/{id}/experiment
PUT /api/v2/issues/{key}/steps/{id}/commit-set
GET /api/v2/issues/{key}/steps
PUT /api/v2/issues/{key}/plans/{id}
GET /api/v2/issues/{key}/close
POST /api/v2/issues/{key}/close
POST /api/v2/issues/{key}/notice-comments
POST /api/v2/issues/{key}/comments
POST /api/v2/issues/{key}/role-failures
GET /api/v2/issues/{key}/results
GET /api/v2/issues/{key}/pull-requests
GET /api/v2/issues/{key}/workflow
PUT /api/v2/issues/{key}/workflow/import
PUT /api/v2/issues/{key}/workflow/import/continuation
POST /api/v2/issues/{key}/workflow/prepared-pull-check
POST /api/v2/issues/{key}/tasks/{task}/take
POST /api/v2/issues/{key}/tasks/{task}/release/{operation}
PUT /api/v2/issues/{key}/waits/{id}
GET /api/v2/issues/{key}/runs/{run}/report
GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}
PUT /api/v2/issues/{key}/runs/{run}/reports
PUT /api/v2/issues/{key}/runs/{run}/launches/{number}
DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}
PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution
PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}
PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}
GET /api/v2/events
GET /api/v2/comments/{id}
POST /api/v2/comments/{id}/replies
POST /api/v2/comments/{id}/direct-replies
GET /api/v2/messages/{id}
POST /api/v2/messages/{id}/replies
GET /api/v2/artifacts/{id}
GET /api/v2/artifacts/{id}/versions/{n}
GET /api/v2/artifacts/{id}/changes
GET /api/v2/artifacts/{id}/reviews
GET /api/v2/asks/{id}
GET /api/v2/me
GET /api/v2/projects
PATCH /api/v2/projects/{key}
GET /api/v2/projects/{key}/legion/daemon
PUT /api/v2/projects/{key}/controller
POST /api/v2/projects/{key}/legion-outages
GET /api/v2/repositories/{owner}/{repo}/app-installation'''.split('\n')
files=subprocess.run(['git','ls-files'],capture_output=True,text=True).stdout.split('\n')
for r in routes:
    m,p=r.split(' ')
    name='route_'+p[1:].replace('/','_')+'+'+m.lower()+'.go'
    shape=body=None
    for f in files:
        if f.endswith('/'+name) or re.sub(r'\{[a-z_]+\}','{}',f.split('/')[-1])==re.sub(r'\{[a-z_]+\}','{}',name):
            s=open(f).read()
            g=re.search(r'\bShape:\s*(.*)',s); b=re.search(r'\bBody:\s*(.*)',s)
            if g or 'RouteRow' in s: shape=(g.group(1) if g else '?'); body=b.group(1) if b else ''; where='/'.join(f.split('/')[:-1])
            if g: break
    print(f"{r:72} {str(shape)[:150]} | {str(body)[:90]}")
