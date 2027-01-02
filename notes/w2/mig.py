import re
d='/legion/scratch/tmp/fd/w2/'
s=open(d+'183001.sql').read()
f=s[s.index("create or replace function public.artifacts_row_security_propagate()"):]
q='doc_conditional_edit_queue'
assert f.count("'%s', "%q)==1
g=f.replace("'%s', "%q,'')
# the two statement blocks that pass keys on to the queue
blocks=re.compile(r"if \((?:(?!\nend if;\nend if;\n).)*?\) and \(started is null or 'doc_conditional_edit_queue' = any\(started\)\) then\n(?:.*\n)*?end if;\nend if;\n")
parts=[];i=0;n=0
for m in re.finditer(r"^if \(.*\) and \(started is null or 'doc_conditional_edit_queue' = any\(started\)\) then\n(?:.*\n){5}end if;\n", g, re.M):
    parts.append(g[i:m.start()]); i=m.end(); n+=1; print(m.group(0)[-260:]); print('--')
parts.append(g[i:]); g=''.join(parts)
assert n==2 and q not in g, (n,g.count(q))
open(d+'propagate.sql','w').write(g)
print(len(f.splitlines()),len(g.splitlines())); print(g[-120:])
