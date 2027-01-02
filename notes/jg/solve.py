import re
D='/legion/scratch/tmp/fd/jg/'
def solve(name, f):
    s=open(D+name).read()
    n=[0]
    def one(m):
        n[0]+=1
        return f(n[0], m.group(1), m.group(2))
    out=re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n', one, s, flags=re.S)
    assert '<<<<<<<' not in out and '>>>>>>>' not in out
    open(D+'x.'+name,'w').write(out); print(name, n[0])
solve('README.md', lambda i,o,g: g+o)
solve('retired_indexes_test.go', lambda i,o,g: g.replace('"public.issues_rank_order", ', '"public.issues_rank_order", "public.events_repo_project", '))
def classes(i,o,g):
    g=g.replace('Parents: from{repositoryOf}','OfRepository: true')
    return g
solve('row_security_classes.go', classes)
def mig(i,o,g):
    line=[l for l in o.splitlines(True) if 'project_role_holder_marks' in l]
    assert len(line)==1
    return line[0]+g
solve('row_security_migrations.go', mig)
solve('row_security_table.go', lambda i,o,g: o+'//\n'+g)
