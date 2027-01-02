import re,sys
D='/legion/scratch/tmp/fd/'
seven='component_facts spec_sources event_write_ids project_privacy_acks embedding_window_states comment_fallback_copies doc_conditional_edit_queue'.split()
floor='project_role_holder_marks repo_projects merge_bot_runner_events merge_bot_runner_events_parked merge_bot_runner_event_failures merge_bot_runner_event_positions ci_loss_interior_scan'.split()
other='architecture_sources spec_check_run_reads outbox_role_undelivered_notes comment_send_request_keys agent_read_tokens machine_login_revocations merge_window_verdicts merge_window_post_attempts check_run_verdicts merge_bot_tree_checks github_read_claims search_term_queue search_term_stats search_term_totals refs_forms_owed block_grammar_owed refs_grammar_owed refs_store_forms_owed refs_result_forms_owed refs_decisions_forms_owed refs_decisions_forms_seed_owed refs_one_source_owed refs_one_source_seed_owed refs_one_source_seed_cursor anchor_artifact_spelling_fill meaning_vectors_stale_sweep workflow_step_fill session_projects_filled server_process_session_recording server_process_search_upkeep server_process_excerpts_owed_by_document server_process_fence_protocols server_process_keyword_spec_vectors server_process_mergeable_barriers server_process_rank_lock_order server_process_version_forms'.split()
for n in sys.argv[1:]:
    import json; raw=open(D+'art/fb_'+n+'/ev.jsonl',errors='replace'); s=''.join(json.loads(l).get('Output','') for l in raw if 'ZZ' in l or 'Output' in l)
    steps=[]; 
    for m in re.finditer(r'ZZSTEP ([^|\n]+)\|([^|\n]+)\|([^|\n]*)\|([^|\n]*)\|(\w+)',s):
        t=(m[1],m[2],set(m[3].split(',')),set(m[4].split(',')),m[5])
        if t not in steps: steps.append(t)
    print('=====',n,len(steps),'steps;',re.findall(r'ZZSTEPS (\d+)',s)[:1])
    order=[t[0] for t in steps]
    for name,group in (('seven',seven),('#20221',floor),('other',other)):
        for g in group:
            own=[t[0] for t in steps if t[1]==g]
            lock=[t[0] for t in steps if g in t[2] and t[1]!=g]
            read=[t[0] for t in steps if g in t[3] and t[1]!=g and t[0] not in lock]
            if own or lock or read or name!='other': print(f'{name:7} {g}: own step {own or "none"}; locked by {lock or "none"}; only named by {read or "none"}')
    last=max((order.index(x) for g in seven for x in [t[0] for t in steps if g in t[2] or g in t[3]] if x not in seven),default=None)
    if last is not None: print('last step that touches one of the seven beside its own:',order[last],'is step',last+1,'of',len(order))
    print('order up to 30:',order[:30])
