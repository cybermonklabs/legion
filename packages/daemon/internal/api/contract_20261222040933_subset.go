package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261222040933 subset: take-in accepts the source task IDs in tasks and answers with kind
// subset, so an architect can assign execution without taking over the source plan.
const subsetContract = 20261222040933

func init() {
	registerEntry(contractEntry{
		id: subsetContract, slug: "subset",
		enumeratedValues: []enumeratedValues{{answer: AnswerTakeIn, keyPath: "kind", values: []EnumeratedValue{
			{Value: string(record.TakeInKindSubset), Since: subsetContract},
		}}},
	})
}
