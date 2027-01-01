// Package topics judges what a session may follow, by its rights and the list of private projects.
package topics

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// EveryTopic is what a program may follow.
const EveryTopic = "notifications.>"

// Rights is what the rights let a session get, in the form of the list rules. Only a full member's session gets the
// mail of public projects that the rights do not name.
func Rights(session string, scope native.CanonicalScope) mailrules.ListRights {
	reader := visible.ReaderOf(session, scope)
	if !reader.ScopeOpensMail {
		return mailrules.ListRights{}
	}
	rights := mailrules.ListRights{Projects: reader.Projects, Others: 1}
	if reader.Member == visible.FullMember {
		rights.Others = 2
	}
	return rights
}

// Judge returns one verdict for each topic of named, in their order. allowed holds the patterns of what the caller
// may follow. The verdict is Later only for a topic that names a project outside the rights while private is not
// whole. A text that is no topic is refused for good, whatever could be read, and one that is longer than a subject
// can be is not read at all.
func Judge(session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList, named []string) []mailrules.TopicVerdict {
	verdicts := make([]mailrules.TopicVerdict, len(named))
	for i, topic := range named {
		var facts mailrules.TopicFacts
		if len(topic) <= native.SubjectMaxBytes {
			facts = factsOf(topic, session, scope, allowed, private)
		}
		verdicts[i] = mailrules.JudgeTopic(topic, facts)
	}
	return verdicts
}

func factsOf(topic, session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList) mailrules.TopicFacts {
	projects := contracts.SubjectProjects(topic)
	namesNone := len(projects) == 0
	others := slices.DeleteFunc(projects, func(project string) bool { return slices.Contains(scope.Projects, project) })
	return mailrules.TopicFacts{
		Session:                session,
		Allowed:                allowed,
		Member:                 scope.Member,
		ProjectAccess:          accessTo(others, private),
		NoProjectTopic:         namesNone && !leavesProjectOpen(topic),
		ReachesNoProject:       namesNone || len(others) > 0,
		ReachesPrivateProjects: namesNone,
		NotStored:              !slices.ContainsFunc(storedSubjects, func(stored string) bool { return bus.SubjectsOverlap(topic, stored) }),
	}
}

var storedSubjects = bus.StreamCapturableSubjects()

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

func leavesProjectOpen(topic string) bool {
	wildcard := strings.IndexAny(topic, "*>")
	return wildcard >= 0 && slices.ContainsFunc(projectPrefixes, func(prefix string) bool {
		return strings.HasPrefix(prefix, topic[:wildcard])
	})
}
