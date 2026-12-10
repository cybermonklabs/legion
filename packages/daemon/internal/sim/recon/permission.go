package recon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Collaborator is a direct repository grant, not an effective permission read.
type Collaborator struct {
	Login string
	Role  string
}

// Team includes parent-chain teams, including teams with no direct repository grant.
// An empty Permission means no direct grant on this repository.
type Team struct {
	Slug       string
	Parent     string
	Permission string
	Members    []string
}

// OrgMember has role member or admin (an organization owner).
type OrgMember struct {
	Login string
	Role  string
}

// Installation is an organization's App installation at collection time.
// Selected repositories are deliberately not inferred from an installation list.
type Installation struct {
	ID          int64
	Slug        string
	Selection   string
	Permissions map[string]string
	Suspended   bool
}

// PermissionInput supplies one repository's complete grants and owner audit log.
type PermissionInput struct {
	Repository     string
	From           time.Time
	To             time.Time
	Logins         []string
	Direct         []Collaborator
	Teams          []Team
	BasePermission string
	Members        []OrgMember
	Installations  []Installation
	Audit          []AuditEntry
}

// PermissionSpan is a login's known effective level on [From, To).
type PermissionSpan struct {
	Login string
	From  time.Time
	To    time.Time
	Level string
}

// PermissionResult partitions each requested login's span into Spans and Unread.
type PermissionResult struct {
	Spans  []PermissionSpan
	Unread []UnreadSpan
}

type permissionTeam struct {
	parent  string
	level   string
	known   bool
	members map[string]bool
}

type permissionApp struct {
	Installation
	reachKnown bool
	reaches    bool
}

type permissionState struct {
	repository string
	logins     []string
	direct     map[string]string
	members    map[string]string
	base       string
	teams      map[string]*permissionTeam
	apps       map[string]*permissionApp
	unread     map[string]string
	aliases    map[string]string
	ever       map[string]map[string]bool
	entries    []AuditEntry
}

// Permission undoes later changes, retaining unread prefixes rather than
// supplying a clean default when an old grant is absent from an audit entry.
func Permission(in PermissionInput) (PermissionResult, error) {
	entries, err := orderedAudit(in.From, in.To, in.Audit)
	if err != nil {
		return PermissionResult{}, err
	}
	if owner, name, ok := strings.Cut(in.Repository, "/"); !ok || owner == "" || name == "" {
		return PermissionResult{}, fmt.Errorf("permission repository %q is not owner/name", in.Repository)
	}
	s := newPermissionState(in, entries)
	courses := make([]PermissionResult, len(s.logins))
	end := in.To
	for i := len(entries) - 1; i >= 0; {
		at := entries[i].At
		if at.Before(end) {
			s.record(courses, at, end)
		}
		for i >= 0 && entries[i].At.Equal(at) {
			s.undo(entries[i], i)
			i--
		}
		end = at
	}
	if in.From.Before(end) {
		s.record(courses, in.From, end)
	}
	var result PermissionResult
	for _, course := range courses {
		slices.Reverse(course.Spans)
		slices.Reverse(course.Unread)
		result.Spans = append(result.Spans, course.Spans...)
		result.Unread = append(result.Unread, course.Unread...)
	}
	return result, nil
}

