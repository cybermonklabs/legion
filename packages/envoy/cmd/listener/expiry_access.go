package main

import (
	"errors"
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
	name, _ := copied.PrivateName()
	named, err := copied.ProjectFacts(reader)
	if name != nil && name.Err != nil {
		return factsForNobody(name.Err)
	}
	if errors.Is(err, frameprojects.ErrProtectedProjectsUnread) {
		return factsForNobody(err)
	}
	facts := session.ExpiryAccessFacts{Projects: slices.Compact(slices.Sorted(slices.Values(named))), Login: copied.Login, Asks: &session.ExpiryAsks{}}
	if name != nil {
		others := slices.DeleteFunc(facts.Projects, func(project string) bool { return project == name.Project })
		facts.PrivateRecord, facts.Projects = true, append([]string{name.Project}, others...)
		facts.EdgeRules = append([]session.ExpiryAccessRule{{Project: name.Project}}, edgeLoginRules(copied.Login)...)
	} else {
		event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
		facts.EdgeRules, facts.OriginFamily = slices.Concat(event, place), string(copied.OriginFamily())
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

func factsForNobody(err error) session.ExpiryAccessFacts {
	reason := frameUnread(err).reason
	return session.ExpiryAccessFacts{PrivateRecord: true, Unread: reason, EdgeRules: []session.ExpiryAccessRule{{Reason: reason}}}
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
	read.asks.Undelivered = slices.DeleteFunc(slices.Clone(text.UndeliveredProjects(frameprojects.Reader{Session: sessionID})), own)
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

func recordedError(reason string) error {
	if reason == "" {
		return nil
	}
	return visible.Refusal(reason)
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		return m.edgeJudges(sessionID, func(projects []string) frameVerdict {
			return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
		})
	}
	if m.private == nil && !facts.PrivateRecord && facts.Login == "" {
		return framePasses()
	}
	asks := facts.Asks
	if asks == nil {
		asks = &session.ExpiryAsks{Results: []string{""}}
	}
	recorded := visible.RecordedFacts{
		OriginFamily: visible.OriginFamily(facts.OriginFamily), Projects: facts.Projects, ProjectErr: recordedError(facts.Unread), Login: facts.Login,
		MentionedProjects: facts.Referenced, MentionErr: recordedError(facts.ReferencesUnread),
		Unplaced: asks.Unplaced, Quote: asks.Quote, Results: asks.Results, ResultErr: recordedError(asks.ResultsUnread), Undelivered: asks.Undelivered,
	}
	if facts.PrivateRecord {
		recorded.Private = &visible.PrivateName{Err: recorded.ProjectErr}
		if len(facts.Projects) > 0 {
			recorded.Private.Project, recorded.Projects = facts.Projects[0], facts.Projects[1:]
		}
	}
	return privateAnswerVerdict(visible.JudgeRecorded(privateReader(sessionID, m.privateScope(sessionID)), m.private.visibilityList(), recorded))
}
