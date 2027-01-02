import os,re,subprocess,sys
T,M,N,O=sys.argv[1:5]; R='mg9/r/'; P='packages/envoy/internal/dispatch/'
def show(c,p): return subprocess.run(['git','show',c+':'+p],check=True,capture_output=True,text=True).stdout
def put(p,s): os.makedirs(os.path.dirname(R+p),exist_ok=True); open(R+p,'w').write(s)
HUNK=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(p,f):
    s,n=HUNK.subn(lambda m:f(m[1],m[2]),show(T,p)); assert n==1,(p,n); put(p,s); return s
CS='packages/envoy-client/src/__tests__/dispatch-command-surface.test.ts'; SR=P+'api/tests/sight/sight_reads_test.go'; LF=P+'store/testdata/lock_form_migrations.txt'
got={l for l in open('mg9/conflicts').read().split('\n') if l}; assert got=={CS,SR,LF},got
def surface(a,b):
    assert (a,b)==('','  specSourceBody,\n  stepsBody,\n'),(a,b); return '  stepsBody,\n'
s=one(CS,surface); assert 'specSourceBody' not in s and s.count('stepsBody')==2
ROW=re.compile(r'^\t("[^"]+"): +"([^"]*)",$',re.M)
def rows(t): return {m[1]:m[2].split(' ') for m in ROW.finditer(t)}
GONE='settings.spec_source.updated'
def sight(a,b):
    mine,main=rows(a),rows(b); base=rows(show(O,SR)); assert mine.keys()==main.keys() and len(mine)==5
    for k in mine: assert [t for t in base[k] if t!=GONE]==mine[k],k
    return b.replace(' '+GONE,'')
s=one(SR,sight); assert GONE not in s,[l[:60] for l in s.split('\n') if GONE in l]
OLD,NEW='20270101182000','20270101181959'
def lock(a,b):
    assert a.count(OLD)==1; return ''.join(sorted((a.replace(OLD,NEW)+b).splitlines(True)))
one(LF,lock)
gone=[]
D=P+'store/migrations/'
for k in ('up','down'):
    p=f'{D}{OLD}_component_time_columns.{k}.sql'; t=show(T,p); n=t.count(OLD); assert n>=1; gone.append(p); put(f'{D}{NEW}_component_time_columns.{k}.sql',t.replace(OLD,NEW))
for k in ('up','down'):
    assert OLD not in show(T,f'{D}20270101182001_components_hold_their_facts.{k}.sql')
open('mg9/gone','w').write('\n'.join(gone)+'\n')