func newPermissionState(in PermissionInput, entries []AuditEntry) *permissionState {
	s := &permissionState{
		repository: in.Repository, logins: sortedUnique(in.Logins), base: in.BasePermission,
		direct: make(map[string]string), members: make(map[string]string), teams: make(map[string]*permissionTeam),
		apps: make(map[string]*permissionApp), unread: make(map[string]string), aliases: make(map[string]string), ever: make(map[string]map[string]bool),
		entries: entries,
	}
	for _, grant := range in.Direct {
		s.direct[grant.Login] = grant.Role
	}
	for _, member := range in.Members {
		s.members[member.Login] = member.Role
	}
	// Rename aliases join membership evidence, not the mutable historical teams.
	for _, e := range entries {
		if e.Action == "team.rename" && e.text("name_was") != "" && e.text("team") != "" {
			s.aliases[s.teamName(e.text("name_was"))] = s.teamName(e.text("team"))
		}
	}
	for _, team := range in.Teams {
		name := s.teamName(team.Slug)
		state := &permissionTeam{parent: s.teamName(team.Parent), level: team.Permission, known: true, members: make(map[string]bool)}
		for _, login := range team.Members {
			state.members[login] = true
			s.addEver(name, login)
		}
		s.teams[name] = state
		if s.ever[s.canonical(name)] == nil {
			s.ever[s.canonical(name)] = make(map[string]bool)
		}
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "team.") && e.text("team") != "" && e.text("user") != "" {
			s.addEver(s.teamName(e.text("team")), e.text("user"))
		}
	}
	// Members of a child inherit every ancestor's repository grant.
	for range len(in.Teams) {
		for name, team := range s.teams {
			if team.parent != "" {
				for login := range s.ever[s.canonical(name)] {
					s.addEver(team.parent, login)
				}
			}
		}
	}
	for _, installation := range in.Installations {
		app := &permissionApp{Installation: installation, reachKnown: installation.Selection == "all", reaches: installation.Selection == "all"}
		key := installation.Slug
		if key == "" {
			key = strconv.FormatInt(installation.ID, 10)
		}
		s.apps[key] = app
	}
	for _, app := range s.apps {
		s.seedSelected(app, entries)
	}
	return s
}

// The latest named change establishes selected membership at this cut.
// An installation boundary prevents reusing evidence for an earlier installation.
func (s *permissionState) seedSelected(app *permissionApp, entries []AuditEntry) {
	if app.Selection != "selected" {
		return
	}
	app.reachKnown = false
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		integration := e.text("integration")
		if integration == "" || (integration != app.Slug && (app.ID == 0 || integration != strconv.FormatInt(app.ID, 10))) {
			continue
		}
		switch e.Action {
		case "integration_installation.repositories_added", "integration_installation.repositories_removed":
			names, err := changedRepositories(e)
			if err != nil {
				return
			}
			if slices.Contains(names, s.repository) {
				app.reachKnown = true
				app.reaches = e.Action == "integration_installation.repositories_added"
				return
			}
		case "integration_installation.suspend", "integration_installation.unsuspend", "integration_installation.version_updated":
			continue
		default:
			if strings.HasPrefix(e.Action, "integration_installation.") {
				return
			}
		}
	}
}

func (s *permissionState) teamName(name string) string {
	return strings.TrimPrefix(name, repositoryOwner(s.repository)+"/")
}

func (s *permissionState) canonical(name string) string {
	for range len(s.aliases) {
		if next := s.aliases[name]; next != "" {
			name = next
		} else {
			break
		}
	}
	return name
}

func (s *permissionState) addEver(team, login string) {
	team = s.canonical(team)
	if s.ever[team] == nil {
		s.ever[team] = make(map[string]bool)
	}
	s.ever[team][login] = true
}

func permissionLevel(level string) (int, bool) {
	switch strings.ToLower(level) {
	case "", "none":
		return 0, true
	case "read", "pull":
		return 1, true
	case "triage":
		return 2, true
	case "write", "push":
		return 3, true
	case "maintain":
		return 4, true
	case "admin":
		return 5, true
	default:
		return 0, false
	}
}

func (s *permissionState) record(courses []PermissionResult, from, to time.Time) {
	teams := slices.Sorted(maps.Keys(s.teams))
	apps := slices.Sorted(maps.Keys(s.apps))
	for i, login := range s.logins {
		level, why := s.level(login, teams, apps)
		course := &courses[i]
		if why != "" {
			if n := len(course.Unread); n > 0 && course.Unread[n-1].Why == why && course.Unread[n-1].From.Equal(to) {
				course.Unread[n-1].From = from
			} else {
				course.Unread = append(course.Unread, UnreadSpan{Subject: login, From: from, To: to, Why: why})
			}
		} else {
			if n := len(course.Spans); n > 0 && course.Spans[n-1].Level == level && course.Spans[n-1].From.Equal(to) {
				course.Spans[n-1].From = from
			} else {
				course.Spans = append(course.Spans, PermissionSpan{Login: login, From: from, To: to, Level: level})
			}
		}
	}
}

