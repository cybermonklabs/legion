package bus

import "slices"

// LostTopics is the topics of held, those that the session's stored interest row followed before a
// call, that the consumer the call found had stopped following and that follows, the list of the
// call, puts back. Messages on them can have gone by. A consumer that is not past its start has
// passed none. A topic that no filter of this build follows is no lost one.
func (step SessionConsumerStep) LostTopics(held, follows []string) []string {
	if step.Kind != ConsumerFound || !step.Passed || len(held) == 0 {
		return nil
	}
	found, sent := filterCoverage(step.Filters), filterCoverage(SessionConsumerFilters(nil, follows))
	return slices.DeleteFunc(slices.Clone(held), func(topic string) bool { return found(topic) || !sent(topic) })
}
