package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func (m *sessionRelays) expiryFactsAndRecipient(sessionID string, stored bus.StoredMessage) (session.ExpiryAccessFacts, bool) {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	var facts session.ExpiryAccessFacts
	var text frameprojects.Text
	var err error
	if project, verdict, record := privateRecordFrame(scope); record {
		facts, text = privateRecordFacts(project, verdict), scope.readableText()
	} else {
		var named []string
		named, text, err = privateFrameProjects(scope)
		event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
		facts = session.ExpiryAccessFacts{
			Projects: slices.Compact(slices.Sorted(slices.Values(named))), EdgeRules: slices.Concat(event, place), Asks: &session.ExpiryAsks{},
		}
	}
	recipientRead := m.recordExpiryRecipient(stored.Subject, text, &facts)
	if facts.Unread != "" {
		return facts, recipientRead
	}
	read, edge := readEventAsks(sessionID, text)
	facts.EdgeRules = append(facts.EdgeRules, edge...)
	if err != nil {
		facts.Unread = frameUnread(err).reason
		return facts, recipientRead
	}
	facts.Referenced, facts.Asks, facts.ReferencesUnread = read.referenced, &read.asks, read.unread
	return facts, recipientRead
}

func (m *sessionRelays) recordExpiryRecipient(subject string, text frameprojects.Text, facts *session.ExpiryAccessFacts) bool {
	if !m.cfg.recipientAccess().stands() || m.cfg.privacy.current() == bus.PrivacyAnswerOpen {
		return false
	}
	var item contracts.Envelope
	if json.Unmarshal(text.Data, &item) != nil || item.Source != "dispatch" {
		return true
	}
	facts.Source = item.Source
	if issue := ordinaryExpiryIssue(subject, text, item); issue != "" {
		facts.IssueKey = issue
		return true
	}
	facts.EventID, facts.SourceEventID, facts.Topic, facts.Role = item.EventID, item.SourceEventID, item.Topic, item.Role
	return true
}

