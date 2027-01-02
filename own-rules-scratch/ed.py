import sys,re
P='/legion/scratch/tmp/own-rules/an/packages/envoy/internal/dispatch/pmdoc/'
def ed(f,*pairs):
    s=open(P+f).read()
    for p in pairs:
        old,new=p[0],p[1]; n=p[2] if len(p)>2 else 1
        c=s.count(old)
        if c!=n:
            print(f'{f}: {c} of {n}: {old[:90]!r}'); continue
        s=s.replace(old,new)
    open(P+f,'w').write(s)
def imp(f,*paths):
    s=open(P+f).read()
    a=s.index('import (\n'); b=s.index('\n)\n',a)
    L=s[a+9:b].split('\n')
    for p in paths:
        line='\t'+(p if p.startswith('"') or ' ' in p else f'"{p}"')
        if line in L: continue
        std='.' not in p.split('/')[0]
        own='sjawhar' in p
        groups=[[]]
        for l in L:
            if l=='': groups.append([])
            else: groups[-1].append(l)
        def kind(g): return 'std' if '.' not in g[0].split('"')[1].split('/')[0] else ('own' if 'sjawhar' in g[0] else 'ext')
        want='std' if std else 'own' if own else 'ext'
        for g in groups:
            if g and kind(g)==want: g.append(line); g.sort(key=lambda l:l.split('"')[1]); break
        else:
            g=[line]; i={'std':0,'ext':1 if kind(groups[0])=='std' else 0,'own':len(groups)}[want]; groups.insert(i,g)
        L='\n\n'.join('\n'.join(g) for g in groups if g).split('\n')
    s=s[:a+9]+'\n'.join(L)+s[b:]; open(P+f,'w').write(s)
def unimp(f,*paths):
    import re
    s=open(P+f).read()
    for p in paths: s=re.sub(r'(?m)^\t(\w+ )?"%s"\n'%re.escape(p),'',s,count=1)
    s=s.replace('import (\n\n','import (\n'); open(P+f,'w').write(s)
def func(f,name):
    s=open(P+f).read(); a=s.index(f'func {name}('); return s[a:s.index('\n}\n',a)+3]
def setfunc(f,name,new):
    s=open(P+f).read(); a=s.index(f'func {name}('); b=s.index('\n}\n',a)+3
    open(P+f,'w').write(s[:a]+new+s[b:])
def restore(f,name):
    o=open('/legion/scratch/tmp/own-rules/orig/'+f).read(); a=o.index(f'func {name}('); setfunc(f,name,o[a:o.index('\n}\n',a)+3])
