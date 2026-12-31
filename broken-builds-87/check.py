# check.py FILE.json: does each build of the file apply to tree/ exactly once, does the edited file still parse, and is its test there?
import json,os,re,subprocess,sys,tempfile
X='/legion/scratch/tmp/t9024/plan360/endings/r87/'; T=X+__import__('os').environ.get('TREE','full')+'/'
tests=[l.split()[0] for l in open(X+'tests.txt')]; bad=0; ids=set()
for b in json.load(open(sys.argv[1])):
    why=[]
    if b['id'] in ids: why.append('id twice')
    ids.add(b['id'])
    for k in ('id','case','broken','test','edits','why_it_is_that_defect','expect'):
        if not b.get(k): why.append('lacks '+k)
    text={}
    for e in b.get('edits') or []:
        if e['file'].endswith('_test.go'): why.append('edits a test')
        if not os.path.exists(T+e['file']): why.append('no file '+e['file']); continue
        s=text.get(e['file']) or open(T+e['file']).read()
        if s.count(e['old'])!=1: why.append('%d places for %r'%(s.count(e['old']),e['old'][:60]))
        text[e['file']]=s.replace(e['old'],e['new'],1)
        if e['old']==e['new']: why.append('changes nothing')
    for f,s in text.items():
        r=subprocess.run(['gofmt','-e'],input=s,capture_output=True,text=True)
        if r.returncode: why.append(r.stderr.split('\n')[0])
    if b.get('test') and not any(re.search(b['test'].split('/')[0],t) for t in tests): why.append('no such test')
    if why: bad+=1; print(b['id'],'; '.join(why))
print('builds',len(ids),'bad',bad); sys.exit(bad>0)
