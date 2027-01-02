import subprocess,os
C='/legion/scratch/tmp/impl9/clone'; X='/legion/scratch/tmp/impl9/mx2/'; T=open('/legion/scratch/tmp/impl9/w2mt.out').readline().strip()
def ed(p,*pairs):
    t=subprocess.run(['git','-C',C,'show',f'{T}:{p}'],capture_output=True,text=True,check=True).stdout
    for a,b in pairs:
        assert t.count(a)==1,(p,a,t.count(a)); t=t.replace(a,b)
    os.makedirs(os.path.dirname(X+p),exist_ok=True); open(X+p,'w').write(t); print(p)
D='packages/envoy/internal/dispatch/'
ed(D+'store/testdata/dropped_schema.sql',('alter table outbox_role_undelivered_notes drop column message_id;\n',''))
ed('packages/envoy/cmd/dispatch/dropped_schema_test.go',('outbox_role_undelivered_notes|',''))
ed(D+'api/apitest/release_one_capture.go',("\t\"outbox_role_undelivered_notes\":  {Post: `$1->>'message_id'`, Of: `$1->>'message_id' is not null`},\n",''))
ed(D+'store/storetest/message_shapes.go',('\tnote := w.message(ShapeRoleUndeliveredNote','\tw.message(ShapeRoleUndeliveredNote'),('''	w.exec("the role-undelivered note", `
		insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at, posted_at, message_id)
		values (nextval('events_id_seq'), $1, $2, 'comment.created', 1, 'expired', now(), now(), $3)`, on.Role, on.IssueKey, note)
''',''))
ed('packages/envoy/cmd/dispatch/twobuild_release_one_private_test.go',('\treleaseOneExec(t, roll.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)\n',''))
