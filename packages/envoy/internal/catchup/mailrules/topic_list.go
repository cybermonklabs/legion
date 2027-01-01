package mailrules

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const topicListMaxBytes = native.ListedTopicsMaxBytes

// TopicRefusal preserves each reason until the host acknowledges the topic.
type TopicRefusal struct {
	Topic   string
	Reason  string
	Instead string
}

// WaitingTopic keeps the whole list's time until a deferred follow counts.
type WaitingTopic struct {
	Topic string
	Since int64
}

// TopicList holds only topic policy, not list recovery facts.
type TopicList struct {
	Topics   []string
	TakenOff []TopicRefusal
	Waiting  []WaitingTopic
}

func cloneTopics(in TopicList) TopicList {
	return TopicList{Topics: slices.Clone(in.Topics), TakenOff: slices.Clone(in.TakenOff), Waiting: slices.Clone(in.Waiting)}
}

func forgetTopic(in *TopicList, topic string) {
	in.Topics = slices.DeleteFunc(in.Topics, func(s string) bool { return s == topic })
	in.TakenOff = slices.DeleteFunc(in.TakenOff, func(r TopicRefusal) bool { return r.Topic == topic })
	in.Waiting = slices.DeleteFunc(in.Waiting, func(w WaitingTopic) bool { return w.Topic == topic })
}

// TakeOff leaves unread rights alone and never restores a topic by itself.
func TakeOff(standing TopicList, verdicts []TopicVerdict) TopicList {
	out := cloneTopics(standing)
	for _, v := range verdicts {
		if v.Reason == "" || v.Later || !slices.Contains(out.Topics, v.Topic) {
			continue
		}
		forgetTopic(&out, v.Topic)
		out.TakenOff = append(out.TakenOff, TopicRefusal{v.Topic, v.Reason, v.Instead})
	}
	return out
}

func topicBytes(list TopicList) int {
	total := len("[")
	for _, topic := range list.Topics {
		total += native.ListedTopicSize(topic)
	}
	for _, refusal := range list.TakenOff {
		total += native.ListedTopicSize(refusal.Topic)
	}
	for _, waiting := range list.Waiting {
		total += native.ListedTopicSize(waiting.Topic)
	}
	return max(total, len("[]"))
}
