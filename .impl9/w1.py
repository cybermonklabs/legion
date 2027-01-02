import sys,re
sys.path.insert(0,"/legion/scratch/tmp/impl9")
from ed import F
R='/legion/scratch/tmp/impl9/w2/packages/envoy/internal/dispatch/store/'
T=['event_write_ids','comment_fallback_copies','outbox_role_undelivered_notes','session_projects_filled','anchor_artifact_spelling_fill','workflow_step_fill','meaning_vectors_stale_sweep','server_process_search_upkeep','server_process_session_recording']
def droplines(p,names,pat):
    f=F(p,R); L=f.t.split('\n'); k=[l for l in L if not any(re.match(pat.replace('@',n),l) for n in names)]
    print(p,len(L)-len(k)); f.t='\n'.join(k); f.save()
droplines('row_security_classes.go',T,r'\t"@":\s')
droplines('table_statements.txt',T,r'@ ')
droplines('testdata/standing_tables.txt',T,r'@$')
f=F('row_security_content.go',R)
f.sub('"comment_deliveries", "comment_fallback_copies",','"comment_deliveries",').sub('"embeddings", "event_write_ids", "events"','"embeddings", "events"').sub('"github_snippet_refs", "server_process_session_recording",','"github_snippet_refs",').save()
f=F('row_security_direct_posts.go',R)
f.sub('"comment_blocks", "comment_fallback_copies", "comment_mentions"','"comment_blocks", "comment_mentions"')
f.sub('''		change(name, func(table *RowSecurityTable) {
			table.Class, table.EachTarget, table.KeysOfParent = RowSecurityLink, true, true
			table.giveTargets(name, secondProjectsOf(table.Parents))
		})
''','''		change(name, func(table *RowSecurityTable) { table.takeKeysOfComment(name) })
''')
f.sub('''func (l RowSecurityList) holdDirectPosts() bool''','''func (t *RowSecurityTable) takeKeysOfComment(name string) {
	t.Class, t.EachTarget, t.KeysOfParent = RowSecurityLink, true, true
	t.giveTargets(name, secondProjectsOf(t.Parents))
}

func (l RowSecurityList) holdDirectPosts() bool''').save()
f=F('row_security_migrations.go',R)
f.sub('''var droppedTables = RowSecurityList{
''','''var droppedTables = RowSecurityList{
	"anchor_artifact_spelling_fill": {Class: RowSecurityServer, Holds: "how many comments and asks of all projects a fill rewrote"},
	"meaning_vectors_stale_sweep": {Class: RowSecurityServer, Holds: "the item that a sweep reached"},
	"outbox_role_undelivered_notes": {Class: RowSecurityServer, Holds: "an event, its issue and its role, until a notice names it"},
	"server_process_session_recording": {Class: RowSecurityServer, Holds: "a server process, and whether it records who uses a session", Surface: "content", Activated: true},
''')
f.sub('''// contentInstalledRegistry is the registry that the installed''','''// droppedAfterTheirRules are the tables whose rules later files changed before a migration dropped them, with the last rule of
// each. withTablesDroppedLater puts them back for the renderers of those files.
var droppedAfterTheirRules = func() RowSecurityList {
	stamped := GeneratorMarks{onePlan: true, primaryKeyRead: true}
	copies := RowSecurityTable{
		Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Surface: "content", Activated: true, GeneratorMarks: stamped,
	}
	keepEntryBeforeDirectPosts("comment_fallback_copies", copies)
	copies.takeKeysOfComment("comment_fallback_copies")
	return RowSecurityList{
		"comment_fallback_copies": copies,
		"event_write_ids": {
			Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "content", Activated: true, GeneratorMarks: stamped,
		},
	}
}()

func withTablesDroppedLater(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	maps.Copy(classes, cloneRowSecurityClasses(droppedAfterTheirRules))
	return classes
}

// contentInstalledRegistry is the registry that the installed''')
f.sub('''	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
''','''	for _, dropped := range []RowSecurityList{droppedTables, droppedAfterTheirRules} {
		for name, table := range dropped {
			if table.Surface == "content" {
				names = append(names, name)
			}
		}
	}
''').save()
f=F('row_security_reply_previews_migrations.go',R)
f.sub('classes := beforeEventTypes(cloneRowSecurityClasses(source), milestoneRecordType)','classes := beforeEventTypes(withTablesDroppedLater(source), milestoneRecordType)').save()
f=F('row_security_one_plan.go',R)
f.sub('''	return function == "answer_agreements_row_security_stamp()"
''','''	return slices.Contains([]string{
		"answer_agreements_row_security_stamp()", "comment_fallback_copies_row_security_stamp()", "event_write_ids_row_security_stamp()",
	}, function)
''').save()
# tests
f=F('catalog_seed_test.go',R); f.cut('	"comment_fallback_copies": {\n','	"comments": {\n').save()
f=F('content_policy_probe_test.go',R); f.cut('	case "comment_fallback_copies":\n','	case "message_deliveries":\n').save()
f=F('content_required_parents_test.go',R)
f.cut('			table: "comment_fallback_copies", project','			table: "document_search", project').cut('			table: "event_write_ids", project','			table: "issue_facts", project').save()
f=F('content_surface_test.go',R)
f.sub('"embeddings", "event_write_ids", "handoffs"','"embeddings", "handoffs"').sub('"comment_blocks", "comment_fallback_copies", "comment_list_marks"','"comment_blocks", "comment_list_marks"')
f.t=re.sub(r'\n\t+"(comment_fallback_copies|event_write_ids)": [^\n]*','',f.t); f.save()
f=F('row_security_below_comment_test.go',R); f.t=re.sub(r'\n\t"comment_fallback_copies": [^\n]*','',f.t); f.save()
f=F('row_security_content_test.go',R)
f.sub('"route_roster_session_projects", "session_projects_filled"}','"route_roster_session_projects"}').sub('comment_blocks comment_fallback_copies comment_list_marks','comment_blocks comment_list_marks').sub('"events event_write_ids going_requests','"events going_requests').save()
f=F('row_security_direct_posts_test.go',R); f.sub('"comment_blocks", "comment_fallback_copies", "comment_mentions"','"comment_blocks", "comment_mentions"').save()
f=F('row_security_late_parents_test.go',R)
f.sub('''	{
		children: []string{"event_write_ids"},
		parents:  []string{"issues"},
		why:      "the event that the row names holds the same issue by a foreign key",
	},
''','').sub('children: []string{"comment_fallback_copies", "going_request_posts",','children: []string{"going_request_posts",').sub('"a copy, a post of a Going request','"a post of a Going request').save()
f=F('row_security_lock_inputs_test.go',R); f.sub('{Table: "comment_fallback_copies", Rows:','{Table: "comment_mentions", Rows:').save()
f=F('store_test.go',R); f.sub('		"server_process_session_recording",\n','').save()
