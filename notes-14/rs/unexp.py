import subprocess,re,sys
G,B,H=sys.argv[1:4]
run=lambda *a: subprocess.run(['git','--git-dir='+G,*a],capture_output=True,text=True).stdout
decl=re.compile(r'^(func (\([^)]*\) )?([A-Za-z_]\w*)|(type|var|const) ([A-Za-z_]\w*))')
def docs(t):
    out={};L=t.split('\n');i=0
    while i<len(L):
        if L[i].startswith('// ') or L[i]=='//':
            j=i
            while j<len(L) and L[j].startswith('//'): j+=1
            m=decl.match(L[j]) if j<len(L) else None
            if m: out[m.group(0)]='\n'.join(L[i:j])
            i=j
        i+=1
    return out
for f in run('diff','--name-only','--diff-filter=AM',B,H,'--','*.go').split():
    a,b=docs(run('show',f'{B}:{f}')),docs(run('show',f'{H}:{f}'))
    for k,v in b.items():
        m=decl.match(k); n=m.group(3) or m.group(5)
        if n[0].islower() and a.get(k)!=v:
            print('NEW' if k not in a else 'edited',f,k,'|',v.split('\n')[0][:110])
