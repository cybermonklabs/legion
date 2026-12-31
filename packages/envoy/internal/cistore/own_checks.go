package cistore

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
)

type ownMark uint8

const (
	markNone ownMark = iota
	markWindow
	markBot
	markVerification
)

func (m ownMark) rearms() bool {
	return m == markWindow || m == markVerification
}

func (m ownMark) grouped() bool {
	return m != markVerification
}

func (m ownMark) holdsHead() bool {
	return m != markVerification
}

func (m ownMark) markedLine() string {
	switch m {
	case markBot:
		return mergeBotRunMarked
	case markVerification:
		return verificationRunMarked
	default:
		return ""
	}
}

const verificationRunMarked = "dispatch verification run marked"

func (c Check) own() ownMark {
	switch {
	case c.MergeWindow:
		return markWindow
	case c.MergeBot:
		return markBot
	case c.Verification:
		return markVerification
	default:
		return markNone
	}
}

func (c *Check) setOwn(m ownMark) {
	c.MergeWindow, c.MergeBot, c.Verification = m == markWindow, m == markBot, m == markVerification
}

type ownCheck struct {
	mark        ownMark
	names       []string
	apps        []string
	firstMarks  bool
	dropsOthers bool
}

func ownChecks(windowApp, botApp string, verifyApps []string, marksWindowAndBot bool) []ownCheck {
	return []ownCheck{
		{mark: markWindow, names: []string{checknames.MergeWindowCheck, checknames.MergeOrderCheck}, apps: someApp(windowApp), firstMarks: marksWindowAndBot},
		{mark: markBot, names: []string{checknames.MergeBotCheck}, apps: someApp(botApp), firstMarks: marksWindowAndBot},
		{mark: markVerification, names: []string{checknames.DispatchVerificationCheck}, apps: slices.Clone(verifyApps), firstMarks: true, dropsOthers: true},
	}
}

func ownCheckName(name string) bool {
	return slices.ContainsFunc(ownChecks("", "", nil, false), func(rule ownCheck) bool { return slices.Contains(rule.names, name) })
}

func someApp(app string) []string {
	if app == "" {
		return nil
	}
	return []string{app}
}

func (s *Store) ownCheckOf(name string) (ownCheck, bool) {
	for _, rule := range s.own {
		if slices.Contains(rule.names, name) {
			return rule, true
		}
	}
	return ownCheck{}, false
}

func (s *Store) firstMark(observation contracts.CIObservation) ownMark {
	rule, found := s.ownCheckOf(observation.CheckName)
	if !found || !rule.firstMarks || !slices.Contains(rule.apps, observation.AppID) {
		return markNone
	}
	return rule.mark
}

func (s *Store) dropsRun(observation contracts.CIObservation) bool {
	rule, found := s.ownCheckOf(observation.CheckName)
	return found && rule.dropsOthers && len(rule.apps) > 0 && !slices.Contains(rule.apps, observation.AppID)
}
