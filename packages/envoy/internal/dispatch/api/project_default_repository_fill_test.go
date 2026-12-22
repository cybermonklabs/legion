package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDefaultRepositoryIDsFillMakesOneBoundedBootPass(t *testing.T) {
	t.Parallel()
	rig := newTestReportRigWithDefault(t, false)
	seedExec(t, rig.db, "legacy default repository", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
	seedExec(t, rig.db, "known repository ID", `insert into github_repository_visibility
		(repository, repository_id, visibility, generation, validated_at) values ('Acme/Widgets', 44, 'PUBLIC', 0, now())`)
	rig.github.run.Store(&testReportRunFixture{repositoryUnreadable: true})
	RunDefaultRepositoryIDsFill(t.Context(), rig.deps)
	if got := rig.github.repositoryReads.Load(); got != 3 {
		t.Fatalf("boot pass read the unavailable repository %d times, want three attempts", got)
	}
	var count int
	if err := rig.db.Pool.QueryRow(t.Context(), `select count(*) from project_default_repo_ids`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the unreadable repository left %d identity rows, err %v; want none", count, err)
	}
	rig.github.run.Store(&testReportRunFixture{})
	RunDefaultRepositoryIDsFill(t.Context(), rig.deps)
	var repo, owner int64
	err := rig.db.Pool.QueryRow(t.Context(), `select repo_id, owner_id from project_default_repo_ids where project = 'ACME'`).Scan(&repo, &owner)
	if err != nil || repo != 44 || owner != 11 {
		t.Fatalf("another boot recorded %d/%d, err %v; want 44/11", repo, owner, err)
	}
}

func TestDefaultRepositoryIDsFillRefusesANameWithAKnownDifferentID(t *testing.T) {
	t.Parallel()
	rig := newTestReportRigWithDefault(t, false)
	seedExec(t, rig.db, "legacy default repository", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
	seedExec(t, rig.db, "known repository ID", `insert into github_repository_visibility
		(repository, repository_id, visibility, generation, validated_at) values ('Acme/Widgets', 45, 'PUBLIC', 0, now())`)
	rig.served.fillDefaultRepositoryIDs(t.Context())
	var refusal string
	if err := rig.db.Pool.QueryRow(t.Context(), `select refusal from project_default_repo_ids where project = 'ACME' and repo_id is null and owner_id is null`).Scan(&refusal); err != nil {
		t.Fatalf("the conflicting identity did not leave a refusal without IDs: %v", err)
	}
	if !strings.Contains(refusal, "45") {
		t.Fatalf("refusal %q does not name the earlier repository ID", refusal)
	}
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic"}
	if response := rig.post(t, run, nil); response.Code != http.StatusConflict || gateRefusalOf(response).Code != "DEFAULT_REPOSITORY_IDS_NOT_RECORDED" {
		t.Fatalf("intake after fill refusal = %d %s, want 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED", response.Code, response.Body.String())
	}
	setDefaultRepository(t, rig.handler, "ACME", "acme/widgets")
	if response := rig.post(t, run, nil); response.Code != http.StatusCreated {
		t.Fatalf("intake after explicit confirmation = %d %s, want 201", response.Code, response.Body.String())
	}
}

func TestDefaultRepositoryIDsFillRefusesAKnownDifferentOwner(t *testing.T) {
	t.Parallel()
	rig := newTestReportRigWithDefault(t, false)
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OLDER", "name": "Earlier owner"}); response.Code != http.StatusCreated {
		t.Fatalf("create earlier project: %d %s", response.Code, response.Body.String())
	}
	seedExec(t, rig.db, "legacy default and earlier owner", `
		update projects set default_repo = 'acme/widgets' where key = 'ACME';
		insert into project_default_repo_ids (project, repo, repo_id, owner_id)
			values ('OLDER', 'acme/widgets', 44, 12)`)
	rig.served.fillDefaultRepositoryIDs(t.Context())
	var refusal string
	err := rig.db.Pool.QueryRow(t.Context(), `select refusal from project_default_repo_ids
		where project = 'ACME' and repo_id is null and owner_id is null`).Scan(&refusal)
	if err != nil || !strings.Contains(refusal, "owner 12") {
		t.Fatalf("fill after transfer = %q, %v; want a refusal naming earlier owner 12", refusal, err)
	}
}

func TestChangingAProjectsRepositoryPinMarksOnlyAffectedCheckStates(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			rig := newTestReportRigWithDefault(t, false)
			if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OTHER", "name": "Other project"}); response.Code != http.StatusCreated {
				t.Fatalf("create other project: %d %s", response.Code, response.Body.String())
			}
			marks := marksRig{handler: rig.handler, database: rig.db}
			marks.fileIssue(t, "ACME", 1)
			marks.fileIssue(t, "ACME", 2)
			marks.fileIssue(t, "OTHER", 1)
			seedExec(t, rig.db, "legacy project default", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
			writePullRequestHeads(t, rig.db,
				pullRequestHead{repo: "acme/widgets", number: 56, state: "open", issue: "ACME-1"},
				pullRequestHead{repo: "acme/widgets", number: 57, state: "open", issue: "OTHER-1"})
			clearMarks := func() {
				t.Helper()
				seedExec(t, rig.db, "clear setup marks", `delete from check_states_owed`)
			}
			wantMarks := func(want string) {
				t.Helper()
				var got string
				if err := rig.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(issue_key, ',' order by issue_key), '') from check_states_owed`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("check state debt = %q, want %q", got, want)
				}
			}
			set := func() *httptest.ResponseRecorder {
				t.Helper()
				if method == http.MethodPut {
					return rig.asPerson(t, method, "/api/v1/projects/ACME/default-repository", map[string]string{"repo": "acme/widgets"})
				}
				return patchDefaultRepositoryV2(t, rig.handler, "ACME", "acme/widgets")
			}
			ok := func() {
				t.Helper()
				if response := set(); response.Code != http.StatusOK {
					t.Fatalf("confirm default = %d %s", response.Code, response.Body.String())
				}
			}
			clearMarks()
			ok()
			wantMarks("ACME-1")
			clearMarks()
			ok()
			wantMarks("")

			rig.github.run.Store(&testReportRunFixture{repositoryID: 45})
			seedExec(t, rig.db, "reject the pin's mark", `
				create function test_reject_pin_debt() returns trigger language plpgsql as $$
				begin raise exception 'test refused repository pin debt'; end $$;
				create trigger test_reject_pin_debt before insert on check_states_owed
					for each row execute function test_reject_pin_debt()`)
			if response := set(); response.Code != http.StatusInternalServerError {
				t.Fatalf("confirmation with a mark refusal = %d %s, want 500", response.Code, response.Body.String())
			}
			var repositoryID int64
			if err := rig.db.Pool.QueryRow(t.Context(), `select repo_id from project_default_repo_ids where project = 'ACME' and repo = 'acme/widgets'`).Scan(&repositoryID); err != nil || repositoryID != 44 {
				t.Fatalf("pin after rejected mark = %d, err %v; want the original 44", repositoryID, err)
			}
			wantMarks("")
			seedExec(t, rig.db, "allow the pin's mark", `drop trigger test_reject_pin_debt on check_states_owed`)
			ok()
			wantMarks("ACME-1,OTHER-1")
			clearMarks()
			rig.github.run.Store(&testReportRunFixture{repositoryID: 45, ownerID: 12})
			ok()
			wantMarks("ACME-1,OTHER-1")
			clearMarks()
			ok()
			wantMarks("")
		})
	}
}
