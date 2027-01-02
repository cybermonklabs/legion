package follow

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const changedElsewhere = "changed_elsewhere"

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
	changedElsewhere:                              "another copy of this program has changed the list of topics",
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
	wants      []string
	made       int
	open       map[string]bool
	isCompared bool
	followed   []string
	leavesOut  map[string][]string
	not        map[string]string
}

func newTopicList(wants []string) *topicList {
	l := &topicList{open: map[string]bool{}, not: map[string]string{}}
	for _, topic := range wants {
		if !slices.Contains(l.wants, topic) {
			l.wants = append(l.wants, topic)
		}
	}
	return l
}

// CheckTopics names the topics that do not fit into the one list that Envoy keeps of a program, and is nil where all do.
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

func (l *topicList) change(topic string, ends bool) nativeclient.TopicChange {
	l.made++
	id := fmt.Sprint("follow-", l.made)
	l.open[id] = true
	return nativeclient.TopicChange{ID: id, Topic: topic, Ends: ends}
}

func (l *topicList) whole() (changes []nativeclient.TopicChange) {
	l.isCompared = true
	clear(l.open)
	for _, topic := range l.wants {
		if l.not[topic] == "" {
			c := l.change(topic, false)
			c.WasFollowed = slices.Contains(l.followed, topic)
			changes = append(changes, c)
		}
	}
	return changes
}

func (l *topicList) takes(n nativeclient.SessionNews) (changes []nativeclient.TopicChange) {
	for _, id := range n.Answered {
		delete(l.open, id)
	}
	for _, no := range n.Refused {
		l.not[no.Topic] = wordsFor(notFollowedSince, no.Reason)
		if no.Instead != "" {
			l.not[no.Topic] += ". Follow " + no.Instead + " in its place"
		}
	}
	for _, off := range n.TakenOff {
		l.not[off.Topic] = wordsFor(notFollowedSince, off.Reason)
	}
	if n.List == nil {
		return nil
	}
	l.followed, l.leavesOut = slices.Clone(n.List.Topics), maps.Clone(n.List.LeavesOut)
	for topic, reason := range n.List.TakenOff {
		l.not[topic] = wordsFor(notFollowedSince, reason)
	}
	for _, topic := range l.followed {
		delete(l.not, topic)
	}
	if l.isCompared {
		return nil
	}
	l.isCompared = true
	for _, topic := range l.wants {
		if !slices.Contains(l.followed, topic) && l.not[topic] == "" {
			changes = append(changes, l.change(topic, false))
		}
	}
	for _, topic := range l.followed {
		if !slices.Contains(l.wants, topic) {
			changes = append(changes, l.change(topic, true))
		}
	}
	return changes
}

func (l *topicList) saysRefused(refused []nativeclient.TopicRefusal) (lines []string) {
	for _, no := range refused {
		lines = append(lines, "not followed: "+no.Topic+": "+l.not[no.Topic])
	}
	return lines
}

func (l *topicList) isSettled() bool { return l.isCompared && len(l.open) == 0 }

func (l *topicList) isEmpty() bool { return len(l.followed) == 0 }

func (l *topicList) report(name string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "following as %s\n", name)
	for _, topic := range l.followed {
		fmt.Fprintf(&out, "  %s\n", topic)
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
		why := l.not[topic]
		if why == "" {
			why = "Envoy does not say why"
		}
		fmt.Fprintf(&out, "%s  %s: %s\n", heading, topic, why)
		heading = ""
	}
	return out.String()
}
