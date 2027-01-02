"""usage: function.py <dir> <the migration's file name>: #18300's propagation of artifacts without doc_conditional_edit_queue"""
import re,sys
M=sys.argv[1]+'/packages/envoy/internal/dispatch/store/migrations/'
s=open(M+'20270101125500_insert_pass.up.sql').read()
a=s.index('create or replace function public.artifacts_row_security_propagate()'); e='revoke all on function public.artifacts_row_security_propagate() from public;\n'; f=s[a:s.index(e,a)+len(e)]
Q='doc_conditional_edit_queue'
n=f.count(f"'{Q}', "); f=f.replace(f"'{Q}', ",'')
block=re.compile(r"^if [^\n]*\(started is null or '"+Q+r"' = any\(started\)\) then\n(?:(?!end if;\nend if;\n).)*?end if;\nend if;\n",re.S|re.M)
found=block.findall(f); print('array entries',n,'blocks',len(found)); [print(re.sub(r'\n','\\n',b)[:140],'...',b.count('\n'),'lines') for b in found]
f=block.sub('',f); assert Q not in f
p=M+sys.argv[2]; o=open(p).read(); head=o[:o.index('create or replace function')]; open(p,'w').write(head+f); print('was',len(o),'is',len(head+f))
