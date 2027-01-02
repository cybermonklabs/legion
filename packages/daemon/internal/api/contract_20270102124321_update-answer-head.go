package api

// 20270102124321 update-answer-head records only the round acknowledgement.
// The request still accepts an optional head from older plugins, and the
// daemon ignores it. New claim views omit the optional updateHead field.
const updateAnswerHeadContract = 20270102124321

func init() {
	registerEntry(contractEntry{id: updateAnswerHeadContract, slug: "update-answer-head"})
}
