package store

type TopicMatcher struct {
	index *subjectIndex
}

func NewTopicMatcher() *TopicMatcher {
	return &TopicMatcher{index: newPerMachineSubjectIndex()}
}

func (m *TopicMatcher) Set(key string, topics []string) {
	m.index.set(key, Interest{Topics: topics})
}

func (m *TopicMatcher) Remove(key string) {
	m.index.remove(key)
}

func (m *TopicMatcher) Match(topic string, visit func(key string)) {
	m.index.match("", topic, oncePerKey(visit))
}
