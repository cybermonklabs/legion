package api

// 20261225213308 check-reschedule: a controller grant or operator token can move a waiting
// production check's next wake earlier without restarting the task that merged.
// POST /legion/v1/checks/reschedule and POST /legion/v1/operator/checks/reschedule take issue,
// openedAt, looks (completed look count), and wakeAt. The controller also supplies grantId.
// The new time must be at least one minute ahead and precede the current wake and final bound.
// Setting the already scheduled time again succeeds without a new wake. Both routes answer
// 200 with wakeAt at database precision. A stale check, open look, or ineligible time is refused
// with 409. The operation leaves the final bound and the evidence of prior looks as they stand.
const checkRescheduleContract = 20261225213308

func init() {
	registerEntry(contractEntry{
		id: checkRescheduleContract, slug: "check-reschedule",
		answers: []Answer{
			{ID: AnswerCheckReschedule, Routes: []string{"POST " + checkRescheduleRoute}, Since: checkRescheduleContract},
		},
		identityAnswers: []AnswerID{AnswerCheckReschedule},
	})
}

const AnswerCheckReschedule AnswerID = "check-reschedule"
