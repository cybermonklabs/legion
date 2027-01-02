p='/legion/scratch/tmp/fd/bin/real.py'; s=open(p).read()
a=s.index("t=show(tree,S+'README.md')"); b=s.index("t=show(L,S+'content_surface_test.go')")
new='''E='packages/envoy/'
def ours(t): return re.sub(r'<<<<<<< .*?\\n(.*?)=======\\n.*?>>>>>>> .*?\\n',lambda m:m.group(1),t,flags=re.S)
t=ours(show(tree,S+'README.md'))
for l in ('Once `20270101051002_drop_doc_conditional_edit_queue` has run','locks no other table that stays','No release from the rollback floor on reads that index'): assert t.count(l)==1,l
new[S+'README.md']=t
B='docs/site/src/content/docs/dispatch/server/backfills.md'; t=show(tree,B)
m=re.search(r'A server that records each use registers that in `server_process_session_recording`.*?\\nThe record of a session\\'s use comes with the release that brings the fill, and the graph\\'s triggers in a later one\\.\\n',t,re.S); assert m and m.group(0).count('\\n')==2
new[B]=t.replace(m.group(0),"Each build from the rollback floor on records each session's use, and the graph's triggers come in a later release.\\n")
new[E+'cmd/dispatch/twobuild_outbox_roll_test.go']=show(L,E+'cmd/dispatch/twobuild_outbox_roll_test.go')
F=E+'cmd/dispatch/outbox_stored_comments_test.go'; t=show(tree,F)
t=once(t,"`select pg_backend_pid() from pg_advisory_xact_lock($1)`, outboxMarkLock)","`select pg_backend_pid() from pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`)`, pgx.QueryExecModeSimpleProtocol)")
new[F]=once(t,"// is let go. A meaning graph that a server builds waits for blocker's transaction too, as\\n// concurrent index builds wait for every older one, and is no record.\\n","// is let go.\\n")
F=E+'internal/dispatch/api/tests/issuestate/issue_role_holders_test.go'; t=show(L,F)
t=once(t,"again, which changes nothing: neither marks the issue's project in\\n// project_role_holder_marks, and no pair it stores has daemon_proven true.","again, which changes nothing. No pair it stores has daemon_proven true.")
i=t.index('func requireNoRoleHolderMark('); j=t.index('\\n}\\n',i)+4; t=t[:i]+t[j:]
t,n=re.subn(r'\\trequireNoRoleHolderMark\\(.*\\)\\n','',t); assert n==3,n
new[F]=subprocess.run(['gofmt'],input=t,capture_output=True,text=True,check=True).stdout
'''
s=s[:a]+new+s[b:]
s=s.replace("print(c)\n","print(c)\nopen('/legion/scratch/tmp/fd/real.files','w').write('\\n'.join(sorted(new))+'\\n')\n")
open(p,'w').write(s)
