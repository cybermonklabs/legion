import re,subprocess,os
d='/legion/scratch/tmp/fd/w2/n/'
def sub(path,pairs):
    p=d+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
q='doc_conditional_edit_queue'
s=open(d+'drop_project_role_holder_marks_test.go').read()
s=s.replace('''// TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks runs the step that a release before the drop still has for
// project_role_holder_marks, in a server that ends in the pause after a try that missed the table. The control is the row
// with done_at alone: the first try misses the table, and the fill stays stopped.
''','''// TestAnEarlierReleasesKeyFillPassesOverTheDroppedQueue runs the step that a release before the drop still has for
// doc_conditional_edit_queue, in a server that ends in the pause after a try that missed the table. The control is the row
// with done_at alone: the first try misses the table, and the fill stays stopped.
''')
s=s.replace('func TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks(','func TestAnEarlierReleasesKeyFillPassesOverTheDroppedQueue(')
s=s.replace('const table = "project_role_holder_marks"','const table = "'+q+'"')
a='\tclasses := cloneRowSecurityClasses(RowSecurityClasses)\n\tclasses[table] = droppedTables[table]\n'; assert s.count(a)==1
s=s.replace(a,'\tclasses := withEditQueue(RowSecurityClasses)\n'); assert 'marks' not in s.lower(), [l for l in s.splitlines() if 'marks' in l.lower()]
open(d+'drop_doc_conditional_edit_queue_test.go','w').write(s)
sub('row_security_generated_functions_test.go',[
 ('\t\t\treturn stamp + asks + artifacts, err\n\t\t},\n','\t\t\treturn stamp + asks + artifacts, err\n\t\t},\n\t\tRowSecurityEditQueueKeysEndSQL,\n'),
 ('\t\treturn strings.Contains(statement, "answer_agreements_row_security_stamp")\n','\t\treturn strings.Contains(statement, "answer_agreements_row_security_stamp") || strings.Contains(statement, "'+q+'_row_security_stamp")\n')])
sub('row_security_materialize_test.go',[('\t\treplyPreviewKeysMigration:            RowSecurityReplyPreviewsSQL,\n','\t\treplyPreviewKeysMigration:            RowSecurityReplyPreviewsSQL,\n\t\t"20270103090000_key_fill_leaves_edit_queue": RowSecurityEditQueueKeysEndSQL,\n')])
sub('row_security_stamp_comparison_test.go',[('\t\t\t\tchangeRow(t, database, down)\n','\t\t\t\tfor _, function := range statedFunctions(t, down) {\n\t\t\t\t\tif !strings.Contains(function, "'+q+'") {\n\t\t\t\t\t\tchangeRow(t, database, function)\n\t\t\t\t\t}\n\t\t\t\t}\n')])
sub('content_surface_test.go',[(' "'+q+'",',''),('\t"'+q+'":   "queued = queued + 1",\n','')])
sub('row_security_content_test.go',[(' '+q+' ',' ')])
sub('inactive_writes_test.go',[(open(d+'inactive_writes_test.go').read()[(lambda t:t.index('\tfor _, row := range []struct {\n\t\tid, state string'))(open(d+'inactive_writes_test.go').read()):].split('\n}\n',1)[0]+'\n','')])
sub('reset.ts',[('  "github_read_claims",\n',''),('  "merge_bot_tree_checks",\n','')])
sub('testdata/lock_form_migrations.txt',[('20270101222820_search_tables_closed.up.sql\n','20270101222820_search_tables_closed.up.sql\n20270103090001_drop_doc_conditional_edit_queue.up.sql\n20270103090002_drop_merge_bot_tree_checks.up.sql\n20270103090003_drop_github_read_claims.up.sql\n')])
sub('README.md',[
 ('The rows of `check_ins`, `embedding_issue_sources`, `project_role_holder_marks` and `search_coverage_issues` have such equal times too: a migration writes the rows of `check_ins` and `project_role_holder_marks`,','The rows of `check_ins`, `doc_conditional_edit_queue`, `embedding_issue_sources` and `search_coverage_issues` have such equal times too: a migration writes the rows of `check_ins` and `doc_conditional_edit_queue`,'),
])
subprocess.run(['gofmt','-w']+[d+f for f in os.listdir(d) if f.endswith('.go')],check=True)
