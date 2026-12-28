package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/session"
)

func expiryBuild(renames ghrename.Renames) string {
	build := buildversion.Current()
	sum := sha256.Sum256([]byte(cmp.Or(build.Commit, build.Revision) + "\n" + renames.String()))
	return hex.EncodeToString(sum[:4])
}

func (m *sessionRelays) expiryAccessFacts(sessionID string, stored bus.StoredMessage) session.ExpiryAccessFacts {
	scope := copyScopeOf(sessionID, stored.Subject, stored.Keep.Origin, stored.Data)
	named, unread := privateFrameProjects(scope)
	event, place := edgeFrameRules(scope, m.cfg.repositoryRenames.CanonicalTopic)
	facts := session.ExpiryAccessFacts{
		Projects: slices.Compact(slices.Sorted(slices.Values(named))), Unread: unread,
		EdgeRules: slices.Concat(event, place),
	}
	referenced, referencesUnread := scope.references()
	if referencesUnread != "" {
		facts.EdgeRules = append(facts.EdgeRules, session.ExpiryAccessRule{Reason: referencesUnread})
	}
	if unread == "" {
		facts.Referenced, facts.ReferencesUnread = referenced, referencesUnread
	}
	return facts
}

func (s copyScope) references() (projects []string, unread string) {
	if s.text.Owner == "" {
		return nil, ""
	}
	if _, err := s.text.Cut(func(project string) bool {
		projects = append(projects, project)
		return true
	}, func() bool { return true }); err != nil {
		return nil, frameUnread(err).reason
	}
	return slices.Compact(slices.Sorted(slices.Values(projects))), ""
}

func (m *sessionRelays) expiryVerdict(sessionID string, facts session.ExpiryAccessFacts) frameVerdict {
	if m.repositories != nil {
		projects, admitted := m.delivery.admissions.of(sessionID)
		if !admitted {
			return frameHolds()
		}
		return edgeRulesVerdict(m.repositories, projects, facts.EdgeRules)
	}
	if m.private == nil {
		return framePasses()
	}
	held, service := m.privateScope(sessionID)
	if service {
		return framePasses()
	}
	return privateAccessVerdict(held, m.private.current, facts.Projects, facts.Unread, func(private []string, readable bool) frameVerdict {
		if facts.ReferencesUnread != "" {
			return frameDrops(facts.ReferencesUnread)
		}
		for _, project := range facts.Referenced {
			if slices.Contains(held.projects, project) || (readable && !slices.Contains(private, project)) {
				continue
			}
			if !readable || !held.known {
				return frameGivesBack()
			}
		}
		return framePasses()
	})
}
