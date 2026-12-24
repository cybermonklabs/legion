package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestE7BlockerPolicyRunsBeforeServing(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"migrate", "step-off", "step-on"} {
		t.Run(mode, func(t *testing.T) {
			db := storetest.Open(t)
			env := stepEnvironment(t, db)
			migrateSQL(t, db, migrateProject+`
				insert into issues(key, project_key, number, title, status, labels, created_by, rank)
				values('REL-2', 'REL', 2, 'Waiting issue', 'todo', array['legion'], '{"kind":"user","id":"operator@example.com"}', 'V');
				insert into issue_links(issue_key, kind, target_key) values('REL-2','blocked_by','REL-1');
				insert into work_records(issue_key, record_revision) values('REL-1',1);
				insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
				values('REL-1',1,1,'repository','[{"repo":"acme/widgets","number":17,"task_id":"a"}]');
				insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
				values('REL-1','acme/widgets',17,'a','merged',repeat('a',40),'main',true);`)
			const eligibility = `select eligible from issue_eligibility where issue_key='REL-2'`
			if migrateRead[bool](t, db, eligibility) {
				t.Fatal("fixture is already eligible with the close-only policy")
			}
			if mode == "step-on" {
				// A receipt for this build must not stand in for the current project list.
				releaseResult(t, env, 0, "", "migrate")
			}
			env["DISPATCH_BLOCKER_MERGE_ENDS_WAIT_PROJECTS"] = "REL"
			if mode == "migrate" {
				releaseResult(t, env, 0, "", "migrate")
			} else {
				if mode == "step-off" {
					delete(env, "DISPATCH_MIGRATE_STEP")
				}
				waitReadyz(t, stepProcess(t, db, env))
			}
			if !migrateRead[bool](t, db, eligibility) {
				t.Fatal("the process did not reconcile the already-blocked issue")
			}
		})
	}
}
