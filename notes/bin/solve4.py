"""usage: solve4.py <tree> <working copy>: writes the solved files of the fourth merge"""
import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; S='packages/envoy/internal/dispatch/store/'
T,W=sys.argv[1:]
show=lambda f: subprocess.run(['git','--git-dir='+G,'show',f'{T}:{S}{f}'],check=True,capture_output=True,text=True).stdout
H=re.compile(r'<<<<<<< .*?\n(.*?)=======\n(.*?)>>>>>>> .*?\n',re.S)
def one(t,f):
    assert len(H.findall(t))==1; return H.sub(lambda m:f(*m.groups()),t)
new={f:show(f) for f in ('migration_locks_test.go','request_role_first_run_test.go','table_statements.txt','row_security_content.go','row_security_materialize_test.go')}
def surface(a,b):
    out=a
    for n in ('"project_role_holder_marks", ','"doc_conditional_edit_queue", '): assert out.count(n)==1; out=out.replace(n,'')
    assert out.replace('"check_ins", ','')==b,'mine differs in more'
    return out
new['content_surface_test.go']=one(show('content_surface_test.go'),surface)
def classes(a,b):
    out=a.replace('Parents: from{repositoryOf}','OfRepository: true')
    assert out.replace('recordParent(recordEventTypes)',"rowOf(\"issues\", `t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'`)")==b,'mine differs in more'
    return out
new['row_security_classes.go']=one(show('row_security_classes.go'),classes); assert 'repositoryOf' not in new['row_security_classes.go']
new['row_security_one_plan.go']=one(show('row_security_one_plan.go'),lambda a,b:a.replace('slices.Concat(','withoutDroppedTables(slices.Concat(').replace('})\n','}))\n'))
for f,s in new.items():
    assert '<<<<<<<' not in s and '>>>>>>>' not in s,f; open(f'{W}/{S}{f}','w').write(s)
print('solved',len(new))
