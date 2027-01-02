import subprocess,sys,json,urllib.parse
repo,a,b,d=sys.argv[1:5]
g=lambda *x: subprocess.run(['git','-C',repo,*x],capture_output=True,text=True).stdout
def load(rev):
    out={}
    for n in g('ls-tree','-r','--name-only',rev,'--',d+'/paths').split('\n'):
        if not n.endswith('.json'): continue
        o=json.loads(g('show',rev+':'+n)); p=urllib.parse.unquote(n[len(d+'/paths/'):-5])
        for m in ('get','put','post','patch','delete'):
            if m in o:
                op=o[m]; ps={(x.get('name') or x.get('$ref','').rsplit('/',1)[-1]):json.dumps(x.get('schema',{}),sort_keys=True) for x in op.get('parameters',[])+o.get('parameters',[])}
                out[m.upper()+' '+p]=(ps,json.dumps(op.get('responses',{}),sort_keys=True),json.dumps(op.get('requestBody',{}),sort_keys=True),op.get('description',''))
    return out
A,B=load(a),load(b)
for k in sorted(set(A)|set(B)):
    if k not in A: print('NEW ',k); continue
    if k not in B: print('GONE',k); continue
    if A[k]!=B[k]:
        pa,pb=A[k][0],B[k][0]
        print('DIFF',k,'| +params',sorted(set(pb)-set(pa)),'-params',sorted(set(pa)-set(pb)),'changed',[x for x in pa if x in pb and pa[x]!=pb[x]],'| responses',A[k][1]!=B[k][1],'body',A[k][2]!=B[k][2],'text',A[k][3]!=B[k][3])
