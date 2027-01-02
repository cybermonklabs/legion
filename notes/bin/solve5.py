"""usage: solve5.py <tree of merge-tree> <main> <working copy>: writes the solved merge; the migrations keep their old numbers"""
import re,subprocess,sys,os
G='/legion/repos/github.com/cybermonklabs/legion/.git'; S='packages/envoy/internal/dispatch/store/'
T,N,W=sys.argv[1:]
def show(r,f): return subprocess.run(['git','--git-dir='+G,'show',f'{r}:{S}{f}'],check=True,capture_output=True,text=True).stdout
H=re.compile(r'<<<<<<< .*?\n(.*?)=======\n(.*?)>>>>>>> .*?\n',re.S)
DROP=['repo_projects','project_role_holder_marks','doc_conditional_edit_queue','ci_loss_interior_scan','merge_bot_runner_events','merge_bot_runner_events_parked','merge_bot_runner_event_positions','merge_bot_runner_event_failures']
new={}
def edit(f,*prs,base=None):
    t=new.get(f) or show(base or T,f)
    for a,b in prs: assert t.count(a)==1,(f,t.count(a),a[:80]); t=t.replace(a,b)
    new[f]=t
def classes(a,b):
    a=a.replace('Parents: from{repositoryOf}','OfRepository: true'); assert not any(f'"{d}"' in a for d in DROP),a
    keys=lambda s:[re.match(r'\s*"(\w+)"',l)[1] for l in s.splitlines()]; assert keys(a)==keys(b),(keys(a),keys(b)); return a
t=H.sub(lambda m:classes(*m.groups()),show(T,'row_security_classes.go')); assert 'repositoryOf' not in t; new['row_security_classes.go']=t
new['testdata/lock_form_migrations.txt']=H.sub(lambda m:m[1]+m[2],show(T,'testdata/lock_form_migrations.txt'))
edit('row_security_content.go',
 ('\tmaps.Copy(contentMigrationRegistry, droppedTables)\n',''),
 ('''	names := slices.Clone(contentRelations)
	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}
''','''	return slices.DeleteFunc(slices.Clone(contentRelations), func(name string) bool {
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
'''))
edit('row_security_sql.go',
 ('	classes := contentSQLRegistry()\n	for _, name := range contentStampedLater {\n','	classes := contentSQLRegistry()\n	maps.Copy(classes, droppedTables)\n	for _, name := range contentStampedLater {\n'),
 ('rowSecuritySQL(classes, contentSQLTables())','rowSecuritySQL(classes, contentMigrationTables())'))
edit('row_security_policies.go',('range contentSQLTables() {','range contentMigrationTables() {'))
edit('row_security_insert_pass.go',
 ('	sql, err := insertPassSQL(contentNewestRegistry())\n','	classes := contentNewestRegistry()\n	maps.Copy(classes, droppedTables)\n	sql, err := insertPassSQL(classes)\n'),
 ('import (\n	"regexp"\n','import (\n	"maps"\n	"regexp"\n'))
new['row_security_edit_queue.go']='''package store

import "strings"

const keyFillLeavesHead = `HEAD`

// RowSecurityKeyFillLeavesSQL takes two tables off the key fill, and renders the propagation of artifacts without the one
// of them that took keys from it. The trigger stays as 20270101125500_insert_pass made it.
func RowSecurityKeyFillLeavesSQL() (string, error) {
	classes := contentNewestRegistry()
	sql, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	function, _, _ := strings.Cut(sql, "create or replace trigger ")
	return keyFillLeavesHead + function, err
}
'''
old=show(T,'migrations/20270101051001_key_fill_leaves_two_tables.up.sql'); head=old[:old.index('create or replace function')]
assert '`' not in head
new['row_security_edit_queue.go']=new['row_security_edit_queue.go'].replace('HEAD',head)
g='row_security_generated_functions_test.go'; new[g]=show(N,g)
edit(g,('		RowSecurityInsertPassSQL,\n','		RowSecurityInsertPassSQL,\n		RowSecurityKeyFillLeavesSQL,\n'),
 ('''		statements = append(statements, "alter function public."+function+onePlanSettings)
	}
	return statements
}
''','''		statements = append(statements, "alter function public."+function+onePlanSettings)
	}
	return onStandingTables(statements)
}

func onStandingTables(statements []string) []string {
	return slices.DeleteFunc(statements, func(statement string) bool {
		for name := range droppedTables {
			if strings.Contains(statement, name) {
				return true
			}
		}
		return false
	})
}
'''))
edit('row_security_stamp_comparison_test.go',('				changeRow(t, database, down)\n','				for _, function := range onStandingTables(statedFunctions(t, down)) {\n					changeRow(t, database, function)\n				}\n'))
edit('row_security_materialize_test.go',('	matchCoverageStamps(t)\n	matchIssueListStamps(t)\n','	leaves, err := RowSecurityKeyFillLeavesSQL()\n	if err != nil {\n		t.Fatal(err)\n	}\n	matchContentMigration(t, "migrations/20270101051001_key_fill_leaves_two_tables.up.sql", leaves)\n	matchCoverageStamps(t)\n	matchIssueListStamps(t)\n'))
for f,s in new.items():
    assert '<<<<<<<' not in s and '>>>>>>>' not in s,f; open(f'{W}/{S}{f}','w').write(s)
if os.path.exists(f'{W}/{S}table_classes.txt'): os.remove(f'{W}/{S}table_classes.txt')
print('solved',len(new))