func (s *permissionState) level(login string, teams, apps []string) (string, string) {
	if why := s.unread[login]; why != "" {
		return "", why
	}
	direct, held := s.direct[login]
	if held && direct == "" {
		return "", "direct permission is not recorded"
	}
	best, ok := permissionLevel(direct)
	if !ok {
		return "", "unknown direct permission " + direct
	}
	if role, member := s.members[login]; member {
		if role == "" {
			return "", "organization role is not recorded"
		}
		if role == "admin" {
			best = 5
		} else if role != "member" {
			return "", "unknown organization role " + role
		} else if s.base == "" {
			return "", "organization base permission is not recorded"
		} else if base, known := permissionLevel(s.base); !known {
			return "", "unknown organization base permission " + s.base
		} else {
			best = max(best, base)
		}
	}
	for _, name := range teams {
		team := s.teams[name]
		if !team.members[login] {
			continue
		}
		for depth := 0; name != ""; depth++ {
			grant := s.teams[name]
			if depth >= len(s.teams) || grant == nil || !grant.known {
				return "", "team " + name + " has no readable grant or parent chain"
			}
			level, known := permissionLevel(grant.level)
			if !known {
				return "", "unknown team permission " + grant.level
			}
			best = max(best, level)
			name = grant.parent
		}
	}
	if strings.HasSuffix(login, "[bot]") {
		for _, key := range apps {
			app := s.apps[key]
			if app.Suspended {
				continue
			}
			if app.Slug == "" {
				return "", "installation has no App slug"
			}
			if login != app.Slug+"[bot]" {
				continue
			}
			if !app.reachKnown {
				return "", "installation " + app.Slug + " repository selection is unread"
			}
			if !app.reaches {
				continue
			}
			if app.Permissions["contents"] != "write" {
				return "", "installation " + app.Slug + " has no contents: write grant"
			}
			best = max(best, 3)
		}
	}
	return [...]string{"none", "read", "triage", "write", "maintain", "admin"}[best], ""
}

func (s *permissionState) mark(login, why string) {
	if login != "" {
		s.unread[login] = why
		return
	}
	for _, subject := range s.logins {
		s.unread[subject] = why
	}
}

func (s *permissionState) markTeam(team, why string) {
	members, held := s.ever[s.canonical(team)]
	if !held {
		s.mark("", why)
		return
	}
	for login := range members {
		s.mark(login, why)
	}
}

func (s *permissionState) app(integration string) (string, *permissionApp) {
	if app := s.apps[integration]; app != nil {
		return integration, app
	}
	for key, app := range s.apps {
		if app.ID != 0 && strconv.FormatInt(app.ID, 10) == integration {
			return key, app
		}
	}
	return integration, nil
}

func (s *permissionState) markApp(integration, why string) {
	_, app := s.app(integration)
	if app != nil && app.Slug != "" {
		s.mark(app.Slug+"[bot]", why)
		return
	}
	if integration != "" {
		if _, err := strconv.ParseInt(integration, 10, 64); err != nil {
			s.mark(integration+"[bot]", why)
			return
		}
	}
	for _, login := range s.logins {
		if strings.HasSuffix(login, "[bot]") {
			s.mark(login, why)
		}
	}
}

// permissionFamily reports whether action may change a repository grant. An organization
// invitation grants nothing: org.add_member records its acceptance, and an email invitation
// names no user an undo could place.
func permissionFamily(action string) bool {
	if action == "org.invite_member" || action == "org.cancel_invitation" {
		return false
	}
	return (strings.HasPrefix(action, "repo.") && strings.Contains(action, "member")) ||
		strings.HasPrefix(action, "team.") ||
		(strings.HasPrefix(action, "org.") && (strings.Contains(action, "member") || strings.Contains(action, "collaborator") || strings.HasPrefix(action, "org.update_default"))) ||
		strings.HasPrefix(action, "integration_installation.")
}

