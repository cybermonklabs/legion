package recon_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
)

type permissionWant struct {
	login string
	from  int
	to    int
	level string
	why   string
}

func permissionInput() recon.PermissionInput {
	return recon.PermissionInput{Repository: "acme/repo-1", From: moment(0), To: moment(4), Logins: []string{"alice"}, BasePermission: "none"}
}

func direct(in *recon.PermissionInput) {
	in.Direct = []recon.Collaborator{{Login: "alice", Role: "write"}}
}

func teamGrant(in *recon.PermissionInput) {
	in.Teams = []recon.Team{{Slug: "reviewers", Permission: "write", Members: []string{"alice"}}}
}

func member(in *recon.PermissionInput) {
	in.Members = []recon.OrgMember{{Login: "alice", Role: "member"}}
	in.BasePermission = "read"
}

func appGrant(in *recon.PermissionInput) {
	in.Logins = []string{"legion-reviewer[bot]"}
	in.Installations = []recon.Installation{{ID: 7, Slug: "legion-reviewer", Selection: "all", Permissions: map[string]string{"contents": "write"}}}
}

func eventWhy(action, detail string) string {
	return action + " at 2001-03-05T02:00:00Z: " + detail
}

func assertPermission(t *testing.T, in recon.PermissionInput, want []permissionWant) {
	t.Helper()
	got, err := recon.Permission(in)
	if err != nil {
		t.Fatal(err)
	}
	var expected recon.PermissionResult
	for _, span := range want {
		if span.why != "" {
			expected.Unread = append(expected.Unread, recon.UnreadSpan{Subject: span.login, From: moment(span.from), To: moment(span.to), Why: span.why})
		} else {
			expected.Spans = append(expected.Spans, recon.PermissionSpan{Login: span.login, From: moment(span.from), To: moment(span.to), Level: span.level})
		}
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("Permission =\n%+v\nwant\n%+v", got, expected)
	}
}

