package contracts

import (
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

func githubRepository(tokens []string) string {
	if len(tokens) < 2 || (tokens[0] == "_" && tokens[1] == "_") {
		return ""
	}
	return tokens[0] + "/" + tokens[1]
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
		{family: native.GithubMergeStatePrefix + ">", read: func(rest []string) (string, string) { return "", githubRepository(rest[1:]) }},
		{family: "notifications.github.>", read: func(rest []string) (string, string) { return "", githubRepository(rest) }},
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
			if rest[0] == "daemon" && len(rest) >= 3 {
				return projectOfToken(rest[1]), ""
			}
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

func PrivateSubject(project, subject string) string {
	return PrivatePrefix + project + "." + subject
}

func SplitPrivate(name string) (project, subject string, ok bool) {
	rest, found := strings.CutPrefix(name, PrivatePrefix)
	if !found {
		return "", "", false
	}
	project, subject, found = strings.Cut(rest, ".")
	if !found || !projectKey.MatchString(project) || !strings.HasPrefix(subject, "notifications.") || len(subject) == len("notifications.") {
		return "", "", false
	}
	return project, subject, true
}

func PublicForm(name string) string {
	if _, subject, private := SplitPrivate(name); private {
		return subject
	}
	return name
}

// PublicSpellings is the public subjects that a follow is matched with for the event stored on name.
// A private event is stored on one subject, so its follows are matched with each form of its public
// name. A public name is matched alone: the other form of a public event is a message of its own.
func PublicSpellings(name string) []string {
	if _, subject, private := SplitPrivate(name); private {
		return TopicForms(subject)
	}
	return []string{name}
}

func DispatchRecordSubjectParts(subject string) (project, issueKey, eventType string, ok bool) {
	wrapper, canonical, private := SplitPrivate(subject)
	if strings.HasPrefix(subject, PrivatePrefix) && !private {
		return "", "", "", false
	}
	if !private {
		canonical = subject
	}
	rest, found := strings.CutPrefix(canonical, DispatchRecordTopicPrefix)
	if !found {
		return "", "", "", false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) != 4 || !projectKey.MatchString(tokens[0]) || !issueEventKeyPattern.MatchString(tokens[1]) ||
		(private && wrapper != tokens[0]) || (tokens[2] != "plan" && tokens[2] != "step") || tokens[3] != "recorded" {
		return "", "", "", false
	}
	return tokens[0], tokens[1], tokens[2] + "." + tokens[3], true
}

func PrivateRecordFilter(topic string) (string, bool) {
	filter, ends := appendPrivateRecordFilter(nil, nil, topic)
	return string(filter), len(ends) != 0
}

func SubjectProject(subject string) (project, repo string, ok bool) {
	if private, wrapped, isPrivate := SplitPrivate(subject); isPrivate {
		if strings.HasPrefix(wrapped, DispatchRecordTopicPrefix) {
			if _, _, _, valid := DispatchRecordSubjectParts(subject); !valid {
				return "", "", false
			}
		}
		_, repo, _ := SubjectProject(wrapped)
		return private, repo, true
	}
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

// SubjectProjects is every project a subject or a topic pattern names: the one SubjectProject reads,
// the one of an issue key behind a wildcard, and, for a role subject, the one its role's claim works
// for, which can differ from the project token before it. It names no NoProject.
func SubjectProjects(topic string) []string {
	var named []string
	add := func(project string) {
		if project != "" && project != NoProject && !slices.Contains(named, project) {
			named = append(named, project)
		}
	}
	if project, _, ok := SubjectProject(topic); ok {
		add(project)
	}
	if rest, isIssue := strings.CutPrefix(topic, DispatchIssueTopicPrefix); isIssue {
		if first, after, found := strings.Cut(rest, "."); found && first == "*" {
			key, _, _ := strings.Cut(after, ".")
			if project, isKey := IssueProject(key); isKey {
				add(project)
			}
		}
	}
	if lane, isRole := strings.CutPrefix(topic, RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		claim, _ := RoleClaimOf(lane)
		add(claim.Project)
	}
	return named
}

func keptLane(topic string) (lane string, ok bool) {
	rest, found := strings.CutPrefix(topic, keptPrefix)
	if !found {
		return "", false
	}
	kind, lane, _ := strings.Cut(rest, ".")
	return lane, kind == "role" || kind == "cursor"
}

func missingProject(topic string) (at int, project string, legacy bool) {
	if rest, found := strings.CutPrefix(topic, DispatchIssueTopicPrefix); found {
		key, _, _ := strings.Cut(rest, ".")
		project, legacy = IssueProject(key)
		return len(DispatchIssueTopicPrefix), project, legacy
	}
	if session, found := strings.CutPrefix(topic, AgentTopicPrefix); found {
		return len(AgentTopicPrefix), "*", !strings.Contains(session, ".") && isLiteral(session)
	}
	if role, found := strings.CutPrefix(topic, RoleTopicPrefix); found {
		return missingRoleProject(topic, role)
	}
	if wrapped, found := strings.CutPrefix(topic, exceptionPrefix); found {
		at, project, legacy = missingProject(wrapped)
		return len(exceptionPrefix) + at, project, legacy
	}
	if role, ok := keptLane(topic); ok {
		return missingRoleProject(topic, role)
	}
	return 0, "", false
}

func missingRoleProject(topic, role string) (at int, project string, legacy bool) {
	if strings.Contains(role, ".") || !isLiteral(role) {
		return 0, "", false
	}
	return len(topic) - len(role), RoleProject(role), true
}

// CanonicalTopic gives a topic that names no project its form with the project, and reports whether
// topic was such a legacy form. It and LegacyTwin build a stored notice's subject from keptPrefix
// itself, because natslayout/verify's scan judges only what is appended to a constant prefix.
func CanonicalTopic(topic string) (canonical string, legacy bool) {
	at, project, legacy := missingProject(topic)
	if !legacy {
		return topic, false
	}
	if strings.HasPrefix(topic, keptPrefix) {
		return keptPrefix + topic[len(keptPrefix):at] + project + "." + topic[at:], true
	}
	return topic[:at] + project + "." + topic[at:], true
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

func isProjectPosition(token string) bool {
	return projectKey.MatchString(token) || token == NoProject || token == "*"
}

func projectToken(canonical string) (at, end int, ok bool) {
	if rest, found := strings.CutPrefix(canonical, DispatchIssueTopicPrefix); found {
		project, keyed, found := strings.Cut(rest, ".")
		key, _, _ := strings.Cut(keyed, ".")
		keyProject, valid := IssueProject(key)
		return len(DispatchIssueTopicPrefix), len(canonical) - len(keyed), found && valid && project == keyProject
	}
	for _, prefix := range [...]string{AgentTopicPrefix, RoleTopicPrefix} {
		if name, found := strings.CutPrefix(canonical, prefix); found {
			return projectTokenOfName(canonical, name)
		}
	}
	if wrapped, found := strings.CutPrefix(canonical, exceptionPrefix); found {
		at, end, ok = projectToken(wrapped)
		return len(exceptionPrefix) + at, len(exceptionPrefix) + end, ok
	}
	if name, kept := keptLane(canonical); kept {
		return projectTokenOfName(canonical, name)
	}
	return 0, 0, false
}

func projectTokenOfName(canonical, name string) (at, end int, ok bool) {
	project, bare, found := strings.Cut(name, ".")
	if !found || strings.Contains(bare, ".") || !isProjectPosition(project) || !isLiteral(bare) {
		return 0, 0, false
	}
	return len(canonical) - len(name), len(canonical) - len(bare), true
}

func LegacyTwin(canonical string) (string, bool) {
	at, end, ok := projectToken(canonical)
	if !ok {
		return "", false
	}
	if strings.HasPrefix(canonical, keptPrefix) {
		return keptPrefix + canonical[len(keptPrefix):at] + canonical[end:], true
	}
	return canonical[:at] + canonical[end:], true
}

// AppendTopicTwin appends to dst the second form TopicForms gives for topic and reports true. For a
// topic of one form, it returns dst as it was and false.
func AppendTopicTwin(dst []byte, topic string) ([]byte, bool) {
	if at, project, legacy := missingProject(topic); legacy {
		dst = append(append(append(dst, topic[:at]...), project...), '.')
		return append(dst, topic[at:]...), true
	}
	if at, end, ok := projectToken(topic); ok {
		return append(append(dst, topic[:at]...), topic[end:]...), true
	}
	return dst, false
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
