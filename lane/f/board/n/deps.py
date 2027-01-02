import re,sys,glob,os
M='github.com/sjawhar/envoy/'
EXT={'github.com/jackc/pgx/v5':'@com_github_jackc_pgx_v5//:pgx','github.com/google/uuid':'@com_github_google_uuid//:uuid'}
for d in sys.argv[1:]:
    b=open(d+'/BUILD.bazel').read()
    for r in re.finditer(r'^go_(library|test|binary)\((.*?)^\)',b,re.S|re.M):
        t=r.group(2); name=re.search(r'name = "([^"]+)"',t).group(1)
        m=re.search(r'srcs = (\[.*?\]|glob\(.*?\))',t,re.S)
        if not m: continue
        srcs=re.findall(r'"([^"]+\.go)"',m.group(1))
        if 'glob' in m.group(1): srcs=[os.path.basename(x) for p in srcs for x in glob.glob(d+'/'+p)]
        imps=set()
        for s in srcs:
            if not os.path.exists(d+'/'+s): print(name,'NO FILE',s); continue
            c=open(d+'/'+s).read(); i=re.search(r'^import \((.*?)^\)',c,re.S|re.M)
            for p in re.findall(r'"([^"]+)"',i.group(1)) if i else re.findall(r'^import "([^"]+)"',c,re.M):
                if p.startswith(M): imps.add('//packages/envoy/'+p[len(M):])
        deps=set(x for x in re.findall(r'"(//packages/envoy/[^":]+)"',(re.search(r'\bdeps = \[(.*?)\]',t,re.S) or [0,''])[1]))
        self='//'+d
        print(d.split('/')[-1],name,'missing',sorted(imps-deps-{self}),'extra',sorted(deps-imps))
