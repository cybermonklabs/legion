package contracts

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	exceptionPrefix = "notifications.envoy.exceptions."
	keptPrefix      = "notifications.envoy.kept."
)

var projectKey = regexp.MustCompile(ProjectKeyPattern)

func isLiteral(token string) bool {
	return token != "" && token != "*" && token != ">"
}

func projectOfToken(token string) string {
	if projectKey.MatchString(token) {
		return token
	}
	return NoProject
}

func IssueProject(key string) (string, bool) {
	project, number, found := strings.Cut(key, "-")
	if !found || number == "" || strings.Trim(number, "0123456789") != "" || !projectKey.MatchString(project) {
		return "", false
	}
	return project, true
}

func legionTokenProject(token string) string {
	if token == "" || strings.Trim(token, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return NoProject
	}
	return projectOfToken(strings.ToUpper(token))
}

func RoleProject(role string) string {
	rest, found := strings.CutPrefix(role, "legion-")
	if !found {
		return NoProject
	}
	token, after, found := strings.Cut(rest, "-")
	if !found || after == "" {
		return NoProject
	}
	return legionTokenProject(token)
}

func roleLaneProject(rest []string) string {
	if len(rest) >= 2 {
		return projectOfToken(rest[0])
	}
	return RoleProject(rest[0])
}

type subjectProjectRow struct {
	family string
	read   func(rest []string) (project, repo string)
}

func noProject([]string) (string, string) { return NoProject, "" }

var subjectProjectRows []subjectProjectRow

func init() {
	subjectProjectRows = []subjectProjectRow{
		{family: "notifications.dispatch.issue.>", read: func(rest []string) (string, string) {
			if project, ok := IssueProject(rest[0]); ok {
				return project, ""
			}
			return projectOfToken(rest[0]), ""
		}},
		{family: "notifications.dispatch.document.>", read: func(rest []string) (string, string) { return projectOfToken(rest[0]), "" }},
		{family: "notifications.dispatch.project.>", read: func(rest []string) (string, string) { return projectOfToken(rest[0]), "" }},
		{family: "notifications.dispatch.record.>", read: func(rest []string) (string, string) { return projectOfToken(rest[0]), "" }},
		{family: native.DispatchAgentPrefix + ">", read: func(rest []string) (string, string) { return projectOfToken(rest[0]), "" }},
		{family: "notifications.dispatch.server.>", read: noProject},
		{family: "notifications.agent.>", read: func(rest []string) (string, string) {
			if len(rest) >= 2 {
				return projectOfToken(rest[0]), ""
			}
			return NoProject, ""
		}},
		{family: "notifications.role.>", read: func(rest []string) (string, string) { return roleLaneProject(rest), "" }},
		{family: "notifications.legion.>", read: func(rest []string) (string, string) {
			if len(rest) >= 2 {
				return legionTokenProject(rest[0]), ""
			}
			return NoProject, ""
		}},
		{family: "notifications.github.>", read: func(rest []string) (string, string) {
			if owner, repo, _, _, ok := native.ParseMergeStateSubject(GithubTopicPrefix + strings.Join(rest, ".")); ok {
				return "", owner + "/" + repo
			}
			if len(rest) < 2 || (rest[0] == "_" && rest[1] == "_") {
				return "", ""
			}
			return "", rest[0] + "/" + rest[1]
		}},
		{family: "notifications.slack.>", read: noProject},
		{family: "notifications.ghostwispr.>", read: noProject},
		{family: "notifications.whatsapp.>", read: noProject},
		{family: "notifications.team.>", read: noProject},
		{family: "notifications.envoy.exceptions.>", read: func(rest []string) (string, string) {
			project, repo, ok := SubjectProject(strings.Join(rest, "."))
			if !ok {
				return NoProject, ""
			}
			return project, repo
		}},
		{family: "notifications.envoy.kept.>", read: func(rest []string) (string, string) {
			if rest[0] == "for" && len(rest) >= 4 {
				rest = rest[2:]
			}
			if (rest[0] == "role" || rest[0] == "cursor") && len(rest) >= 2 {
				return roleLaneProject(rest[1:]), ""
			}
			return NoProject, ""
		}},
		{family: native.NoticePrefix + ">", read: func(rest []string) (string, string) {
			if len(rest) >= 2 {
				return projectOfToken(rest[0]), ""
			}
			return NoProject, ""
		}},
		{family: native.BrokerWakePrefix + ">", read: noProject},
		{family: "notifications.envoy.resume.>", read: noProject},
		{family: GithubRateTopicPrefix + ">", read: noProject},
		{family: "envoy.private.direct_send.>", read: noProject},
		{family: "notifications.envoy.takeover.>", read: func(rest []string) (string, string) {
			if len(rest) == 4 {
				return projectOfToken(rest[0]), ""
			}
			return RoleProject(rest[0]), ""
		}},
		{family: native.SessionMailboxPrefix + ">", read: noProject},
		{family: native.RoleMailboxPrefix + ">", read: noProject},
		{family: native.MailboxFencePrefix + ">", read: noProject},
		{family: native.ContextPrefix + ">", read: noProject},
		{family: native.AuthorityRecordPrefix + ">", read: noProject},
		{family: native.AuthorityPassSubject, read: noProject},
		{family: native.AuthorityIndexSubject, read: noProject},
		{family: native.CopyFencePrefix + ">", read: noProject},
		{family: native.DeadLetterPrefix + ">", read: noProject},
		{family: native.AgentInputCutSubject, read: noProject},
		{family: native.CatchupVisibilitySubject, read: noProject},
		{family: native.CatchupWitnessSubject, read: noProject},
		{family: native.RetirePrefix + ">", read: noProject},
		{family: "$KV." + native.TransfersBucket + ".>", read: noProject},
	}
}

