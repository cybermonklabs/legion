package bus

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SessionFilterLeftOut is a topic of a session's interest row that SessionTopicFilter leaves out
// as no topic the session can follow, with what made it go. Merged is "" for a topic that does not
// begin with the literal NotificationTopicPrefix; for a wildcard topic that fed a filter of the
// reduction reaching another session's private subjects, it is that filter, and Mates the other
// topics that fed it, in the order of the filter.
type SessionFilterLeftOut struct {
	Topic  string
	Merged string
	Mates  []string
}

// SessionTopicFilter is the subjects the listener filters sessionID's consumer on for topics, the
// topics of the session's interest row, before SessionConsumerFilters adds each subject's forms and
// reduces them: the session's agent subject in the old form and each topic the listener keeps, a
// topic of GitHub's lane whose kind token is a wildcard expanded to the kinds a session gets
// without naming them (contracts.GithubSessionTopics). It also returns each topic it leaves out by
// a rule a registration names in its answer (SessionFilterLeftOut). cmd/listener's
// sessionConsumerFilter states each rule and why it holds; the listener and any reader that must
// build the filter the listener built call this one function.
func SessionTopicFilter(sessionID string, topics []string) ([]string, []SessionFilterLeftOut) {
	filter, leftOut := SessionTopicFilterUnexpanded(sessionID, topics)
	expanded := make([]string, 0, len(filter))
	for _, topic := range filter {
		if !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			expanded = append(expanded, topic)
			continue
		}
		expanded = append(expanded, contracts.GithubSessionTopics(topic)...)
	}
	return expanded, leftOut
}

// SessionTopicFilterUnexpanded is SessionTopicFilter with its topics of GitHub's lane as the row
// spells them, before contracts.GithubSessionTopics expands their wildcard kind, which leaves
// nothing out.
//
// It leaves out, silently, a topic the server would refuse as a filter subject
// (CheckFilterSubject), a role lane or the exception lane of one (RoleLane), a wildcard topic that
// reaches a private stream subject other than the session's own, and a task subagent's agent topic
// that reaches one. It leaves out, and returns, a topic that does not begin with the literal
// NotificationTopicPrefix, then each wildcard topic that fed a filter of the reduction of the rest
// that reaches another session's private subjects (leaveOutLeakingMerges).
func SessionTopicFilterUnexpanded(sessionID string, topics []string) ([]string, []SessionFilterLeftOut) {
	filter := make([]string, 0, len(topics)+1)
	filter = append(filter, contracts.LegacyAgentSubject(sessionID))
	var leftOut []SessionFilterLeftOut
	for _, topic := range topics {
		if CheckFilterSubject(topic) != nil || RoleLane(topic) || wildcardReachesAnotherSession(sessionID, topic) {
			continue
		}
		if IsTaskSubagentAgentTopic(topic) && ReachesPrivateStreamSubject(sessionID, topic, nil) {
			continue
		}
		if !strings.HasPrefix(topic, NotificationTopicPrefix) {
			leftOut = append(leftOut, SessionFilterLeftOut{Topic: topic})
			continue
		}
		filter = append(filter, topic)
	}
	filter, merges := leaveOutLeakingMerges(sessionID, filter)
	return filter, append(leftOut, merges...)
}

// wildcardReachesAnotherSession reports whether topic, a topic of sessionID's interest row, has a
// `*` or `>` token and reaches a private stream subject that is not the session's own
// (ReachesPrivateStreamSubject, read with no roles). The session's own agent subject in the new
// form under a wildcard project (notifications.agent.*.<session>) is its own and does not. A
// literal topic never does here: the rule read with no roles counts a controller notice lane as
// private whatever the session holds, and the row keeps such a lane only while its claim names the
// session (store.MergedTopics), which is the rule's own reading with the session's roles.
func wildcardReachesAnotherSession(sessionID, topic string) bool {
	return HasWildcardToken(topic) && ReachesPrivateStreamSubject(sessionID, topic, nil)
}

// HasWildcardToken reports whether topic has a `*` or `>` token.
func HasWildcardToken(topic string) bool {
	tokens := strings.Split(topic, ".")
	return slices.Contains(tokens, "*") || slices.Contains(tokens, ">")
}

// leaveOutLeakingMerges is filter without the wildcard topics that fed a filter of its reduction
// (SessionConsumerReduction, the filter set the consumer carries, forms of each topic included)
// that has a wildcard token and reaches a private stream subject other than sessionID's own, and
// those topics with what made each go. The reduction tracks, for each filter it makes, the topics
// whose forms went into it (ReducedSessionFilter.Fed): a filter that is one topic's form as it came
// is that topic's own, and one the reduction merged was fed by every topic a form of which went
// into that merge or a merge before it. So a merge that reaches another session takes out exactly
// the wildcard topics that fed it, through a chain of merges and through a topic's other form
// (contracts.TopicForms) alike, and a topic the merged filter only contains, such as
// notifications.envoy.exceptions.notifications.github.> beside the pair
// notifications.envoy.exceptions.foo.* and notifications.envoy.exceptions.*.bar, fed nothing and
// stays.
//
// A literal topic is never left out: it overlaps another topic only when that one contains it,
// so it merges with nothing as it is spelled, and the only wildcard forms a literal has, the old
// form of an agent subject or of its exception lane read under every project
// (notifications.agent.*.<session>), name only the subjects that literal names. Such a form that
// reaches another session, the form of another session's agent subject an earlier build's row
// left, is that literal's own filter and leaves nothing out. Every merge has a wildcard topic
// among what fed it, since two literals' forms never overlap without one containing the other.
//
// Each pass reduces the filter, leaves out every topic so found, and reduces again, until a pass
// finds none: each pass that finds one leaves out at least one wildcard topic, so the loop ends,
// and a row with no such filter is reduced once and left as it is.
func leaveOutLeakingMerges(sessionID string, filter []string) ([]string, []SessionFilterLeftOut) {
	var leftOut []SessionFilterLeftOut
	for {
		var found []SessionFilterLeftOut
		isFound := func(topic string) bool {
			return slices.ContainsFunc(found, func(left SessionFilterLeftOut) bool { return left.Topic == topic })
		}
		for _, reduced := range SessionConsumerReduction(filter) {
			if !HasWildcardToken(reduced.Subject) || !ReachesPrivateStreamSubject(sessionID, reduced.Subject, nil) {
				continue
			}
			for _, topic := range reduced.Fed {
				if !HasWildcardToken(topic) || isFound(topic) {
					continue
				}
				mates := slices.DeleteFunc(slices.Clone(reduced.Fed), func(other string) bool { return other == topic })
				found = append(found, SessionFilterLeftOut{Topic: topic, Merged: reduced.Subject, Mates: mates})
			}
		}
		if len(found) == 0 {
			return filter, leftOut
		}
		leftOut = append(leftOut, found...)
		filter = slices.DeleteFunc(slices.Clone(filter), isFound)
	}
}
