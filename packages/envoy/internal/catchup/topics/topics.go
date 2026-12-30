// Package topics judges what a session may follow, by its rights and the list of private projects.
package topics

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// EveryTopic is what a program may follow.
const EveryTopic = "notifications.>"

// Rights is what the rights let a session get, in the form of the list rules. No rights say whom the session works
// for, so each session counts as one of a limited member.
func Rights(session string, scope native.CanonicalScope) mailrules.ListRights {
	reader := visible.ReaderOf(session, scope, visible.LimitedMember)
	if !reader.ScopeOpensMail {
		return mailrules.ListRights{}
	}
	return mailrules.ListRights{Projects: reader.Projects, Others: 1}
}

// Judge returns one verdict for each topic of named, in their order. allowed holds the patterns of what the caller
// may follow. The verdict is Later only for a topic that names a project outside the rights while private is not
// whole. A text that is no topic is refused for good, whatever could be read.
func Judge(session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList, named []string) []mailrules.TopicVerdict {
	verdicts := make([]mailrules.TopicVerdict, len(named))
	for i, topic := range named {
		verdicts[i] = mailrules.JudgeTopic(topic, factsOf(topic, session, scope, allowed, private))
	}
	return verdicts
}

func factsOf(topic, session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList) mailrules.TopicFacts {
	projects := contracts.SubjectProjects(topic)
	namesNone := len(projects) == 0
	others := slices.DeleteFunc(projects, func(project string) bool { return slices.Contains(scope.Projects, project) })
	parent, subagent := contracts.TaskSubagentTopicOwner(topic)
	return mailrules.TopicFacts{
		Session:        session,
		OwnSubagent:    subagent && parent == session,
		Allowed:        allowed,
		ProjectAccess:  accessTo(others, private),
		NoProjectTopic: namesNone && !leavesProjectOpen(topic),
		// A limited member's session gets nothing of a public project outside its rights, and only leaves_out can
		// tell it so.
		ReachesNoProject:       namesNone || len(others) > 0,
		ReachesPrivateProjects: namesNone,
	}
}

// accessTo judges the projects of a topic that the rights do not hold. It is empty where only the unread list could
// tell.
func accessTo(others []string, private visible.PrivateList) string {
	switch {
	case len(others) == 0:
		return "open"
	case private.State != visible.ListWhole:
		return ""
	case slices.ContainsFunc(others, func(project string) bool { return slices.Contains(private.Projects, project) }):
		return "closed"
	}
	return "open"
}

// projectPrefixes begin the subjects whose next token can be a project.
var projectPrefixes = func() []string {
	const project = "PRJ"
	var prefixes []string
	for _, family := range contracts.SubjectProjectFamilies() {
		prefix, open := strings.CutSuffix(family, ">")
		if named, _, _ := contracts.SubjectProject(prefix + project + "." + project); open && named == project {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes
}()

// leavesProjectOpen reports whether topic has a wildcard before or at the place of the project, so that it can match
// messages of any project.
func leavesProjectOpen(topic string) bool {
	wildcard := strings.IndexAny(topic, "*>")
	return wildcard >= 0 && slices.ContainsFunc(projectPrefixes, func(prefix string) bool {
		return strings.HasPrefix(prefix, topic[:wildcard])
	})
}
