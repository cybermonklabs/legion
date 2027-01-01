package copyrules

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// ForgedTopic is the refusal of a stored message whose envelope names, by its topic or its role
// mark, what the subject it is stored on does not.
const ForgedTopic = "forged_topic"

const teamTopicPrefix = "notifications.team."

// StoredRole names the role that a stored message is for, as written before contracts.RoleClaimOf
// reads its claim, and whether the envelope's role mark names it rather than a role lane.
//
// On a subject that a session or program may publish itself (a role subject, a four-token agent
// subject or a team subject) the stored subject alone names the role: a role subject its own, the
// others none. There a topic that names neither the stored subject nor its equivalent form (the old
// and project forms of one role claim, the three- and four-token agent subjects of one session),
// and any role mark, is ForgedTopic. A refused role subject still names its own role, so that a
// caller can report on that role and on no other.
//
// Every other subject routes by itself: a service copy deliberately carries a recipient topic, and
// the listener forwards a role's message on its holder's three-token agent subject. There the
// envelope's role topic names the role, and failing that its role mark.
func StoredRole(storedSubject, envelopeTopic, roleMark string) (role string, marked bool, refusal string) {
	if lane, ok := strings.CutPrefix(storedSubject, contracts.RoleTopicPrefix); ok {
		if roleMark != "" || !sameRoleClaim(lane, envelopeTopic) {
			return lane, false, ForgedTopic
		}
		return lane, false, ""
	}
	if publishedBySender(storedSubject) {
		if roleMark != "" || !sameSender(storedSubject, envelopeTopic) {
			return "", false, ForgedTopic
		}
		return "", false, ""
	}
	if lane, ok := strings.CutPrefix(envelopeTopic, contracts.RoleTopicPrefix); ok && lane != "" {
		if claim, _ := contracts.RoleClaimOf(lane); claim.Key != "" {
			return lane, false, ""
		}
	}
	return roleMark, roleMark != "", ""
}

// TopicNamesSubject reports whether an envelope's topic names the subject its message is stored on:
// the same role claim on a role subject, the same session on a four-token agent subject in either
// of its forms, and the same words on every other subject.
func TopicNamesSubject(storedSubject, envelopeTopic string) bool {
	if lane, ok := strings.CutPrefix(storedSubject, contracts.RoleTopicPrefix); ok {
		return sameRoleClaim(lane, envelopeTopic)
	}
	return sameSender(storedSubject, envelopeTopic)
}

func sameRoleClaim(lane, envelopeTopic string) bool {
	named, ok := strings.CutPrefix(envelopeTopic, contracts.RoleTopicPrefix)
	stored, storedErr := contracts.RoleClaimOf(lane)
	claim, claimErr := contracts.RoleClaimOf(named)
	return ok && storedErr == nil && claimErr == nil && stored.Key == claim.Key
}

func publishedBySender(subject string) bool {
	agent, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	return ok && strings.Contains(agent, ".") || strings.HasPrefix(subject, teamTopicPrefix)
}

func sameSender(storedSubject, envelopeTopic string) bool {
	if envelopeTopic == storedSubject {
		return true
	}
	if !strings.HasPrefix(storedSubject, contracts.AgentTopicPrefix) {
		return false
	}
	twin, ok := contracts.LegacyTwin(storedSubject)
	return ok && envelopeTopic == twin
}
