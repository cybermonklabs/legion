package api

// 20270101200509 issue-pod-delete: POST /legion/v1/issues/pod-delete lets the controller end the pod of an issue
// now, whatever its agents do. The daemon then starts the issue's agents again in a new pod, also after it had
// stopped trying. The answer names the pod, and says whether the daemon had stopped and whether a pause holds the
// starts. Existing answers keep their shape.
const issuePodDeleteContract = 20270101200509

func init() {
	registerEntry(contractEntry{
		id: issuePodDeleteContract, slug: "issue-pod-delete",
		answers:         []Answer{{ID: AnswerPodDelete, Routes: []string{"POST " + issuePodDeletePath}, Since: issuePodDeleteContract}},
		identityAnswers: []AnswerID{AnswerPodDelete},
	})
}
