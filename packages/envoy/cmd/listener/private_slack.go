package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func slackProjects(projects []string, channels map[string][]string) []contracts.PrivateProject {
	private := make([]contracts.PrivateProject, 0, len(projects))
	for _, project := range projects {
		private = append(private, contracts.PrivateProject{Project: project, SlackChannels: channels[project]})
	}
	return private
}

func (s copyScope) slackChannels() []string {
	channels := []string{}
	for _, subject := range []string{s.subject, s.origin, s.text.Topic} {
		if strings.HasPrefix(subject, "notifications.slack.") {
			channel, _ := contracts.SubjectSlackChannel(subject)
			channels = append(channels, channel)
		}
	}
	slices.Sort(channels)
	return slices.Compact(channels)
}

func privateFrameVerdictWithSlack(held mailAccess, source *privateProjects, scope copyScope) frameVerdict {
	view := source.fresh()
	verdict := privateFrameVerdict(held, view.current, scope)
	if verdict.action != framePass {
		return verdict
	}
	if slack := privateSlackVerdict(held, view, scope.slackChannels()); slack.action != framePass {
		return slack
	}
	return verdict
}

func privateSlackVerdict(held mailAccess, view *privateProjectsView, channels []string) frameVerdict {
	if len(channels) == 0 {
		return framePasses()
	}
	if view == nil {
		return frameGivesBack()
	}
	lacks := func(project string) bool { return !held.known || !slices.Contains(held.receives, project) }
	matched, waits := false, false
	for _, channel := range channels {
		named, unknown := contracts.SlackChannelProjects(channel, view.slack)
		switch {
		case !slices.ContainsFunc(named, lacks):
		case held.known:
			return frameDrops(withheldPrivateProject)
		default:
			return frameGivesBack()
		}
		matched = matched || len(named) != 0
		waits = waits || slices.ContainsFunc(unknown, lacks)
	}
	if !matched && waits {
		return frameGivesBack()
	}
	return framePasses()
}

func (h *privateHold) slackTopicRefused(topic string) (bool, error) {
	if h == nil {
		return false, nil
	}
	if _, literal := contracts.SubjectSlackChannel(topic); !literal {
		return false, nil
	}
	view := h.source.fresh()
	if view == nil {
		return false, errPrivateProjectsUnknown
	}
	named, _ := contracts.SubjectProjectsWithSlack(topic, view.slack)
	for _, project := range named {
		if refused, err := h.refuses(project); err != nil || refused {
			return refused, err
		}
	}
	return false, nil
}