func SubjectProjectFamilies() []string {
	families := make([]string, len(subjectProjectRows))
	for i, row := range subjectProjectRows {
		families[i] = row.family
	}
	return families
}

func familyRest(family, subject string) (string, bool) {
	prefix, wildcard := strings.CutSuffix(family, ">")
	if !wildcard {
		return "", subject == family
	}
	if len(subject) > len(prefix) && strings.HasPrefix(subject, prefix) {
		return subject[len(prefix):], true
	}
	return "", false
}

func SubjectProject(subject string) (project, repo string, ok bool) {
	for _, row := range subjectProjectRows {
		if rest, named := familyRest(row.family, subject); named {
			project, repo = row.read(strings.Split(rest, "."))
			return project, repo, true
		}
	}
	if !strings.HasPrefix(subject, "notifications.") {
		return "", "", false
	}
	return NoProject, "", true
}

func keptLane(topic string) (kind string, rest []string, ok bool) {
	lane, found := strings.CutPrefix(topic, keptPrefix)
	if !found {
		return "", nil, false
	}
	kind, after, _ := strings.Cut(lane, ".")
	if kind != "role" && kind != "cursor" {
		return "", nil, false
	}
	return kind, strings.Split(after, "."), true
}

func CanonicalTopic(topic string) (canonical string, legacy bool) {
	if rest, found := strings.CutPrefix(topic, DispatchIssueTopicPrefix); found {
		key, _, _ := strings.Cut(rest, ".")
		if project, ok := IssueProject(key); ok {
			return DispatchIssueTopicPrefix + project + "." + rest, true
		}
		return topic, false
	}
	if session, found := strings.CutPrefix(topic, AgentTopicPrefix); found {
		if !strings.Contains(session, ".") && isLiteral(session) {
			return AgentTopicPrefix + "*." + session, true
		}
		return topic, false
	}
	if role, found := strings.CutPrefix(topic, RoleTopicPrefix); found {
		if !strings.Contains(role, ".") && isLiteral(role) {
			return RoleTopicPrefix + RoleProject(role) + "." + role, true
		}
		return topic, false
	}
	if wrapped, found := strings.CutPrefix(topic, exceptionPrefix); found {
		if canonical, legacy := CanonicalTopic(wrapped); legacy {
			return exceptionPrefix + canonical, true
		}
		return topic, false
	}
	if kind, rest, ok := keptLane(topic); ok && len(rest) == 1 && isLiteral(rest[0]) {
		return keptPrefix + kind + "." + RoleProject(rest[0]) + "." + rest[0], true
	}
	return topic, false
}

func LegacyIssueFilter(topic string) (canonical string, legacy bool) {
	if wrapped, found := strings.CutPrefix(topic, exceptionPrefix); found {
		if canonical, legacy := LegacyIssueFilter(wrapped); legacy {
			return exceptionPrefix + canonical, true
		}
		return "", false
	}
	tokens := strings.Split(topic, ".")
	if len(tokens) < 4 || !familyToken(tokens[0], "notifications") || !familyToken(tokens[1], "dispatch") || !familyToken(tokens[2], "issue") {
		return "", false
	}
	rest := tokens[3:]
	if issueKeyToken(rest[0]) || (issueFilterMatches(rest, issueKeyToken) && !issueFilterMatches(rest, projectKey.MatchString, issueKeyToken)) {
		return DispatchIssueTopicPrefix + "*." + strings.Join(rest, "."), true
	}
	return "", false
}