func (s *permissionState) undo(e AuditEntry, before int) {
	if !permissionFamily(e.Action) {
		return
	}
	repoScoped := strings.HasPrefix(e.Action, "repo.") ||
		(strings.HasPrefix(e.Action, "team.") && strings.Contains(e.Action, "repository")) ||
		e.Action == "org.add_outside_collaborator"
	if repo := e.text("repo"); repoScoped && repo != "" && repo != s.repository {
		return
	}
	user, team := e.text("user"), s.teamName(e.text("team"))
	fail := func(detail string) { s.mark(user, eventReason(e, detail)) }
	switch e.Action {
	case "repo.add_member", "org.add_outside_collaborator":
		if e.Action == "org.add_outside_collaborator" {
			user = e.text("invitee")
		}
		if e.text("repo") == "" || user == "" {
			fail("missing repo or user")
			return
		}
		delete(s.direct, user)
	case "repo.update_member":
		old := e.text("old_repo_permission")
		if _, known := permissionLevel(old); e.text("repo") == "" || user == "" || old == "" || !known {
			fail("missing or invalid old_repo_permission, repo or user")
			return
		}
		s.direct[user] = old
	case "repo.remove_member", "org.remove_outside_collaborator", "org.convert_to_outside_collaborator", "org.remove_member":
		fail("previous grant is not recorded")
	case "org.add_member":
		if user == "" {
			fail("missing user")
			return
		}
		delete(s.members, user)
	case "org.update_default_repository_permission":
		old := e.text("old_default_repository_permission")
		if _, known := permissionLevel(old); old == "" || !known {
			for login := range s.members {
				s.mark(login, eventReason(e, "missing or invalid old_default_repository_permission"))
			}
			return
		}
		s.base = old
	case "team.add_repository", "team.update_repository_permission", "team.remove_repository", "team.add_member", "team.remove_member", "team.create", "team.rename":
		s.undoTeam(e, team, user)
	case "integration_installation.create", "integration_installation.destroy", "integration_installation.suspend", "integration_installation.unsuspend", "integration_installation.repositories_added", "integration_installation.repositories_removed", "integration_installation.version_updated":
		s.undoApp(e, before)
	default:
		why := "unknown audit action " + e.Action
		switch {
		case strings.HasPrefix(e.Action, "integration_installation."):
			s.markApp(e.text("integration"), why)
		case strings.HasPrefix(e.Action, "org.update_default"):
			for login := range s.members {
				s.mark(login, why)
			}
		case strings.HasPrefix(e.Action, "team.") && user == "" && team != "":
			s.markTeam(team, why)
		default:
			if user == "" {
				user = e.text("invitee")
			}
			s.mark(user, why)
		}
	}
}

func (s *permissionState) undoTeam(e AuditEntry, name, user string) {
	fail := func(detail string) { s.markTeam(name, eventReason(e, detail)) }
	if name == "" {
		s.mark("", eventReason(e, "missing team"))
		return
	}
	team := s.teams[name]
	switch e.Action {
	case "team.create":
		delete(s.teams, name)
		return
	case "team.rename":
		old := s.teamName(e.text("name_was"))
		if old == "" || team == nil || s.teams[old] != nil {
			fail("missing or unplaceable name_was")
			return
		}
		delete(s.teams, name)
		s.teams[old] = team
		for _, child := range s.teams {
			if child.parent == name {
				child.parent = old
			}
		}
		return
	case "team.remove_repository":
		fail("previous team repository permission is not recorded")
		if team != nil {
			team.known = false
		}
		return
	}
	if team == nil {
		if user != "" {
			s.mark(user, eventReason(e, "team has no readable grant or parent chain"))
		} else {
			fail("team has no readable grant or parent chain")
		}
		team = &permissionTeam{members: make(map[string]bool)}
		s.teams[name] = team
	}
	switch e.Action {
	case "team.add_repository", "team.update_repository_permission":
		if e.text("repo") == "" {
			fail("missing repo")
			return
		}
		if e.Action == "team.add_repository" {
			team.level, team.known = "none", true
			return
		}
		old := e.text("old_repo_permission")
		if _, known := permissionLevel(old); old == "" || !known {
			fail("missing or invalid old_repo_permission")
			return
		}
		team.level, team.known = old, true
	case "team.add_member", "team.remove_member":
		if user == "" {
			fail("missing user")
			return
		}
		if e.Action == "team.add_member" {
			delete(team.members, user)
		} else {
			team.members[user] = true
		}
	}
}

