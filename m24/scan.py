import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion'; B='eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882'; X='2ebd1003528025ff0a32b25f8afb87c87ba690f2'; A=open('/legion/scratch/tmp/m23/headpair').read().strip(); R=open('/legion/scratch/tmp/m24/tree').read().strip()
def git(*a): return subprocess.run(['git','-C',G,*a],check=True,capture_output=True,text=True).stdout
def removed(a,b):
    d=git('diff','-U0',a,b,'--','*.go'); decl=re.compile(r'^([-+])(?:func (?:\([^)]*\) )?(\w+)\s*[(\[]|(?:type|const|var) (\w+)\b|\t(\w+)\s+(?:[\w.\[\]*]+\s+)?= )',re.M)
    m={'-':set(),'+':set()}
    for s,*n in decl.findall(d): m[s].add(next(x for x in n if x))
    return {n for n in m['-']-m['+'] if len(n)>3}
def added(a,b):
    f=None; out=[]
    for l in git('diff','-U0',a,b,'--','*.go').splitlines():
        if l.startswith('+++ '): f=l[6:]
        elif l.startswith('+'): out.append((f,l[1:]))
    return out
for who,gone,lines in (('removed by the pair, used in lines of #22458',removed(B,A),added(B,X)),('removed by #22458, used in lines of the pair',removed(B,X),added(B,A))):
    print('==',who,len(gone)); pat=re.compile(r'\b('+'|'.join(map(re.escape,sorted(gone))) +r')\b'); cache={}
    for f,l in lines:
        for n in set(pat.findall(l)):
            if f not in cache:
                try: cache[f]=git('show',f'{R}:{f}')
                except subprocess.CalledProcessError: cache[f]=''
            if l.strip() and l in cache[f]: print(n,'|',f,'|',l.strip()[:120])