func familyToken(token, name string) bool { return token == name || token == "*" }

func issueFilterMatches(tokens []string, lead ...func(string) bool) bool {
	fixed, open := tokens, false
	if len(tokens) > 0 && tokens[len(tokens)-1] == ">" {
		fixed, open = tokens[:len(tokens)-1], true
	}
	if !open && len(fixed) < len(lead)+2 {
		return false
	}
	for i, token := range fixed {
		class := issueTypeToken
		if i < len(lead) {
			class = lead[i]
		}
		if token != "*" && !class(token) {
			return false
		}
	}
	return true
}

func issueKeyToken(token string) bool  { return strings.Contains(token, "-") }
func issueTypeToken(token string) bool { return !strings.Contains(token, "-") }

var issueFamily = strings.Split(strings.TrimSuffix(DispatchIssueTopicPrefix, "."), ".")

type IssueReloadHintKind string

const (
	IssueReloadHintIssue   IssueReloadHintKind = "issue"
	IssueReloadHintProject IssueReloadHintKind = "project"
	IssueReloadHintScope   IssueReloadHintKind = "scope"
)

// IssueReloadHint is one entry of IssueReloadHints: one issue (Kind issue, with Project and Key),
// one project's issues (Kind project, with Project) or the issues the context's scope permits
// (Kind scope, with neither). Kind says which, so the zero value is no hint rather than the widest.
type IssueReloadHint struct {
	Kind    IssueReloadHintKind
	Project string
	Key     string
}

// IssueReloadHints classifies applied follows as reloadable Dispatch issue state, not a recovery
// of lost events. A follow names one issue when every issue subject it can match is that issue's,
// even under a wildcard project, since a key is valid only under its own project; else one project
// when every match is in it; else the scope's issues. A follow that can match no issue subject
// names nothing. Entries are distinct, sorted by project then key with empty values first, and a
// broader entry does not remove a narrower one.
func IssueReloadHints(follows []string) []IssueReloadHint {
	var hints []IssueReloadHint
	for _, follow := range follows {
		if hint, ok := issueReloadHint(follow); ok {
			hints = append(hints, hint)
		}
	}
	slices.SortFunc(hints, func(a, b IssueReloadHint) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Key, b.Key))
	})
	return slices.Compact(hints)
}

func issueReloadHint(follow string) (IssueReloadHint, bool) {
	form := follow
	if canonical, legacy := CanonicalTopic(follow); legacy {
		form = canonical
	} else if canonical, legacy := LegacyIssueFilter(follow); legacy {
		form = canonical
	}
	tokens := strings.Split(form, ".")
	for i, name := range issueFamily {
		switch {
		case i == len(tokens)-1 && tokens[i] == ">":
			return IssueReloadHint{Kind: IssueReloadHintScope}, true
		case i >= len(tokens) || !familyToken(tokens[i], name):
			return IssueReloadHint{}, false
		}
	}
	rest := tokens[len(issueFamily):]
	if !issueFilterMatches(rest, projectKey.MatchString, issueKeyToken) {
		return IssueReloadHint{}, false
	}
	if len(rest) > 1 && isLiteral(rest[1]) {
		project, ok := IssueProject(rest[1])
		if !ok || (isLiteral(rest[0]) && rest[0] != project) {
			return IssueReloadHint{}, false
		}
		return IssueReloadHint{Kind: IssueReloadHintIssue, Project: project, Key: rest[1]}, true
	}
	if isLiteral(rest[0]) {
		return IssueReloadHint{Kind: IssueReloadHintProject, Project: rest[0]}, true
	}
	return IssueReloadHint{Kind: IssueReloadHintScope}, true
}

func isProjectPosition(token string) bool {
	return projectKey.MatchString(token) || token == NoProject || token == "*"
}

