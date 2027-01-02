import re,textwrap
def hunks(p,choices):
    s=open(p).read(); n=0
    pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
    def f(m):
        nonlocal n; c=choices[n]; n+=1; return c(m[1],m[3])
    s=pat.sub(f,s); assert n==len(choices),(p,n); assert '<<<<<<<' not in s; open(p,'w').write(s)
D='packages/envoy/internal/dispatch/delivery/'; S='packages/envoy/internal/dispatch/store/'
#hunks(D+'intake_route_test.go',[lambda o,t:o.replace('"delivery_runs", "delivery_run_jobs", ','')])
def line(o,t):
    a="`lockDeployProgram`) and, in a `testhooks` build alone, its session groups (`delivery-session-groups`, through `lockSessionGroups`);"
    assert o.count(a)==1; i=o.index(a); before=o[:i]
    j=before.rindex('`deploy-program'); print(o[max(0,i-260):i+len(a)])
    return o.replace(a,'`lockDeployProgram`);')
def tail(o,t):
    parts=o.split('\n\n',1); assert parts[0].startswith('- `delivery-change-log`'); return parts[1]
hunks(S+'advisorystore/README.md',[lambda o,t:o,line,tail])
gone={'deployed-event','production-deploys','stored-attribution'}
def names(o,t):
    out='';line='\t'
    for n in re.findall(r'"([^"]+)"',o):
        if n in gone: continue
        w=f'"{n}",'
        if len(line)+len(w)+1>118: out+=line.rstrip()+'\n'; line='\t'
        line+=w+' '
    return out+line.rstrip()+'\n'
hunks(S+'background.go',[names])
hunks(S+'row_security_classes.go',[lambda o,t:''.join(l for l in o.splitlines(True) if '"doc_' in l)])
hunks(S+'table_statements.txt',[lambda o,t:o.replace('legion_current, delivery_pull_requests, issue_sessions','legion_current, issue_sessions',1),lambda o,t:''])
