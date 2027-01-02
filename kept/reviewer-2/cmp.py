import sys,re
def load(f):
    d={}
    for l in open(f):
        p=[x.strip() for x in l.rstrip('\n').split(' | ')]
        if len(p)<4: continue
        s=p[1]
        if s=='no record': e='no record'
        else:
            g=dict(re.findall(r'(\w+)=("[^"]*"|\S+)',s))
            e=('SLOT' if g.get('slot')=='true' else 'noslot')+' tree='+g['tree'][-3:]+' stop='+g['stoppedBy'].strip('"')[-3:]+' '+g['status']
        x=p[4] if len(p)>4 else ''
        bad='' if x.startswith('broken=[] failing=[]') else ' '+x[:160]
        w=p[3] if len(p)>3 else ''
        d[p[0]]=(e+bad+(' ['+w+']' if 'true' in w else ''))
    return d
a,b=load(sys.argv[1]),load(sys.argv[2])
for k in sorted(set(a)|set(b)):
    print(('  ' if a.get(k)==b.get(k) else '* ')+k+'\n      new: '+str(a.get(k))+'\n      old: '+str(b.get(k)))