// Each row plants a grant-changing fact. Undoing that fact, rather than taking
// today's effective grant for the week, is the invariant stated by the row.
func TestPermissionUndoesEveryGrantAction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		invariant string
		setup     func(*recon.PermissionInput)
		action    string
		fields    string
		before    string
		after     string
		unread    string
	}{
		// A new collaborator had no direct grant before the addition.
		{"repo add", "adding a collaborator does not backdate the grant", direct, "repo.add_member", `"repo":"acme/repo-1","user":"alice","permission":"write"`, "none", "write", ""},
		// The old role, not old_permissions or the new role, determines the past.
		{"repo update", "the named old role is restored", direct, "repo.update_member", `"repo":"acme/repo-1","user":"alice","old_repo_permission":"triage","new_repo_permission":"write","old_permissions":"{\"admin\":false,\"maintain\":false,\"pull\":true,\"push\":false,\"triage\":true}"`, "triage", "write", ""},
		// A removal lacks its former role even though today's absence is known.
		{"repo remove", "a missing previous collaborator role is unread", nil, "repo.remove_member", `"repo":"acme/repo-1","user":"alice"`, "", "none", "previous grant is not recorded"},
		// Outside-collaborator additions name invitee rather than user.
		{"outside add", "an invitee's grant begins at the event", direct, "org.add_outside_collaborator", `"repo":"acme/repo-1","invitee":"alice","permission":"write"`, "none", "write", ""},
		// These organization-wide events give no repository-specific old grant.
		{"outside remove", "an outside removal is unread on every owner repository", nil, "org.remove_outside_collaborator", `"user":"alice"`, "", "none", "previous grant is not recorded"},
		{"outside convert", "a conversion does not invent its previous grants", direct, "org.convert_to_outside_collaborator", `"user":"alice"`, "", "write", "previous grant is not recorded"},
		{"org remove", "a removed member's former role is not assumed", nil, "org.remove_member", `"user":"alice"`, "", "none", "previous grant is not recorded"},
		// Organization membership supplies the base grant only after joining.
		{"org add", "base permission requires membership", member, "org.add_member", `"user":"alice","permission":"read"`, "none", "read", ""},
		// A team repository grant starts when it is added, not when the team formed.
		{"team repository add", "repository access is not backdated", teamGrant, "team.add_repository", `"team":"acme/reviewers","repo":"acme/repo-1","permission":"write"`, "none", "write", ""},
		// Team updates carry the same old-role field as collaborator updates.
		{"team repository update", "the old team role is restored", teamGrant, "team.update_repository_permission", `"team":"acme/reviewers","repo":"acme/repo-1","old_repo_permission":"read","new_repo_permission":"write","old_permissions":"{\"admin\":false,\"maintain\":false,\"pull\":true,\"push\":false,\"triage\":false}"`, "read", "write", ""},
		// A removed team repository grant does not name its old level.
		{"team repository remove", "a missing former team level is unread", func(in *recon.PermissionInput) { teamGrant(in); in.Teams[0].Permission = "" }, "team.remove_repository", `"team":"acme/reviewers","repo":"acme/repo-1"`, "", "none", "previous team repository permission is not recorded"},
		// A membership addition is inverted even if the team itself predates it.
		{"team member add", "team membership starts at the addition", teamGrant, "team.add_member", `"team":"acme/reviewers","user":"alice"`, "none", "write", ""},
		// A reviewer removed during the week still had the team's earlier grant.
		{"team member remove", "a former reviewer keeps the grant before removal", func(in *recon.PermissionInput) { teamGrant(in); in.Teams[0].Members = nil }, "team.remove_member", `"team":"acme/reviewers","user":"alice"`, "write", "none", ""},
		// A newly created team did not grant access before its existence.
		{"team create", "team existence bounds its inherited grant", teamGrant, "team.create", `"team":"acme/reviewers"`, "none", "write", ""},
		// A new App was absent before installation.
		{"installation create", "an App grant starts at installation", appGrant, "integration_installation.create", `"integration":"legion-reviewer","repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "none", "write", ""},
		// A destroyed App is restored from the permissions recorded by the event.
		{"installation destroy", "a destroyed App's recorded grant is restored", func(in *recon.PermissionInput) { appGrant(in); in.Installations = nil }, "integration_installation.destroy", `"integration":"legion-reviewer","repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "write", "none", ""},
		// Suspension, unlike destruction, retains an inactive installation.
		{"installation suspend", "suspension does not erase the earlier grant", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Suspended = true }, "integration_installation.suspend", `"integration":"legion-reviewer","repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "write", "none", ""},
		{"installation unsuspend", "an unsuspended App had no active grant before", appGrant, "integration_installation.unsuspend", `"integration":"legion-reviewer","repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "none", "write", ""},
		// A named selected-repository event establishes membership in both directions.
		{"installation repositories added", "a named selected addition establishes its boundary", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Selection = "selected" }, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-1\"]","repository_selection":"selected"`, "none", "write", ""},
		{"installation repositories removed", "a named selected removal restores the earlier reach", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Selection = "selected" }, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-1\"]","repository_selection":"selected"`, "write", "none", ""},
		{"installation repositories removed names", "a removal's own names restore the earlier reach", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Selection = "selected" }, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repositories_removed_names":["acme/repo-1"],"repository_selection":"selected"`, "write", "none", ""},
		// GitHub records a repository created or deleted in the organization against each
		// installation of all its repositories; another repository's change leaves this reach.
		{"repository created under all", "another repository's creation leaves an all installation's reach", appGrant, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":["acme/ygo"],"repository_selection":"all"`, "write", "write", ""},
		{"repository deleted under all", "a deletion naming no repository leaves an all installation's reach", appGrant, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repository_selection":"all"`, "write", "write", ""},
		// Unchanged permissions survive an App version update; added ones do not.
		{"installation version unchanged", "the previous permissions use the unchanged payload", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{\"issues\":\"write\"}","permissions_upgraded":"{}","permissions_unchanged":"{\"contents\":\"write\"}"`, "write", "write", ""},
		// GitHub omits an empty map of changes, and writes an upgrade's new level alone.
		{"installation version upgrade omitted", "an omitted upgrade map changes nothing", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":{"statuses":"write"},"permissions_unchanged":{"contents":"write","pull_requests":"write"}`, "write", "write", ""},
		{"installation version added omitted", "an omitted added map removes nothing", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_unchanged":{"contents":"write","pull_requests":"write"},"permissions_upgraded":{"actions_variables":"write"}`, "write", "write", ""},
		{"installation version unrelated upgrade", "an unrelated upgrade's new level leaves the unchanged contents grant", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":{"statuses":"write"},"permissions_upgraded":{"checks":"write","security_events":"write"},"permissions_unchanged":{"contents":"write"}`, "write", "write", ""},
		{"installation version unrelated downgrade", "an unrelated downgrade or removal leaves the unchanged contents grant", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_downgraded":{"members":"read"},"permissions_removed":{"issues":"write"},"permissions_unchanged":{"contents":"write"}`, "write", "write", ""},
		// An invitation grants nothing until org.add_member records its acceptance; an email
		// invitation names no user at all.
		{"organization email invitation", "an invitation without a user leaves every grant", direct, "org.invite_member", `"org":"acme"`, "write", "write", ""},
		{"organization invitation cancelled", "a cancelled invitation leaves the grant", direct, "org.cancel_invitation", `"org":"acme","user":"alice"`, "write", "write", ""},
		{"organization member invitation", "an invitation naming the user leaves the grant", direct, "org.invite_member", `"org":"acme","user":"alice"`, "write", "write", ""},
		// A named old base permission replaces today's base permission.
		{"organization base update", "the old base grant is restored for members", member, "org.update_default_repository_permission", `"old_default_repository_permission":"write","new_default_repository_permission":"read"`, "write", "read", ""},
		// An unknown old base cannot be replaced by today's base for all members.
		{"organization base missing", "an unnamed previous base is unread", member, "org.update_default_repository_permission", `"new_default_repository_permission":"read"`, "", "read", "missing or invalid old_default_repository_permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			if tc.setup != nil {
				tc.setup(&in)
			}
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, tc.action, tc.fields})}
			login := in.Logins[0]
			why := ""
			if tc.unread != "" {
				why = eventWhy(tc.action, tc.unread)
			}
			want := []permissionWant{{login, 0, 2, tc.before, why}, {login, 2, 4, tc.after, ""}}
			if tc.before == tc.after && why == "" {
				want = []permissionWant{{login, 0, 4, tc.after, ""}}
			}
			t.Log(tc.invariant)
			assertPermission(t, in, want)
		})
	}
}

