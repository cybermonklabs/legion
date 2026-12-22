package api

const planStagedContract = 20261222071954

func init() {
	registerEntry(contractEntry{
		id: planStagedContract, slug: "plan-staged",
		enumeratedFields: []EnumeratedField{{Answer: AnswerPlanRegister, KeyPath: "staged.state", Values: []EnumeratedValue{
			{Value: "pending", Since: planStagedContract},
			{Value: "refused", Since: planStagedContract},
			{Value: "taken", Since: planStagedContract},
		}}},
	})
}
