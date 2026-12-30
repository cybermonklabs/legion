package contracts

import (
	"slices"
	"strings"
)

// PrivateProject names a private project and its Slack channel IDs. Nil channels are unknown;
// a non-nil empty slice means the project has no channels.
type PrivateProject struct {
	Project       string
	SlackChannels []string
}

// SubjectSlackChannel returns the literal channel ID in a Slack subject or topic pattern.
func SubjectSlackChannel(subject string) (string, bool) {
	if !strings.HasPrefix(subject, "notifications.slack.") {
		return "", false
	}
	tokens := strings.Split(subject, ".")
	if len(tokens) <= 3 || !isLiteral(tokens[3]) {
		return "", false
	}
	return tokens[3], true
}

// SubjectProjectsWithSlack returns the projects a subject names, and for a Slack subject what
// SlackChannelProjects returns for its channel. Non-Slack subjects use SubjectProjects.
func SubjectProjectsWithSlack(subject string, private []PrivateProject) (projects, unknown []string) {
	if !strings.HasPrefix(subject, "notifications.slack.") {
		return SubjectProjects(subject), nil
	}
	channel, _ := SubjectSlackChannel(subject)
	return SlackChannelProjects(channel, private)
}

// SlackChannelProjects returns the private projects whose Slack channel IDs include channel.
// Unknown contains projects whose channels are unknown only when no project names channel, so an
// empty channel, that of a Slack subject with no literal channel ID, returns each of them.
func SlackChannelProjects(channel string, private []PrivateProject) (projects, unknown []string) {
	for _, entry := range private {
		if slices.Contains(entry.SlackChannels, channel) && !slices.Contains(projects, entry.Project) {
			projects = append(projects, entry.Project)
		}
	}
	if len(projects) != 0 {
		return projects, nil
	}
	for _, entry := range private {
		if entry.SlackChannels == nil && !slices.Contains(unknown, entry.Project) {
			unknown = append(unknown, entry.Project)
		}
	}
	return nil, unknown
}