// Historical membership, hierarchy and timestamp order must determine the
// permission when a review happened, not merely the collection-time member list.
func TestPermissionMembershipAndOrdering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.PermissionInput)
		events []auditSpec
		want   []permissionWant
	}{
		// No grant and no naming event is a known none, not missing history.
		{"absent login", nil, nil, []permissionWant{{"alice", 0, 4, "none", ""}}},
		// The maximum grant wins across overlapping direct, base and team grants.
		{"several teams and multi-hop parents", func(in *recon.PermissionInput) {
			direct(in)
			member(in)
			in.Teams = []recon.Team{{Slug: "root", Permission: "maintain"}, {Slug: "child", Parent: "root"}, {Slug: "leaf", Parent: "child", Members: []string{"alice"}}, {Slug: "other", Permission: "triage", Members: []string{"alice"}}}
		}, nil, []permissionWant{{"alice", 0, 4, "maintain", ""}}},
		// An organization owner has admin even with a lower direct role.
		{"owner", func(in *recon.PermissionInput) {
			direct(in)
			in.Members = []recon.OrgMember{{Login: "alice", Role: "admin"}}
		}, nil, []permissionWant{{"alice", 0, 4, "admin", ""}}},
		// Removing one team does not remove another team's grant.
		{"overlapping memberships", func(in *recon.PermissionInput) {
			teamGrant(in)
			in.Teams = append(in.Teams, recon.Team{Slug: "admins", Permission: "admin", Members: []string{"alice"}})
		}, []auditSpec{{2, "team.add_member", `"team":"admins","user":"alice"`}}, []permissionWant{{"alice", 0, 2, "write", ""}, {"alice", 2, 4, "admin", ""}}},
		// Renaming must redirect earlier events and children's parent links.
		{"rename", func(in *recon.PermissionInput) {
			in.Teams = []recon.Team{{Slug: "new", Permission: "write"}, {Slug: "leaf", Parent: "new", Members: []string{"alice"}}}
		}, []auditSpec{{1, "team.add_repository", `"team":"old","repo":"acme/repo-1","permission":"write"`}, {3, "team.rename", `"team":"new","name_was":"old"`}}, []permissionWant{{"alice", 0, 1, "none", ""}, {"alice", 1, 4, "write", ""}}},
		// Ever-members include users absent from the collection-time team.
		{"removed repository reaches past member", func(in *recon.PermissionInput) { in.Teams = []recon.Team{{Slug: "reviewers"}} }, []auditSpec{{2, "team.remove_repository", `"team":"reviewers","repo":"acme/repo-1"`}, {3, "team.remove_member", `"team":"reviewers","user":"alice"`}}, []permissionWant{{"alice", 0, 2, "", eventWhy("team.remove_repository", "previous team repository permission is not recorded")}, {"alice", 2, 4, "none", ""}}},
		// The same prefix rule reaches ever-members of nested child teams.
		{"removed ancestor repository reaches past child member", func(in *recon.PermissionInput) {
			in.Teams = []recon.Team{{Slug: "root"}, {Slug: "leaf", Parent: "root"}}
		}, []auditSpec{{2, "team.remove_repository", `"team":"root","repo":"acme/repo-1"`}, {3, "team.remove_member", `"team":"leaf","user":"alice"`}}, []permissionWant{{"alice", 0, 2, "", eventWhy("team.remove_repository", "previous team repository permission is not recorded")}, {"alice", 2, 4, "none", ""}}},
		// A removed reviewer's write access is bounded by the membership event.
		{"reverse chronological input", direct, []auditSpec{{3, "repo.update_member", `"repo":"acme/repo-1","user":"alice","old_repo_permission":"read","new_repo_permission":"write","old_permissions":"{\"pull\":true,\"push\":false}"`}, {1, "repo.add_member", `"repo":"acme/repo-1","user":"alice","permission":"read"`}}, []permissionWant{{"alice", 0, 1, "none", ""}, {"alice", 1, 3, "read", ""}, {"alice", 3, 4, "write", ""}}},
		// Equal timestamps undo in reverse input order without a zero-width span.
		{"timestamp ties", direct, []auditSpec{{2, "repo.add_member", `"repo":"acme/repo-1","user":"alice","permission":"read"`}, {2, "repo.update_member", `"repo":"acme/repo-1","user":"alice","old_repo_permission":"read","new_repo_permission":"write","old_permissions":"{\"pull\":true,\"push\":false}"`}}, []permissionWant{{"alice", 0, 2, "none", ""}, {"alice", 2, 4, "write", ""}}},
		// An event outside the requested prefix cannot rewrite it.
		{"before start ignored", direct, []auditSpec{{-1, "repo.remove_member", `"repo":"acme/repo-1","user":"alice"`}}, []permissionWant{{"alice", 0, 4, "write", ""}}},
		// An event at collection time still determines the preceding span.
		{"at collection time", direct, []auditSpec{{4, "repo.add_member", `"repo":"acme/repo-1","user":"alice","permission":"write"`}}, []permissionWant{{"alice", 0, 4, "none", ""}}},
		// Other repositories and unrelated audit families do not reach this grant.
		{"excluded subjects", direct, []auditSpec{{2, "repo.mystery_member", `"repo":"acme/repo-2","user":"alice"`}, {2, "repo.download_zip", `"repo":"acme/repo-1"`}, {2, "org.mystery_member", `"user":"bob"`}}, []permissionWant{{"alice", 0, 4, "write", ""}}},
		// Unknown families must not be mistaken for unchanged current grants.
		{"unknown repo action", direct, []auditSpec{{2, "repo.mystery_member", `"repo":"acme/repo-1","user":"alice"`}}, []permissionWant{{"alice", 0, 2, "", "unknown audit action repo.mystery_member"}, {"alice", 2, 4, "write", ""}}},
		{"unknown team action", teamGrant, []auditSpec{{2, "team.mystery", `"team":"reviewers"`}}, []permissionWant{{"alice", 0, 2, "", "unknown audit action team.mystery"}, {"alice", 2, 4, "write", ""}}},
		{"unknown org collaborator action", direct, []auditSpec{{2, "org.mystery_collaborator", `"user":"alice"`}}, []permissionWant{{"alice", 0, 2, "", "unknown audit action org.mystery_collaborator"}, {"alice", 2, 4, "write", ""}}},
		{"unknown org default action", member, []auditSpec{{2, "org.update_default_mystery", ``}}, []permissionWant{{"alice", 0, 2, "", "unknown audit action org.update_default_mystery"}, {"alice", 2, 4, "read", ""}}},
		// Unknown events without a held subject cannot exclude any requested user.
		{"unknown unheld team", direct, []auditSpec{{2, "team.mystery", `"team":"unheld"`}}, []permissionWant{{"alice", 0, 2, "", "unknown audit action team.mystery"}, {"alice", 2, 4, "write", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			if tc.setup != nil {
				tc.setup(&in)
			}
			in.Audit = auditEntries(t, tc.events)
			assertPermission(t, in, tc.want)
		})
	}
}

