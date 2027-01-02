import sys
p=sys.argv[1]+'/packages/envoy/internal/dispatch/store/README.md'; t=open(p).read()
a='A rollback to the rollback floor or a later release needs neither file: each of those releases runs on the functions that the migrations leave.\n'
assert t.count(a)==1
t=t.replace(a,"Do not run `20270101125500_insert_pass.down.sql` after that drop either: it ends without an error and puts back a function that writes to the dropped table, so each later change of a document's project or owner fails with SQLSTATE `42P01`.\nA rollback to the rollback floor or a later release needs none of the three files: each of those releases runs on the functions that the migrations leave.\n")
open(p,'w').write(t)
