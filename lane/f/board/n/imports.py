import re,sys,subprocess
fs=subprocess.run(['git','diff','HEAD','--name-only','--diff-filter=d','--','*.go'],capture_output=True,text=True).stdout.split()
ALIAS={'github.com/jackc/pgx/v5':'pgx','github.com/google/uuid':'uuid'}
for f in fs:
    s=open(f).read()
    m=re.search(r'^import \((.*?)^\)',s,re.S|re.M)
    body=s[m.end():] if m else s
    code=re.sub(r'//[^\n]*','',body)
    names={}
    for l in (m.group(1).split('\n') if m else []):
        k=re.match(r'\s*(?:([\w.]+)\s+)?"([^"]+)"',l)
        if not k: continue
        n=k.group(1) or ALIAS.get(k.group(2)) or re.sub(r'^go-','',[p for p in k.group(2).split('/') if not re.fullmatch(r'v\d+',p)][-1])
        names[n]=k.group(2)
        if n not in '._' and not re.search(r'(?<![\w.])'+re.escape(n)+r'\.',code): print(f,'UNUSED',n)
    used=set(re.findall(r'(?<![\w.)\]"])([a-z][a-z0-9]*)\.[A-Z]\w*',re.sub(r'"(?:\\.|[^"\\\n])*"|`[^`]*`','""',code)))
    decl=set(re.findall(r'\b([a-z]\w*)\b(?=[^\n]*(?::=|\brange\b))',code))|set(re.findall(r'[(,]\s*([a-z]\w*)(?:, [a-z]\w*)* [*\[\w]',code))|set(re.findall(r'\bvar ([a-z]\w*)',code))|set(re.findall(r'^\s*([a-z]\w*)(?:, \w+)* [*\[\w]',code,re.M))
    for u in sorted(used-set(names)-decl): print(f,'MISSING?',u)
