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

// Rights is what the rights let a session get, in the form of the list rules. Only the word full makes the session one
// of a full member.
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
// may follow. While private is not whole, the verdict is Later for a topic that names a project outside the rights, and
// for a limited member's topic of one Slack channel, which a project of the rights may name. A project whose channels
// are not known names none. A text that is no topic is refused for good, whatever could be read.
func Judge(session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList, named []string) []mailrules.TopicVerdict {
	verdicts := make([]mailrules.TopicVerdict, len(named))
	for i, topic := range named {
		verdicts[i] = mailrules.JudgeTopic(topic, factsOf(topic, session, scope, allowed, private))
		if verdicts[i].Reason == native.SessionTopicReasonLimitedMember && private.State != visible.ListWhole && slackChannel(topic) != "" {
			verdicts[i] = mailrules.TopicVerdict{Topic: topic, Later: true}
		}
	}
	return verdicts
}

func factsOf(topic, session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList) mailrules.TopicFacts {
	projects := contracts.SubjectProjects(topic)
	ownChannel := isOwnChannel(slackChannel(topic), scope, private)
	namesNone := len(projects) == 0 && !ownChannel
	others := slices.DeleteFunc(projects, func(project string) bool { return slices.Contains(scope.Projects, project) })
	parent, subagent := contracts.TaskSubagentTopicOwner(topic)
	return mailrules.TopicFacts{
		Session:                session,
		OwnSubagent:            subagent && parent == session,
		Allowed:                allowed,
		Member:                 scope.Member,
		ProjectAccess:          accessTo(others, private),
		NoProjectTopic:         namesNone && !leavesProjectOpen(topic),
		SlackInSessionProject:  ownChannel,
		ReachesNoProject:       namesNone || len(others) > 0,
		ReachesPrivateProjects: namesNone,
	}
}

func slackChannel(topic string) string {
	rest, slack := strings.CutPrefix(topic, "notifications.slack.")
	_, rest, _ = strings.Cut(rest, ".")
	channel, _, _ := strings.Cut(rest, ".")
	if !slack || strings.ContainsAny(channel, "*>") {
		return ""
	}
	return channel
}

func isOwnChannel(channel string, scope native.CanonicalScope, private visible.PrivateList) bool {
	return private.State == visible.ListWhole && slices.ContainsFunc(private.Projects, func(project string) bool {
		return slices.Contains(scope.Projects, project) && slices.Contains(private.Channels[project], channel)
	})
}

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
