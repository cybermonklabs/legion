import re
A='packages/envoy/internal/dispatch/api/'
V=['GET /api/v1/projects/{key}/legion/board','GET /api/v2/projects/{key}/legion/board','GET /api/v2/projects/{key}/legion/observations']
START=re.compile(r'^\s*\{?"(?:'+'|'.join(re.escape(v) for v in V)+r')"')
STR=re.compile(r'"(?:\\.|[^"\\])*"|`[^`]*`')
def drop(t):
    out=[];depth=None;n=0
    for l in t.split('\n'):
        b=STR.sub('',l); d=sum(b.count(c) for c in '{[(')-sum(b.count(c) for c in '}])')
        if depth is None and START.match(l):
            n+=1
            if d>0: depth=d
            continue
        if depth is not None:
            depth+=d
            if depth<=0: depth=None
            continue
        out.append(l)
    return '\n'.join(out),n
def legion(t,m):
    t,n=drop(t); assert n==3,n; return t
def theirs(t,m):
    t=hunk(t,lambda a,b:b); assert not drop(t)[1]; return t
def beside(t,m):
    assert t.count('\nLEGION_NOT_CONFIGURED\n')==1; return t.replace('\nLEGION_NOT_CONFIGURED\n','\n')
SOLVE={A+'apitest/testserver/read_class_drive.go':theirs,A+'apitest/testserver/read_class_drive_v2.go':theirs,
A+'apitest/testserver/module_legion.go':legion,A+'testdata/v2-refusal-codes-beside.txt':beside}
