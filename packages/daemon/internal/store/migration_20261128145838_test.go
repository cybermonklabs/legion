package store

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
)

func TestAWorkspaceDeclinesRecipientSurvivesMigrationAndRollsBack(t *testing.T) {
	t.Parallel()
	const version = 20261128145838
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if _, err := st.Pool().Exec(ctx, `insert into idle_release_declines
		(project, issue, declined_at, checked_at, role, reason, head, commits)
		values ('legion', 'LEGION-208', now(), now(), 'implementer', 'unpushed_work', 'kept-head', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertDecline := func(want string) {
		t.Helper()
		var recipient, head string
		var commits int
		if err := st.Pool().QueryRow(ctx, `select claim, head, commits from idle_release_declines`).Scan(&recipient, &head, &commits); err != nil {
			t.Fatalf("read migrated decline: %v", err)
		}
		if recipient != want || head != "kept-head" || commits != 1 {
			t.Fatalf("migrated decline = recipient %q, head %q, commits %d; want %q and unchanged work", recipient, head, commits, want)
		}
	}
	assertDecline("")
	now := time.Now().UTC()
	decline := IdleReleaseDecline{At: now, Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork,
		Head: "kept-head", Commits: 1, Claim: podToken,
		Message: &IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-implementer","body":"push your work"}`)}}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline); err != nil || told {
		t.Fatalf("the role's own claim was told again after the upgrade = %t, %v; want no repeat", told, err)
	}
	assertDecline("")
	const keyed = claim.Token("legion-legion-legion-208-implementer-2")
	decline.Claim = keyed
	decline.Message.Payload = []byte(`{"role":"legion-legion-legion-208-implementer-2","body":"push your work"}`)
	decline.At = now.Add(time.Minute)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline); err != nil || !told {
		t.Fatalf("the keyed claim was told of the same work = %t, %v; want its own notice", told, err)
	}
	assertDecline(string(keyed))
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, "the workspace decline recipient")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `select claim from idle_release_declines`); err == nil {
		t.Fatal("the decline's recipient column still exists after rollback")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertDecline("")
}
