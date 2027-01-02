import re,sys,pathlib
root=pathlib.Path(sys.argv[1])/'packages/daemon/internal/daemon'
fam={'issues/artifacts':'issueDocumentsPath','issues/events':'issueEventsPath','issues/comments':'issueCommentsPath','issues/results':'issueResultsPath','artifacts/reviews':'documentReviewsPath'}
fake=re.compile(r'URL\.Path|\bpath ==|request\.Path|^\s*case |httptest\.NewRequest|request\.target|want := feedRequest|callTaskFake|HasPrefix')
left=[]; n=0
for p in sorted(root.glob('*_test.go')):
    s=p.read_text(); out=[]
    for i,l in enumerate(s.split('\n'),1):
        o=l
        if '/api/v2/' in l and not fake.search(l):
            def plain(m):
                f=fam.get(m[1]+'/'+m[3]); 
                if not f: return m[0]
                x=re.sub(r'^url\.PathEscape\((.*)\)$',r'\1',m[2].strip())
                q=m[4]
                if q and not q.startswith('?'): return m[0]
                rest=m.string[m.end():m.end()+3]
                if q and rest.startswith('+'): return m[0]   # a query built further: by hand
                return f'{f}({x})' if not q else f'{f}({x}, "{q[1:]}")'
            l=re.sub(r'"/api/v2/(issues|artifacts)/"\s*\+\s*([\w.()\[\]]+?)\s*\+\s*"/(artifacts|events|comments|results|reviews)([^"]*)"',plain,l)
            def spr(m):
                f=fam.get(m[1]+'/'+m[2])
                if not f: return m[0]
                args=[a.strip() for a in m[4].split(', ')]
                x=re.sub(r'^url\.PathEscape\((.*)\)$',r'\1',args[0])
                return f'{f}({x}, fmt.Sprintf("{m[3][1:]}", {", ".join(args[1:])}))'
            l=re.sub(r'fmt\.Sprintf\("/api/v2/(issues|artifacts)/%s/(artifacts|events|comments|results|reviews)(\?[^"]*)", ((?:[^()]|\([^()]*\))*)\)',spr,l)
        if l!=o: n+=1
        if re.search(r'/api/v2/(issues|artifacts)/[^/]*/(artifacts|events|comments|results|reviews)\b',l): left.append(f'{p.name}:{i}: {l.strip()[:200]}')
        out.append(l)
    t='\n'.join(out)
    if t!=s: p.write_text(t)
print(n,'lines changed'); print('\n'.join(left))
