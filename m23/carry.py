# carry.py <dir>: solves the two files of the carry, in <dir>/{base,ours,mt}: the group's side stands, and my change is applied to it
import re,sys
d=sys.argv[1]; rd=lambda s,f: open(f'{d}/{s}/{f}').read()
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
para=lambda t,n: re.search(r'//   - '+n+r':.*?\n(?=//   - |//\n|// [^ ]|[^/])',t,re.S)
def leases(t,base,ours):
    mine=para(ours,'refs-forms-scope')[0]
    def one(m):
        old=para(m[2]+'//\n','refs-forms-one-source'); assert old,'no old paragraph'
        return m[2].replace(old[0],mine)
    return pat.sub(one,t)
def funcs(t,base,ours):
    name=lambda l: l.strip().split(':')[0]
    b,o={name(l) for l in base.splitlines()},{name(l) for l in ours.splitlines()}; gone,new=b-o,o-b
    assert all(n.startswith('"') for n in gone|new) and not new,(gone,new)
    print('functions that my change removes:',len(gone))
    r=pat.sub(lambda m: ''.join(l for l in m[2].splitlines(True) if name(l) not in gone),t)
    left=gone&{name(l) for l in r.splitlines()}; assert not left,left
    return r
for f,fn in (('pool_leases.go',leases),('sqlfunctions_generated.go',funcs)):
    t=rd('mt',f); n=len(pat.findall(t)); r=fn(t,rd('base',f),rd('ours',f)) if n else t
    assert '<<<<<<<' not in r and '>>>>>>>' not in r; open(f'{d}/out/{f}','w').write(r); print(f,'conflicts solved:',n)
    assert 'refs-forms-one-source' not in r,f
