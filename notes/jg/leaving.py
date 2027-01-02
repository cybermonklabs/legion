D='/legion/scratch/tmp/fd/jg/'
s=open(D+'x.README.md').read()
old="The migration that drops it also deletes its row in `key_fills`: no release knows the row after that, so nothing would end it once a restore had opened it again.\n"
new="""Its row in `key_fills` stays, as ended, until the rollback floor is a release that walks the table no more.
A server of an older release adds a missing row again, at its start or when its fill reaches the step, and its fill then tries the dropped table and stops with SQLSTATE 42P01.
Once no such release can run, a migration deletes the row, because nothing would end it once a restore had opened it again.
"""
assert s.count(old)==1
open(D+'x.README.md','w').write(s.replace(old,new))
