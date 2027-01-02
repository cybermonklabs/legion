# imports.py FILE...: imports that a Go file does not use, and package names it uses without an import (by a list of this part's packages)
import re,sys
for p in sys.argv[1:]:
    s=open(p).read(); m=re.search(r'^import \((.*?)^\)',s,re.S|re.M)
    if not m: continue
    body=s[m.end():]; code=re.sub(r'//.*','',body); have=set()
    for al,path in re.findall(r'^\t(?:(\S+) )?"([^"]+)"',m[1],re.M):
        last=path.split('/')[-1]; last=path.split('/')[-2] if re.fullmatch(r'v\d+',last) else last
        name=al or {'go-jose':'jose','nats.go':'nats','go-cmp':'cmp','yaml.v3':'yaml'}.get(last,last); have.add(name)
        if name not in '_.' and not re.search(r'(?<![\w.])'+re.escape(name)+r'\.',code): print(p.split('/')[-1],'UNUSED',path)
    for n in 'api config ends errors fmt identity identityboot metrics natscallout natsgrant natshold natslogin oauthwire oidc pgxpool sessionlist sessionpath slog store strings sync atomic time context logindb'.split():
        if n not in have and re.search(r'(?<![\w.])'+n+r'\.[A-Z]',code): print(p.split('/')[-1],'MISSING?',n)
