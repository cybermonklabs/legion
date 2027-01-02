# usage: builders.py <clone> <rev> : each function of the daemon's tests that builds an HTTP request, with or without the test mark
import subprocess,re,sys
repo,rev=sys.argv[1:3]
g=lambda *a: subprocess.run(['git','-C',repo,*a],capture_output=True,text=True).stdout
files=sorted(set(x.split(':',1)[1] for x in g('grep','-lE',r'http\.NewRequest|http\.(Get|Post|PostForm)\(|\.(Get|Post)\(',rev,'--','packages/daemon/*_test.go').split('\n') if x))
for f in files:
    s=g('show',f'{rev}:{f}'); L=s.split('\n'); fn='?'; start=0; funcs=[]
    for i,l in enumerate(L):
        m=re.match(r'func (?:\([^)]*\) )?(\w+)\(',l)
        if m: funcs.append([m.group(1),i,len(L)])
    for a,b in zip(funcs,funcs[1:]): a[2]=b[1]
    for n,a,b in funcs:
        body='\n'.join(L[a:b])
        for k in range(a,b):
            if re.search(r'http\.NewRequest|http\.(Get|Post|PostForm)\(',L[k]) and 'httptest' not in L[k]:
                print('MARK ' if 'X-Dispatch-Test-Call' in body else '  -  ',f.split('/')[-1]+':'+str(k+1),n,'|',L[k].strip()[:170])
