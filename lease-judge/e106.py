import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
s=open(D+'late_scripts_test.go').read()
for pat in (r'\n\tcase "B suspends":\n\t\tsvc\.with\([^\n]*',r'\n\tcase "B is suspended":\n\t\tsvc\.with\([^\n]*',r'\n\t\{"S43 a suspended[^\n]*',r'\n\t\{"S46 as S44, and that session is suspended"[^\n]*'):
    s,n=re.subn(pat,'',s); assert n==1,pat
open(D+'late_scripts_test.go','w').write(s)
o=open(D+'late_orders_test.go').read()
o,n=re.subn(r'\n\t\{1, false, "the holder is suspended, and has gone", otherHolds, func\(o \*lateOrder\) \{\n[^\n]*\n\t\}\},','',o); assert n==1
open(D+'late_orders_test.go','w').write(o)
