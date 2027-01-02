"""usage: solve8.py <dir> <dir of my old files>: the conflicts of eb6c643b with main 593c6ae2, after the generator's move"""
import re,sys
R=sys.argv[1]+'/packages/envoy/internal/dispatch/store/'; OLD=sys.argv[2]+'/'
C=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def rd(p): return open(p).read()
def conflicts(f,pick,n):
    t=rd(R+f); assert len(C.findall(t))==n,(f,len(C.findall(t))); i=iter(range(n)); t=C.sub(lambda m:pick(next(i),m[1],m[2]),t); assert '<<<<<<<' not in t and '>>>>>>>' not in t; open(R+f,'w').write(t)
def sub(f,*prs):
    t=rd(R+f)
    for a,b in prs: assert t.count(a)==1,(f,t.count(a),a[:80]); t=t.replace(a,b)
    open(R+f,'w').write(t)
def func(t,head,end='\n}\n'):
    i=t.index(head); j=t.index(end,i)+len(end); return i,j
def moved(i,a,b):
    if i==0: assert b==''; return ''
    assert b.startswith('func heldRelationLockErrors('); return a[a.rindex('func heldRelationLockErrors('):]
conflicts('migration_lock_forms_test.go',moved,2)
old=rd(OLD+'migration_lock_forms_test.go'); f='migration_lock_forms_generator_test.go'; t=rd(R+f)
for head,ohead in (('// alone names what is wrong','func (l lockTrace) busyBesideDrops('),('// TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce runs','// TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce runs')):
    i,j=func(t,head); oi,oj=func(old,ohead)
    if 'busyBesideDrops' in ohead: oj=func(old,'// alone names what is wrong')[1]
    t=t[:i]+old[oi:oj]+t[j:]
open(R+f,'w').write(t)
def empty(i,a,b): assert b=='' ; return ''
conflicts('row_security_content.go',empty,2+1 if len(C.findall(rd(R+'row_security_content.go')))==3 else len(C.findall(rd(R+'row_security_content.go'))))
conflicts('row_security_sql.go',empty,1)
conflicts('row_security_one_plan.go',lambda i,a,b:b+'\tmaps.Copy(classes, droppedTables)\n',1)
M='row_security_migrations.go'
sub(M,('\tclasses := contentSQLRegistry()\n\tstatements, err := rowSecuritySQL(classes, contentSQLTables(), contentStampedLater...)\n','\tclasses := contentSQLRegistry()\n\tmaps.Copy(classes, droppedTables)\n\tstatements, err := rowSecuritySQL(classes, contentMigrationTables(), contentStampedLater...)\n'),
 ('''func contentSQLTables() []string {
	names := slices.Clone(contentRelations)
	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}
''','''func contentSQLTables() []string {
	return slices.DeleteFunc(slices.Clone(contentRelations), func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}

func contentMigrationTables() []string {
	names := contentSQLTables()
	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
	return names
}
'''),
 ('''var droppedTables = RowSecurityList{
	"search_builtin_ranking": {''','''var droppedTables = RowSecurityList{
	"doc_conditional_edit_queue": {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Surface: "content", Activated: true},
	"project_role_holder_marks": {Class: RowSecurityProject, Placed: projectsOwn, Surface: "content", Activated: true},
	"search_builtin_ranking": {'''),
 ('\tdelete(classes, "check_ins")\n\tmaps.Copy(classes, droppedTables)\n','\tdelete(classes, "check_ins")\n'))
f='row_security_edit_queue.go'; t=rd(R+f); assert t.startswith('package store\n'); open(R+f,'w').write('//go:build testhooks\n\n'+t)
print('solved')
