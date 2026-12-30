package api

// 20261225213308 check-reschedule: a project controller grant or configured operator token
// can move a waiting production check's next wake earlier without restarting the merged task.
// POST /legion/v1/checks/reschedule and POST /legion/v1/operator/checks/reschedule take issue,
// openedAt, looks (completed look count), and wakeAt. The controller also supplies grantId.
// The new time must be at least one minute ahead and precede the current wake and final bound.
// The new time must respect failed-look backoff. Queued start-hold retries keep their schedule.
// A check accepts one override every two hours. An exact repeat succeeds without renewing that cooldown.
// Both routes answer 200 with wakeAt at database precision or 409 for a stale check, open look,
// parked verification, blocked or busy retry, active cooldown, or ineligible time.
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