func (s *permissionState) undoApp(e AuditEntry, before int) {
	integration := e.text("integration")
	key, app := s.app(integration)
	fail := func(detail string) { s.markApp(integration, eventReason(e, detail)) }
	if integration == "" {
		fail("missing integration")
		return
	}
	if e.Action == "integration_installation.create" {
		delete(s.apps, key)
		return
	}
	if e.Action == "integration_installation.destroy" {
		var permissions map[string]string
		if err := e.decode("permissions", &permissions); err != nil || permissions == nil {
			fail("missing or invalid permissions")
			return
		}
		selection := e.text("repository_selection")
		if selection != "all" && selection != "selected" {
			fail("missing or invalid repository_selection")
			return
		}
		slug := integration
		if _, err := strconv.ParseInt(integration, 10, 64); err == nil {
			fail("destroyed installation has no App slug")
			return
		}
		s.apps[key] = &permissionApp{Installation: Installation{Slug: slug, Selection: selection, Permissions: permissions}, reachKnown: selection == "all", reaches: selection == "all"}
		s.seedSelected(s.apps[key], s.entries[:before])
		return
	}
	if app == nil {
		fail("installation is not held")
		return
	}
	switch e.Action {
	case "integration_installation.suspend":
		app.Suspended = false
	case "integration_installation.unsuspend":
		app.Suspended = true
	case "integration_installation.repositories_added", "integration_installation.repositories_removed":
		if e.Action == "integration_installation.repositories_removed" && app.Selection == "all" && e.text("repository_selection") == "all" &&
			!e.has("repositories_removed_names") && !e.has("repositories_added_names") {
			// GitHub records a repository deleted from the organization as a removal naming no
			// repository from each installation that reaches all its repositories: such an
			// installation reaches this repository before the entry as after it.
			return
		}
		names, err := changedRepositories(e)
		if err != nil {
			fail(err.Error())
			return
		}
		if !slices.Contains(names, s.repository) {
			return
		}
		if e.text("repository_selection") != "selected" {
			fail("repository change has no selected repository_selection")
			return
		}
		app.Selection = "selected"
		app.reachKnown = true
		app.reaches = e.Action == "integration_installation.repositories_removed"
	case "integration_installation.version_updated":
		permissions, err := previousAppPermissions(e)
		if err != nil {
			fail(err.Error())
			return
		}
		app.Permissions = permissions
	}
}

// changedRepositories reads the repositories a repositories_added or repositories_removed entry
// names: an addition's repositories_added_names, and a removal's repositories_removed_names, or
// its repositories_added_names where it has no repositories_removed_names.
func changedRepositories(e AuditEntry) ([]string, error) {
	key := "repositories_added_names"
	if e.Action == "integration_installation.repositories_removed" {
		if e.has("repositories_removed_names") {
			key = "repositories_removed_names"
		} else if !e.has(key) {
			return nil, errors.New("missing repositories_removed_names and repositories_added_names")
		}
	}
	var names []string
	if err := e.decode(key, &names); err != nil || names == nil {
		return nil, errors.New("missing or invalid " + key)
	}
	return names, nil
}

// previousAppPermissions undoes a version_updated entry: the permissions before it are the
// unchanged ones, with each changed permission's old level restored and each added one left out.
// GitHub omits a map of changes it has nothing to put in, and writes an upgrade's new level
// alone. A changed permission with no old level is left out of the previous permissions, but
// contents, the one permission a reviewer level reads, leaves the entry unplaceable.
func previousAppPermissions(e AuditEntry) (map[string]string, error) {
	var unchanged map[string]string
	if err := e.decode("permissions_unchanged", &unchanged); err != nil || unchanged == nil {
		return nil, errors.New("missing or invalid permissions_unchanged")
	}
	for _, key := range []string{"permissions_upgraded", "permissions_downgraded", "permissions_removed"} {
		changed, err := optionalPermissions(e, key)
		if err != nil {
			return nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(changed)) {
			var change struct {
				Old string `json:"old"`
			}
			switch {
			case json.Unmarshal(changed[name], &change) == nil && change.Old != "":
				unchanged[name] = change.Old
			case name == "contents":
				return nil, fmt.Errorf("%s %s has no old value", key, name)
			default:
				delete(unchanged, name)
			}
		}
	}
	added, err := optionalPermissions(e, "permissions_added")
	if err != nil {
		return nil, err
	}
	for name := range added {
		delete(unchanged, name)
	}
	return unchanged, nil
}

// optionalPermissions decodes a version_updated entry's map of permissions under key. GitHub
// omits a map it has nothing to put in, so an absent key is empty, but a present one must hold a
// map.
func optionalPermissions(e AuditEntry, key string) (map[string]json.RawMessage, error) {
	if !e.has(key) {
		return nil, nil
	}
	var permissions map[string]json.RawMessage
	if err := e.decode(key, &permissions); err != nil || permissions == nil {
		return nil, errors.New("invalid " + key)
	}
	return permissions, nil
}
