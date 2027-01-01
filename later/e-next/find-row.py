import json,glob,sys,os
names=sys.argv[1:]
for d in sorted(glob.glob('run-530[67]*')+glob.glob('run-5308*'),key=lambda x:int(x[4:])):
    for p in glob.glob(d+'/tester-*/evidence/*/*/*/*/verdict.json')+glob.glob(d+'/tester-*/evidence/*/verdict.json'):
        if any(n in p for n in names):
            v=json.load(open(p)); print(d,p.split('/')[1],v['host'],v['name'],v['verdict'],(v.get('reason') or '')[:110].replace('\n',' '))
