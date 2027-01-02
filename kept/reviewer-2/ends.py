import sys,re,collections
def load(p):
    d={}
    for l in open(p):
        k,_,v=l.rstrip('\n').partition(' | ')
        d[k]=v
    return d
def end(v):
    if v.startswith('no record'): return 'no record'
    g=dict(re.findall(r'(\w+)=("[^"]*"|\S+)',v))
    s=('SLOT' if g.get('slot')=='true' else 'noslot')+' tree='+g.get('tree','?')[-3:]+' stop='+g.get('stoppedBy','').strip('"')[-3:]+' '+g.get('phase','?')+'/'+g.get('status','?')+' gen='+g.get('gen','?')
    return s
def extra(k,v):
    x=''
    m=re.search(r'retros rows=\d+ started=(\d+) opened=(\d+)',v)
    if m: x+=f' retro s{m[1]}o{m[2]}'
    m=re.search(r'dispatch shows (\S+)',v)
    if m: x+=' shows='+m[1]
    x+=''.join(' '+a+b for a,b in re.findall(r'(first|second|third) rows=\d+ wrote=(\[[^\]]*\])',v))
    if 'broken=[]' not in v and 'broken=' in v: x+=' BROKEN '+v[v.index('broken='):][:150]
    elif 'failing=[]' not in v and 'failing=' in v: x+=' FAILING '+v[v.index('failing='):][:150]
    return x
n,o=load(sys.argv[1]),load(sys.argv[2]); p=sys.argv[3]; mode=sys.argv[4] if len(sys.argv)>4 else 'diff'
for k in sorted(set(n)|set(o)):
    if not k.startswith(p): continue
    a,b=n.get(k,'-'),o.get(k,'-'); ea,eb=end(a)+extra(k,a),end(b)+extra(k,b)
    if mode=='all' or ea!=eb: print(k,'\n    new',ea,'\n    old',eb)
