package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/mentions"
)

func writesMention(body string, origins text.Origins) bool {
	probe := &mentionProbe{}
	located, _ := mentions.Mentions(body, origins, probe)
	return len(located) > 0 || probe.asked
}

type mentionProbe struct{ asked bool }

func (p *mentionProbe) Issues([]string) (map[string]bool, error) {
	p.asked = true
	return nil, nil
}

func (p *mentionProbe) Questions() (mentions.Questions, error) {
	p.asked = true
	return mentions.Questions{}, nil
}

func (p *mentionProbe) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }
