package issuekit

const AssigneeQuery = `select assignee from issues where key = $1`

// KeptIf is the answer of an AuthorizeStoredSuccess hook that changes no kept answer: the kept
// answer to a caller the hook admits, and nothing after the refusal it wrote.
func KeptIf(stored []byte, ok bool) ([]byte, bool) {
	if !ok {
		return nil, false
	}
	return stored, true
}
