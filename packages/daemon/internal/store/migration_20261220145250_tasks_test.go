package store

import (
	"context"
	"reflect"
	"testing"
)

// A rollback must reopen each completed tester whose own task still stands in testing, regardless
// of the issue's derived phase or another testing task's completion. It must not reopen a tester
// belonging to a task that is no longer at that step.
func TestTheVerdictWayBackReopensEachTestingTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('ACME-1','ACME-1','ACME','root','implementing',1,'in_progress','A',1),
		('ACME-2','ACME-2','ACME','root','testing',1,'testing','B',1)`)
	exec(`insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at) values
		('ACME-1',1,1,'owner','p','owner',now()), ('ACME-2',1,1,'owner','p','owner',now())`)
	exec(`insert into plan_tasks (issue,generation,task,plan_version,block_text,state,running_kind,position) values
		('ACME-1',1,'a',1,'a','running','step',1), ('ACME-1',1,'b',1,'b','running','step',2),
		('ACME-2',1,'a',1,'a','running','step',2), ('ACME-2',1,'b',1,'b','running','step',2),
		('ACME-2',1,'c',1,'c','running','step',1)`)
	exec(`insert into plan_steps (issue,generation,task,position,role,type) values
		('ACME-1',1,'a',1,'implementer','implementation'), ('ACME-1',1,'b',2,'tester','testing'),
		('ACME-2',1,'a',2,'tester','testing'), ('ACME-2',1,'b',2,'tester','testing'),
		('ACME-2',1,'c',1,'implementer','implementation'), ('ACME-2',1,'c',2,'tester','testing')`)
	exec(`insert into phases (issue,role,claim,step_task,step_place,handoff_commit,handoff_record,handoff_version,verdict,summary,states_serial) values
		('ACME-1','tester','t1','b',2,'h1','test-b1',1,'','tested',3),
		('ACME-2','tester','ta','a',2,'','',0,'','',null),
		('ACME-2','tester','tb','b',2,'h2','test-b2',1,'','tested',0),
		('ACME-2','tester','tc','c',2,'h3','test-c2',1,'','tested',4)`)
	exec(wayBackOf(t, phaseVerdictGoneVersion, phaseVerdictGoneRelease))
	got := rowsAsText(t, store, `select row(issue,step_task,handoff_commit,handoff_record)::text from phases order by issue,step_task`)
	want := []string{`(ACME-1,b,"","")`, `(ACME-2,a,"","")`, `(ACME-2,b,"","")`, `(ACME-2,c,h3,test-c2)`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tester rows after rollback = %v, want %v", got, want)
	}
}
