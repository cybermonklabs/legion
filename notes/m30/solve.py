import re
D='/legion/scratch/tmp/fd/m30/'
def parts(s):
    return re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def solve(f,fn):
    s=open(D+f).read(); rx=parts(s); assert len(rx.findall(s))==1,f
    s=rx.sub(lambda m:fn(m.group(1),m.group(2)),s); assert '<<<<<<<' not in s and '>>>>>>>' not in s
    open(D+'out/'+f,'w').write(s)
solve('README.md',lambda a,b:a+b)
def kf(a,b):
    i=a.index("so the migration does not delete the row."); head=a[:a.index("// step out of the fill ends the step's row in a migration:")]
    return head+"""// step out of the fill ends the step's row in a migration: it sets started_at and done_at, and inserts the row where there
// is none. An older server passes over a step only where the row has both (prepareKeyFill). Every row without a done_at
// keeps the fill from being done, and an older server adds a missing row again at each start (NameKeyFillSteps), so the
// migration does not delete the row.
"""
solve('key_fill_background.go',kf)
solve('retired_indexes_hooks_test.go',lambda a,b:a)
solve('retired_indexes_test.go',lambda a,b:a.replace('"public.issues_rank_order", ','"public.issues_rank_order", "public.events_repo_project", '))
solve('row_security_classes.go',lambda a,b:a)
