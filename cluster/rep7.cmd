cd packages/daemon
go vet -tags e2e ./... > /work/out/vet.log 2>&1; echo "vet $?"; grep -v '^#\|downloading' /work/out/vet.log | cut -c1-220 | head -40
T=$(cat internal/daemon/{rank_order_test,rank_order_read_test,unread_rank_order_test,boot_rank_order_test,readback_rank_bus_test,controller_tick_reread_test,controller_tick_foreign_blocker_test,admission_liveness_test,owed_pass_test,hold_place_test,task_backlog_reopen_test,task_backlog_stop_test,hidden_child_test,unread_close_orders_test,verified_root_parent_todo_test,outbox_tree_cleanup_test,ancestor_tree_test,dispatch_copy_test,issue_row_read_test,issue_reconcile_test,stop_linked_root_asked_todo_test,readmission_failure_window_test,boot_catch_up_hold_test}.go | grep -oE '^func Test[A-Za-z0-9_]+' | sed 's/func //' | sort -u | paste -sd'|')
echo "$T" | tr '|' '\n' | wc -l
go test ./internal/daemon -vet=off -gcflags=-e -count=1 -timeout 30m -json -run "^($T)\$" > /work/out/daemon.json 2>/work/out/daemon.err; echo "daemon $?"
cat > /work/out/sum.py <<'P'
import json,sys
src,n=sys.argv[1],int(sys.argv[2])
out={};bad=[];pk={}
for l in open(src,errors='replace'):
    try: e=json.loads(l)
    except Exception: continue
    k=(e.get('Package') or e.get('ImportPath'),e.get('Test'))
    a=e['Action']
    if a in('output','build-output'): out.setdefault(k,[]).append(e['Output'])
    elif a in('fail','pass') :
        if e.get('Test') is None: pk[k[0]]=(a,e.get('Elapsed'))
        elif a=='fail': bad.append(k)
print(pk); print(len(bad),'failed')
for (i,t),v in out.items():
    if t is None and any('_test.go:' in x or 'undefined' in x or 'panic' in x for x in v): print(i, ''.join(v)[:5000])
with open(src+'.fails','w') as f:
    for k in bad: f.write('### %s %s\n%s\n'%(k[0],k[1],''.join(out.get(k,[]))))
for k in bad[:n]:
    print('###',k[0].split('/')[-1],k[1]); print(''.join(x for x in out.get(k,[]) if not x.startswith('=== ') and not x.startswith('{') and not x.startswith('time='))[:600])
P
python3 /work/out/sum.py /work/out/daemon.json 70