// A second unplaceable event supplies the earliest reason for the older
// interval, while the later unread interval retains the later event's reason.
func TestPermissionUnreadNamesTheEarliestUnplaceableEvent(t *testing.T) {
	t.Parallel()
	in := permissionInput()
	direct(&in)
	in.Logins = []string{"carol", "alice", "bob", "alice"}
	in.Audit = auditEntries(t, []auditSpec{{1, "repo.remove_member", `"repo":"acme/repo-1","user":"alice"`}, {3, "org.remove_member", `"user":"alice"`}})
	assertPermission(t, in, []permissionWant{
		{"alice", 0, 1, "", "repo.remove_member at 2001-03-05T01:00:00Z: previous grant is not recorded"},
		{"alice", 1, 3, "", "org.remove_member at 2001-03-05T03:00:00Z: previous grant is not recorded"},
		{"alice", 3, 4, "write", ""}, {"bob", 0, 4, "none", ""}, {"carol", 0, 4, "none", ""},
	})
}

// Missing grant material and unsupported old values stay named unread facts.
// Each row plants the missing or malformed value in an otherwise readable path.
func TestPermissionUnreadReasons(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.PermissionInput)
		action string
		fields string
		detail string
	}{
		{"missing collaborator old role", direct, "repo.update_member", `"repo":"acme/repo-1","user":"alice","new_repo_permission":"write","old_permissions":"{\"push\":true}"`, "missing or invalid old_repo_permission, repo or user"},
		{"invalid collaborator old role", direct, "repo.update_member", `"repo":"acme/repo-1","user":"alice","old_repo_permission":"custom","new_repo_permission":"write","old_permissions":"{}"`, "missing or invalid old_repo_permission, repo or user"},
		{"missing collaborator subject", direct, "repo.add_member", `"repo":"acme/repo-1","permission":"write"`, "missing repo or user"},
		{"missing org member subject", member, "org.add_member", `"permission":"read"`, "missing user"},
		{"missing team", teamGrant, "team.add_member", `"user":"alice"`, "missing team"},
		{"missing team old role", teamGrant, "team.update_repository_permission", `"team":"reviewers","repo":"acme/repo-1","new_repo_permission":"write","old_permissions":"{}"`, "missing or invalid old_repo_permission"},
		{"missing team repository", teamGrant, "team.add_repository", `"team":"reviewers","permission":"write"`, "missing repo"},
		{"missing team member", teamGrant, "team.remove_member", `"team":"reviewers"`, "missing user"},
		{"missing rename previous name", teamGrant, "team.rename", `"team":"reviewers"`, "missing or unplaceable name_was"},
		{"unheld team", direct, "team.remove_member", `"team":"unheld","user":"alice"`, "team has no readable grant or parent chain"},
		{"missing App identity", appGrant, "integration_installation.destroy", `"repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "missing integration"},
		{"missing destroyed permissions", appGrant, "integration_installation.destroy", `"integration":"legion-reviewer","repository_selection":"all"`, "missing or invalid permissions"},
		{"malformed destroyed JSON text", appGrant, "integration_installation.destroy", `"integration":"legion-reviewer","repository_selection":"all","permissions":"{"`, "missing or invalid permissions"},
		{"missing destroyed selection", appGrant, "integration_installation.destroy", `"integration":"legion-reviewer","permissions":"{\"contents\":\"write\"}"`, "missing or invalid repository_selection"},
		{"destroyed numeric integration", appGrant, "integration_installation.destroy", `"integration":8,"repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "destroyed installation has no App slug"},
		{"installation not held", appGrant, "integration_installation.suspend", `"integration":8,"repository_selection":"all","permissions":"{\"contents\":\"write\"}"`, "installation is not held"},
		{"missing repository list", appGrant, "integration_installation.repositories_added", `"integration":"legion-reviewer","repository_selection":"selected"`, "missing or invalid repositories_added_names"},
		{"unplaceable repository selection", appGrant, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-1\"]","repository_selection":"all"`, "repository change has no selected repository_selection"},
		{"missing removal lists", appGrant, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repository_selection":"selected"`, "missing repositories_removed_names and repositories_added_names"},
		{"invalid removal list under all", appGrant, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repositories_removed_names":null,"repository_selection":"all"`, "missing or invalid repositories_removed_names"},
		{"unplaceable removal selection", appGrant, "integration_installation.repositories_removed", `"integration":"legion-reviewer","repositories_removed_names":["acme/repo-1"],"repository_selection":"all"`, "repository change has no selected repository_selection"},
		{"missing unchanged permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{}","permissions_upgraded":"{}"`, "missing or invalid permissions_unchanged"},
		{"null unchanged permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_unchanged":null`, "missing or invalid permissions_unchanged"},
		{"malformed upgraded permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_upgraded":"{","permissions_unchanged":"{\"contents\":\"write\"}"`, "invalid permissions_upgraded"},
		{"null upgraded permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_upgraded":null,"permissions_unchanged":{"contents":"write"}`, "invalid permissions_upgraded"},
		{"upgrade names only new value", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{}","permissions_upgraded":"{\"contents\":\"write\"}","permissions_unchanged":"{}"`, "permissions_upgraded contents has no old value"},
		{"upgrade names only new contents value beside others", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_upgraded":{"checks":"write","contents":"write"},"permissions_unchanged":{"metadata":"read"}`, "permissions_upgraded contents has no old value"},
		{"downgrade names only new value", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_downgraded":{"contents":"read"},"permissions_unchanged":{}`, "permissions_downgraded contents has no old value"},
		{"removal names no old value", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_removed":{"contents":"write"},"permissions_unchanged":{}`, "permissions_removed contents has no old value"},
		{"malformed added permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{","permissions_unchanged":"{\"contents\":\"write\"}"`, "invalid permissions_added"},
		{"null added permissions", appGrant, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":null,"permissions_unchanged":{"contents":"write"}`, "invalid permissions_added"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			tc.setup(&in)
			in.Audit = []recon.AuditEntry{audit(t, auditSpec{2, tc.action, tc.fields})}
			current, err := recon.Permission(in)
			if err != nil {
				t.Fatal(err)
			}
			want := eventWhy(tc.action, tc.detail)
			if len(current.Unread) != 1 || current.Unread[0] != (recon.UnreadSpan{Subject: in.Logins[0], From: moment(0), To: moment(2), Why: want}) {
				t.Fatalf("unread = %+v; want the prefix with %q", current.Unread, want)
			}
		})
	}
}

// An App review is readable only with an active installation, a known
// repository selection and a contents: write grant; other evidence is not enough.
func TestPermissionAppsAndIncompleteCurrentGrants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.PermissionInput)
		events []auditSpec
		why    string
		prefix bool
	}{
		// An all installation reaches a repository without a per-repository read.
		{"all repositories", appGrant, nil, "", false},
		// Selected membership is not supplied by the installation list.
		{"selected unknown", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Selection = "selected" }, nil, "installation legion-reviewer repository selection is unread", false},
		// An entry naming another repository does not establish this selection.
		{"other selected repository", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Selection = "selected" }, []auditSpec{{2, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-2\"]","repository_selection":"selected"`}}, "installation legion-reviewer repository selection is unread", false},
		// A known non-write App permission is not promoted to write.
		{"contents not write", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Permissions["contents"] = "read" }, nil, "installation legion-reviewer has no contents: write grant", false},
		// A numeric installation without a slug cannot be assigned to a bot login.
		{"App slug missing", func(in *recon.PermissionInput) { appGrant(in); in.Installations[0].Slug = "" }, nil, "installation has no App slug", false},
		// Unknown App changes affect the App's bot, not an arbitrary human grant.
		{"unknown App action", appGrant, []auditSpec{{2, "integration_installation.mystery", `"integration":"legion-reviewer"`}}, "unknown audit action integration_installation.mystery", true},
		// Upgrades restore explicit old values instead of keeping contents: write.
		{"upgrade with old value", appGrant, []auditSpec{{2, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{}","permissions_upgraded":"{\"contents\":{\"old\":\"read\",\"new\":\"write\"}}","permissions_unchanged":"{}"`}}, "installation legion-reviewer has no contents: write grant", true},
		// Added permissions were absent from the old installation.
		{"added contents removed", appGrant, []auditSpec{{2, "integration_installation.version_updated", `"integration":"legion-reviewer","permissions_added":"{\"contents\":\"write\"}","permissions_upgraded":"{}","permissions_unchanged":"{\"issues\":\"read\"}"`}}, "installation legion-reviewer has no contents: write grant", true},
		// Unknown direct and organization role strings are not silently downgraded.
		{"unknown direct role", func(in *recon.PermissionInput) { direct(in); in.Direct[0].Role = "custom" }, nil, "unknown direct permission custom", false},
		{"direct role missing", func(in *recon.PermissionInput) { direct(in); in.Direct[0].Role = "" }, nil, "direct permission is not recorded", false},
		{"unknown organization role", func(in *recon.PermissionInput) { member(in); in.Members[0].Role = "custom" }, nil, "unknown organization role custom", false},
		{"organization role missing", func(in *recon.PermissionInput) { member(in); in.Members[0].Role = "" }, nil, "organization role is not recorded", false},
		{"unknown organization base", func(in *recon.PermissionInput) { member(in); in.BasePermission = "custom" }, nil, "unknown organization base permission custom", false},
		{"organization base missing", func(in *recon.PermissionInput) { member(in); in.BasePermission = "" }, nil, "organization base permission is not recorded", false},
		// An unread ancestor cannot be replaced by a child's lower grant.
		{"missing parent", func(in *recon.PermissionInput) { teamGrant(in); in.Teams[0].Parent = "unheld" }, nil, "team unheld has no readable grant or parent chain", false},
		{"unknown team role", func(in *recon.PermissionInput) { teamGrant(in); in.Teams[0].Permission = "custom" }, nil, "unknown team permission custom", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			tc.setup(&in)
			in.Audit = auditEntries(t, tc.events)
			login, end := in.Logins[0], 4
			if tc.prefix {
				end = 2
			}
			want := []permissionWant{{login, 0, end, "", tc.why}}
			if tc.why == "" {
				want[0].level = "write"
			}
			if tc.prefix {
				want = append(want, permissionWant{login, 2, 4, "write", ""})
			}
			assertPermission(t, in, want)
		})
	}
}

