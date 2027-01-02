# m11.py <directory with the files of the tree with conflict markers> <out dir>: solves the conflicts of the join with the chain of 2 January
import re,subprocess,os,sys
C='/legion/scratch/tmp/impl9/clone'; T=sys.argv[1]; X=sys.argv[2].rstrip('/')+'/'
S='packages/envoy/internal/dispatch/'; M='packages/envoy/cmd/dispatch/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def show(p): return open(T.rstrip('/')+'/'+p).read()
def put(p,t):
    assert '<<<<<<<' not in t and '>>>>>>> ' not in t,p; os.makedirs(os.path.dirname(X+p),exist_ok=True); open(X+p,'w').write(t); print('solved',p)
def sub(a,b,t,n=1): assert t.count(a)==n,(a[:90],t.count(a)); return t.replace(a,b)
def cut(t,a,b): i=t.index(a); j=t.index(b,i); return t[:i]+t[j:]
def res(p,fn,after=lambda t:t):
    t=show(p); h=pat.findall(t); assert h,p
    out=fn(h); assert len(out)==len(h),(p,len(h)); it=iter(out); put(p,after(pat.sub(lambda m:next(it),t)))
def edit(p,fn): put(p,fn(show(p)))

# one lease caller fewer on each side: 49 callers, 139 connections
res('docs/site/src/content/docs/dispatch/running-dispatch.md',lambda h:[sub('the anchor artifact spelling fill, ','',sub('All 50 lease','All 49 lease',sub('| 140 | 50 |','| 139 | 49 |',h[0][1])))])
edit('docs/testing/the-test-connection-budget.md',lambda t:sub('8 processes × 141 connections','8 processes × 140 connections',sub('= 1151.','= 1143.',sub('(1143), `PoolBudget` gives each process 140','(1135), `PoolBudget` gives each process 139',t))))
edit(S+'testlimits/testlimits.go',lambda t:sub('8 x 141 test','8 x 140 test',sub('connections = 1151 to','connections = 1143 to',t)))
edit('packages/envoy/infra/docs/gcp-dispatch-inputs.md',lambda t:sub('`ConnectionsPerProcess` connections (140)','`ConnectionsPerProcess` connections (139)',t))
edit('packages/envoy/infra/gcp/dispatch_connections_test.go',lambda t:sub('opens 108\n','opens 107\n',sub('as set, 114.','as set, 113.',sub('require.Equal(t, 108, dispatchRoleDemand','require.Equal(t, 107, dispatchRoleDemand',t))))
edit('packages/envoy/infra/gcp/dispatch_roles.go',lambda t:sub('dispatchConnectionsPerPod = 140','dispatchConnectionsPerPod = 139',sub('dispatchWorkerLeaseCallers = 50','dispatchWorkerLeaseCallers = 49',t)))
edit(S+'store/pool_leases.go',lambda t:sub('at most 140 connections','at most 139 connections',sub('const LeasePoolSize = 50','const LeasePoolSize = 49',t)))
edit(S+'store/role_pools_test.go',lambda t:sub(', 140, 50}',', 139, 49}',sub('opens 108 connections','opens 107 connections',sub('beside it, 114.','beside it, 113.',sub('got != 108 {','got != 107 {',sub('want 108"','want 107"',t)))),4))
edit('packages/envoy/.changes/unreleased/INFRA-10507-finished-fills-Removed-20270102-043100.yaml',lambda t:sub('fewer: 140 at the default','fewer: 139 at the default',sub('with 50 in the lease pool','with 49 in the lease pool',t)))

def control(t):
    i=t.index('  await sql(`with removed as (\n'); e='    delete from server_process_session_recording r using removed where r.instance = removed.instance`);\n'; j=t.index(e)+len(e)
    return t[:i]+'  await sql(`delete from server_processes where instance = ${sqlLiteral(instance)}::uuid`);\n'+t[j:]
put('packages/dispatch/e2e/process-control.ts',control(show('packages/dispatch/e2e/process-control.ts')))

