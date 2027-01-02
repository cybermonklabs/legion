import re,sys
def sub(t,a,b,n=1):
    assert t.count(a)==n,(t.count(a),a); return t.replace(a,b)
p=sys.argv[1]; t=open(p).read()
t,n=re.subn(r'(?ms)^<<<<<<< [^\n]*\n.*?^=======\n(.*?)^>>>>>>> [^\n]*\n',r'\1',t); assert n==2
t=sub(t,'''func contentWithDirectPosts() RowSecurityList {
	classes := contentNewestRegistry()
	maps.Copy(classes, droppedTables)
	return classes
}

''','')
t=sub(t,'''		rendered, err := rowSecuritySQL(classes, contentMigrationTables())
''','''		classes = maps.Clone(classes)
		maps.Copy(classes, droppedTables)
		rendered, err := rowSecuritySQL(classes, contentMigrationTables())
''')
t=sub(t,'''	for _, name := range contentMigrationTables() {
		relation''','''	for _, name := range contentSQLTables() {
		relation''')
open(p,'w').write(t)
p=sys.argv[2]; t=open(p).read()
t,n=re.subn(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',r'\1\2',t); assert n==1
open(p,'w').write(t)
