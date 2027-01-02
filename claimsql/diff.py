import re, os, sys
d=os.environ['TMPDIR']+'/rec/claimsql/'
def parts(f):
    s=open(d+f).read()
    fn={}
    for m in re.finditer(r'(?ms)^create or replace function public\.(\w+)\(.*?^(?:end )?\$\$;$', s): fn[m[1]]=m[0]
    tr={}
    for m in re.finditer(r'(?m)^create trigger (\w+) [^;]*;\n', s): tr[m[1]]=m[0]
    return fn,tr
a,at=parts('legion.sql'); b,bt=parts('claims.sql')
print('functions',len(a),len(b),'triggers',len(at),len(bt))
print('gone', sorted(set(a)-set(b)), sorted(set(at)-set(bt)))
print('new', sorted(set(b)-set(a)))
print('changed', [n for n in a if n in b and a[n]!=b[n]])
print('still named', [n for n in b if 'delivery_pull' in b[n]])
for n in a:
    if n in b and a[n]!=b[n]: open(d+'up_'+n+'.sql','w').write(b[n]+'\n'); open(d+'down_'+n+'.sql','w').write(a[n]+'\n')
