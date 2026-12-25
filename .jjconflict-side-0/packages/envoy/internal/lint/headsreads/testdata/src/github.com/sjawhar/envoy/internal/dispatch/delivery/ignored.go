//go:build ignore

package delivery

// ignoredCopy takes the request's answers in a file go build leaves out of the package.
func ignoredCopy(answers HeadAnswers) string { // allowed: a file go build does not select is outside the rule
	return answers.heads["head"]
}

// ignoredMemory keeps answers in a file go build leaves out of the package.
type ignoredMemory struct{ kept []HeadAnswers } // allowed: a file go build does not select is outside the rule
