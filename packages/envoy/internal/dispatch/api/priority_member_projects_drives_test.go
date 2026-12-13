package api

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	for _, name := range []string{"issues_priority_members_project", "issues_priority_members_key", "issues_priority_members_deleted", "issues_priority_members_truncated", "issues_priority_members_inserted"} {
		writingOffDrives["issues."+name] = priorityProjectSourceDrive(name)
	}
	for _, name := range []string{"priority_tuples_priority_members_changed", "priority_tuples_priority_members_deleted", "priority_tuples_priority_members_truncated"} {
		writingOffDrives["priority_tuples."+name] = priorityProjectSourceDrive(name)
	}
	for _, name := range []string{"priority_members_copy", "priority_members_copy_issue", "priority_members_copy_priority", "priority_members_owed_insert", "priority_members_owed_issue", "priority_members_owed_priority"} {
		writingOffDrives["priority_members."+name] = priorityProjectMemberDrive(name)
	}
}

func priorityProjectDriveExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func seedPriorityProjectDrive(t *testing.T, db *store.Store) {
	t.Helper()
	priorityProjectDriveExec(t, db, `insert into projects(key,name,default_assignee) values ('ACME','ACME','owner@example.com'),('BETA','BETA','owner@example.com');
		insert into issues(key,project_key,number,title,parent_key,created_by,rank) values
		('ACME-1','ACME',1,'Root',null,'{"kind":"user","id":"reader"}','a0'),
		('BETA-1','BETA',1,'Leaf','ACME-1','{"kind":"user","id":"reader"}','a0'),
		('BETA-2','BETA',2,'Other',null,'{"kind":"user","id":"reader"}','a0');
		insert into priority_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
		values ('issue','ACME-1','advances','priority','drive-priority',now(),'{}',0);
		truncate priority_member_projects_owed`)
}

func priorityProjectSourceDrive(name string) writingOffDrive {
	return func(t *testing.T, db *store.Store, _ bool) {
		seedPriorityProjectDrive(t, db)
		if name == "issues_priority_members_key" {
			priorityProjectDriveExec(t, db, `delete from issue_resolved where issue_key='BETA-2'`)
		}
		holder, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(t.Context(), `select from priority_members where issue_key='BETA-1' for update`); err != nil {
			t.Fatal(err)
		}
		writes := map[string]string{
			"issues_priority_members_project":            `update issues set project_key='BETA',number=9 where key='ACME-1'`,
			"issues_priority_members_key":                `update issues set key='RENAMED-2' where key='BETA-2'`,
			"issues_priority_members_deleted":            `delete from issues where key='BETA-2'`,
			"issues_priority_members_truncated":          `truncate issues cascade`,
			"issues_priority_members_inserted":           `insert into issues(key,project_key,number,title,created_by,rank) values ('BETA-3','BETA',3,'Reborn','{}','a0')`,
			"priority_tuples_priority_members_changed":   `update priority_tuples set asserted=false where from_id='ACME-1'`,
			"priority_tuples_priority_members_deleted":   `delete from priority_tuples where from_id='ACME-1'`,
			"priority_tuples_priority_members_truncated": `truncate priority_tuples`,
		}
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(t.Context(), `set local lock_timeout='100ms'`); err != nil {
			t.Fatal(err)
		}
		// TRUNCATE takes no member-row lock, including when the source has been emptied.
		if _, err := tx.Exec(t.Context(), writes[name]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var count int
		if err := tx.QueryRow(t.Context(), `select count(*) from priority_member_projects_owed`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Fatalf("%s did not record debt", name)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func priorityProjectMemberDrive(name string) writingOffDrive {
	return func(t *testing.T, db *store.Store, _ bool) {
		seedPriorityProjectDrive(t, db)
		holder, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(t.Context(), `lock table issues,priority_tuples in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(t.Context(), `set local lock_timeout='100ms'`); err != nil {
			t.Fatal(err)
		}
		sql := `insert into priority_members(priority_id,issue_key,own,inherited,rule_projects) values ('drive-priority','BETA-2',true,false,array['FORGED'])`
		issue, priority := "BETA-2", "drive-priority"
		if slices.Contains([]string{"priority_members_copy_issue", "priority_members_owed_issue"}, name) {
			sql = `update priority_members set issue_key='BETA-2' where priority_id='drive-priority' and issue_key='BETA-1'`
		} else if slices.Contains([]string{"priority_members_copy_priority", "priority_members_owed_priority"}, name) {
			sql = `update priority_members set priority_id='other-priority' where priority_id='drive-priority' and issue_key='BETA-1'`
			issue, priority = "BETA-1", "other-priority"
		}
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
		var copy []string
		if err := tx.QueryRow(t.Context(), `select rule_projects from priority_members where priority_id=$1 and issue_key=$2`, priority, issue).Scan(&copy); err != nil {
			t.Fatal(err)
		}
		if len(copy) != 0 {
			t.Fatalf("%s accepted a supplied or changed-key copy: %v", name, copy)
		}
		var owed int
		if err := tx.QueryRow(t.Context(), `select count(*) from priority_member_projects_owed`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed == 0 {
			t.Fatalf("%s omitted debt", name)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
