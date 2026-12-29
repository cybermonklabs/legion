package copyrules

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ForgedTopic is a topic that does not name the subject its publisher may write.
const ForgedTopic = "forged_topic"

// TopicRefusal compares only publisher-owned sends. Service copies deliberately carry a
// recipient topic different from their stored subject, so their stored subject alone routes them.
func TopicRefusal(storedSubject, envelopeTopic string) string {
	if role, ok := strings.CutPrefix(storedSubject, contracts.RoleTopicPrefix); ok {
		topicRole, topicIsRole := strings.CutPrefix(envelopeTopic, contracts.RoleTopicPrefix)
		storedClaim, storedErr := contracts.RoleClaimOf(role)
		topicClaim, topicErr := contracts.RoleClaimOf(topicRole)
		if topicIsRole && storedErr == nil && topicErr == nil && storedClaim.Key == topicClaim.Key {
			return ""
		}
		return ForgedTopic
	}
	if agent, ok := strings.CutPrefix(storedSubject, contracts.AgentTopicPrefix); ok {
		if !strings.Contains(agent, ".") {
			return ""
		}
		twin, valid := contracts.LegacyTwin(storedSubject)
		if envelopeTopic == storedSubject || valid && envelopeTopic == twin {
			return ""
		}
		return ForgedTopic
	}
	if strings.HasPrefix(storedSubject, "notifications.team.") && storedSubject != envelopeTopic {
		return ForgedTopic
	}
	return ""
}