res(M+'coverage_counts_test.go',lambda h:['\t\t"server_processes",\n'])
res(S+'store/storetest/upkeep_clock.go',lambda h:['\t"server_processes",\n'])
res(M+'embed_queue_registration_test.go',lambda h:[sub('owner_lock_protocol)','owner_lock_protocol, schema_version)',sub("interval '1 hour', $1)","interval '1 hour', $1, 25)",h[0][0]))])
res(M+'worker_alone_documents_multiprocess_test.go',lambda h:[sub('owner_lock_protocol)','owner_lock_protocol, schema_version)',sub("'{stale}', $1)","'{stale}', $1, 25)",h[0][0]))])
res(M+'worker_takeover_rig_multiprocess_test.go',lambda h:[sub('owner_lock_protocol)','owner_lock_protocol, schema_version)',sub("OwnerLockProtocol) + `)`","OwnerLockProtocol) + `, 25)`",h[0][0]))])
res(S+'embedqueue/active_test.go',lambda h:[h[0][0],h[1][0]],lambda t:sub("'{fingerprint}', 1, 1, ","'{fingerprint}', 25, 25, ",t,2))
res(S+'embedqueue/gate_answer_test.go',lambda h:[h[0][0]])
res(S+'embedqueue/lock_order_test.go',lambda h:[h[0][0]])
res(S+'store/key_fill_older_server_test.go',lambda h:[h[0][0]])
res(S+'store/sqlfunctions_generated.go',lambda h:[h[0][1]+h[0][0]])
def statements(h):
    mine={l.split(' ')[0]:l for l in h[0][0].splitlines(True)}
    return [''.join(mine[l.split(' ')[0]] if l.split(' ')[0] in ('server_process_search_upkeep','server_process_session_recording') else l for l in h[0][1].splitlines(True))]
res(S+'store/table_statements.txt',statements)
res(S+'upkeep/gate_test.go',lambda h:[x[0] for x in h],lambda t:sub("(instance, commit, owner_lock_protocol) values ($1, 'later', 1)","(instance, commit, owner_lock_protocol, schema_version) values ($1, 'later', 1, 25)",t))

P=S+'processes/'
res(P+'BUILD.bazel',lambda h:['        "earlier_release_facts_test.go",\n        "fact_tables_test.go",\n',''])
HEAD='''// The database refuses registrations at protocol 0 (migration 20261221082654).
//
// What a build must know of the builds beside it is a column of server_processes, and the question
// ends when the rollback floor passes the release that added the column. The builds from the
// rollback floor on still read some of these facts from tables of their own, and take a process
// without its rows there for a build before the fact. So the database keeps those rows with the
// process's row (the triggers server_process_facts_kept, migration 20270101033000, and
// server_process_last_facts_kept, migration 20270102090200), and no code here names the tables.
'''
def proc(h):
    return [HEAD,sub('\tSearchUpkeep     bool\n','',h[1][1]),'','',sub(', &p.SearchUpkeep)',')',h[4][1]),'',sub(', SessionRecording)',')',h[6][1]),'','']
def procafter(t):
    t=sub('embedder_identity, coalesce(file_store, false),\n\tfrom server_processes','embedder_identity, coalesce(file_store, false)\n\tfrom server_processes',t)
    i=t.index('\t\twith registered as (\n\t\t\tinsert into server_processes'); j=t.index('on conflict (instance) do nothing`,\n',i)+len('on conflict (instance) do nothing`,\n')
    t=t[:i]+'''\t\tinsert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			going_run_shape)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, nullif($10::integer, 0))
		on conflict (instance) do update set heartbeat_at = now()`,
'''+t[j:]
    i=t.index('const deregisterStatement = `'); j=t.index('// RunPrune deletes',i)
    t=t[:i]+'const deregisterStatement = `delete from server_processes where instance = $1`\n\n'+t[j:]
    t=sub('''// PruneAge by the database's clock, with their registration rows (pruneStatement): what
// processes that died without deregistering left behind. A zero interval uses PruneInterval.
''','''// PruneAge by the database's clock: what processes that died without deregistering left behind.
// A zero interval uses PruneInterval.
''',t)
    i=t.index('const pruneStatement = `')
    return t[:i]+'''func prune(ctx context.Context, db execer) (int64, error) {
	pruned, err := db.Exec(ctx,
		`delete from server_processes where heartbeat_at < now() - make_interval(secs => $1)`, PruneAge.Seconds())
	return pruned.RowsAffected(), err
}
'''
def fixproc(t):
    # an empty hunk between two blank lines leaves one blank line too many
    return re.sub(r'\n\n\n+','\n\n',t)
