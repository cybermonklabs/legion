package delivery

import "strings"

type ParentAgents struct {
	groupOf map[string]SessionGroup
	titles  map[string]string
	names   map[string]bool
}

func NewParentAgents(groups []SessionGroup, titles map[string]string) ParentAgents {
	agents := ParentAgents{
		groupOf: make(map[string]SessionGroup),
		titles:  titles,
		names:   make(map[string]bool, len(groups)),
	}
	for _, group := range groups {
		agents.names[strings.ToLower(group.Name)] = true
		for _, session := range group.Sessions {
			agents.groupOf[session] = group
		}
	}
	return agents
}

func (p ParentAgents) Value(session string) string {
	if group, ok := p.groupOf[session]; ok {
		return group.ParentAgentValue()
	}
	title := SessionTitle(p.titles, session)
	if _, hasTitle := p.titles[session]; hasTitle && p.names[strings.ToLower(title)] {
		return title + " (" + session + ")"
	}
	return title
}