// A malformed repository is an input error, not a known-none permission.
func TestPermissionNeedsARepository(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "acme", "/repo-1", "acme/"} {
		in := permissionInput()
		in.Repository = name
		_, err := recon.Permission(in)
		if err == nil || err.Error() != fmt.Sprintf("permission repository %q is not owner/name", name) {
			t.Fatalf("Permission(%q) error = %v", name, err)
		}
	}
}

// A destroyed selected installation uses evidence from its own lifetime.
// Evidence before a later creation cannot establish the new installation's reach.
func TestPermissionSelectedInstallationLifetimes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.PermissionInput)
		events []auditSpec
		want   []permissionWant
	}{
		// Repository membership recorded before destruction restores the old grant.
		{"selected destroyed", func(in *recon.PermissionInput) {
			appGrant(in)
			in.Installations = nil
		}, []auditSpec{
			{1, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-1\"]","repository_selection":"selected"`},
			{3, "integration_installation.destroy", `"integration":"legion-reviewer","repository_selection":"selected","permissions":"{\"contents\":\"write\"}"`},
		}, []permissionWant{{"legion-reviewer[bot]", 0, 1, "none", ""}, {"legion-reviewer[bot]", 1, 3, "write", ""}, {"legion-reviewer[bot]", 3, 4, "none", ""}}},
		// A new selected installation has unknown reach despite the prior one's grant.
		{"selected reinstalled", func(in *recon.PermissionInput) {
			appGrant(in)
			in.Installations[0].Selection = "selected"
		}, []auditSpec{
			{1, "integration_installation.repositories_added", `"integration":"legion-reviewer","repositories_added_names":"[\"acme/repo-1\"]","repository_selection":"selected"`},
			{2, "integration_installation.destroy", `"integration":"legion-reviewer","repository_selection":"selected","permissions":"{\"contents\":\"write\"}"`},
			{3, "integration_installation.create", `"integration":"legion-reviewer","repository_selection":"selected","permissions":"{\"contents\":\"write\"}"`},
		}, []permissionWant{{"legion-reviewer[bot]", 0, 1, "none", ""}, {"legion-reviewer[bot]", 1, 2, "write", ""}, {"legion-reviewer[bot]", 2, 3, "none", ""}, {"legion-reviewer[bot]", 3, 4, "", "installation legion-reviewer repository selection is unread"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			tc.setup(&in)
			in.Audit = auditEntries(t, tc.events)
			assertPermission(t, in, tc.want)
		})
	}
}

// The subject filters may exclude a known unrelated user, but may not discard
// a past team member merely because the team later changed its slug.
func TestPermissionSubjectReach(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  func(*recon.PermissionInput)
		events []auditSpec
		want   []permissionWant
	}{
		// A base-permission change cannot reach a known nonmember.
		{"base excludes nonmember", func(in *recon.PermissionInput) {
			member(in)
			in.Logins = []string{"alice", "bob"}
		}, []auditSpec{{2, "org.update_default_repository_permission", `"new_default_repository_permission":"read"`}},
			[]permissionWant{{"alice", 0, 2, "", eventWhy("org.update_default_repository_permission", "missing or invalid old_default_repository_permission")}, {"alice", 2, 4, "read", ""}, {"bob", 0, 4, "none", ""}}},
		// An App-specific unknown does not invalidate a human's independent grants.
		{"App event excludes human", direct,
			[]auditSpec{{2, "integration_installation.mystery", `"integration":"legion-reviewer"`}},
			[]permissionWant{{"alice", 0, 4, "write", ""}}},
		// Ever-member evidence follows a rename even when removal predates the grant loss.
		{"renamed team past member", func(in *recon.PermissionInput) {
			in.Teams = []recon.Team{{Slug: "new"}}
		}, []auditSpec{
			{1, "team.remove_member", `"team":"old","user":"alice"`},
			{2, "team.remove_repository", `"team":"old","repo":"acme/repo-1"`},
			{3, "team.rename", `"team":"new","name_was":"old"`},
		}, []permissionWant{{"alice", 0, 2, "", eventWhy("team.remove_repository", "previous team repository permission is not recorded")}, {"alice", 2, 4, "none", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := permissionInput()
			tc.setup(&in)
			in.Audit = auditEntries(t, tc.events)
			assertPermission(t, in, tc.want)
		})
	}
}
