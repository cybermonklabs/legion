D='/legion/scratch/tmp/fd/jg/'
def put(s,old,new):
    assert s.count(old)==1,(s.count(old),old[:80]); return s.replace(old,new)
s=open(D+'x.key_fill.go').read()
s=put(s,"""// the table left the key fill, its name is a view now, or a migration dropped it. It also takes the rows of such a table out of waits_for, because no
// batch walks over them again.
""","""// the table left the key fill, its name is a view now, or a migration dropped it. It also takes the rows of such a table out
// of waits_for, because no batch walks over them again.
""")
open(D+'x.key_fill.go','w').write(s)
r=open(D+'x.README.md').read()
r=put(r,"""Its row in `key_fills` stays, as ended, until the rollback floor is a release that walks the table no more.
A server of an older release adds a missing row again, at its start or when its fill reaches the step, and its fill then tries the dropped table and stops with SQLSTATE 42P01.
Until then the key fill ends the row again wherever a restore has opened it, because `droppedTables` names the table.
Once no such release can run, a migration deletes the row.
""","""Its row in `key_fills` stays, as ended, until the rollback floor is a release that walks the table no more, and a later migration deletes it.
Without the row, a server of an older release adds it again, at its start or when its fill reaches the step, and its fill then tries the dropped table and stops with SQLSTATE 42P01.
While the row stays, the key fill ends it again wherever a restore has opened it, because `droppedTables` names the table.
""")
open(D+'x.README.md','w').write(r)
