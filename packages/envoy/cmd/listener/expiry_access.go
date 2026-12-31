package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/session"
)

func (m *sessionRelays) expiryCheckedAccessFacts(sessionID, origin string, frame copyrules.StoredFrame) session.ExpiryAccessFacts {
	if refusal := frame.Refusal(); refusal != "" {
		return session.ExpiryAccessFacts{Unread: refusal, EdgeRules: []session.ExpiryAccessRule{{Reason: refusal}}}
	}
	scope := checkedCopyScope(sessionID, origin, frame)
	var facts session.ExpiryAccessFacts
	var text frameprojects.Text
	var err error
	if project, verdict, record := privateRecordFrame(scope); record {
		facts, text = privateRecordFacts(project, verdict), scope.readableText()
		if facts.Unread != "" {
			return facts
		}
	} else {
		var named []string
		named, text, err = privateFrameProjects(scope)
		event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
		facts = session.ExpiryAccessFacts{
			Projects: slices.Compact(slices.Sorted(slices.Values(named))), EdgeRules: slices.Concat(event, place),
			Asks: &session.ExpiryAsks{}, OriginFamily: privateOriginFamily(scope.origin),
		}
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
		everything := func() bool { return true }
		read = cutForAsks(text, frameprojects.Reader{
			Session: sessionID, SeesResult: func(string) bool { return true }, SeesUnknownQuote: everything, SeesCutReferences: everything,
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
	seesResult, seesQuote, seesCutReferences := reader.SeesResult, reader.SeesUnknownQuote, reader.SeesCutReferences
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
		read.asks.Unplaced, read.asks.Quote = true, true
		return seesQuote != nil && seesQuote()
	}
	reader.SeesCutReferences = func() bool {
		read.asks.Unplaced = true
		return seesCutReferences != nil && seesCutReferences()
	}
	if _, err := text.Cut(reader); err != nil {
		return eventAsks{unread: frameUnread(err).reason}
	}
	read.referenced = slices.Compact(slices.Sorted(slices.Values(read.referenced)))
	read.asks.Results = slices.Compact(slices.Sorted(slices.Values(read.asks.Results)))
	return read
}

func privateRecordFacts(project string, verdict frameVerdict) session.ExpiryAccessFacts {
	if verdict.action != framePass {
		return session.ExpiryAccessFacts{PrivateRecord: true, Unread: verdict.reason,
			EdgeRules: []session.ExpiryAccessRule{{Reason: verdict.reason}}}
	}
	return session.ExpiryAccessFacts{PrivateRecord: true, Projects: []string{project},
		EdgeRules: []session.ExpiryAccessRule{{Project: project}}}
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, _, standing, verdict := m.edgeProjects(sessionID)
		if verdict.action != framePass {
			return verdict
		}
		live, _ := liveStanding(m.registry, sessionID, standing)
		return edgeRulesVerdict(m.repositories, slices.Concat(projects, live), facts.EdgeRules)
	}
	if m.private == nil && !facts.PrivateRecord {
		return framePasses()
	}
	held := m.privateScope(sessionID)
	if facts.PrivateRecord {
		verdict := framePasses()
		if facts.Unread != "" {
			verdict = frameDrops(facts.Unread)
		} else if !slices.ContainsFunc(facts.Projects, func(project string) bool { return slices.Contains(held.receives, project) }) {
			verdict = frameDrops(withheldPrivateProject)
		}
		return m.privateRecordAccess(held, verdict, recordedAsks(facts))
	}
	if verdict := privateListVerdict(facts.OriginFamily, m.private.present); verdict.action != framePass {
		return verdict
	}
	return privateAccessVerdict(held, m.private.current, facts.Projects, facts.Unread, recordedAsks(facts))
}

func recordedAsks(facts session.ExpiryAccessFacts) func(*privateReader) frameVerdict {
	return func(reader *privateReader) frameVerdict {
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
		switch {
		case asks.Quote:
			reader.seesUnknownQuote()
		case asks.Unplaced:
			reader.seesUnplaced()
		}
		return reader.settled(framePasses())
	}
}