res(P+'processes.go',proc,lambda t:fixproc(procafter(t)))

def ptests(h):
    w=sub(' || !got.SearchUpkeep','',sub(' and search upkeep','',sub('identity, a file store','identity and a file store',h[1][1])))
    keep=h[5][1]; i=keep.index("// A process whose heartbeat is past PruneAge is admitted again"); j=keep.index('func fleetReading(')
    k=keep[i:j].rstrip('\n')
    k=sub('''// Negative control: an admission that writes its rows of server_process_session_recording and
// server_process_search_upkeep in a statement before its server_processes row finds both there and
// writes neither, and with the prune first the process is then live without them.
''','''// Negative control: an admission that writes its rows of a fact table in a statement before its
// server_processes row finds them there and writes none, and with the prune first the process is then
// live without them. An admission writes its server_processes row alone, and the database the others.
''',k)
    a=k.index('\t\tif !searchUpkeepRowExists('); b=k.index('\t}\n}',a)
    k=k[:a]+'''\t\tvar kept bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from server_process_search_upkeep where instance = $1)
				and exists (select from server_process_session_recording where instance = $1 and session_recording = 1)`,
			registration.ID).Scan(&kept); err != nil {
			t.Fatalf("%s: read the process's last two facts: %v", order.name, err)
		}
		if !kept {
			t.Errorf("%s: the live process lacks its row of server_process_search_upkeep or of server_process_session_recording", order.name)
		}
'''+k[b:]
    assert k.endswith('\t}\n}')
    return ['@@FORMS@@',w,'@@GONE@@','@@GONE@@','@@GONE@@','}\n\n'+k[:-len('\t}\n}')]]
def ptafter(t):
    t=sub('@@FORMS@@}\n\n','',t)
    t=sub('@@GONE@@\t}\n','',t,3) if False else t
    # the hunks of these three ifs end before the closing brace that both sides share
    t=sub('@@GONE@@\t}\n','',t,3)
    i=t.index('// insertEarlierBuildProcess inserts'); j=t.index('// rolledBack runs change',i); t=t[:i]+t[j:]
    t=sub('''// Deregister deletes the row and the process's registration rows, and stops the heartbeat, so the
// process is neither live nor written again.
''','''// Deregister deletes the row and stops the heartbeat, so the process is neither live nor written
// again.
''',t)
    t=sub('''// The prune loop deletes the rows whose heartbeat the database dates more than ten minutes ago,
// each with the process's registration rows, and keeps every newer one, live or not, with its rows.
''','''// The prune loop deletes the rows whose heartbeat the database dates more than ten minutes ago, and
// keeps every newer one, live or not.
''',t)
    t=sub('''// prunedRow deletes every row of id, its registration rows with it, with Deregister's statement,
// as prune does once its heartbeat is PruneAge old. The outer delete is of the search upkeep
// registration through the removed server_processes row, so it affects one row where that
// registration was present.
''','''// prunedRow deletes the row of id with Deregister's statement, as prune does once its heartbeat is
// PruneAge old.
''',t)
    return t
res(P+'processes_test.go',ptests,ptafter)
edit(P+'fact_tables_test.go',lambda t:sub('1, 1, 2, 1, 1, SessionRecording)','1, 1, 2, 1, 1, 1)',t))
edit(P+'earlier_release_facts_test.go',lambda t:sub('owner_lock_protocol, legion_state_intake)','owner_lock_protocol, legion_state_intake, schema_version)',sub("'earlier', $1, $2, 1)","'earlier', $1, $2, 1, 25)",t)))
