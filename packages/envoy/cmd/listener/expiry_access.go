package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
)

func (m *sessionRelays) expiryCheckedAccessFacts(sessionID, origin string, frame copyrules.StoredFrame) session.ExpiryAccessFacts {
	if refusal := frame.Refusal(); refusal != "" {
		return session.ExpiryAccessFacts{Unread: refusal, EdgeRules: []session.ExpiryAccessRule{{Reason: refusal}}}
	}
	scope := checkedCopyScope(sessionID, origin, frame)
	copied, reader := scope.copied, visible.Reader{Session: sessionID}
	var facts session.ExpiryAccessFacts
	var err error
	if project, verdict, record := privateRecordFrame(scope); record {
		if facts = privateRecordFacts(project, verdict); facts.Unread != "" {
			return facts
		}
	} else {
		var named []string
		named, err = copied.ProjectFacts(reader)
		event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
		facts = session.ExpiryAccessFacts{
			Projects: slices.Compact(slices.Sorted(slices.Values(named))), EdgeRules: slices.Concat(event, place), Asks: &session.ExpiryAsks{},
			OriginFamily: string(copied.OriginFamily()),
		}
	}
	read, edge := readEventAsks(sessionID, copied.TextFor(reader))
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
	read.asks.Undelivered = slices.DeleteFunc(slices.Clone(text.UndeliveredProjects()), own)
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

func recordedError(reason string) error {
	if reason == "" {
		return nil
	}
	return visible.Refusal(reason)
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, verdict := m.edgeProjects(sessionID)
		if verdict.action != framePass {
			return verdict
		}
		return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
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
		facts.OriginFamily = string(visible.OtherOrigin)
		return m.privateRecordAccess(held, verdict, func(private visible.PrivateList) frameVerdict {
			return recordedVerdict(sessionID, held, private, facts)
		})
	}
	return recordedVerdict(sessionID, held, m.private.visibilityList(), facts)
}

func recordedVerdict(sessionID string, held mailAccess, private visible.PrivateList, facts session.ExpiryAccessFacts) frameVerdict {
	asks := facts.Asks
	if asks == nil {
		asks = &session.ExpiryAsks{Results: []string{""}}
	}
	return privateAnswerVerdict(visible.JudgeRecorded(privateReader(sessionID, held), private, visible.RecordedFacts{
		OriginFamily: visible.OriginFamily(facts.OriginFamily), Projects: facts.Projects, ProjectErr: recordedError(facts.Unread),
		MentionedProjects: facts.Referenced, MentionErr: recordedError(facts.ReferencesUnread),
		Unplaced: asks.Unplaced, Results: asks.Results, ResultErr: recordedError(asks.ResultsUnread), Undelivered: asks.Undelivered,
	}))
}