func LegacyTwin(canonical string) (string, bool) {
	if rest, found := strings.CutPrefix(canonical, DispatchIssueTopicPrefix); found {
		project, keyed, found := strings.Cut(rest, ".")
		key, _, _ := strings.Cut(keyed, ".")
		keyProject, ok := IssueProject(key)
		if !found || !ok || project != keyProject {
			return "", false
		}
		return DispatchIssueTopicPrefix + keyed, true
	}
	for _, prefix := range []string{AgentTopicPrefix, RoleTopicPrefix} {
		if rest, found := strings.CutPrefix(canonical, prefix); found {
			tokens := strings.Split(rest, ".")
			if len(tokens) == 2 && isProjectPosition(tokens[0]) && isLiteral(tokens[1]) {
				return prefix + tokens[1], true
			}
			return "", false
		}
	}
	if wrapped, found := strings.CutPrefix(canonical, exceptionPrefix); found {
		if twin, ok := LegacyTwin(wrapped); ok {
			return exceptionPrefix + twin, true
		}
		return "", false
	}
	if kind, rest, ok := keptLane(canonical); ok && len(rest) == 2 && isProjectPosition(rest[0]) && isLiteral(rest[1]) {
		return keptPrefix + kind + "." + rest[1], true
	}
	return "", false
}

func TopicForms(topic string) []string {
	forms := []string{topic}
	if canonical, legacy := CanonicalTopic(topic); legacy {
		forms = append(forms, canonical)
	} else if twin, ok := LegacyTwin(topic); ok {
		forms = append(forms, twin)
	}
	return forms
}

// TopicOfForms is the topic whose forms forms names, as TopicForms gives them, in its new form
// (CanonicalTopic of forms[0]): false where forms is empty or names a form that is not one of
// TopicForms(forms[0]), which is a form of another topic. A read of one topic's forms, such as
// Dispatch's read of a topic's native followers, takes no forms of two.
func TopicOfForms(forms []string) (string, bool) {
	if len(forms) == 0 {
		return "", false
	}
	of := TopicForms(forms[0])
	for _, form := range forms[1:] {
		if !slices.Contains(of, form) {
			return "", false
		}
	}
	topic, _ := CanonicalTopic(forms[0])
	return topic, true
}

func CanonicalRole(role string) (project, name string, legacy bool) {
	if project, name, found := strings.Cut(role, "."); found {
		if (projectKey.MatchString(project) || project == NoProject) && name != "" && !strings.Contains(name, ".") {
			return project, name, false
		}
	}
	return RoleProject(role), role, true
}

var issueEventKeyPattern = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-[0-9]+$`)

func IssueEventKey(subject string) (key string, legacy, ok bool) {
	rest, found := strings.CutPrefix(subject, DispatchIssueTopicPrefix)
	if !found {
		return "", false, false
	}
	first, after, _ := strings.Cut(rest, ".")
	if issueEventKeyPattern.MatchString(first) {
		return first, true, true
	}
	second, _, _ := strings.Cut(after, ".")
	if match := issueEventKeyPattern.FindStringSubmatch(second); match != nil && match[1] == first {
		return second, false, true
	}
	return "", false, false
}

func RoleClaimKey(project, role string) string {
	if project == RoleProject(role) {
		return role
	}
	return project + "." + role
}

func ClaimProject(role, requested string) (string, error) {
	own := RoleProject(role)
	if requested == "" {
		return own, nil
	}
	if own != NoProject {
		if requested != own {
			return "", fmt.Errorf("role %s works for project %s, and a claim of it cannot ask for project %s", role, own, requested)
		}
		return own, nil
	}
	if !projectKey.MatchString(requested) && requested != NoProject {
		return "", fmt.Errorf("a claim of role %s asks for project %s, which is no project key", role, requested)
	}
	return requested, nil
}

type RoleClaimName struct {
	Project string
	Role    string
	Key     string
	Legacy  bool
}

func RoleClaimOf(role string) (RoleClaimName, error) {
	requested, name, legacy := CanonicalRole(role)
	if legacy {
		requested = ""
	}
	project, err := ClaimProject(name, requested)
	if err != nil {
		own := RoleProject(name)
		return RoleClaimName{Project: own, Role: name, Key: RoleClaimKey(own, name), Legacy: legacy}, err
	}
	return RoleClaimName{Project: project, Role: name, Key: RoleClaimKey(project, name), Legacy: legacy}, nil
}

func ParseRoleClaimKey(key string) (project, role string) {
	if project, role, found := strings.Cut(key, "."); found {
		if (projectKey.MatchString(project) || project == NoProject) && role != "" && !strings.Contains(role, ".") {
			return project, role
		}
	}
	return RoleProject(key), key
}
