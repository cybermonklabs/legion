import sys
D='/legion/scratch/tmp/fd/'; s=open(D+'out/lf_body.md').read(); head=open(D+'l6f').read().strip(); run=sys.argv[1]
def sub(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
sub("  - The lock test counts a table as dropped only when no relation has its name any more. Before, a migration could drop a busy table, create a view of that name and take another table too, and the test accepted it. The review of #22176 found this.\n",
"  - The lock test no longer lets a migration drop a busy table, give its name to a view and take another table too. Before, it took the busy table for gone. The review of #22176 found this. A table that is not busy may be replaced in that way beside the tables to which it points.\n")
a=s.index("`TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` has four more"); b=s.index("See Verification",a)
s=s[:a]+"`TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce` has six more cases. It refuses four: the busy table that a view replaces, a stronger lock given back, a drop of the busy table itself beside others, and a partitioned table without its partitions. It accepts two: a table that a view replaces, beside the table to which it points, and a dropped table with a name that `information_schema` has too. The control has one fact for both rules and looks the name up in every schema, as before. There the same test fails on those two (`@@CTL@@` on `scratch/INFRA-10507-lock-form-directory-control`, run `@@CRUN@@`). "+s[b:]
a=s.index("Chain: this stands on"); b=s.index("\n",a); s=s[:a]+s[b:].lstrip("\n")
s=s.replace("@@HEAD@@",head).replace("@@RUN@@",run)
if len(sys.argv)>2: s=s.replace("@@CTL@@",open(D+'l6k2.c').read()[:10]).replace("@@CRUN@@",sys.argv[2])
open(D+'out/lf_body2.md','w').write(s)
