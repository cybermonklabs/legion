import re
M=(1<<64)-1; MUL=(2549297995355413924<<64)|4865540595714422341; INC=(6364136223846793005<<64)|1442695040888963407; A=(1<<128)-1
class R:
    def __init__(s,a,b): s.st=(a<<64)|b
    def u(s):
        s.st=(s.st*MUL+INC)&A; hi=s.st>>64; lo=s.st&M
        hi^=hi>>32; hi=hi*0xda942042e4dd58b5&M; hi^=hi>>48; return hi*(lo|1)&M
    def n(s,n):
        if n&(n-1)==0: return s.u()&(n-1)
        p=s.u()*n; lo=p&M
        if lo<n:
            th=((1<<64)-n)%n
            while lo<th: p=s.u()*n; lo=p&M
        return p>>64
P='/legion/scratch/tmp/own-rules/an/packages/envoy/internal/dispatch/pmdoc/'
def words(f,name):
    t=open(P+f).read(); a=t.index(f'var {name} = []string{{'); b=t.index('\n}',a)
    return [eval('"'+w+'"') for w in re.findall(r'"((?:[^"\\]|\\.)*)"',t[a:b])]
def L(s): return len(s.encode())
def real(target,seed):
    W=words('find_marks_test.go','realSizeWords'); r=R(seed,0x9e3779b97f4a7c15); link=[0]
    word=lambda: W[r.n(len(W))]
    ws=lambda c: ' '.join([word() for _ in range(c)])
    def sent():
        c=6+r.n(11); p=[]
        while len(p)<c:
            k=r.n(14)
            if k==0: p.append('`'+word()+'`')
            elif k==1: p.append('**'+ws(1+r.n(3))+'**')
            elif k==2: p.append('*'+ws(1+r.n(2))+'*')
            elif k==3: link[0]+=1; p.append('[%s](https://example.com/p/%d)'%(ws(1+r.n(3)),link[0]))
            else: p.append(word())
        t=' '.join(p); return t[0].upper()+t[1:]+'.'
    def para(): return ' '.join([sent() for _ in range(2+r.n(4))])
    def bl():
        o=[]
        for _ in range(2+r.n(4)):
            o.append('- '+sent())
            if r.n(3)==0:
                for _ in range(1+r.n(3)): o.append('  - '+sent())
        return '\n'.join(o)
    def ol():
        o=[]
        for i in range(2+r.n(4)):
            o.append('%d. %s'%(i+1,sent()))
            if r.n(4)==0: o.append('   - '+sent())
        return '\n'.join(o)
    def table():
        o=["| Name | Value | Note |","| --- | --- | --- |"]
        for _ in range(2+r.n(4)):
            a=word(); b=r.n(1000); c=ws(2+r.n(4)); d=word(); o.append('| %s | %d | %s `%s` |'%(a,b,c,d))
        return '\n'.join(o)
    def code(s):
        a=ws(4); b=ws(3); return '```go\nfunc section%d(reader string) string {\n\t// %s\n\treturn reader + "%s"\n}\n```'%(s,a,b)
    size=0; B=[]
    def add(b): nonlocal size; B.append(b); size+=L(b)+2
    s=1
    while size<target:
        add('## Section %d'%s)
        for _ in range(1+r.n(3)): add(para())
        if r.n(2)==0: add(bl())
        if r.n(3)==0: add(ol())
        sub=1
        while sub<=1+r.n(2):
            add('### Subsection %d.%d'%(s,sub)); add(para())
            k=r.n(3)
            if k==0: add(table())
            elif k==1: add(code(s))
            add(para()); sub+=1
        s+=1
    return s-1,size
def walk():
    W=words('walk_test.go','walkWords'); r=R(641,2026); n=0
    def sent():
        o=[]
        for _ in range(8+r.n(12)):
            w=W[r.n(len(W))]; k=r.n(24)
            if k==0: w='**'+w+'**'
            elif k==1: w='_'+w+'_'
            elif k==2: w='`'+w+'`'
            elif k==3: w='~~'+w+'~~'
            elif k==4: w='[%s](https://example.com/w%d)'%(w,r.n(1000))
            o.append(w)
        return ' '.join(o)+'.'
    def para(): return ' '.join([sent() for _ in range(3+r.n(3))])+'\n\n'
    def nl(ind,d):
        o=''
        for i in range(2):
            o+=ind+'- '+sent()+'\n'
            if i==0 and d>1: o+=nl(ind+'  ',d-1)
        return o
    def q(ind,d):
        o=''
        for i in (1,2):
            o+='> %s%d. %s\n'%(ind,i,sent())
            if i==1 and d>1: o+=q(ind+'   ',d-1)
        return o
    s=0
    while n<420000:
        t='## Section %d %s\n\n'%(s,sent())
        for _ in range(3): t+=para()
        t+=nl('',6)+'\n'+para()+q('',5)+'\n| Column | Owner | State | Note |\n| --- | --- | --- | --- |\n'
        for _ in range(6): t+='| %s | %s | %s | %s |\n'%(W[r.n(len(W))],W[r.n(len(W))],W[r.n(len(W))],sent())
        t+='\n'+para()+':::callout{#walk-callout-%d kind="note" title="Section %d"}\n%s\n\n'%(s,s,sent())+nl('',2)+':::\n\n---\n\n'
        n+=L(t); s+=1
    return s,n
print(real(150000,1),real(400000,2),walk())
