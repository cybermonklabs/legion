package checkkit

import "errors"

// StoredPlanWords is what an answer may say of err, a failure to read the stored plan that a check result rests
// on: the words name the plan's issue only to a reader who sees it. It is false for every other error.
func StoredPlanWords(err error) (string, bool) {
	plan, told := errors.AsType[*storedPlanError](err)
	if !told {
		return "", false
	}
	return plan.words, true
}
