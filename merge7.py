import os,re,subprocess,sys
T,M=sys.argv[1:3]; R='mg7/r/'; A='packages/envoy/internal/dispatch/architecture/'
def show(c,p): return subprocess.run(['git','show',c+':'+p],check=True,capture_output=True,text=True).stdout
def put(p,s): os.makedirs(os.path.dirname(R+p),exist_ok=True); open(R+p,'w').write(s)
def patch(p,d):
    put(p,show(M,p)); subprocess.run(['patch','-s','--no-backup-if-mismatch',R+p,d],check=True)
HUNK=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(p,f):
    s,n=HUNK.subn(lambda m:f(m[1],m[2]),show(T,p)); assert n==1,(p,n); put(p,s)
def drop(a,b):
    assert (a,b)==('  stepsBody,\n','  specSourceBody,\n'),(a,b); return ''
AP='packages/envoy/internal/dispatch/api/'; TS=AP+'apitest/testserver/'; RD=AP+'apitest/routedrives/'; LH=AP+'tests/sight/lists_of_hidden_projects_test.go'
MOVED=['module_checks.go','read_class_drive.go','read_class_drive_seed.go']
known={LH,*(TS+f for f in MOVED),'packages/envoy-client/src/__tests__/dispatch-command-surface.test.ts',A+'importer.go','packages/envoy/internal/dispatch/store/testdata/lock_form_migrations.txt'}
got=set(open('mg7/conflicts').read().split())
assert got==known,got^known
patch(A+'importer.go','mg7/imp.diff'); patch(A+'components.go','mg7/comp.diff')
one('packages/envoy-client/src/__tests__/dispatch-command-surface.test.ts',drop)
one('packages/envoy/internal/dispatch/store/testdata/lock_form_migrations.txt',lambda a,b:b+a)
SPEC=re.compile(r'spec-sources|spec_sources|SpecSource|DriveSpecRepo')
for f in MOVED:
    t=show(M,TS+f); assert not SPEC.search(t),f; put(TS+f,t)
    t=show(M,RD+f)
    if f=='read_class_drive_seed.go': t,n=re.subn(r'\tw\.As\([^\n]*DriveSpecRepo[^\n]*\n\n','',t)
    else: t,n=re.subn(r'\t"GET /api/v[12]/projects/\{key\}/spec-sources": [^\n]*\n\t\tStatement: [^\n]*spec_sources[^\n]*\n','',t)
    assert n==1 and not SPEC.search(t),(f,n); put(RD+f,t)
t=show(M,LH); t,n=re.subn(r'func TestASpecSourceHidesItsWriter.*?\n}\n\n(?=func )','',t,flags=re.S); assert n==1 and not SPEC.search(t),n; put(LH,t)
