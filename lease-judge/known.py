# known.py TABLE: writes known-orders.md from a table of olds/ and the scripts' own names and sources.
import re,sys
D='/legion/scratch/tmp/t9024/plan360/endings/'
C=['856d466f','#15040','4bb1f62b','55e728e1','19397a65']; V=['856d466f','4bb1f62b','55e728e1','19397a65','#15040']
T={l[:62].strip():dict(zip(C,[x!='-' for x in l[62:].split()])) for l in open(D+'olds/'+sys.argv[1]) if re.match(r'^[A-Z]\d+ ',l)}
S=re.findall(r'^\t\{"([A-Z]\d+ [^"]*)", "([^"]*)"',open(D+'late/late_scripts_test.go').read(),re.M)
out=['| Order | From | '+' | '.join(V)+' |','|'+' --- |'*(len(V)+2)]; miss=[]
for n,f in S:
    k=n[:62].strip()
    if k not in T: miss.append(n); continue
    out.append('| %s | %s | %s |'%(n,f,' | '.join('**wrong**' if T[k][v] else 'right' for v in V)))
open(D+'late/known-orders.md','w').write('\n'.join(out)+'\n')
print(len(out)-2,'orders; missing',miss,{v:sum(T[k][v] for k in T) for v in V})
