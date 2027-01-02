import ast,subprocess,sys
J=sys.argv[1]; src=open('/legion/scratch/tmp/t8535b/joined/plant.py').read()
tree=ast.parse(src); ns={'E':'internal/roleservice/'}
for n in tree.body:
    if isinstance(n,ast.Assign) and n.targets[0].id=='PLANTS': ns['P']=eval(compile(ast.Expression(n.value),'p','eval'),ns)
for p in ns['P']:
    for path,old,new in p['edits']:
        s=subprocess.run(['git','show',f'{J}:packages/envoy/{path}'],capture_output=True,text=True).stdout
        print(p['id'],path,'fits' if s.count(old)==1 else f'DOES NOT FIT ({s.count(old)})')
