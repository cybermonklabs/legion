# mkfault.py HANDFILE: each fault of HANDFILE as edits on w-login's files of now, written over its stored patch with the head kept.
# HANDFILE sets F = {name: [(file below packages/envoy, old, new), ...]}; a pair (file, None, None) keeps the patch's old part for that file.
import difflib,os,re,sys
W='/legion/scratch/tmp/impl/w-login/'; F={}; exec(open(sys.argv[1]).read())
listed={os.path.basename(l.strip())[:-6]:l.strip() for l in open('/legion/scratch/tmp/impl/login-answer/patches5.txt')}
for n,edits in F.items():
    src=W+listed[n]; text=open(src).read(); head=text[:text.index('--- ')]; parts={m[1]:m[0] for m in re.finditer(r'^--- a/(\S+)\n.*?(?=^--- a/|\Z)',text,re.S|re.M)}
    now={}; kept=''
    for f,a,b in edits:
        p='packages/envoy/'+f
        if a is None: kept+=parts[p]; continue
        s=now.setdefault(p,[open(W+p).read()]*2); assert s[1].count(a)==1,(n,f,a,s[1].count(a)); now[p]=[s[0],s[1].replace(a,b)]
    body=''
    for p,(x,y) in sorted(now.items()): body+=''.join(difflib.unified_diff(x.splitlines(True),y.splitlines(True),'a/'+p,'b/'+p))
    open(src,'w').write(head+body+kept); print('by hand',n)
