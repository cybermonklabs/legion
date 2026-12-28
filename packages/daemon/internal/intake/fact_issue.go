package intake

func IssueOf(fact Fact) (string, bool) {
	return fact.namedIssue()
}
