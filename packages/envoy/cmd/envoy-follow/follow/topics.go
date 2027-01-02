package follow

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var notFollowedSince = map[string]string{
	native.SessionTopicReasonNotATopic:            "this is not written as a topic",
	native.SessionTopicReasonPrivateLane:          "this is mail to single agents or roles, or Envoy's own, and nobody else gets it",
	native.SessionTopicReasonNameOfAnotherSession: "this is mail to one agent, and only the agent itself gets it",
	native.SessionTopicReasonPrivateProject:       "it names a private project, and no program gets messages of one",
	native.SessionTopicReasonRawCi:                "this is the raw way of CI events into Envoy, and nobody gets them there",
	native.SessionTopicReasonCiNotYet:             "Envoy does not bring CI events this way yet",
	native.SessionTopicReasonNoRight:              "Envoy's settings do not let this program follow it",
	native.SessionTopicReasonListFull:             "it does not fit into the list of topics",
	native.SessionCallRefusalListTooLarge:         "it does not fit into the list of topics",
}

var leftOut = map[string]string{
	native.SessionTopicGapPrivateProjects: "messages of private projects",
	native.SessionTopicGapCiEvents:        "CI events",
	native.SessionTopicGapDirectMail:      "mail to single agents and roles, and Envoy's own",
	native.SessionTopicGapNotStored:       "every message, since Envoy keeps none under such a name: the topic can be misspelt",
}

func wordsFor(words map[string]string, word string) string {
	if said, is := words[word]; is {
		return said
	}
	return "Envoy says " + word
}

type topicList struct {
	wants     []string
	made      int
	open      map[string]nativeclient.TopicChange
	isKnown   bool
	isWhole   bool
	at        nativeclient.ListAt
	found     *nativeclient.ListAt
	handled   *nativeclient.Word
	isJudged  bool
	owesGap   bool
	gaps      int
	followed  []string
	leavesOut map[string][]string
	not       map[string]string
	stays     map[string]bool
}

func newTopicList(wants []string) *topicList {
	l := &topicList{open: map[string]nativeclient.TopicChange{}, not: map[string]string{}, stays: map[string]bool{}}
	for _, topic := range wants {
		if !slices.Contains(l.wants, topic) {
			l.wants = append(l.wants, topic)
		}
	}
	return l
}

// CheckTopics says why Envoy cannot keep the topics in one list, and nil where it can.
func CheckTopics(topics []string) error {
	topics = newTopicList(topics).wants
	if native.ListedTopicsSize(topics) <= native.ListedTopicsMaxBytes {
		return nil
	}
	var fits, rest []string
	for _, topic := range topics {
		if native.ListedTopicsSize(append(fits, topic)) > native.ListedTopicsMaxBytes {
			rest = append(rest, topic)
		} else {
			fits = append(fits, topic)
		}
	}
	return fmt.Errorf("the topics have more than the %d bytes that Envoy keeps in one list, so nothing was changed. These do not fit:\n  %s",
		native.ListedTopicsMaxBytes, strings.Join(rest, "\n  "))
}

func (l *topicList) names(subject string) bool {
	return slices.ContainsFunc(l.wants, func(topic string) bool {
		return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool {
			return strings.Count(form, ".") <= strings.Count(subject, ".") && contracts.FilterCovers(form, subject)
		})
	})
}

func (l *topicList) holds(mail native.SessionMailCopy, goesWithoutWord bool) (why string) {
	switch {
	case !l.isKnown:
		return "Envoy has not said yet which topics this program follows"
	case !goesWithoutWord && slices.ContainsFunc(l.followed, l.isOfAnotherCopy):
		others := slices.DeleteFunc(slices.Clone(l.followed), func(topic string) bool { return !l.isOfAnotherCopy(topic) })
		return "the list of topics still holds " + strings.Join(others, ", ") + ", which this command does not follow"
	case mail.LogID == l.at.LogID && mail.ListSeq > l.at.ListSeq:
		return "Envoy has a newer list of topics than the one that this command knows"
	case l.owesGap || l.gaps > 0:
		return "the program gets a gap first"
	}
	return ""
}

func (l *topicList) isOfAnotherCopy(topic string) bool {
	return !slices.Contains(l.wants, topic) && !l.stays[topic]
}

func (l *topicList) judgesTheRunBefore() {
	if l.isJudged || l.found == nil || l.handled == nil {
		return
	}
	l.isJudged = true
	l.owesGap = l.handled.LogID != l.found.LogID || l.handled.LogSeq < l.found.ListSeq
}

func (l *topicList) owesNone() { l.isJudged, l.owesGap = true, false }

func (l *topicList) gapComes() {
	l.owesNone()
	l.gaps++
}

func (l *topicList) change(topic string, ends bool) nativeclient.TopicChange {
	l.made++
	c := nativeclient.TopicChange{ID: fmt.Sprint("follow-", l.made), Topic: topic, Ends: ends, WasFollowed: !ends && slices.Contains(l.followed, topic)}
	l.open[c.ID] = c
	return c
}

