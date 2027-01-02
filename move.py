import re,sys,pathlib
root=pathlib.Path(sys.argv[1])/'packages/daemon/internal/daemon'
files='''architect_world_live composed_workflows_cancel_last_task_live controller_feeds_combined event_progress goal_check_live goal_context_reader_live goal_context_recovery_live handoff_records_live linked_root_dispatch_unlink native_reopen_grant native_root_reopen_live owner_steps_client_live owner_steps_live pod_hold_mixed project_release_kind_live provider_capacity_native_slot reason_802_two_generation task_backlog_reopen task_cancellation_history task_ci_retro_merger task_finished task_grouped_return_outage task_wait_two_holders tasks_attestation tasks_findings tasks_one_task_release verified_child_reopen_order composed_workflows_return_lifecycle_live whole_lists_scratch_dispatch'''.split()
special=('default-repository','/whoami','/text"','/inbox','/me/replies','/retract','/handoffs','/events?','dispatchtest')
for f in files:
    p=root/(f+'_test.go'); s=p.read_text(); out=[]
    for i,l in enumerate(s.split('\n'),1):
        if '"/api/v1/' in l and not any(x in l for x in special):
            l=l.replace('"/api/v1/','"/api/v2/')
            if 'MethodPost, "/api/v2/issues",' in l: print('FORCE?',f,i,l.strip()[:150])
        elif '/api/v1' in l: print('LEFT',f,i,l.strip()[:150])
        out.append(l)
    p.write_text('\n'.join(out))