func ordinaryExpiryIssue(subject string, text frameprojects.Text, item contracts.Envelope) string {
	if text.EventErr != nil || text.Event == nil || text.Delivery != nil || item.Role != "" {
		return ""
	}
	issue := roleframe.JSONText(text.Event["issue_key"])
	if _, ok := contracts.IssueProject(issue); !ok || roleframe.JSONText(text.Event["artifact_id"]) != "" {
		return ""
	}
	storedIssue, _, stored := contracts.IssueEventKey(subject)
	shownIssue, _, shown := contracts.IssueEventKey(item.Topic)
	if !stored || !shown || storedIssue != issue || shownIssue != issue {
		return ""
	}
	payload, err := roleframe.JSONObject(text.Event["payload"])
	if err != nil || !contracts.DispatchEventRestsOnIssue(roleframe.JSONText(text.Event["type"]), issue, payload) {
		return ""
	}
	return issue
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
		projects, verdict := m.edgeProjects(sessionID)
		if verdict.action != framePass {
			return verdict
		}
		return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
	}
	if m.private == nil && !facts.PrivateRecord {
		return framePasses()
	}
	held := m.private.mailAccessOf(m.sessions, sessionID)
	if facts.PrivateRecord {
		verdict := framePasses()
		if facts.Unread != "" {
			verdict = frameDrops(facts.Unread)
		} else if !slices.ContainsFunc(facts.Projects, func(project string) bool { return slices.Contains(held.receives, project) }) {
			verdict = frameDrops(withheldPrivateProject)
		}
		return m.private.privateRecordAccess(held, verdict, recordedAsks(facts))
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

func (m *sessionRelays) expiryRecipientVerdict(ctx context.Context, sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	named := listenerwire.SessionAccessItem{IssueKey: facts.IssueKey, Role: facts.Role}
	if named.IssueKey == "" {
		named.EventID, named.SourceEventID, named.Topic = facts.EventID, facts.SourceEventID, facts.Topic
	}
	recipient, err := m.cfg.judgeNamed(ctx, sessionID, facts.Source, named)
	switch {
	case err == nil && recipient.outcome == recipientRefused:
		return frameDrops(withheldRecipientRefused)
	case err == nil && recipient.outcome == recipientAllowed:
		return framePasses()
	}
	return frameGivesBack()
}

const expiryQuestionsAtOnce = 4

func (m *sessionRelays) expiryVerdicts(ctx context.Context, sessionID string, lost []session.ExpiryCandidate) func(session.ExpiryAccessFacts) frameVerdict {
	type decision struct {
		facts   session.ExpiryAccessFacts
		verdict frameVerdict
	}
	var decisions []*decision
	of := func(facts session.ExpiryAccessFacts) int {
		return slices.IndexFunc(decisions, func(held *decision) bool { return held.facts.Equal(facts) })
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget()/2)
	defer cancel()
	var questions sync.WaitGroup
	slots := make(chan struct{}, expiryQuestionsAtOnce)
	for _, candidate := range lost {
		facts := candidate.AccessFacts
		if of(facts) >= 0 {
			continue
		}
		next := &decision{facts: facts, verdict: m.expiryVerdict(sessionID, facts)}
		decisions = append(decisions, next)
		if next.verdict.action != framePass {
			continue
		}
		slots <- struct{}{}
		questions.Go(func() {
			defer func() { <-slots }()
			next.verdict = m.expiryRecipientVerdict(ctx, sessionID, facts)
		})
	}
	questions.Wait()
	return func(facts session.ExpiryAccessFacts) frameVerdict {
		if at := of(facts); at >= 0 {
			return decisions[at].verdict
		}
		return frameGivesBack()
	}
}

func (m *sessionRelays) judgeExpiredRecipients(ctx context.Context, sessionID string, expiry *session.KnownExpiry) func(session.ExpiryAccessFacts) bool {
	verdicts := m.expiryVerdicts(ctx, sessionID, expiry.Lost)
	expiry.Lost = slices.DeleteFunc(expiry.Lost, func(lost session.ExpiryCandidate) bool {
		if verdict := verdicts(lost.AccessFacts); verdict.action != frameDrop || verdict.reason != withheldRecipientRefused {
			return false
		}
		for i := range expiry.Reports {
			report := &expiry.Reports[i]
			report.Losses = slices.DeleteFunc(slices.Clone(report.Losses), func(key session.ExpiryKey) bool { return key == lost.Key() })
		}
		return true
	})
	expiry.Reports = slices.DeleteFunc(expiry.Reports, func(report session.ExpiryReport) bool {
		return len(report.Losses) == 0 && len(report.Notices) == 0
	})
	return func(facts session.ExpiryAccessFacts) bool { return verdicts(facts).action == framePass }
}

type expiryRecipientInspection struct {
	facts     session.ExpiryAccessFacts
	inspected bool
}

func (m *sessionRelays) fillExpiryRecipients(ctx context.Context, sessionID string, read session.ExpiryRead, expiry *session.KnownExpiry, recipients map[session.ExpiryKey]expiryRecipientInspection) error {
	if !m.cfg.recipientAccess().stands() || m.cfg.privacy.current() == bus.PrivacyAnswerOpen {
		return nil
	}
	for i := range expiry.Owed {
		owed := &expiry.Owed[i]
		if owed.RecipientRead || owed.StreamID != read.StreamID || owed.Sequence < read.First {
			continue
		}
		recipient, found := recipients[owed.Key()]
		if !found {
			stored, err := m.cfg.client.StoredMessageAt(ctx, owed.Sequence)
			if errors.Is(err, nats.ErrMsgNotFound) {
				recipients[owed.Key()] = expiryRecipientInspection{}
				continue
			}
			if err != nil {
				return err
			}
			_, text, _ := privateFrameProjects(copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data))
			recipient.inspected = m.recordExpiryRecipient(stored.Subject, text, &recipient.facts)
			recipients[owed.Key()] = recipient
		}
		if !recipient.inspected {
			continue
		}
		owed.RecipientRead = true
		facts := recipient.facts
		owed.AccessFacts.Source, owed.AccessFacts.IssueKey = facts.Source, facts.IssueKey
		owed.AccessFacts.EventID, owed.AccessFacts.SourceEventID = facts.EventID, facts.SourceEventID
		owed.AccessFacts.Topic, owed.AccessFacts.Role = facts.Topic, facts.Role
	}
	return nil
}
