package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	named, text, err := privateFrameProjects(scope)
	event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), EdgeRules: slices.Concat(event, place), Asks: &session.ExpiryAsks{},
	}
	read, edge := readEventAsks(sessionID, text)
	facts.EdgeRules = append(facts.EdgeRules, edge...)
	if err != nil {
		facts.Unread = frameUnread(err).reason
		return facts
	}
	facts.Referenced, facts.Asks, facts.ReferencesUnread = read.referenced, &read.asks, read.unread
	return facts
}

type eventAsks struct {
	referenced []string
	asks       session.ExpiryAsks
	unread     string
}

func readEventAsks(sessionID string, text frameprojects.Text) (read eventAsks, edge []session.ExpiryAccessRule) {
	if text.Event == nil || text.EventErr != nil {
		return eventAsks{}, nil
	}
	own := func(project string) bool { return project != "" && project == text.Owner }
	read = cutForAsks(text, frameprojects.Reader{Session: sessionID, SeesResult: own})
	if hidden := read.unread; hidden != "" {
		read = cutForAsks(text, frameprojects.Reader{
			Session: sessionID, SeesResult: func(string) bool { return true }, SeesUnknownQuote: func() bool { return true },
		})
		if len(read.asks.Results) > 0 {
			read.asks.ResultsUnread = hidden
		}
		if unread := cutForAsks(text, frameprojects.Reader{Session: sessionID}).unread; unread != "" {
			edge = append(edge, session.ExpiryAccessRule{Reason: unread})
		} else {
			for _, project := range read.asks.Results {
				if project != "" {
					edge = append(edge, session.ExpiryAccessRule{Project: project, Reason: hidden})
				}
			}
		}
	}
	read.asks.Undelivered = slices.DeleteFunc(slices.Clone(undeliveredProjects(text)), own)
	return read, edge
}

func cutForAsks(text frameprojects.Text, reader frameprojects.Reader) (read eventAsks) {
	seesResult, seesQuote := reader.SeesResult, reader.SeesUnknownQuote
	reader.Sees = func(project string) bool {
		if project != "" {
			read.referenced = append(read.referenced, project)
		}
		return project != ""
	}
	if seesResult != nil {
		reader.SeesResult = func(project string) bool {
			if project == "" || project != text.Owner {
				read.asks.Results = append(read.asks.Results, project)
			}
			return seesResult(project)
		}
	}
	reader.SeesUnplaced = func() bool {
		read.asks.Unplaced = true
		return false
	}
	reader.SeesUnknownQuote = func() bool {
		read.asks.Unplaced = true
		return seesQuote != nil && seesQuote()
	}
	if _, err := text.Cut(reader); err != nil {
		return eventAsks{unread: frameUnread(err).reason}
	}
	read.referenced = slices.Compact(slices.Sorted(slices.Values(read.referenced)))
	read.asks.Results = slices.Compact(slices.Sorted(slices.Values(read.asks.Results)))
	return read
}

// privateRulesOf returns the rules that a private record adds (edgeRules.private), none where the message was on no
// private subject.
func privateRulesOf(rules []session.ExpiryAccessRule) []session.ExpiryAccessRule {
	marked := slices.IndexFunc(rules, func(rule session.ExpiryAccessRule) bool { return rule.Reason == withheldPrivateProject })
	return rules[:marked+1]
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, admitted := m.delivery.admissions.of(sessionID)
		if !admitted {
			return frameHolds()
		}
		return asEdgeVerdict(edgeRulesVerdict(m.repositories, projects, facts.EdgeRules))
	}
	ofPrivate := privateRulesOf(facts.EdgeRules)
	if m.private == nil && len(ofPrivate) == 0 {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if len(ofPrivate) > 0 {
		if answer, answered := privateRecordAnswer(held, service, edgeRulesVerdict(nil, held.projects, ofPrivate)); answered {
			return answer
		}
		if m.private == nil {
			return edgeRulesVerdict(nil, held.projects, facts.EdgeRules)
		}
	}
	if service {
		return framePasses()
	}
	return privateAccessVerdict(held, m.private.current, facts.Projects, facts.Unread, func(reader *privateReader) frameVerdict {
		asks := facts.Asks
		if asks == nil {
			asks = &session.ExpiryAsks{Results: []string{""}}
		}
		if verdict := reader.undeliveredVerdict(asks.Undelivered); verdict.action != framePass {
			return verdict
		}
		if facts.ReferencesUnread != "" {
			return frameDrops(facts.ReferencesUnread)
		}
		for _, project := range facts.Referenced {
			reader.sees(project)
		}
		hidden := false
		for _, project := range asks.Results {
			hidden = !reader.seesResult(project) || hidden
		}
		if hidden && asks.ResultsUnread != "" {
			return frameDrops(asks.ResultsUnread)
		}
		if asks.Unplaced {
			reader.seesUnplaced()
		}
		return reader.settled(framePasses())
	})
}