func (l *topicList) whole() (changes []nativeclient.TopicChange) {
	l.isKnown, l.isWhole = true, true
	l.owesNone()
	clear(l.open)
	for _, topic := range l.wants {
		if l.not[topic] == "" {
			changes = append(changes, l.change(topic, false))
		}
	}
	return changes
}

func (l *topicList) takes(n nativeclient.SessionNews) (bringsAGap bool) {
	wasKnown, before := l.isKnown && !l.isWhole, l.followed
	for _, c := range n.Changes {
		l.open[c.ID] = c
	}
	var answered []nativeclient.TopicChange
	for _, id := range n.Answered {
		if c, isOpen := l.open[id]; isOpen {
			answered = append(answered, c)
			delete(l.open, id)
		}
	}
	for _, no := range n.Refused {
		l.not[no.Topic] = wordsFor(notFollowedSince, no.Reason)
		if no.Instead != "" {
			l.not[no.Topic] += ". Follow " + no.Instead + " in its place"
		}
	}
	for _, off := range n.TakenOff {
		if off.Reason != nativeclient.ChangedElsewhere {
			l.not[off.Topic] = wordsFor(notFollowedSince, off.Reason)
		}
	}
	if n.List != nil {
		l.isKnown, l.isWhole = true, false
		if l.at = n.List.At; l.found == nil {
			l.found = &n.List.At
		}
		l.followed, l.leavesOut = slices.Clone(n.List.Topics), maps.Clone(n.List.LeavesOut)
		for topic, reason := range n.List.TakenOff {
			l.not[topic] = wordsFor(notFollowedSince, reason)
		}
		for _, topic := range l.followed {
			delete(l.not, topic)
		}
		maps.DeleteFunc(l.stays, func(topic string, _ bool) bool { return !slices.Contains(l.followed, topic) })
	}
	elsewhere := slices.Concat(n.TakenOff, n.TakenOn)
	for _, c := range answered {
		switch isFollowed := slices.Contains(l.followed, c.Topic); {
		case slices.Contains(elsewhere, nativeclient.TopicNotice{Topic: c.Topic, Reason: nativeclient.ChangedElsewhere}):
		case c.Ends && isFollowed:
			l.stays[c.Topic] = true
		case !c.Ends && !isFollowed && l.not[c.Topic] == "":
			l.not[c.Topic] = "Envoy does not say why"
		}
	}
	if wasKnown && n.SignedInElsewhere {
		l.isJudged, l.owesGap = true, true
	}
	hasBegun := wasKnown && slices.ContainsFunc(l.followed, func(topic string) bool {
		return slices.Contains(l.wants, topic) && !slices.Contains(before, topic)
	})
	if hasBegun || n.Gap != nil {
		l.gapComes()
	}
	l.judgesTheRunBefore()
	return hasBegun && n.Gap == nil
}

func (l *topicList) lacks() (follows, ends []string) {
	if !l.isKnown || l.isWhole {
		return nil, nil
	}
	isOpen := map[string]bool{}
	for _, c := range l.open {
		isOpen[c.Topic] = true
	}
	for _, topic := range l.wants {
		if !slices.Contains(l.followed, topic) && l.not[topic] == "" && !isOpen[topic] {
			follows = append(follows, topic)
		}
	}
	for _, topic := range l.followed {
		if l.isOfAnotherCopy(topic) && !isOpen[topic] {
			ends = append(ends, topic)
		}
	}
	return follows, ends
}

func (l *topicList) isDue() bool {
	follows, ends := l.lacks()
	return len(follows)+len(ends) > 0
}

func (l *topicList) changes() (changes []nativeclient.TopicChange) {
	follows, ends := l.lacks()
	for _, topic := range follows {
		changes = append(changes, l.change(topic, false))
	}
	for _, topic := range ends {
		changes = append(changes, l.change(topic, true))
	}
	return changes
}

func (l *topicList) saysRefused(refused []nativeclient.TopicRefusal) (lines []string) {
	for _, no := range refused {
		lines = append(lines, "not followed: "+no.Topic+": "+l.not[no.Topic])
	}
	return lines
}

func (l *topicList) isSettled() bool { return l.isKnown && len(l.open) == 0 && !l.isDue() }

func (l *topicList) isEmpty() bool { return len(l.followed) == 0 }

func (l *topicList) report(name string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "following as %s\n", name)
	for _, topic := range l.followed {
		fmt.Fprintf(&out, "  %s\n", topic)
		if l.stays[topic] {
			out.WriteString("    is not in the command: Envoy keeps it on the list all the same, so its messages come too\n")
		}
		if gaps := l.leavesOut[topic]; len(gaps) > 0 {
			said := make([]string, len(gaps))
			for i, gap := range gaps {
				said[i] = wordsFor(leftOut, gap)
			}
			fmt.Fprintf(&out, "    leaves out: %s\n", strings.Join(said, "; "))
		}
	}
	heading := "not followed\n"
	for _, topic := range l.wants {
		if slices.Contains(l.followed, topic) {
			continue
		}
		fmt.Fprintf(&out, "%s  %s: %s\n", heading, topic, l.not[topic])
		heading = ""
	}
	return out.String()
}
