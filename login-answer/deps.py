# deps.py DIR...: for each package of packages/envoy, the imports of its library and tests against the deps of its BUILD file
import re,sys,glob,os
os.chdir('/legion/scratch/tmp/impl/w-login/packages/envoy')
def label(i):
    if i.startswith('github.com/sjawhar/envoy/'): return '//packages/envoy/'+i[len('github.com/sjawhar/envoy/'):]
    if '.' not in i.split('/')[0]: return None
    return i
def norm(l):
    if l.startswith('//packages/envoy'): return l.split(':')[0]
    return l
known={}
for d in sys.argv[1:]:
    b=open(d+'/BUILD.bazel').read()
    for rule in re.findall(r'^go_(?:library|test)\((.*?)^\)',b,re.S|re.M):
        name=re.search(r'name = "([^"]+)"',rule).group(1)
        srcs=re.search(r'srcs = \[(.*?)\]',rule,re.S)
        if not srcs: print(name,'no plain srcs'); continue
        srcs=re.findall(r'"([^"]+\.go)"',srcs.group(1))
        deps=re.search(r'\n    deps = \[(.*?)\]',rule,re.S); deps=set(map(norm,re.findall(r'"([^"]+)"',deps.group(1)))) if deps else set()
        imp=set()
        for f in srcs:
            if not os.path.exists(d+'/'+f): print(name,'missing',f); continue
            t=open(d+'/'+f).read(); m=re.search(r'^import \((.*?)^\)',t,re.S|re.M)
            for i in (re.findall(r'"([^"]+)"',m.group(1)) if m else re.findall(r'^import (?:\w+ )?"([^"]+)"',t,re.M)):
                if label(i): imp.add(label(i))
        inner={i for i in imp if i.startswith('//')}; ext=imp-inner
        di={x for x in deps if x.startswith('//packages/envoy')}; de={x for x in deps if x.startswith('@')}
        self='//packages/envoy/'+d
        print(name,'| missing',sorted(inner-di-{self}),'| unused',sorted(di-inner),'| ext imports',len(ext),'deps',len(de))
        if d!='cmd/cipherd' or len(ext)!=len(de): print('   ',sorted(ext),'\n   ',sorted(de))
    on=set(f for f in os.listdir(d) if f.endswith('.go')); listed=set(re.findall(r'"([^"/]+\.go)"',b)); print(d,'not listed',sorted(on-listed))
